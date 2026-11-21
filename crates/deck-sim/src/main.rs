//! Deck simulator: runs the same `Os` as the firmware behind a TCP link.
//!
//! ```sh
//! deck-sim [--link 127.0.0.1:7070] [--control 127.0.0.1:7071] [--headless] [--manual-clock]
//! ```
//!
//! deckd connects to the link port. In the window the mouse is the finger and SPACE (or B) the side
//! button; S saves a screenshot. The control port takes one JSON command per line, for tests:
//!
//! `{"cmd":"touch","x":10,"y":10}` · `{"cmd":"lift"}` · `{"cmd":"button","down":true}` ·
//! `{"cmd":"advance","ms":500}` (manual clock) · `{"cmd":"shot","path":"a.png"}` · `{"cmd":"state"}` ·
//! `{"cmd":"cut"}` / `{"cmd":"mend"}` (the cable) · `{"cmd":"corrupt","lines":1}`

use std::fs::File;
use std::io::{BufRead, BufReader, BufWriter, ErrorKind, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::sync::mpsc::{channel, Receiver, Sender};
use std::time::{Duration, Instant};

use deck_ui::gfx::{Canvas, H, W};
use deck_ui::os::{Action, Os, Power, BRIGHT};
use serde_json::{json, Value};

const FRAME: Duration = Duration::from_millis(16);

type Reply = Sender<Value>;

struct Sim {
    os: Os,
    link: TcpListener,
    peer: Option<TcpStream>,
    cut: bool,
    corrupt: u32,
    start: Instant,
    /// milliseconds of the manual clock
    manual: Option<u32>,
    touch: Option<(i32, i32)>,
    button: bool,
    fb: Vec<u16>,
    frames: u32,
}

impl Sim {
    fn now(&self) -> u32 {
        self.manual.unwrap_or_else(|| self.start.elapsed().as_millis() as u32)
    }

    fn pump(&mut self) {
        let now = self.now();
        match self.link.accept() {
            Ok((s, _)) if !self.cut => {
                let _ = s.set_nonblocking(true);
                let _ = s.set_nodelay(true);
                self.os.reset_link(0);
                self.peer = Some(s);
            }
            _ => {}
        }
        let mut buf = [0u8; 65536];
        let mut dead = false;
        if let Some(p) = &mut self.peer {
            loop {
                match p.read(&mut buf) {
                    Ok(0) => {
                        dead = true;
                        break;
                    }
                    Ok(n) => {
                        for b in &mut buf[..n] {
                            if self.corrupt > 0 && *b == b'{' {
                                *b = b'#';
                                self.corrupt -= 1;
                            }
                        }
                        self.os.feed(0, &buf[..n], now);
                    }
                    Err(e) if e.kind() == ErrorKind::WouldBlock => break,
                    Err(_) => {
                        dead = true;
                        break;
                    }
                }
            }
        }
        if dead {
            self.peer = None;
        }
        self.os.touch(self.touch.or(self.os.injected.touch), now);
        let b = self.button || self.os.injected.button;
        self.os.button(b, now);
        self.os.tick(now);
        self.os.send_shot(now);
        for a in self.os.take_actions() {
            match a {
                Action::SaveBrightness(b) => eprintln!("brightness {b}"),
                Action::ForgetBluetooth => eprintln!("forget bluetooth host"),
            }
        }
        let out = self.os.take_out();
        if let Some(p) = &mut self.peer {
            let _ = p.set_nonblocking(false);
            if p.write_all(&out).is_err() {
                self.peer = None;
            } else {
                let _ = p.set_nonblocking(true);
            }
        }
    }

    fn render(&mut self, force: bool) -> bool {
        let now = self.now();
        if !(self.os.needs_frame(now) || force) {
            return false;
        }
        // in bands, like the firmware
        for y in (0..H).step_by(80) {
            let at = (y * W) as usize;
            self.os.draw(&mut Canvas::new(&mut self.fb[at..at + (80 * W) as usize], y), now);
        }
        self.frames += 1;
        true
    }

    fn rgb(&self) -> impl Iterator<Item = [u8; 3]> + '_ {
        let k = self.os.backlight() as f32 / BRIGHT as f32;
        // a dimmed panel is still readable: show it less dark than it is
        let k = if self.os.power() == Power::Off { 0.0 } else { 0.35 + 0.65 * k };
        self.fb.iter().map(move |&p| {
            let (r, g, b) = ((p >> 11) & 31, (p >> 5) & 63, p & 31);
            [r << 3 | r >> 2, g << 2 | g >> 4, b << 3 | b >> 2].map(|v| (f32::from(v) * k) as u8)
        })
    }

    fn shot(&mut self, path: &str) -> Result<(), String> {
        self.render(true);
        let f = File::create(path).map_err(|e| e.to_string())?;
        let mut enc = png::Encoder::new(BufWriter::new(f), W as u32, H as u32);
        enc.set_color(png::ColorType::Rgb);
        let px: Vec<u8> = self.rgb().flatten().collect();
        enc.write_header().and_then(|mut w| w.write_image_data(&px)).map_err(|e| e.to_string())
    }

    fn command(&mut self, v: &Value) -> Value {
        match v["cmd"].as_str().unwrap_or("") {
            "touch" => {
                self.touch = Some((v["x"].as_i64().unwrap_or(0) as i32, v["y"].as_i64().unwrap_or(0) as i32));
            }
            "lift" => self.touch = None,
            "button" => self.button = v["down"].as_bool().unwrap_or(false),
            "advance" => {
                if let Some(ms) = self.manual {
                    // in small steps, so timers and gestures see time pass
                    let total = v["ms"].as_u64().unwrap_or(0) as u32;
                    let step = if total > 60_000 { 1000 } else { 16 };
                    let mut left = total;
                    self.manual = Some(ms);
                    while left > 0 {
                        let d = left.min(step);
                        left -= d;
                        self.manual = self.manual.map(|m| m.wrapping_add(d));
                        self.pump();
                    }
                }
            }
            "shot" => {
                if let Err(e) = self.shot(v["path"].as_str().unwrap_or("shot.png")) {
                    return json!({"error": e});
                }
            }
            "cut" => {
                self.cut = true;
                self.peer = None;
            }
            "mend" => self.cut = false,
            "corrupt" => self.corrupt = v["lines"].as_u64().unwrap_or(1) as u32,
            "state" => {
                let (good, bad) = self.os.line_counts();
                return json!({"linked": self.os.linked(), "app": self.os.visible(),
                    "power": format!("{:?}", self.os.power()).to_lowercase(), "backlight": self.os.backlight(),
                    "good": good, "bad": bad, "frames": self.frames, "now": self.now(),
                    "view": self.os.describe()});
            }
            c => return json!({"error": format!("unknown command {c:?}")}),
        }
        self.pump();
        json!({"ok": true})
    }
}

