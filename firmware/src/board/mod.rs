//! SenseCAP Indicator D1, ESP32-S3 side: display, touch, IO expander, user button, backlight and
//! the UART0 link (CH340) to the Mac.
//!
//! I2C (GPIO 39/40) is shared by the IO expander and the touch controller.

mod display;
mod expander;
mod touch;

use std::collections::VecDeque;
use std::sync::{Arc, Mutex};

use anyhow::{anyhow, Result};
use esp_idf_svc::hal::cpu::Core;
use esp_idf_svc::hal::delay::{FreeRtos, TickType};
use esp_idf_svc::hal::gpio::{AnyIOPin, Input, PinDriver, Pull};
use esp_idf_svc::hal::i2c::{I2cConfig, I2cDriver};
use esp_idf_svc::hal::ledc::{config::TimerConfig, LedcDriver, LedcTimerDriver};
use esp_idf_svc::hal::peripherals::Peripherals;
use esp_idf_svc::hal::task::thread::ThreadSpawnConfiguration;
use esp_idf_svc::hal::uart::{config::Config as UartConfig, UartDriver, UartTxDriver};
use esp_idf_svc::hal::units::Hertz;
use esp_idf_svc::sys;

pub use display::Display;
use expander::Expander;

/// Speed of the USB link; deckd's must match (DECK_BAUD at build time, to measure others).
fn baud() -> u32 {
    option_env!("DECK_BAUD").and_then(|b| b.parse().ok()).unwrap_or(460_800)
}

/// Bytes from the Mac kept until the main loop reads them: a whole snapshot.
const RX_MAX: usize = 64 * 1024;

/// I2C timeout in ticks (1 ms each).
const I2C_TIMEOUT: u32 = 20;

pub struct Board {
    i2c: I2cDriver<'static>,
    button: PinDriver<'static, Input>,
    backlight: LedcDriver<'static>,
    tx: UartTxDriver<'static>,
    rx: Arc<Mutex<VecDeque<u8>>>,
    pub display: Display,
}

impl Board {
    pub fn new() -> Result<Self> {
        let p = Peripherals::take()?;
        let pins = p.pins;

        let timer = LedcTimerDriver::new(p.ledc.timer0, &TimerConfig::new().frequency(Hertz(5000)))?;
        let mut backlight = LedcDriver::new(p.ledc.channel0, timer, pins.gpio45)?;
        backlight.set_duty(0)?;

        let button = PinDriver::input(pins.gpio38, Pull::Up)?;
        let mut i2c = I2cDriver::new(p.i2c0, pins.gpio39, pins.gpio40, &I2cConfig::new().baudrate(Hertz(400_000)))?;
        // installed from core 1, so its interrupt runs there: on core 0 the panel's bounce-buffer
        // interrupt delays it past the 128 bytes the hardware holds
        let (uart0, tx_pin, rx_pin) = (p.uart0, pins.gpio43, pins.gpio44);
        ThreadSpawnConfiguration { pin_to_core: Some(Core::Core1), ..Default::default() }.set()?;
        let uart = std::thread::spawn(move || {
            UartDriver::new(
                uart0,
                tx_pin,
                rx_pin,
                Option::<AnyIOPin>::None,
                Option::<AnyIOPin>::None,
                &UartConfig::default().baudrate(Hertz(baud())).rx_fifo_size(4096).tx_fifo_size(8192),
            )
        })
        .join()
        .map_err(|_| anyhow!("uart"))??;
        ThreadSpawnConfiguration::default().set()?;
        // SAFETY: valid port with its driver installed. The default (120 of 128 bytes) leaves no margin.
        unsafe { sys::esp!(sys::uart_set_rx_full_threshold(uart.port(), 48))? };
        let (tx, uart_rx) = uart.into_split();
        // its own task: a frame takes ~18 ms, and the driver's buffer must not fill up meanwhile
        let rx = Arc::new(Mutex::new(VecDeque::with_capacity(RX_MAX)));
        let queue = rx.clone();
        std::thread::Builder::new().name("serial rx".into()).stack_size(4096).spawn(move || {
            let mut buf = [0u8; 512];
            loop {
                let n = uart_rx.read(&mut buf, TickType::new_millis(2).ticks()).unwrap_or(0);
                if n > 0 {
                    let mut q: std::sync::MutexGuard<VecDeque<u8>> = queue.lock().unwrap();
                    if q.len() + n <= RX_MAX {
                        q.extend(&buf[..n]);
                    }
                }
            }
        })?;

        let mut exp = Expander::new(&mut i2c);
        exp.set(&mut i2c, expander::RP2040_RST, true); // keep the RP2040 running
        exp.output(&mut i2c, expander::RP2040_RST);
        exp.set(&mut i2c, expander::TP_RST, false);
        exp.output(&mut i2c, expander::TP_RST);
        FreeRtos::delay_ms(5);
        exp.set(&mut i2c, expander::TP_RST, true);

        let display =
            Display::new(&mut i2c, &mut exp, PinDriver::output(pins.gpio41)?, PinDriver::output(pins.gpio48)?)?;

        let mut board = Board { i2c, button, backlight, tx, rx, display };
        board.set_backlight(80);
        Ok(board)
    }

    pub fn set_backlight(&mut self, pct: u32) {
        let max = self.backlight.get_max_duty();
        let _ = self.backlight.set_duty(max * pct.min(100) / 100);
    }

    /// Finger position, in screen coordinates, while touching.
    pub fn touch(&mut self) -> Option<(i32, i32)> {
        touch::read(&mut self.i2c)
    }

    pub fn button(&self) -> bool {
        self.button.is_low()
    }

    /// Whatever has arrived on the serial link, without blocking.
    pub fn read_serial(&mut self, buf: &mut [u8]) -> usize {
        let mut q = self.rx.lock().unwrap();
        let n = buf.len().min(q.len());
        for (b, v) in buf.iter_mut().zip(q.drain(..n)) {
            *b = v;
        }
        n
    }

    /// Sends as much of `data` as fits in the driver's buffer, without blocking; returns how much.
    pub fn write_serial(&mut self, data: &[u8]) -> usize {
        let mut free = 0usize;
        // SAFETY: valid port and out pointer.
        unsafe { sys::uart_get_tx_buffer_free_size(self.tx.port(), &raw mut free) };
        let n = data.len().min(free.saturating_sub(64)); // the driver keeps some for itself
        if n == 0 {
            return 0;
        }
        self.tx.write(&data[..n]).unwrap_or(0)
    }
}

/// Milliseconds since boot (wraps after ~49 days; compare with `wrapping_sub`).
pub fn millis() -> u32 {
    // SAFETY: plain ESP-IDF getter.
    (unsafe { sys::esp_timer_get_time() } / 1000) as u32
}
