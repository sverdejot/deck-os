//! The deck's behaviour, through what the shell sees: bytes, fingers, button, time and pixels.

use deck_ui::gfx::{Canvas, H, W};
use deck_ui::os::{Action, Os, Power, BRIGHT, DIM, IDLE_DIM_MS, IDLE_OFF_MS};
use deck_ui::wire::{Decoder, Encoder, Msg};
use serde_json::{json, Value};

/// A deck with a scripted host and a clock.
struct Rig {
    os: Os,
    enc: Encoder,
    dec: Decoder,
    now: u32,
    got: Vec<Msg>,
    lose: bool,
}

impl Rig {
    fn new() -> Rig {
        Rig {
            os: Os::new(0, BRIGHT, None),
            enc: Encoder::default(),
            dec: Decoder::default(),
            now: 0,
            got: vec![],
            lose: false,
        }
    }

    fn linked() -> Rig {
        let mut r = Rig::new();
        r.hello();
        r.apps(&[("agent-deck", "running"), ("macro-pad", "running")]);
        r
    }

    fn hello(&mut self) {
        self.enc = Encoder::default();
        self.send("sys", "hello", json!({"proto": 1, "version": "0", "host": "Mac"}));
    }

    fn send(&mut self, ch: &str, verb: &str, body: Value) {
        let l = self.enc.line(ch, verb, &body);
        if !std::mem::take(&mut self.lose) {
            self.os.feed(0, l.as_bytes(), self.now);
        }
        self.collect();
    }

    fn collect(&mut self) {
        let out = self.os.take_out();
        let got = &mut self.got;
        self.dec.feed(&out, |m| got.push(m));
    }

    fn apps(&mut self, apps: &[(&str, &str)]) {
        self.send("sys", "apps.begin", json!({}));
        for (id, status) in apps {
            self.send("sys", "app", json!({"id": id, "name": id, "status": status, "accent": "blue", "button": "event", "home_after": 30000}));
        }
        self.send("sys", "apps.commit", json!({}));
    }

    fn grid(&mut self, ch: &str, rev: u64, tiles: &[&str]) {
        self.send(ch, "begin", json!({"rev": rev, "screen": "g", "home": "g"}));
        self.send(ch, "obj", json!({"id": "g", "type": "grid"}));
        for t in tiles {
            self.send(
                ch,
                "obj",
                json!({"id": t, "type": "tile", "parent": "g", "title": t, "confirm": t.starts_with("danger")}),
            );
        }
        self.send(ch, "commit", json!({}));
    }

    /// Lets time pass with the host alive (or not).
    fn wait(&mut self, ms: u32, alive: bool) {
        let end = self.now + ms;
        while self.now < end {
            let d = (end - self.now).min(if ms > 20_000 { 1000 } else { 16 });
            self.now += d;
            if alive && self.now % 2000 < d {
                self.send("sys", "ping", json!({"seq": {}}));
            }
            self.os.tick(self.now);
            self.collect();
        }
    }

    fn press(&mut self, x: i32, y: i32, ms: u32) {
        for _ in 0..=ms / 16 {
            self.os.touch(Some((x, y)), self.now);
            self.wait(16, true);
        }
        self.os.touch(None, self.now);
        self.wait(16, true);
    }

    fn tap(&mut self, x: i32, y: i32) {
        self.press(x, y, 80);
    }

    fn button(&mut self, ms: u32) {
        for _ in 0..=ms / 16 {
            self.os.button(true, self.now);
            self.wait(16, true);
        }
        self.os.button(false, self.now);
        self.wait(16, true);
    }

    fn view(&self) -> Value {
        self.os.describe()
    }

    /// Messages with that verb since last asked.
    fn take(&mut self, verb: &str) -> Vec<Msg> {
        let all = std::mem::take(&mut self.got);
        all.into_iter().filter(|m| m.verb == verb).collect()
    }

    fn render(&self, band: i32) -> Vec<u16> {
        let mut fb = vec![0u16; (W * H) as usize];
        for y in (0..H).step_by(band as usize) {
            let a = (y * W) as usize;
            let b = ((y + band).min(H) * W) as usize;
            self.os.draw(&mut Canvas::new(&mut fb[a..b], y), self.now);
        }
        fb
    }
}

