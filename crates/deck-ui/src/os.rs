//! The deck's operating system: link state, launcher, system layer, gestures, button and power.
//!
//! The shell (firmware or simulator) feeds it bytes, touch and button readings, calls
//! [`Os::tick`], sends what [`Os::take_out`] returns, applies [`Os::backlight`] and
//! [`Os::take_actions`], and draws when [`Os::needs_frame`] says so.

use std::collections::{HashMap, HashSet};
use std::rc::Rc;

use serde_json::{json, Value};

use crate::gfx::{fonts, Canvas, Rgb, H, W};
use crate::grid::{self, Rect};
use crate::scene::{Applied, Channel};
use crate::splash::Splash;
use crate::text::fit;
use crate::theme::{self, on_accent_muted, ACCENT, BG, ERR, FAINT, FAINTER, GREY, GREY_HI, MUTED, TEXT, WARN};
use crate::widgets::{
    draw_button, draw_centered, draw_glyph, draw_row, header, Detail, Glyph, Grid, Icon, Row, State, Target, Tile,
    Touch, View, KINDS,
};
use crate::wire::{Decoder, Encoder, Msg, PROTO, SYS};

/// Version of the release, given when it is built.
pub const VERSION: &str = match option_env!("DECK_VERSION") {
    Some(v) => v,
    None => "dev",
};

pub const BRIGHT: u32 = 80;
pub const DIM: u32 = 15;
pub const LINK_TIMEOUT_MS: u32 = 7000;
const HELLO_EVERY_MS: u32 = 2000;
const RESYNC_EVERY_MS: u32 = 2000;
const HOLD_MS: u32 = 400;
const HOLD_HINT_MS: u32 = 120;
const SLOP_PX: i32 = 14;
const SWIPE_PX: f32 = 70.0;
const FLASH_MS: u32 = 500;
const TOAST_MS: u32 = 1400;
const ATTENTION_MS: u32 = 5400;
const FADE_MS: u32 = 400;
const DEBOUNCE_MS: u32 = 30;
const SHORT_MS: u32 = 700;
const OVERLAY_MS: u32 = 500;
pub const HOME_MS: u32 = 1500;
const EXPAND_MS: u32 = 160;
const DETAIL_GUARD_MS: u32 = 300;
const DETAIL_TIMEOUT_MS: u32 = 30_000;
const BOOT_SPLASH_MS: u32 = 2500;
pub const IDLE_DIM_MS: u32 = 5 * 60_000;
pub const IDLE_OFF_MS: u32 = 30 * 60_000;
pub const LOCKED_OFF_MS: u32 = 60_000;
const ICON_BYTES: usize = 64 * 64 + 48 * 48;
const CARD_Y: f32 = H as f32 - 92.0;

/// Things only the shell can do.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Action {
    SaveBrightness(u32),
    ForgetBluetooth,
}

#[derive(Debug, Clone, Default, PartialEq)]
struct App {
    id: String,
    name: String,
    short: String,
    accent: String,
    mono: String,
    icon: String,
    desc: String,
    version: String,
    /// badge
    state: String,
    text: String,
    /// running | stopped | error
    status: String,
    meta: String,
    error: String,
    /// event | next-page | none
    button: String,
    home_after: u32,
}

impl App {
    fn from(v: &Value) -> Option<App> {
        let s = |k: &str| v[k].as_str().unwrap_or("").to_string();
        let id = s("id");
        (!id.is_empty()).then(|| App {
            id,
            name: s("name"),
            short: s("short"),
            accent: s("accent"),
            mono: s("mono"),
            icon: s("icon"),
            desc: s("desc"),
            version: s("version"),
            state: s("state"),
            text: s("text"),
            status: s("status"),
            meta: s("meta"),
            error: s("error"),
            button: s("button"),
            home_after: v["home_after"].as_u64().unwrap_or(0) as u32,
        })
    }

    fn color(&self) -> Rgb {
        theme::accent(&self.accent)
    }
}

#[derive(Clone, PartialEq, Eq, Debug)]
enum Place {
    Apps,
    System,
    AppDetail(String),
    App(String),
}

/// A tile that asked for confirmation.
struct Confirm {
    app: String,
    obj: String,
    rev: u64,
    view: Detail,
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
enum Hit {
    Attention,
    On(Target),
}

struct Finger {
    start: (i32, i32),
    at: (i32, i32),
    since: u32,
    hit: Option<Hit>,
    swiping: bool,
    held: bool,
    /// woke the deck up: does nothing until it lifts
    swallowed: bool,
    /// scene revision and object when it touched: what the user saw
    rev: u64,
    obj: String,
}

#[derive(Default)]
struct Button {
    down: Option<u32>,
    /// fired already, or woke the deck up
    done: bool,
}

struct Launch {
    from: Rect,
    color: Rgb,
    at: u32,
}

struct Link {
    last_rx: u32,
    up: bool,
    ever: bool,
    lost_at: u32,
    last_hello: Option<u32>,
    host: String,
    version: String,
    via: String,
    /// version of a deckd that speaks another protocol, and whether it is the newer side
    mismatch: Option<(String, bool)>,
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Power {
    On,
    Dim,
    Off,
}

pub struct Os {
    link: Link,
    dec: [Decoder; 2],
    enc: Encoder,
    sys_expect: Option<u32>,
    out: Vec<u8>,
    actions: Vec<Action>,

    apps: Vec<App>,
    staged: Option<Vec<App>>,
    channels: HashMap<String, Channel>,
    icons: HashMap<String, Rc<Icon>>,
    icon_parts: HashMap<String, Vec<u8>>,

    place: Place,
    launcher: Grid,
    detail: Option<Detail>,
    detail_since: u32,
    view: Option<View>,
    view_screen: String,
    confirm: Option<Confirm>,
    page: usize,
    page_x: f32,
    launcher_page: usize,

    finger: Option<Finger>,
    button: Button,
    flash: Option<(String, u32)>,
    launch: Option<Launch>,
    toast: Option<(String, u32)>,
    /// dots under the toast: (on, count)
    toast_dots: Option<(usize, usize)>,
    attention: Option<(String, String, u32)>,
    home_sent: bool,
    hints: HashMap<String, u32>,
    splash: Option<Splash>,
    boot: u32,