fn control(addr: &str, tx: Sender<(Value, Reply)>) {
    let l = TcpListener::bind(addr).unwrap_or_else(|e| panic!("control port {addr}: {e}"));
    std::thread::spawn(move || {
        for s in l.incoming().flatten() {
            let tx = tx.clone();
            std::thread::spawn(move || {
                let mut w = s.try_clone().expect("clone socket");
                for line in BufReader::new(s).lines().map_while(Result::ok) {
                    let v: Value = serde_json::from_str(&line).unwrap_or(Value::Null);
                    let (rtx, rrx) = channel();
                    if tx.send((v, rtx)).is_err() {
                        return;
                    }
                    let r = rrx.recv().unwrap_or(Value::Null);
                    if writeln!(w, "{r}").is_err() {
                        return;
                    }
                }
            });
        }
    });
}

fn step(sim: &mut Sim, rx: &Receiver<(Value, Reply)>) {
    while let Ok((v, reply)) = rx.try_recv() {
        let r = sim.command(&v);
        let _ = reply.send(r);
    }
    sim.pump();
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    let opt = |k: &str, d: &str| {
        args.iter().position(|a| a == k).and_then(|i| args.get(i + 1)).map_or(d.to_string(), Clone::clone)
    };
    let has = |k: &str| args.iter().any(|a| a == k);
    let link = TcpListener::bind(opt("--link", "127.0.0.1:7070")).expect("link port");
    link.set_nonblocking(true).expect("nonblocking");
    let (tx, rx) = channel();
    control(&opt("--control", "127.0.0.1:7071"), tx);
    let mut sim = Sim {
        os: Os::new(0, BRIGHT, None),
        link,
        peer: None,
        cut: false,
        corrupt: 0,
        start: Instant::now(),
        manual: has("--manual-clock").then_some(0),
        touch: None,
        button: false,
        fb: vec![0; (W * H) as usize],
        frames: 0,
    };
    eprintln!("deck-sim ready");
    #[cfg(feature = "window")]
    if !has("--headless") {
        window(&mut sim, &rx);
        return;
    }
    loop {
        step(&mut sim, &rx);
        sim.render(false);
        std::thread::sleep(FRAME / 4);
    }
}

#[cfg(feature = "window")]
fn window(sim: &mut Sim, rx: &Receiver<(Value, Reply)>) {
    use minifb::{Key, KeyRepeat, MouseButton, MouseMode, Window, WindowOptions};
    let mut win = Window::new("deck-os simulator", W as usize, H as usize, WindowOptions::default()).expect("window");
    win.set_target_fps(60);
    let mut px = vec![0u32; (W * H) as usize];
    let (mut mouse, mut key, mut shots, mut shown) = (false, false, 0, Power::On);
    while win.is_open() {
        let down = win.get_mouse_down(MouseButton::Left);
        if down {
            sim.touch = win.get_mouse_pos(MouseMode::Clamp).map(|(x, y)| (x as i32, y as i32));
        } else if mouse {
            sim.touch = None;
        }
        mouse = down;
        let b = win.is_key_down(Key::Space) || win.is_key_down(Key::B);
        if b != key {
            sim.button = b;
            key = b;
        }
        if win.is_key_pressed(Key::S, KeyRepeat::No) {
            shots += 1;
            let path = format!("deck-sim-{shots}.png");
            eprintln!("{path}: {:?}", sim.shot(&path));
        }
        step(sim, rx);
        if sim.render(false) || sim.os.power() != shown {
            shown = sim.os.power();
            for (d, [r, g, b]) in px.iter_mut().zip(sim.rgb()) {
                *d = u32::from(r) << 16 | u32::from(g) << 8 | u32::from(b);
            }
        }
        let _ = win.update_with_buffer(&px, W as usize, H as usize);
    }
}