#[test]
fn boots_into_the_launcher() {
    let mut r = Rig::new();
    r.wait(100, false);
    assert_eq!(r.view()["place"], "apps");
    let hello = r.take("hello");
    assert_eq!(hello[0].body["device"], "deck-os");
    assert_eq!(hello[0].body["ack"], false);
}

#[test]
fn opens_an_app_and_comes_home() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 1, &["a", "b"]);
    r.tap(240, 100);
    assert_eq!(r.view()["place"], "app:agent-deck");
    assert_eq!(r.take("open")[0].body["app"], "agent-deck");
    r.button(1200); // not long enough: nothing
    assert_eq!(r.view()["place"], "app:agent-deck");
    assert!(r.take("ev").is_empty());
    r.button(200);
    assert_eq!(r.take("ev")[0].body["kind"], "button");
    r.button(1600);
    assert_eq!(r.view()["place"], "apps");
    assert_eq!(r.take("close").len(), 1);
}

#[test]
fn taps_and_holds_carry_the_revision_seen() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 7, &["a", "b"]);
    r.tap(240, 100);
    r.take("ev");
    r.tap(240, 100);
    let ev = r.take("ev");
    assert_eq!(ev[0].body, json!({"obj": "a", "kind": "tap", "rev": 7}));
    r.press(240, 400, 600);
    assert_eq!(r.take("ev")[0].body, json!({"obj": "b", "kind": "hold", "rev": 7}));
    // the tile under the finger becomes another one before it lifts: no tap
    r.os.touch(Some((240, 100)), r.now);
    r.grid("agent-deck", 8, &["x", "y"]);
    r.os.touch(None, r.now);
    r.wait(50, true);
    assert!(r.take("ev").is_empty());
}

#[test]
fn confirm_needs_a_hold() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 1, &["danger"]);
    r.tap(240, 100);
    r.tap(240, 100);
    assert_eq!(r.view()["confirm"], true);
    r.tap(240, 370);
    assert!(r.take("ev").is_empty());
    r.press(240, 370, 600);
    assert_eq!(r.take("ev")[0].body["kind"], "tap");
    assert_eq!(r.view()["confirm"], false);
    r.tap(240, 100);
    r.tap(240, 430); // cancel
    assert_eq!(r.view()["confirm"], false);
    assert!(r.take("ev").is_empty());
}

#[test]
fn snapshots_are_atomic_and_gaps_ask_for_one() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 1, &["a"]);
    r.tap(240, 100);
    let before = r.view()["tiles"].clone();
    r.send("agent-deck", "begin", json!({"rev": 2, "screen": "g", "home": "g"}));
    r.send("agent-deck", "obj", json!({"id": "g", "type": "grid"}));
    assert_eq!(r.view()["tiles"], before, "half a snapshot must not show");
    r.take("resync");
    r.lose = true;
    r.send("agent-deck", "obj", json!({"id": "z", "type": "tile", "parent": "g", "title": "z"}));
    r.send("agent-deck", "commit", json!({}));
    assert_eq!(r.view()["tiles"], before);
    assert_eq!(r.take("resync")[0].body["channel"], "agent-deck");
    // what it has may be old: no events until the snapshot comes
    r.tap(240, 100);
    assert!(r.take("ev").is_empty());
    r.grid("agent-deck", 3, &["z"]);
    r.tap(240, 100);
    assert_eq!(r.take("ev")[0].body["rev"], 3);
}

#[test]
fn a_lost_last_line_is_found_by_the_keepalive() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 1, &["a"]);
    r.lose = true;
    r.send("agent-deck", "set", json!({"id": "a", "rev": 2, "props": {"title": "new"}}));
    r.take("resync");
    r.send("sys", "ping", json!({"seq": {"agent-deck": 5}}));
    r.wait(50, true);
    assert_eq!(r.take("resync")[0].body["channel"], "agent-deck");
}