    brightness: u32,
    last_input: u32,
    locked_at: Option<u32>,
    wake_until: Option<u32>,
    power: Power,
    dirty: bool,
    shot: bool,
    /// touches and button injected by the host (debugging on the device)
    pub injected: Injected,
}

#[derive(Default)]
pub struct Injected {
    pub touch: Option<(i32, i32)>,
    pub button: bool,
}

fn since(now: u32, t: u32) -> u32 {
    now.wrapping_sub(t)
}

impl Os {
    pub fn new(now: u32, brightness: u32, splash: Option<Splash>) -> Os {
        Os {
            link: Link {
                last_rx: now,
                up: false,
                ever: false,
                lost_at: now,
                last_hello: None,
                host: String::new(),
                version: String::new(),
                via: String::new(),
                mismatch: None,
            },
            dec: [Decoder::default(), Decoder::default()],
            enc: Encoder::default(),
            sys_expect: None,
            out: Vec::new(),
            actions: Vec::new(),
            apps: Vec::new(),
            staged: None,
            channels: HashMap::new(),
            icons: HashMap::new(),
            icon_parts: HashMap::new(),
            place: Place::Apps,
            launcher: Grid::default(),
            detail: None,
            detail_since: now,
            view: None,
            view_screen: String::new(),
            confirm: None,
            page: 0,
            page_x: 0.0,
            launcher_page: 0,
            finger: None,
            button: Button::default(),
            flash: None,
            launch: None,
            toast: None,
            toast_dots: None,
            attention: None,
            home_sent: false,
            hints: HashMap::new(),
            splash,
            boot: now,
            brightness: if brightness == DIM { DIM } else { BRIGHT },
            last_input: now,
            locked_at: None,
            wake_until: None,
            power: Power::On,
            dirty: true,
            shot: false,
            injected: Injected::default(),
        }
    }

    // ---- shell side ----------------------------------------------------------------------------

    pub fn take_out(&mut self) -> Vec<u8> {
        std::mem::take(&mut self.out)
    }

    pub fn take_actions(&mut self) -> Vec<Action> {
        std::mem::take(&mut self.actions)
    }

    pub fn linked(&self) -> bool {
        self.link.up
    }

    /// Id of the app on view.
    pub fn visible(&self) -> Option<&str> {
        match &self.place {
            Place::App(id) => Some(id),
            _ => None,
        }
    }

    pub fn power(&self) -> Power {
        self.power
    }

    /// Backlight, in percent.
    pub fn backlight(&self) -> u32 {
        match self.power {
            Power::On => self.brightness,
            Power::Dim => DIM,
            Power::Off => 0,
        }
    }

    /// What is on view, for tests: place, screen and the texts of tiles and rows.
    pub fn describe(&self) -> Value {
        let place = match &self.place {
            Place::Apps => "apps".to_string(),
            Place::System => "system".to_string(),
            Place::AppDetail(id) => format!("detail:{id}"),
            Place::App(id) => format!("app:{id}"),
        };
        let tiles = |g: &Grid| -> Vec<Value> {
            g.tiles
                .iter()
                .map(|t| json!({"id": t.id, "title": t.title, "sub": t.sub, "state": format!("{:?}", t.state).to_lowercase()}))
                .collect()
        };
        let rows = |d: &Detail| -> Value {
            json!({"label": d.label, "heading": d.heading, "context": d.context,
                "rows": d.rows.iter().map(|r| r.label.clone()).collect::<Vec<_>>(),
                "blocks": d.blocks.iter().map(|b| b.1.clone()).collect::<Vec<_>>(),
                "button": d.button.as_ref().map(|b| b.1.clone())})
        };
        let mut v = json!({"place": place, "screen": self.view_screen, "page": self.page,
            "toast": self.toast.as_ref().map(|t| &t.0), "attention": self.attention.as_ref().map(|a| &a.1),
            "confirm": self.confirm.is_some(), "mismatch": self.link.mismatch.is_some()});
        match (&self.place, &self.view) {
            (Place::Apps, _) => v["tiles"] = json!(tiles(&self.launcher)),
            (Place::AppDetail(_), _) => v["detail"] = self.detail.as_ref().map_or(Value::Null, rows),
            (Place::App(_), Some(View::Grid(g))) => v["tiles"] = json!(tiles(g)),
            (Place::App(_), Some(View::Detail(d))) => v["detail"] = rows(d),
            (Place::App(_), Some(View::Empty(a, _))) => v["empty"] = json!(a),
            _ => {}
        }
        v
    }

    /// Lines received and dropped so far.
    pub fn line_counts(&self) -> (u32, u32) {
        (self.dec[0].good + self.dec[1].good, self.dec[0].bad + self.dec[1].bad)
    }

    pub fn stats(&mut self, body: &Value) {
        if self.link.up {
            self.send(SYS, "stats", body);
        }
    }

    fn send(&mut self, channel: &str, verb: &str, body: &Value) {
        let l = self.enc.line(channel, verb, body);
        self.out.extend_from_slice(l.as_bytes());
    }

    /// Bytes from the host over link `k` (0 USB, 1 Bluetooth).
    pub fn feed(&mut self, k: usize, data: &[u8], now: u32) {
        let mut msgs = Vec::new();
        self.dec[k].feed(data, |m| msgs.push(m));
        for m in msgs {
            if m.channel == SYS && m.verb == "hello" {
                self.hello(k, &m, now);
                continue;
            }
            if !self.link.up {
                continue; // not before the handshake
            }
            self.link.last_rx = now;
            if m.channel == SYS {
                self.system(&m, now);
            } else {
                self.app_line(&m, now);
            }
        }
    }

    /// Link lost (the Bluetooth peer left, for instance): drop half-received lines.
    pub fn reset_link(&mut self, k: usize) {
        self.dec[k].reset();
    }

    // ---- protocol ------------------------------------------------------------------------------

    fn say_hello(&mut self, ack: bool) {
        let mut icons: Vec<&String> = self.icons.keys().collect();
        icons.sort();
        let body = json!({"proto": PROTO, "fw": VERSION, "w": W, "h": H, "widgets": KINDS,
            "caps": ["icons", "debug"], "icons": icons, "ack": ack, "device": "deck-os"});
        self.send(SYS, "hello", &body);
    }

    fn hello(&mut self, k: usize, m: &Msg, now: u32) {
        let proto = m.body["proto"].as_u64().unwrap_or(0);
        let s = |k: &str| m.body[k].as_str().unwrap_or("").to_string();
        self.enc.reset();
        self.dirty = true;
        if proto != PROTO {
            self.link.mismatch = Some((s("version"), proto > PROTO));
            self.link.up = false;
            self.say_hello(true);
            return;
        }
        let was = self.link.up;
        self.link.mismatch = None;
        self.link.up = true;
        self.link.last_rx = now;
        self.link.host = s("host");
        self.link.version = s("version");
        self.link.via = if k == 0 { "USB".into() } else { "Bluetooth".into() };
        self.sys_expect = Some(m.seq.wrapping_add(1));
        self.staged = None;
        for c in self.channels.values_mut() {
            c.relink();
        }
        self.say_hello(true);
        if let Place::App(id) = self.place.clone() {
            self.send(SYS, "open", &json!({"app": id}));
        }
        if !was && self.link.ever {
            let t = format!("{} connected", if self.link.host.is_empty() { "Host" } else { &self.link.host });
            self.show_toast(t, now);
        }
        self.link.ever = true;
        self.rebuild_launcher();
    }

    fn resync(&mut self, ch: &str) {
        self.send(SYS, "resync", &json!({"channel": ch}));
    }

