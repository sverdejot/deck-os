//! deck-os firmware for the SenseCAP Indicator D1 (ESP32-S3): the hardware under [`deck_ui::os::Os`].

mod ble;
mod board;
mod render;
mod splash;

use std::collections::VecDeque;

use anyhow::Result;
use deck_ui::os::{Action, Os, BRIGHT};
use esp_idf_svc::hal::delay::FreeRtos;
use esp_idf_svc::nvs::{EspDefaultNvsPartition, EspNvs};
use esp_idf_svc::sys;
use serde_json::json;

use ble::Ble;
use board::{millis, Board};
use render::Renderer;

const FRAME_MS: u32 = 16;
const STATS_EVERY_MS: u32 = 5000;

fn main() -> Result<()> {
    sys::link_patches();
    esp_idf_svc::log::EspLogger::initialize_default();

    // before the panel starts: flash accesses stall the cache
    let splash = splash::load();
    let nvs = EspNvs::new(EspDefaultNvsPartition::take()?, "deck-os", true)?;
    let brightness = nvs.get_u8("bright").ok().flatten().map_or(BRIGHT, u32::from);

    let mut board = Board::new()?;
    // before Bluetooth: the render bands need two big blocks of internal RAM, which the radio's
    // allocations would leave fragmented
    let mut renderer = Renderer::new()?;
    let ble = Ble::start()?;

    let mut os = Os::new(millis(), brightness, splash);
    let mut light = 0;
    let mut buf = [0u8; 1024];
    let (mut last_frame, mut last_stats, mut slowest) = (0u32, 0u32, (0u32, 0u32));
    let mut ble_up = false;
    let mut tx: VecDeque<u8> = VecDeque::new();

    loop {
        let now = millis();
        loop {
            let n = board.read_serial(&mut buf);
            if n == 0 {
                break;
            }
            os.feed(0, &buf[..n], now);
        }
        loop {
            let n = ble.read(&mut buf);
            if n == 0 {
                break;
            }
            os.feed(1, &buf[..n], now);
        }
        if ble.connected() != ble_up {
            ble_up = !ble_up;
            os.reset_link(1);
        }

        os.touch(board.touch().or(os.injected.touch), now);
        os.button(board.button() || os.injected.button, now);
        os.tick(now);
        os.send_shot(now);
        for a in os.take_actions() {
            match a {
                Action::SaveBrightness(b) => {
                    if let Err(e) = nvs.set_u8("bright", b as u8) {
                        log::warn!("nvs: {e}");
                    }
                }
                Action::ForgetBluetooth => ble.forget(),
            }
        }
        if now.wrapping_sub(last_stats) > STATS_EVERY_MS {
            last_stats = now;
            let (good, bad) = os.line_counts();
            os.stats(&json!({"good": good, "bad": bad, "frame_us": slowest.0, "draw_us": slowest.1, "up_ms": now,
                "int_free": heap(sys::MALLOC_CAP_INTERNAL).0, "int_block": heap(sys::MALLOC_CAP_INTERNAL).1,
                "int_min": heap(sys::MALLOC_CAP_INTERNAL).2, "psram_free": heap(sys::MALLOC_CAP_SPIRAM).0}));
            slowest = (0, 0);
        }
        // whatever the deck says goes over both links: the Mac uses one at a time
        let out = os.take_out();
        if !out.is_empty() {
            ble.write(&out);
            tx.extend(out);
        }
        while !tx.is_empty() {
            let n = board.write_serial(tx.as_slices().0);
            if n == 0 {
                break;
            }
            tx.drain(..n);
        }
        if os.backlight() != light {
            light = os.backlight();
            board.set_backlight(light);
        }

        if now.wrapping_sub(last_frame) > FRAME_MS && os.needs_frame(now) {
            last_frame = now;
            let (total, drawing) = renderer.frame(&mut board.display, |c| os.draw(c, now));
            slowest = (slowest.0.max(total), slowest.1.max(drawing));
        } else {
            FreeRtos::delay_ms(2);
        }
    }
}

/// Free bytes, largest free block and lowest free bytes ever of a kind of memory.
fn heap(caps: u32) -> (usize, usize, usize) {
    // SAFETY: plain ESP-IDF getters.
    unsafe {
        (
            sys::heap_caps_get_free_size(caps),
            sys::heap_caps_get_largest_free_block(caps),
            sys::heap_caps_get_minimum_free_size(caps),
        )
    }
}