#[test]
fn without_a_link_touches_do_nothing_and_are_not_kept() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 1, &["a"]);
    r.tap(240, 100);
    r.take("ev");
    r.wait(8000, false);
    assert!(!r.os.linked());
    let (now, os) = (r.now, &mut r.os);
    os.touch(Some((240, 100)), now);
    os.touch(None, now + 80);
    os.tick(now + 90);
    assert_eq!(r.view()["place"], "app:agent-deck");
    r.hello();
    r.grid("agent-deck", 2, &["a"]);
    r.wait(500, true);
    assert!(r.take("ev").is_empty(), "a tap made offline must never arrive");
    // HOME works offline
    r.wait(8000, false);
    r.os.button(true, r.now);
    r.wait(1600, false);
    r.os.button(false, r.now);
    assert_eq!(r.view()["place"], "apps");
    assert_eq!(r.view()["tiles"][0]["state"], "off");
}

#[test]
fn reconnecting_reopens_the_app() {
    let mut r = Rig::linked();
    r.grid("macro-pad", 1, &["a"]);
    r.tap(240, 400);
    r.wait(8000, false);
    r.take("open");
    r.hello();
    assert_eq!(r.take("open")[0].body["app"], "macro-pad");
}

#[test]
fn attention_never_switches_by_itself() {
    let mut r = Rig::linked();
    r.grid("macro-pad", 1, &["a"]);
    r.tap(240, 400);
    r.send("sys", "attention", json!({"app": "agent-deck", "text": "agent-deck needs you"}));
    assert_eq!(r.view()["attention"], "agent-deck needs you");
    r.wait(2000, true);
    assert_eq!(r.view()["place"], "app:macro-pad");
    r.tap(240, 420);
    assert_eq!(r.view()["place"], "app:agent-deck");
    // not for the app on view
    r.send("sys", "attention", json!({"app": "agent-deck", "text": "x"}));
    assert_eq!(r.view()["attention"], Value::Null);
    r.send("sys", "attention", json!({"app": "macro-pad", "text": "x"}));
    r.wait(6000, true);
    assert_eq!(r.view()["attention"], Value::Null, "it goes away");
}

#[test]
fn sleeps_by_levels_and_the_first_touch_only_wakes() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 1, &["a"]);
    r.wait(IDLE_DIM_MS + 2000, true);
    assert_eq!((r.os.power(), r.os.backlight()), (Power::Dim, DIM));
    r.wait(IDLE_OFF_MS - IDLE_DIM_MS, true);
    assert_eq!((r.os.power(), r.os.backlight()), (Power::Off, 0));
    r.send("sys", "attention", json!({"app": "agent-deck", "text": "x"}));
    r.wait(100, true);
    assert_eq!(r.os.power(), Power::Dim, "attention lights it up, dimly");
    r.wait(40_000, true);
    assert_eq!(r.os.power(), Power::Off);
    r.tap(240, 100);
    assert_eq!(r.os.power(), Power::On);
    assert_eq!(r.view()["place"], "apps", "the first touch does nothing else");
    r.tap(240, 100);
    assert_eq!(r.view()["place"], "app:agent-deck");
}

#[test]
fn goes_dark_when_the_mac_locks() {
    let mut r = Rig::linked();
    r.send("sys", "power", json!({"locked": true}));
    r.wait(70_000, true);
    assert_eq!(r.os.power(), Power::Off);
    r.send("sys", "power", json!({"locked": false}));
    r.wait(100, true);
    assert_eq!(r.os.power(), Power::On);
}

#[test]
fn goes_back_to_the_apps_first_screen() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 1, &["a"]);
    r.tap(240, 100);
    r.send("agent-deck", "add", json!({"rev": 2, "obj": {"id": "d", "type": "detail", "heading": "x"}}));
    r.send("agent-deck", "screen", json!({"rev": 2, "id": "d"}));
    assert_eq!(r.view()["screen"], "d");
    r.wait(29_000, true);
    assert!(r.take("home").is_empty());
    r.wait(3000, true);
    r.wait(19_000, true);
    assert_eq!(r.take("home").len(), 1, "once");
}