    fn system(&mut self, m: &Msg, now: u32) {
        if self.sys_expect != Some(m.seq) {
            self.staged = None;
            self.resync(SYS);
        }
        self.sys_expect = Some(m.seq.wrapping_add(1));
        let b = &m.body;
        match m.verb.as_str() {
            "ping" => {
                for (ch, next) in b["seq"].as_object().into_iter().flatten() {
                    let next = next.as_u64().unwrap_or(0) as u32;
                    self.channels.entry(ch.clone()).or_default().check_tail(next);
                }
                self.send(SYS, "pong", &json!({}));
            }
            "apps.begin" => self.staged = Some(Vec::new()),
            "app" => {
                let Some(a) = App::from(b) else { return };
                if let Some(st) = &mut self.staged {
                    st.push(a);
                    return;
                }
                if let Some(old) = self.apps.iter_mut().find(|x| x.id == a.id) {
                    if *old == a {
                        return;
                    }
                    *old = a;
                    self.apps_changed(now);
                }
            }
            "apps.commit" => {
                if let Some(st) = self.staged.take() {
                    self.apps = st;
                    let known: HashSet<String> = self.apps.iter().map(|a| a.id.clone()).collect();
                    self.channels.retain(|k, _| known.contains(k));
                    self.apps_changed(now);
                }
            }
            "toast" => self.show_toast(b["text"].as_str().unwrap_or("").into(), now),
            "attention" => {
                let app = b["app"].as_str().unwrap_or("");
                if self.visible() != Some(app) && self.apps.iter().any(|a| a.id == app) {
                    self.attention = Some((app.into(), b["text"].as_str().unwrap_or("").into(), now));
                    self.wake_until = Some(now.wrapping_add(30_000));
                    self.dirty = true;
                }
            }
            "power" => {
                let locked = b["locked"].as_bool().unwrap_or(false);
                if locked != self.locked_at.is_some() {
                    self.locked_at = locked.then_some(now);
                    if !locked {
                        self.last_input = now;
                    }
                }
            }
            "icon" => self.icon_part(b),
            "shot" => self.shot = true,
            "touch" => {
                self.injected.touch = match (b["x"].as_i64(), b["y"].as_i64()) {
                    (Some(x), Some(y)) => Some((x as i32, y as i32)),
                    _ => None,
                };
            }
            "button" => self.injected.button = b["down"].as_bool().unwrap_or(false),
            _ => {}
        }
    }

    fn icon_part(&mut self, b: &Value) {
        let (Some(hash), Some(data)) = (b["hash"].as_str(), b["data"].as_str()) else { return };
        let buf = self.icon_parts.entry(hash.to_string()).or_default();
        if b["off"].as_u64() != Some(buf.len() as u64) {
            self.icon_parts.remove(hash); // a chunk was lost: the next handshake brings it again
            return;
        }
        buf.extend(unbase64(data));
        if buf.len() >= ICON_BYTES {
            let all = self.icon_parts.remove(hash).unwrap_or_default();
            let icon = Icon { s64: all[..4096].to_vec(), s48: all[4096..ICON_BYTES].to_vec() };
            self.icons.insert(hash.to_string(), Rc::new(icon));
            self.rebuild_launcher();
        }
    }

    fn app_line(&mut self, m: &Msg, now: u32) {
        let ch = self.channels.entry(m.channel.clone()).or_default();
        match ch.apply(m.seq, &m.verb, &m.body) {
            Applied::Nothing => {}
            Applied::Changed => {
                if self.visible() == Some(&m.channel) {
                    self.rebuild_view(now);
                }
            }
            Applied::Gap => self.ask_missing(now),
        }
    }

    /// Asks for the snapshots still missing, repeating in case the request is lost.
    fn ask_missing(&mut self, now: u32) {
        let due: Vec<String> = self
            .channels
            .iter_mut()
            .filter(|(_, c)| c.awaiting && c.asked_ms.is_none_or(|t| since(now, t) > RESYNC_EVERY_MS))
            .map(|(k, c)| {
                c.asked_ms = Some(now);
                k.clone()
            })
            .collect();
        for ch in due {
            self.resync(&ch);
        }
    }

    // ---- views ---------------------------------------------------------------------------------

    fn app(&self, id: &str) -> Option<&App> {
        self.apps.iter().find(|a| a.id == id)
    }

    fn glyph(&self, a: &App) -> Glyph {
        match self.icons.get(&a.icon) {
            Some(i) => Glyph::Mask(i.clone()),
            None if a.mono.is_empty() => Glyph::Mono(a.name.chars().take(1).collect::<String>().to_uppercase()),
            None => Glyph::Mono(a.mono.clone()),
        }
    }

    fn rebuild_launcher(&mut self) {
        let up = self.link.up;
        let tiles = self
            .apps
            .iter()
            .map(|a| {
                let mut t = Tile::new(&a.id, &a.name, a.color());
                t.short.clone_from(&a.short);
                t.glyph = self.glyph(a);
                (t.state, t.sub) = if !up {
                    (State::Off, "Host disconnected".into())
                } else if a.status == "error" {
                    (State::Error, "Not running".into())
                } else {
                    (State::parse(&a.state), a.text.clone())
                };
                t
            })
            .collect();
        self.launcher = Grid::new(tiles);
        self.launcher_page = self.launcher_page.min(self.launcher.pages() - 1);
        self.dirty = true;
    }

    fn apps_changed(&mut self, now: u32) {
        self.rebuild_launcher();
        match self.place.clone() {
            Place::AppDetail(id) if self.app(&id).is_some() => self.build_detail(&id),
            Place::App(id) => {
                let failed = self.app(&id).is_none_or(|a| a.status == "error");
                let has_scene = self.channels.get(&id).is_some_and(|c| c.scene.is_some());
                if failed && !has_scene {
                    let name = self.app(&id).map_or(id, |a| a.name.clone());
                    self.go_launcher(now);
                    self.show_toast(format!("{name} didn't start"), now);
                } else if self.app(&id).is_none() {
                    self.go_launcher(now);
                }
            }
            Place::AppDetail(_) => self.go_launcher(now),
            _ => {}
        }
    }

    fn build_detail(&mut self, id: &str) {
        let Some(a) = self.app(id).cloned() else { return };
        let up = self.link.up;
        let err = a.status == "error";
        let (label, col) = match a.status.as_str() {
            _ if !up => ("DISCONNECTED", FAINT),
            "error" => ("NOT RUNNING", ERR),
            "running" => ("RUNNING", a.color()),
            _ => ("STOPPED", FAINT),
        };
        let mut blocks = vec![("ABOUT".to_string(), a.desc.clone(), 3)];
        if !a.error.is_empty() {
            blocks.push(("LAST ERROR".into(), a.error.clone(), 2));
        }
        let mut d = Detail {
            label: label.into(),
            label_col: Some(col),
            context: format!("v{}", a.version),
            meta: if a.meta.is_empty() { self.link.host.clone() } else { format!("{} · {}", self.link.host, a.meta) },
            blocks,
            ..Detail::default()
        };
        d.rows.push(Row {
            id: "restart".into(),
            num: String::new(),
            label: "Hold to restart".into(),
            confirm: true,
            marker: if up { ACCENT } else { FAINTER },
        });
        d.button = Some(("open".into(), if err { "Retry".into() } else { "Open".into() }));
        self.detail = Some(d);
        self.dirty = true;
    }

    fn rebuild_view(&mut self, _now: u32) {
        let Some(id) = self.visible().map(str::to_string) else { return };
        let color = self.app(&id).map_or(ACCENT, App::color);
        let sc = self.channels.get(&id).and_then(|c| c.scene.as_ref());
        let screen = sc.map(|s| s.screen.clone()).unwrap_or_default();
        self.view = sc.and_then(|s| View::compile(s, color));
        if screen != self.view_screen {
            self.view_screen = screen;
            self.page = 0;
            self.page_x = 0.0;
            self.home_sent = false;
            self.cancel_press();
            self.confirm = None;
        }
        if let Some(View::Grid(g)) = &self.view {
            self.page = self.page.min(g.pages() - 1);
        }
        // a question under the finger must not become another one
        let gone = |c: &Confirm| {
            let sc = self.channels.get(&c.app).and_then(|k| k.scene.as_ref());
            sc.is_none_or(|s| s.get(&c.obj).is_none())
        };
        if self.confirm.as_ref().is_some_and(gone) {
            self.confirm = None;
        }
        self.dirty = true;
    }

    fn cancel_press(&mut self) {
        if let Some(f) = &mut self.finger {
            f.hit = None;
        }
    }

    fn leave_app(&mut self) {
        if let Some(id) = self.visible().map(str::to_string) {
            if self.link.up {
                self.send(SYS, "close", &json!({"app": id}));
            }
        }
        self.confirm = None;
        self.view = None;
        self.view_screen.clear();
        self.launch = None;
    }

    fn go_launcher(&mut self, _now: u32) {
        self.leave_app();
        self.place = Place::Apps;
        self.detail = None;
        self.page = self.launcher_page;
        self.page_x = 0.0;
        self.cancel_press();
        self.dirty = true;
    }

    fn open_app(&mut self, id: &str, from: Option<Rect>, now: u32) {
        let Some(a) = self.app(id).cloned() else { return };
        if !self.link.up {
            return;
        }
        if a.status == "error" {
            self.send(SYS, "restart", &json!({"app": id}));
            self.show_toast(format!("Restarting {}", a.name), now);
            return;
        }
        if matches!(self.place, Place::Apps) {
            self.launcher_page = self.page;
        }
        self.leave_app();
        self.launch = from.map(|from| Launch { from, color: a.color(), at: now });
        self.place = Place::App(id.into());
        self.page = 0;
        self.page_x = 0.0;
        *self.hints.entry(id.into()).or_insert(0) += 1;
        self.attention = self.attention.take().filter(|x| x.0 != id);
        self.send(SYS, "open", &json!({"app": id}));
        self.view_screen.clear();
        self.rebuild_view(now);
    }

    fn show_toast(&mut self, text: String, now: u32) {
        if !text.is_empty() {
            self.toast = Some((text, now));
            self.toast_dots = None;
            self.dirty = true;
        }
    }

    // ---- time ----------------------------------------------------------------------------------

    /// Per-loop housekeeping.
    pub fn tick(&mut self, now: u32) {
        if self.link.up && since(now, self.link.last_rx) > LINK_TIMEOUT_MS {
            self.link.up = false;
            self.link.lost_at = now;
            self.link.last_hello = None;
            self.staged = None;
            self.injected = Injected::default();
            self.cancel_press();
            self.confirm = None;
            self.rebuild_launcher();
            if let Place::AppDetail(id) = self.place.clone() {
                self.build_detail(&id);
            }
        }
        if !self.link.up && self.link.last_hello.is_none_or(|t| since(now, t) > HELLO_EVERY_MS) {
            self.link.last_hello = Some(now);
            self.enc.reset();
            self.say_hello(false);
        }
        if self.link.up {
            self.ask_missing(now);
        }
        if self.splash.is_some() {
            if since(now, self.boot) > BOOT_SPLASH_MS {
                self.splash = None;
                self.dirty = true;
            } else if let Some(s) = &mut self.splash {
                self.dirty |= s.tick(now);
            }
        }
        if self.finger.is_none() && self.page_x != 0.0 {
            self.page_x *= 0.72;
            if self.page_x.abs() < 0.5 {
                self.page_x = 0.0;
            }
            self.dirty = true;
        }
        if matches!(self.place, Place::AppDetail(_))
            && self.finger.is_none()
            && since(now, self.detail_since) > DETAIL_TIMEOUT_MS
        {
            self.go_launcher(now);
        }
        if self.toast.as_ref().is_some_and(|t| since(now, t.1) > TOAST_MS) {
            self.toast = None;
            self.dirty = true;
        }
        if self.attention.as_ref().is_some_and(|a| since(now, a.2) > ATTENTION_MS) {
            self.attention = None;
            self.dirty = true;
        }
        if self.flash.as_ref().is_some_and(|f| since(now, f.1) > FLASH_MS) {
            self.flash = None;
            self.dirty = true;
        }
        if self.launch.as_ref().is_some_and(|l| since(now, l.at) > EXPAND_MS) {
            self.launch = None;
            self.dirty = true;
        }
        self.home_after(now);
        self.update_power(now);
    }

    fn home_after(&mut self, now: u32) {
        let Place::App(id) = &self.place else { return };
        let id = id.clone();
        let after = self.app(&id).map_or(0, |a| a.home_after);
        let away = self
            .channels
            .get(&id)
            .and_then(|c| c.scene.as_ref())
            .is_some_and(|s| !s.home.is_empty() && s.screen != s.home);
        let idle = self.finger.is_none() && since(now, self.last_input) > after;
        if after > 0 && away && idle && !self.home_sent && self.link.up {
            self.home_sent = true;
            self.send(&id, "home", &json!({}));
        }
    }

    fn update_power(&mut self, now: u32) {
        let idle = since(now, self.last_input);
        let locked = self.locked_at.is_some_and(|t| since(now, t) >= LOCKED_OFF_MS);
        let alone = self.link.ever && !self.link.up && since(now, self.link.lost_at) >= LOCKED_OFF_MS;
        let mut p = if idle >= IDLE_OFF_MS || ((locked || alone) && idle >= LOCKED_OFF_MS) {
            Power::Off
        } else if idle >= IDLE_DIM_MS {
            Power::Dim
        } else {
            Power::On
        };
        match self.wake_until {
            Some(t) if (t.wrapping_sub(now) as i32) > 0 => {
                if p == Power::Off {
                    p = Power::Dim;
                }
            }
            _ => self.wake_until = None,
        }
        if p != self.power {
            self.power = p;
            self.dirty = true;
        }
    }