#[test]
fn failed_apps_are_retried_not_opened() {
    let mut r = Rig::linked();
    r.apps(&[("agent-deck", "error"), ("macro-pad", "running")]);
    r.tap(240, 100);
    assert_eq!(r.view()["place"], "apps");
    assert_eq!(r.take("restart")[0].body["app"], "agent-deck");
    // one that fails before its first scene comes back with a word
    r.tap(240, 400);
    r.apps(&[("agent-deck", "running"), ("macro-pad", "error")]);
    assert_eq!(r.view()["place"], "apps");
    assert_eq!(r.view()["toast"], "macro-pad didn't start");
}

#[test]
fn other_protocol_versions_are_refused() {
    let mut r = Rig::new();
    r.send("sys", "hello", json!({"proto": 99, "version": "9", "host": "Mac"}));
    assert_eq!(r.view()["mismatch"], true);
    assert!(!r.os.linked());
    r.apps(&[("a", "running")]);
    assert_eq!(r.view()["tiles"], json!([]));
}

#[test]
fn system_screen() {
    let mut r = Rig::linked();
    r.button(100);
    assert_eq!(r.view()["place"], "system");
    r.tap(240, 220);
    assert_eq!(r.os.take_actions(), [Action::SaveBrightness(DIM)]);
    assert_eq!(r.os.backlight(), DIM);
    r.tap(240, 370);
    assert_eq!(r.os.take_actions(), []);
    r.press(240, 370, 600);
    assert_eq!(r.os.take_actions(), [Action::ForgetBluetooth]);
    r.button(100);
    assert_eq!(r.view()["place"], "apps");
}

#[test]
fn bands_draw_the_same_as_a_whole_frame() {
    let mut r = Rig::linked();
    r.grid("agent-deck", 1, &["a", "b", "c", "d", "e"]);
    let check = |r: &Rig, what: &str| {
        let full = r.render(H);
        for band in [80, 37, 1] {
            assert!(full == r.render(band), "{what}, bands of {band}");
        }
    };
    check(&r, "launcher");
    r.tap(240, 100);
    r.wait(400, true);
    check(&r, "grid");
    r.press(100, 60, 80);
    r.os.button(true, r.now);
    r.wait(900, true);
    check(&r, "overlay");
}

#[test]
fn pages_swipe() {
    let mut r = Rig::linked();
    let ids: Vec<String> = (0..12).map(|i| format!("t{i}")).collect();
    r.grid("agent-deck", 1, &ids.iter().map(String::as_str).collect::<Vec<_>>());
    r.tap(240, 100);
    for x in [400, 350, 250, 150] {
        r.os.touch(Some((x, 240)), r.now);
        r.wait(16, true);
    }
    r.os.touch(None, r.now);
    r.wait(600, true);
    assert_eq!(r.view()["page"], 1);
    assert!(r.take("ev").is_empty());
    r.tap(60, 60);
    assert_eq!(r.take("ev")[0].body["obj"], "t9");
}

#[test]
fn hostile_scenes_do_not_break_it() {
    let mut r = Rig::linked();
    r.tap(240, 100);
    for (kind, props) in [
        ("grid", json!({})),
        ("detail", json!({"heading": "\u{1F600} ".repeat(300), "label": 5})),
        ("meters", json!({"title": null})),
        ("chart", json!({"n": 96, "series": [{"values": ["x", -1, 1e30]}], "days": [1, null], "today": -9})),
        ("empty", json!({"title": "x".repeat(2000)})),
        ("nonsense", json!({})),
    ] {
        let mut o = props;
        o["id"] = json!("s");
        o["type"] = json!(kind);
        r.send("agent-deck", "begin", json!({"rev": 1, "screen": "s", "home": "s"}));
        r.send("agent-deck", "obj", o);
        for (i, t) in ["tile", "meter", "option", "block", "item", "button"].iter().cycle().take(30).enumerate() {
            r.send(
                "agent-deck",
                "obj",
                json!({"id": format!("c{i}"), "type": t, "parent": "s", "value": 999_999, "bar": 5000,
                "marks": -4, "title": "wide ".repeat(50), "label": "", "lines": -3, "mono": "ÑÑÑ"}),
            );
        }
        r.send("agent-deck", "commit", json!({}));
        r.render(80);
        r.tap(240, 200);
    }
}