    // ---- input ---------------------------------------------------------------------------------

    /// Marks activity; true if it only woke the deck up.
    fn woke(&mut self, now: u32) -> bool {
        self.last_input = now;
        self.wake_until = None;
        let asleep = self.power != Power::On;
        self.update_power(now);
        asleep
    }

    /// Side button reading.
    pub fn button(&mut self, down: bool, now: u32) {
        match (down, self.button.down) {
            (true, None) => {
                let done = self.woke(now);
                self.button = Button { down: Some(now), done };
            }
            (true, Some(t)) => {
                self.last_input = now;
                if !self.button.done && since(now, t) >= HOME_MS {
                    self.button.done = true;
                    if matches!(self.place, Place::App(_)) {
                        self.go_launcher(now);
                    }
                }
            }
            (false, Some(t)) => {
                let held = since(now, t);
                let done = self.button.done;
                self.button = Button::default();
                self.dirty = true;
                if done {
                } else if (DEBOUNCE_MS..SHORT_MS).contains(&held) {
                    self.short_press(now);
                } else if held >= HOME_MS && matches!(self.place, Place::App(_)) {
                    self.go_launcher(now); // the loop was stalled when it was due
                }
            }
            (false, None) => {}
        }
    }

    fn short_press(&mut self, now: u32) {
        match self.place.clone() {
            Place::Apps | Place::System => {
                let system = self.place == Place::Apps;
                self.place = if system { Place::System } else { Place::Apps };
                self.page = if system { 0 } else { self.launcher_page };
                self.page_x = 0.0;
                self.toast = Some((if system { "System" } else { "Apps" }.into(), now));
                self.toast_dots = Some((usize::from(system), 2));
            }
            Place::AppDetail(_) => self.go_launcher(now),
            Place::App(id) => {
                if !self.live(&id) {
                    return;
                }
                if self.confirm.take().is_some() {
                    return;
                }
                match self.app(&id).map_or("event", |a| a.button.as_str()) {
                    "none" => {}
                    "next-page" => {
                        if let Some(View::Grid(g)) = &self.view {
                            self.page = (self.page + 1) % g.pages();
                        }
                    }
                    _ => self.event(&id, "", "button"),
                }
            }
        }
    }

    /// The app's scene is current: the host is here and no snapshot is missing.
    fn live(&self, id: &str) -> bool {
        self.link.up && self.channels.get(id).is_some_and(|c| c.scene.is_some() && !c.awaiting)
    }

    fn event(&mut self, app: &str, obj: &str, kind: &str) {
        let rev = self.channels.get(app).and_then(|c| c.scene.as_ref()).map_or(0, |s| s.rev);
        self.event_at(app, obj, kind, rev);
    }

    fn event_at(&mut self, app: &str, obj: &str, kind: &str, rev: u64) {
        if self.live(app) {
            self.send(app, "ev", &json!({"obj": obj, "kind": kind, "rev": rev}));
        }
    }

    fn scene_rev(&self) -> u64 {
        let sc = self.visible().and_then(|id| self.channels.get(id)).and_then(|c| c.scene.as_ref());
        sc.map_or(0, |s| s.rev)
    }

    /// Object of the app's scene under `t`.
    fn target_id(&self, t: Target) -> String {
        let id = match (&self.view, t) {
            (Some(View::Grid(g)), Target::Tile(i)) => g.tiles.get(i).map(|t| t.id.clone()),
            (Some(View::Detail(d)), Target::Option(k)) => d.rows.get(k).map(|r| r.id.clone()),
            (Some(View::Detail(d)), Target::Button) => d.button.as_ref().map(|b| b.0.clone()),
            (Some(_), Target::Outside) => Some(self.view_screen.clone()),
            _ => None,
        };
        id.unwrap_or_default()
    }

    fn grid(&self) -> Option<&Grid> {
        if self.confirm.is_some() {
            return None;
        }
        match (&self.place, &self.view) {
            (Place::Apps, _) => Some(&self.launcher),
            (Place::App(_), Some(View::Grid(g))) => Some(g),
            _ => None,
        }
    }

    fn hit(&self, x: i32, y: i32) -> Option<Hit> {
        if self.attention.is_some() && y >= CARD_Y as i32 && y < CARD_Y as i32 + 64 {
            return Some(Hit::Attention);
        }
        if let Some(c) = &self.confirm {
            return Some(Hit::On(c.view.at(x, y)));
        }
        match &self.place {
            Place::Apps => self.launcher.at(self.page, x, y).map(|i| Hit::On(Target::Tile(i))),
            Place::System => (0..2).find(|&k| system_row(k).contains(x, y)).map(|k| Hit::On(Target::Option(k))),
            Place::AppDetail(_) => self.detail.as_ref().map(|d| Hit::On(d.at(x, y))),
            Place::App(id) => {
                if !self.live(id) {
                    return None;
                }
                match &self.view {
                    Some(View::Grid(g)) => g.at(self.page, x, y).map(|i| Hit::On(Target::Tile(i))),
                    Some(View::Detail(d)) => Some(Hit::On(d.at(x, y))),
                    _ => Some(Hit::On(Target::Outside)),
                }
            }
        }
    }

    /// Whether a hold on `t` does something.
    fn holdable(&self, t: Target) -> bool {
        if let Some(c) = &self.confirm {
            return matches!(t, Target::Option(k) if c.view.rows.get(k).is_some_and(|r| r.confirm));
        }
        match (&self.place, t) {
            (Place::Apps | Place::App(_), Target::Tile(_)) => true,
            (Place::System, Target::Option(1)) => true,
            (Place::AppDetail(_), Target::Option(_)) => self.link.up,
            (Place::App(_), Target::Option(k)) => {
                matches!(&self.view, Some(View::Detail(d)) if d.rows.get(k).is_some_and(|r| r.confirm))
            }
            _ => false,
        }
    }

    /// This loop's touch reading (`None` = no finger).
    pub fn touch(&mut self, touch: Option<(i32, i32)>, now: u32) {
        match (touch, self.finger.is_some()) {
            (Some((x, y)), false) => {
                let swallowed = self.woke(now);
                let hit = if swallowed { None } else { self.hit(x, y) };
                let rev = self.scene_rev();
                let obj = match hit {
                    Some(Hit::On(t)) => self.target_id(t),
                    _ => String::new(),
                };
                self.finger = Some(Finger {
                    rev,
                    obj,
                    start: (x, y),
                    at: (x, y),
                    since: now,
                    hit,
                    swiping: false,
                    held: false,
                    swallowed,
                });
                self.dirty = true;
            }
            (Some((x, y)), true) => self.finger_moved(x, y, now),
            (None, true) => {
                self.finger_lifted(now);
                self.dirty = true;
            }
            (None, false) => {}
        }
    }

    fn finger_moved(&mut self, x: i32, y: i32, now: u32) {
        self.last_input = now;
        let pages = self.grid().map_or(1, Grid::pages);
        let page = self.page;
        let Some(f) = &mut self.finger else { return };
        f.at = (x, y);
        if f.swallowed || f.held {
            return;
        }
        let (dx, dy) = (x - f.start.0, y - f.start.1);
        if !f.swiping && pages > 1 && dx.abs() > SLOP_PX && f.hit != Some(Hit::Attention) {
            f.swiping = true;
            f.hit = None;
        }
        if f.swiping {
            let mut off = dx as f32;
            if (page == 0 && off > 0.0) || (page + 1 >= pages && off < 0.0) {
                off *= 0.3;
            }
            self.page_x = off;
            self.dirty = true;
            return;
        }
        if f.hit.is_some() && (dx.abs() > SLOP_PX || dy.abs() > SLOP_PX) {
            f.hit = None;
            self.dirty = true;
            return;
        }
        if let Some(Hit::On(t)) = f.hit {
            if since(now, f.since) > HOLD_MS && self.holdable(t) {
                let mut seen = (0, String::new());
                if let Some(f) = &mut self.finger {
                    f.held = true;
                    f.hit = None;
                    seen = (f.rev, f.obj.clone());
                }
                self.dirty = true;
                self.hold(t, seen, now);
            }
        }
    }

    fn finger_lifted(&mut self, now: u32) {
        let Some(f) = self.finger.take() else { return };
        if f.swallowed || f.held {
            return;
        }
        if f.swiping {
            let pages = self.grid().map_or(1, Grid::pages);
            if self.page_x < -SWIPE_PX && self.page + 1 < pages {
                self.page += 1;
                self.page_x += W as f32;
            } else if self.page_x > SWIPE_PX && self.page > 0 {
                self.page -= 1;
                self.page_x -= W as f32;
            }
            return;
        }
        match f.hit {
            Some(Hit::Attention) => {
                if let Some((app, ..)) = self.attention.take() {
                    self.open_app(&app, None, now);
                }
            }
            Some(Hit::On(t)) => self.tap(t, (f.rev, f.obj), now),
            None => {}
        }
    }

    fn tap(&mut self, t: Target, seen: (u64, String), now: u32) {
        if self.confirm.is_some() {
            if matches!(t, Target::Button | Target::Outside) {
                self.confirm = None;
            } else {
                self.show_toast("Hold to confirm".into(), now);
            }
            return;
        }
        match (self.place.clone(), t) {
            (Place::Apps, Target::Tile(i)) => {
                let Some(id) = self.launcher.tiles.get(i).map(|t| t.id.clone()) else { return };
                let n = self.launcher.tiles.len();
                let rect = grid::paged_rect(n, i);
                self.open_app(&id, Some(rect), now);
            }
            (Place::System, Target::Option(0)) => {
                self.brightness = if self.brightness == BRIGHT { DIM } else { BRIGHT };
                self.actions.push(Action::SaveBrightness(self.brightness));
            }
            (Place::System, Target::Option(_)) => self.show_toast("Hold to forget".into(), now),
            (Place::AppDetail(id), Target::Button) => self.open_app(&id, None, now),
            (Place::AppDetail(_), Target::Option(_)) if self.link.up => {
                self.show_toast("Hold to restart".into(), now);
            }
            (Place::AppDetail(_), Target::Outside) if since(now, self.detail_since) > DETAIL_GUARD_MS => {
                self.go_launcher(now);
            }
            (Place::App(id), _) => self.tap_app(&id, t, seen, now),
            _ => {}
        }
    }

    /// A tap on the app: only if the object under the finger is still the one it landed on, and
    /// with the revision seen then.
    fn tap_app(&mut self, id: &str, t: Target, (rev, obj): (u64, String), now: u32) {
        if !self.live(id) || obj.is_empty() || obj != self.target_id(t) {
            return;
        }
        match (&self.view, t) {
            (Some(View::Grid(g)), Target::Tile(i)) if g.tiles[i].confirm => {
                let tile = &g.tiles[i];
                let view = Detail {
                    label: "CONFIRM".into(),
                    label_col: Some(ERR),
                    heading: tile.title.clone(),
                    meta: tile.sub.clone(),
                    rows: vec![Row {
                        id: "run".into(),
                        num: String::new(),
                        label: "Hold to run".into(),
                        confirm: true,
                        marker: ERR,
                    }],
                    button: Some(("cancel".into(), "Cancel".into())),
                    ..Detail::default()
                };
                self.confirm = Some(Confirm { app: id.into(), obj, rev, view });
                return;
            }
            (Some(View::Detail(d)), Target::Option(k)) if d.rows[k].confirm => {
                self.show_toast("Hold to confirm".into(), now);
                return;
            }
            (Some(_), _) => {}
            (None, _) => return,
        }
        self.flash = Some((obj.clone(), now));
        self.event_at(id, &obj, "tap", rev);
    }

    fn hold(&mut self, t: Target, (rev, obj): (u64, String), now: u32) {
        if let Some(c) = self.confirm.take() {
            self.flash = Some((c.obj.clone(), now));
            self.event_at(&c.app, &c.obj, "tap", c.rev);
            return;
        }
        match (self.place.clone(), t) {
            (Place::Apps, Target::Tile(i)) => {
                let Some(id) = self.launcher.tiles.get(i).map(|t| t.id.clone()) else { return };
                self.launcher_page = self.page;
                self.detail_since = now;
                self.build_detail(&id);
                self.place = Place::AppDetail(id);
            }
            (Place::System, _) => {
                self.actions.push(Action::ForgetBluetooth);
                self.show_toast("Bluetooth host forgotten".into(), now);
            }
            (Place::AppDetail(id), _) => {
                self.send(SYS, "restart", &json!({"app": id}));
                let name = self.app(&id).map_or(id, |a| a.name.clone());
                self.go_launcher(now);
                self.show_toast(format!("Restarting {name}"), now);
            }
            (Place::App(id), t @ (Target::Tile(_) | Target::Option(_))) if obj == self.target_id(t) => {
                let kind = if matches!(t, Target::Tile(_)) { "hold" } else { "tap" };
                self.event_at(&id, &obj, kind, rev);
            }
            _ => {}
        }
    }

    // ---- drawing -------------------------------------------------------------------------------

    /// Something changed or moves: draw a frame.
    pub fn needs_frame(&mut self, now: u32) -> bool {
        if self.power == Power::Off {
            return false;
        }
        std::mem::take(&mut self.dirty) || self.animating(now)
    }

    fn animating(&self, now: u32) -> bool {
        if self.toast.is_some() || self.attention.is_some() || self.flash.is_some() || self.launch.is_some() {
            return true;
        }
        if self.button.down.is_some_and(|t| since(now, t) >= OVERLAY_MS) || self.page_x != 0.0 {
            return true;
        }
        if let Some(Finger { hit: Some(Hit::On(t)), held: false, .. }) = &self.finger {
            if self.holdable(*t) {
                return true;
            }
        }
        self.grid().is_some_and(|g| g.pulsing(self.page))
    }

    fn touch_state(&self, now: u32) -> Touch<'_> {
        let mut t = Touch::default();
        if let Some(Finger { hit: Some(Hit::On(target)), since: at, held: false, .. }) = &self.finger {
            t.pressed = Some(*target);
            let ms = since(now, *at);
            if ms >= HOLD_HINT_MS && self.holdable(*target) {
                t.hold = ((ms - HOLD_HINT_MS) as f32 / (HOLD_MS - HOLD_HINT_MS) as f32).min(1.0);
            }
        }
        if let Some((id, at)) = &self.flash {
            t.flash = Some((id, 1.0 - (since(now, *at) as f32 / FLASH_MS as f32).min(1.0)));
        }
        t
    }

    /// Draws the frame into `c` (called once per band).
    pub fn draw(&self, c: &mut Canvas, now: u32) {
        if let Some(s) = &self.splash {
            s.draw(c);
            return;
        }
        c.fill_rect(0, 0, W, H, BG.pack());
        if let Some((v, newer)) = &self.link.mismatch {
            header(c, "UPDATE NEEDED", WARN, "");
            let what = if *newer { "Update the firmware" } else { "Update deckd" };
            c.text(&fonts::HEAD, what, 24, 54, TEXT, 0, 1.0);
            c.text(&fonts::SUB, &format!("Firmware {VERSION} · deckd {v}"), 24, 98, MUTED, 0, 1.0);
            return;
        }
        let touch = self.touch_state(now);
        match &self.place {
            Place::Apps => self.draw_launcher(c, touch, now),
            Place::System => self.draw_system(c, touch),
            Place::AppDetail(id) => self.draw_detail(c, id, touch),
            Place::App(id) => self.draw_app(c, id, touch, now),
        }
        if let Some((text, at)) = &self.toast {
            self.draw_toast(c, text, fade(since(now, *at), TOAST_MS));
        }
        if let Some((app, text, at)) = &self.attention {
            let color = self.app(app).map_or(ACCENT, App::color);
            draw_card(c, text, Some(color), fade(since(now, *at), ATTENTION_MS));
        }
        self.draw_home_overlay(c, now);
    }

    fn draw_launcher(&self, c: &mut Canvas, touch: Touch, now: u32) {
        if self.launcher.tiles.is_empty() {
            for k in 0..4 {
                let (x, y) = (196.0 + (k % 2) as f32 * 48.0, 86.0 + (k / 2) as f32 * 48.0);
                c.frame(x, y, 40.0, 40.0, 4.0, GREY);
            }
            if self.link.up {
                draw_centered(c, "No apps yet", "Add one to ~/.config/deck-os/apps");
            } else {
                draw_centered(c, "No apps yet", "Waiting for a host");
            }
            return;
        }
        self.launcher.draw(c, self.page, self.page_x, touch, now);
    }

    fn draw_system(&self, c: &mut Canvas, touch: Touch) {
        header(c, "SYSTEM", FAINT, &format!("deck-os {VERSION}"));
        c.text(&fonts::TAG, "HOST", 24, 70, FAINT, 2, 1.0);
        if self.link.up {
            c.round_rect(24.0, 97.0, 10.0, 10.0, 0.0, ACCENT, 1.0);
        } else {
            c.frame(24.0, 97.0, 10.0, 10.0, 2.0, GREY);
        }
        let host = if self.link.host.is_empty() { "No host" } else { &self.link.host };
        c.text(&fonts::TITLE, &fit(&fonts::TITLE, host, W - 90), 42, 92, TEXT, 0, 1.0);
        let how = if self.link.up {
            format!("{} · deckd {}", self.link.via, self.link.version)
        } else {
            "Not connected".into()
        };
        c.text(&fonts::SUB, &how, 24, 122, MUTED, 0, 1.0);
        c.text(&fonts::TAG, "DISPLAY", 24, 170, FAINT, 2, 1.0);
        let rows = [("Brightness", ACCENT), ("Forget Bluetooth host", ERR)];
        for (k, (label, marker)) in rows.into_iter().enumerate() {
            let row = Row { id: String::new(), num: String::new(), label: label.into(), confirm: k == 1, marker };
            let pressed = touch.pressed == Some(Target::Option(k));
            draw_row(c, system_row(k), &row, pressed, if pressed && k == 1 { touch.hold } else { 0.0 });
        }
        let pct = format!("{}%", self.brightness);
        c.text(&fonts::TITLE, &pct, W - 46 - fonts::TITLE.width(&pct, 0), 210, MUTED, 0, 1.0);
    }

    fn draw_detail(&self, c: &mut Canvas, id: &str, touch: Touch) {
        let (Some(d), Some(a)) = (&self.detail, self.app(id)) else { return };
        // the icon and name sit where a scene's detail has its heading
        header(c, &d.label, d.label_col.unwrap_or(FAINT), &d.context);
        let alive = self.link.up && a.status != "error";
        draw_glyph(c, &self.glyph(a), 24, 54, 48, if alive { a.color() } else { FAINTER });
        c.text(&fonts::HEAD, &fit(&fonts::HEAD, &a.name, W - 112), 88, 54, TEXT, 0, 1.0);
        c.text(&fonts::SUB, &fit(&fonts::SUB, &d.meta, W - 112), 88, 86, MUTED, 0, 1.0);
        let mut y = 124;
        for (label, text, max) in &d.blocks {
            c.text(&fonts::TAG, label, 24, y, FAINT, 2, 1.0);
            y += 20;
            for line in crate::text::wrap(&fonts::SUB, text, W - 48, *max) {
                c.text(&fonts::SUB, &line, 24, y, TEXT, 0, 1.0);
                y += fonts::SUB.line_height();
            }
            y += 16;
        }
        for (k, row) in d.rows.iter().enumerate() {
            let pressed = touch.pressed == Some(Target::Option(k));
            let r = crate::widgets::row_rect(d.rows.len(), k);
            draw_row(c, r, row, pressed, if pressed { touch.hold } else { 0.0 });
        }
        if let Some((_, label)) = &d.button {
            let col = if self.link.up { TEXT } else { FAINTER };
            draw_button(c, label, touch.pressed == Some(Target::Button), col);
        }
    }

    fn draw_app(&self, c: &mut Canvas, id: &str, touch: Touch, now: u32) {
        if let Some(l) = &self.launch {
            let t = (since(now, l.at) as f32 / EXPAND_MS as f32).min(1.0);
            let k = 1.0 - (1.0 - t) * (1.0 - t);
            self.launcher.draw(c, self.launcher_page, 0.0, Touch::default(), now);
            let r = l.from;
            let (x0, y0) = ((r.x * (1.0 - k)) as i32, (r.y * (1.0 - k)) as i32);
            let x1 = (r.x + r.w + (W as f32 - r.x - r.w) * k) as i32;
            let y1 = (r.y + r.h + (H as f32 - r.y - r.h) * k) as i32;
            c.fill_rect(x0, y0, x1 - x0, y1 - y0, l.color.pack());
            return;
        }
        match (&self.confirm, &self.view) {
            (Some(k), _) => View::draw_detail(&k.view, c, touch),
            (None, Some(v)) => v.draw(c, self.page, self.page_x, touch, now),
            (None, None) => self.draw_splash(c, id),
        }
        if !self.link.up {
            c.round_rect(0.0, 0.0, W as f32, H as f32, 0.0, BG, 0.5);
            draw_card(c, "Host disconnected", None, 1.0);
        }
    }

    fn draw_splash(&self, c: &mut Canvas, id: &str) {
        let Some(a) = self.app(id) else { return };
        let color = a.color();
        c.fill_rect(0, 0, W, H, color.pack());
        c.frame(176.0, 106.0, 128.0, 128.0, 6.0, BG);
        draw_glyph(c, &self.glyph(a), 208, 138, 64, BG);
        c.text_centered(&fonts::BIG, &a.name, W as f32 / 2.0, 302.0, BG, 1.0);
        let muted = on_accent_muted(color);
        c.text_centered(&fonts::SUB, "Opening…", W as f32 / 2.0, 352.0, muted, 1.0);
        if self.hints.get(id).copied().unwrap_or(0) <= 3 {
            c.text_centered(&fonts::SUB, "Hold the side button to go back", W as f32 / 2.0, 378.0, muted, 1.0);
        }
    }

    fn draw_toast(&self, c: &mut Canvas, text: &str, a: f32) {
        let Some((on, n)) = self.toast_dots else {
            draw_card(c, text, None, a);
            return;
        };
        let w = (fonts::TITLE.width(text, 0) + 48) as f32;
        c.round_rect(((W as f32 - w) / 2.0).round(), CARD_Y, w, 64.0, 0.0, theme::toast_bg(), 0.92 * a);
        c.text_centered(&fonts::TITLE, text, W as f32 / 2.0, CARD_Y + 24.0, TEXT, a);
        for i in 0..n {
            let x = (W as f32 / 2.0 + (i as f32 - (n - 1) as f32 / 2.0) * 14.0).round();
            let (col, k) = if i == on { (TEXT, a) } else { (MUTED, 0.5 * a) };
            c.round_rect(x - 3.0, CARD_Y + 45.0, 6.0, 6.0, 0.0, col, k);
        }
    }

    fn draw_home_overlay(&self, c: &mut Canvas, now: u32) {
        let Some(t) = self.button.down else { return };
        let held = since(now, t);
        if self.button.done || held < OVERLAY_MS || !matches!(self.place, Place::App(_)) {
            return;
        }
        c.round_rect(120.0, CARD_Y, 240.0, 64.0, 0.0, theme::toast_bg(), 0.92);
        c.text_centered(&fonts::TITLE, "Back to launcher", W as f32 / 2.0, CARD_Y + 24.0, TEXT, 1.0);
        c.round_rect(144.0, CARD_Y + 44.0, 192.0, 4.0, 0.0, GREY_HI, 1.0);
        let w = (192.0 * (held as f32 / HOME_MS as f32).min(1.0)).round();
        c.round_rect(144.0, CARD_Y + 44.0, w, 4.0, 0.0, ACCENT, 1.0);
    }

    // ---- screenshots ---------------------------------------------------------------------------

    /// Sends the current frame to the host, if it asked: runs of (count, RGB565) in base64 lines.
    pub fn send_shot(&mut self, now: u32) {
        if !std::mem::take(&mut self.shot) {
            return;
        }
        const ROWS: i32 = 16;
        let mut runs: Vec<u8> = Vec::new();
        let mut buf = vec![0u16; (W * ROWS) as usize];
        let mut part = 0;
        for y in (0..H).step_by(ROWS as usize) {
            self.draw(&mut Canvas::new(&mut buf, y), now);
            let mut i = 0;
            while i < buf.len() {
                let mut n = 1;
                while i + n < buf.len() && buf[i + n] == buf[i] && n < 0xFFFF {
                    n += 1;
                }
                runs.extend((n as u16).to_le_bytes());
                runs.extend(buf[i].to_le_bytes());
                i += n;
                if runs.len() >= 2400 {
                    let data = base64(&runs);
                    self.send(SYS, "shot", &json!({"part": part, "data": data}));
                    part += 1;
                    runs.clear();
                }
            }
        }
        let data = base64(&runs);
        self.send(SYS, "shot", &json!({"part": part, "data": data, "end": true}));
    }
}

fn system_row(k: usize) -> Rect {
    Rect { x: 24.0, y: if k == 0 { 192.0 } else { 344.0 }, w: W as f32 - 48.0, h: 56.0 }
}

fn fade(t: u32, total: u32) -> f32 {
    let solid = total - FADE_MS;
    if t < solid {
        1.0
    } else {
        1.0 - ((t - solid) as f32 / FADE_MS as f32).min(1.0)
    }
}

/// A system card near the bottom, with a marker when it can be tapped.
fn draw_card(c: &mut Canvas, text: &str, marker: Option<Rgb>, a: f32) {
    let extra = if marker.is_some() { 22 } else { 0 };
    let text = fit(&fonts::TITLE, text, W - 80 - extra);
    let w = (fonts::TITLE.width(&text, 0) + 48 + extra) as f32;
    let x = ((W as f32 - w) / 2.0).round();
    c.round_rect(x, CARD_Y, w, 64.0, 0.0, theme::toast_bg(), 0.92 * a);
    if let Some(m) = marker {
        c.round_rect(x + 24.0, CARD_Y + 27.0, 10.0, 10.0, 0.0, m, a);
    }
    c.text_centered(&fonts::TITLE, &text, (W as f32 + extra as f32) / 2.0, CARD_Y + 32.0, TEXT, a);
}

const B64: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

pub fn base64(data: &[u8]) -> String {
    let mut s = String::with_capacity(data.len().div_ceil(3) * 4);
    for c in data.chunks(3) {
        let n = u32::from(c[0]) << 16
            | u32::from(c.get(1).copied().unwrap_or(0)) << 8
            | u32::from(c.get(2).copied().unwrap_or(0));
        for i in 0..4 {
            s.push(if i <= c.len() { B64[(n >> (18 - 6 * i)) as usize & 63] as char } else { '=' });
        }
    }
    s
}

pub fn unbase64(s: &str) -> Vec<u8> {
    let mut out = Vec::with_capacity(s.len() / 4 * 3);
    let (mut n, mut bits) = (0u32, 0);
    for b in s.bytes() {
        let Some(v) = B64.iter().position(|&x| x == b) else { continue };
        n = (n << 6 | v as u32) & 0xFF_FFFF;
        bits += 6;
        if bits >= 8 {
            bits -= 8;
            out.push((n >> bits) as u8);
        }
    }
    out
}
