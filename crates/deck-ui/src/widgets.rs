//! The widget kit: a screen of a scene, laid out once ([`View::compile`]) and drawn per band.

use std::rc::Rc;

use serde_json::Value;

use crate::gfx::{fonts, Canvas, Rgb, H, W};
use crate::grid::{self, Rect, PER_PAGE};
use crate::scene::{Obj, Scene};
use crate::text::{fit, fit_tracked, wrap};
use crate::theme::{
    self, on_accent_muted, BG, ERR, FAINT, FAINTER, GREY, GREY_HI, MUTED, ON_ACCENT, TEXT, TEXT_HI, WARN,
};

pub const KINDS: [&str; 5] = ["grid", "detail", "meters", "chart", "empty"];

const MARGIN: f32 = 24.0;
const BUTTON_H: f32 = 48.0;
const BUTTON_TOP: f32 = H as f32 - MARGIN - BUTTON_H;
const ROW_H: f32 = 56.0;
const ROW_GAP: f32 = 6.0;
const BORDER: f32 = 2.0;
const PULSE: f32 = 3.0;
const MARK: f32 = 7.0;
const MARK_GAP: f32 = 4.0;

// ---- gesture state the widgets draw --------------------------------------------------------------

/// What a finger can be on.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Target {
    Tile(usize),
    Option(usize),
    Button,
    Outside,
}

/// Transient input state, for drawing.
#[derive(Clone, Copy, Default)]
pub struct Touch<'a> {
    pub pressed: Option<Target>,
    /// how far the hold is (0 = not shown)
    pub hold: f32,
    /// object just tapped and how bright its flash still is
    pub flash: Option<(&'a str, f32)>,
}

// ---- tiles ---------------------------------------------------------------------------------------

#[derive(Clone, Copy, PartialEq, Eq, Debug, Default)]
pub enum State {
    #[default]
    Idle,
    Busy,
    Wait,
    Ready,
    Error,
    /// its host is away
    Off,
}

impl State {
    pub fn parse(s: &str) -> State {
        match s {
            "busy" => State::Busy,
            "wait" => State::Wait,
            "ready" => State::Ready,
            "error" => State::Error,
            _ => State::Idle,
        }
    }
}

/// 8-bit coverage at both sizes.
#[derive(Debug, PartialEq)]
pub struct Icon {
    pub s64: Vec<u8>,
    pub s48: Vec<u8>,
}

#[derive(Clone, Debug)]
pub enum Glyph {
    None,
    Mono(String),
    Mask(Rc<Icon>),
}

#[derive(Clone, Debug)]
pub struct Tile {
    pub id: String,
    pub title: String,
    /// used instead of `title` on the smallest tiles
    pub short: String,
    pub sub: String,
    pub header: String,
    pub glyph: Glyph,
    pub state: State,
    pub accent: Rgb,
    pub marks: u32,
    /// bar along the bottom, 0-100; negative for none
    pub bar: i32,
    /// working fills the tile with the accent (sessions) instead of just marking it (launcher)
    pub solid_busy: bool,
    pub confirm: bool,
    text: TileText,
}

#[derive(Clone, Debug, Default)]
struct TileText {
    title: Vec<String>,
    sub: String,
    header: String,
    pad: f32,
    icon: i32,
    show_header: bool,
}

impl Tile {
    pub fn new(id: &str, title: &str, accent: Rgb) -> Tile {
        Tile {
            id: id.into(),
            title: title.into(),
            short: String::new(),
            sub: String::new(),
            header: String::new(),
            glyph: Glyph::None,
            state: State::Idle,
            accent,
            marks: 0,
            bar: -1,
            solid_busy: false,
            confirm: false,
            text: TileText::default(),
        }
    }

    fn from(o: &Obj, app_accent: Rgb) -> Tile {
        let accent = if o.str("accent").is_empty() { app_accent } else { theme::accent(o.str("accent")) };
        let mono = o.str("mono");
        Tile {
            sub: o.str("sub").into(),
            header: o.str("header").to_uppercase(),
            glyph: if mono.is_empty() { Glyph::None } else { Glyph::Mono(mono.chars().take(2).collect()) },
            state: State::parse(o.str("state")),
            marks: o.int("marks", 0).clamp(0, 99) as u32,
            bar: o.int("bar", -1) as i32,
            solid_busy: true,
            confirm: o.flag("confirm"),
            ..Tile::new(&o.id, o.str("title"), accent)
        }
    }

    fn layout(&mut self, r: Rect) {
        let pad = if r.w >= 400.0 && r.h >= 300.0 {
            28.0
        } else if r.h >= 140.0 && r.w >= 200.0 {
            20.0
        } else {
            14.0
        };
        let inner = (r.w - 2.0 * pad) as i32;
        let has_icon = !matches!(self.glyph, Glyph::None);
        let icon = if r.w >= 200.0 && r.h >= 200.0 { 64 } else { 48 };
        let show_header = !has_icon && r.h >= 100.0;
        let show_sub = !self.sub.is_empty() && r.h >= 120.0;
        let top = pad
            + if has_icon {
                icon as f32 + 6.0
            } else if show_header {
                28.0
            } else {
                0.0
            };
        let bottom = pad + if show_sub { (fonts::SUB.line_height() + 2) as f32 } else { 0.0 };
        let room = ((r.h - top - bottom) / fonts::TITLE.line_height() as f32) as usize;
        let max = if has_icon { room.clamp(1, 2) } else { room.clamp(1, 4) };
        let name = if pad < 20.0 && !self.short.is_empty() { &self.short } else { &self.title };
        let badge = if self.marks > 0 { marks_width(self.marks) as i32 + 10 } else { 0 };
        self.text = TileText {
            title: wrap(&fonts::TITLE, name, inner, max),
            sub: if show_sub { fit(&fonts::SUB, &self.sub, inner) } else { String::new() },
            header: fit_tracked(&fonts::TAG, &self.header, inner - badge, 2),
            pad,
            icon,
            show_header,
        };
    }

    fn draw(&self, c: &mut Canvas, r: Rect, pressed: bool, hold: f32, flash: f32, now: u32) {
        if r.y - PULSE >= c.clip_y1 as f32
            || r.y + r.h + PULSE <= c.clip_y0 as f32
            || r.x - PULSE >= W as f32
            || r.x + r.w + PULSE <= 0.0
        {
            return;
        }
        let a = self.accent;
        let t = &self.text;
        let solid = self.solid_busy && self.state == State::Busy;
        if solid {
            c.round_rect(r.x, r.y, r.w, r.h, 0.0, if pressed { a.mix(TEXT_HI, 0.25) } else { a }, 1.0);
        } else {
            // a waiting tile's border pulses outwards into the gap: the inside never moves
            let (mut grow, mut border) = (0.0, BG.mix(a, 0.35));
            match self.state {
                State::Wait => {
                    let p = 0.5 + 0.5 * (now as f32 / 260.0).sin();
                    grow = (PULSE * p).round();
                    border = BG.mix(a, 0.6 + 0.4 * p);
                }
                State::Ready => border = a,
                State::Error => border = ERR,
                State::Off => border = GREY,
                State::Idle | State::Busy => {}
            }
            c.frame(r.x - grow, r.y - grow, r.w + 2.0 * grow, r.h + 2.0 * grow, BORDER + grow, border);
            let inside = match self.state {
                State::Off => BG,
                _ if pressed => GREY_HI,
                _ => GREY,
            };
            c.round_rect(r.x + BORDER, r.y + BORDER, r.w - 2.0 * BORDER, r.h - 2.0 * BORDER, 0.0, inside, 1.0);
        }
        let inset = if solid { 0.0 } else { BORDER };
        if hold > 0.0 {
            let col = if solid { ON_ACCENT } else { TEXT };
            c.round_rect(r.x + inset, r.y + inset, ((r.w - 2.0 * inset) * hold).round(), 4.0, 0.0, col, 1.0);
        }
        if flash > 0.0 {
            c.round_rect(r.x, r.y, r.w, r.h, 0.0, TEXT_HI, flash * 0.45);
        }

        let (fg, faint) = match self.state {
            _ if solid => (ON_ACCENT, on_accent_muted(a)),
            State::Off => (MUTED, FAINT),
            State::Error => (TEXT, TEXT),
            _ => (TEXT, FAINT),
        };
        let ink = match self.state {
            _ if solid => ON_ACCENT,
            State::Off | State::Error => FAINTER,
            _ => a,
        };
        let (x, y) = ((r.x + t.pad) as i32, (r.y + t.pad) as i32);
        draw_glyph(c, &self.glyph, x, y, t.icon, ink);
        if !matches!(self.glyph, Glyph::None) {
            let mark = match self.state {
                State::Error => Some(ERR),
                State::Wait | State::Busy => Some(if solid { ON_ACCENT } else { a }),
                _ => None,
            };
            if let Some(m) = mark {
                c.round_rect(r.x + r.w - t.pad - MARK, r.y + t.pad + 3.0, MARK, MARK, 0.0, m, 1.0);
            }
        }
        if t.show_header {
            c.text(&fonts::TAG, &t.header, x, y, faint, 2, 1.0);
        }
        if self.marks > 0 {
            draw_marks(c, self.marks, r.x + r.w - t.pad, r.y + t.pad, ink);
        }
        let lh = fonts::TITLE.line_height();
        let mut bottom = (r.y + r.h - t.pad) as i32;
        if !t.sub.is_empty() {
            c.text(&fonts::SUB, &t.sub, x, bottom - fonts::SUB.ascent, faint, 0, 1.0);
            bottom -= fonts::SUB.line_height() + 2;
        }
        let y0 = bottom - t.title.len() as i32 * lh + (lh - fonts::TITLE.ascent);
        for (l, line) in t.title.iter().enumerate() {
            c.text(&fonts::TITLE, line, x, y0 + l as i32 * lh, fg, 0, 1.0);
        }
        if self.bar >= 0 {
            let (bw, by) = (r.w - 2.0 * inset, r.y + r.h - inset - 4.0);
            let (track, fill) =
                if solid { (BG.mix(a, 0.65), ON_ACCENT) } else { (GREY_HI, if self.bar >= 80 { WARN } else { FAINT }) };
            c.round_rect(r.x + inset, by, bw, 4.0, 0.0, track, 1.0);
            c.round_rect(r.x + inset, by, bw * self.bar.min(100) as f32 / 100.0, 4.0, 0.0, fill, 1.0);
        }
    }
}

pub fn draw_glyph(c: &mut Canvas, g: &Glyph, x: i32, y: i32, size: i32, col: Rgb) {
    match g {
        Glyph::None => {}
        Glyph::Mono(s) => {
            let h = size as f32 / 2.0;
            c.text_centered(&fonts::BIG, s, x as f32 + h, y as f32 + h, col, 1.0);
        }
        Glyph::Mask(m) => {
            c.mask(x, y, size, size, if size == 64 { &m.s64 } else { &m.s48 }, col, 1.0);
        }
    }
}

fn marks_label(n: u32) -> String {
    if n > 9 {
        "9+".into()
    } else {
        n.to_string()
    }
}

fn marks_width(n: u32) -> f32 {
    if n <= 4 {
        n as f32 * MARK + (n as f32 - 1.0) * MARK_GAP
    } else {
        MARK + 5.0 + fonts::TAG.width(&marks_label(n), 1) as f32
    }
}

fn draw_marks(c: &mut Canvas, n: u32, right: f32, y: f32, col: Rgb) {
    let x = right - marks_width(n);
    let top = (y + (fonts::TAG.ascent as f32 - MARK) / 2.0).round();
    if n <= 4 {
        for k in 0..n {
            c.round_rect(x + k as f32 * (MARK + MARK_GAP), top, MARK, MARK, 0.0, col, 1.0);
        }
    } else {
        c.round_rect(x, top, MARK, MARK, 0.0, col, 1.0);
        c.text(&fonts::TAG, &marks_label(n), (x + MARK + 5.0) as i32, y as i32, col, 1, 1.0);
    }
}

/// A paged grid of tiles.
#[derive(Default)]
pub struct Grid {
    pub tiles: Vec<Tile>,
}

impl Grid {
    pub fn new(mut tiles: Vec<Tile>) -> Grid {
        let n = tiles.len();
        for (i, t) in tiles.iter_mut().enumerate() {
            t.layout(grid::paged_rect(n, i));
        }
        Grid { tiles }
    }

    pub fn pages(&self) -> usize {
        grid::page_count(self.tiles.len())
    }

    pub fn at(&self, page: usize, x: i32, y: i32) -> Option<usize> {
        let n = self.tiles.len();
        let count = grid::page_size(n, page);
        (0..count).find(|&k| grid::tile_rect(n, k, count).contains(x, y)).map(|k| page * PER_PAGE + k)
    }

    pub fn pulsing(&self, page: usize) -> bool {
        self.tiles.iter().skip(page * PER_PAGE).take(PER_PAGE).any(|t| t.state == State::Wait)
    }

    pub fn draw(&self, c: &mut Canvas, page: usize, off: f32, touch: Touch, now: u32) {
        self.draw_page(c, page as isize, off, touch, now);
        if off > 0.0 {
            self.draw_page(c, page as isize - 1, off - W as f32, touch, now);
        }
        if off < 0.0 {
            self.draw_page(c, page as isize + 1, off + W as f32, touch, now);
        }
        let pc = self.pages();
        for p in (0..pc).filter(|_| pc > 1) {
            let on = p == page;
            let x = (W as f32 / 2.0 + (p as f32 - (pc - 1) as f32 / 2.0) * 18.0).round();
            let (side, col, a) = if on { (8.0, TEXT, 1.0) } else { (6.0, MUTED, 0.6) };
            c.round_rect(x - side / 2.0, H as f32 - 11.0 - side / 2.0, side, side, 0.0, col, a);
        }
    }

    fn draw_page(&self, c: &mut Canvas, p: isize, off: f32, touch: Touch, now: u32) {
        let n = self.tiles.len();
        let Ok(p) = usize::try_from(p) else { return };
        if p >= self.pages() {
            return;
        }
        let count = grid::page_size(n, p);
        for k in count..grid::slot_count(n, count) {
            let r = grid::tile_rect(n, k, count);
            if count > 0 && r.y < c.clip_y1 as f32 && r.y + r.h > c.clip_y0 as f32 {
                c.frame(r.x + off, r.y, r.w, r.h, 2.0, GREY);
            }
        }
        for k in 0..count {
            let mut r = grid::tile_rect(n, k, count);
            r.x += off;
            let i = p * PER_PAGE + k;
            let t = &self.tiles[i];
            let pressed = touch.pressed == Some(Target::Tile(i));
            let flash = touch.flash.filter(|f| f.0 == t.id).map_or(0.0, |f| f.1);
            t.draw(c, r, pressed, if pressed { touch.hold } else { 0.0 }, flash, now);
        }
    }
}

// ---- detail --------------------------------------------------------------------------------------

pub struct Row {
    pub id: String,
    pub num: String,
    pub label: String,
    pub confirm: bool,
    pub marker: Rgb,
}

#[derive(Default)]
pub struct Detail {
    pub label: String,
    pub label_col: Option<Rgb>,
    pub context: String,
    pub heading: String,
    pub meta: String,
    /// label, text, most lines
    pub blocks: Vec<(String, String, usize)>,
    pub list_label: String,
    /// title, sub, right
    pub items: Vec<(String, String, String)>,
    pub rows: Vec<Row>,
    /// id and label of the bottom button
    pub button: Option<(String, String)>,
}

/// One column up to 4 rows, two beyond.
pub fn row_rect(n: usize, k: usize) -> Rect {
    let cols = if n > 4 { 2 } else { 1 };
    let rows = n.div_ceil(cols);
    let cw = (W as f32 - 2.0 * MARGIN - ROW_GAP * (cols - 1) as f32) / cols as f32;
    let top = BUTTON_TOP - 8.0 - rows as f32 * ROW_H - rows.saturating_sub(1) as f32 * ROW_GAP;
    Rect {
        x: MARGIN + (k % cols) as f32 * (cw + ROW_GAP),
        y: top + (k / cols) as f32 * (ROW_H + ROW_GAP),
        w: cw,
        h: ROW_H,
    }
}

impl Detail {
    fn from(sc: &Scene, o: &Obj, accent: Rgb) -> Detail {
        let mut d = Detail {
            label: o.str("label").to_uppercase(),
            label_col: Some(match o.str("tone") {
                "accent" => accent,
                "error" => ERR,
                "warn" => WARN,
                _ => FAINT,
            }),
            context: o.str("context").into(),
            heading: o.str("heading").into(),
            meta: o.str("meta").into(),
            list_label: o.str("list").to_uppercase(),
            ..Detail::default()
        };
        for k in sc.children(&o.id) {
            match k.kind.as_str() {
                "block" => d.blocks.push((
                    k.str("label").to_uppercase(),
                    k.str("text").into(),
                    k.int("lines", 4).clamp(1, 12) as usize,
                )),
                "item" => d.items.push((k.str("title").into(), k.str("sub").into(), k.str("right").into())),
                "option" => d.rows.push(Row {
                    id: k.id.clone(),
                    num: k.str("num").into(),
                    label: k.str("label").into(),
                    confirm: k.flag("confirm"),
                    marker: accent,
                }),
                "button" => d.button = Some((k.id.clone(), k.str("label").into())),
                _ => {}
            }
        }
        d.rows.truncate(6);
        d
    }

    pub fn at(&self, x: i32, y: i32) -> Target {
        if let Some(k) = (0..self.rows.len()).find(|&k| row_rect(self.rows.len(), k).contains(x, y)) {
            return Target::Option(k);
        }
        if self.button.is_some() && y >= BUTTON_TOP as i32 - 4 {
            return Target::Button;
        }
        Target::Outside
    }

    fn draw(&self, c: &mut Canvas, touch: Touch) {
        let (x, w) = (MARGIN as i32, W - 2 * MARGIN as i32);
        header(c, &self.label, self.label_col.unwrap_or(FAINT), &self.context);
        let n = self.rows.len();
        let floor = match (n, &self.button) {
            (0, None) => H - MARGIN as i32,
            (0, _) => BUTTON_TOP as i32 - 12,
            _ => row_rect(n, 0).y as i32 - 12,
        };
        let mut y = 54;
        let lh = fonts::HEAD.line_height();
        let max = usize::try_from((floor - y) / lh).unwrap_or(0).clamp(1, if n > 0 { 8 } else { 2 });
        let head = wrap(&fonts::HEAD, &self.heading, w, max);
        for (l, line) in head.iter().enumerate() {
            c.text(&fonts::HEAD, line, x, y + l as i32 * lh, TEXT, 0, 1.0);
        }
        y += head.len() as i32 * lh + 4;
        let lh = fonts::SUB.line_height();
        if !self.meta.is_empty() && y + lh <= floor {
            c.text(&fonts::SUB, &fit(&fonts::SUB, &self.meta, w), x, y, MUTED, 0, 1.0);
            y += lh + 10;
        }
        // the first block (what is going on now) goes before the list
        for (i, (label, text, max)) in self.blocks.iter().enumerate() {
            if i == 1 {
                self.draw_items(c, &mut y, x, w, floor);
            }
            if text.is_empty() || y + lh * 2 > floor {
                continue;
            }
            c.text(&fonts::TAG, label, x, y, FAINT, 2, 1.0);
            y += 20;
            let room = usize::try_from((floor - y) / lh).unwrap_or(0);
            let lines = wrap(&fonts::SUB, text, w, (*max).min(room));
            for (l, line) in lines.iter().enumerate() {
                c.text(&fonts::SUB, line, x, y + l as i32 * lh, TEXT, 0, 1.0);
            }
            y += lines.len() as i32 * lh + 12;
        }
        if self.blocks.len() < 2 {
            self.draw_items(c, &mut y, x, w, floor);
        }
        for (k, row) in self.rows.iter().enumerate() {
            let pressed = touch.pressed == Some(Target::Option(k));
            let hold = if pressed && row.confirm { touch.hold } else { 0.0 };
            draw_row(c, row_rect(n, k), row, pressed, hold);
        }
        if let Some((_, label)) = &self.button {
            draw_button(c, label, touch.pressed == Some(Target::Button), TEXT);
        }
    }

    fn draw_items(&self, c: &mut Canvas, y: &mut i32, x: i32, w: i32, floor: i32) {
        let lh = fonts::SUB.line_height();
        if self.items.is_empty() || *y + 20 + lh > floor {
            return;
        }
        c.text(&fonts::TAG, &format!("{} · {}", self.list_label, self.items.len()), x, *y, FAINT, 2, 1.0);
        *y += 20;
        let room = usize::try_from((floor - *y) / lh).unwrap_or(0).clamp(1, 4);
        let shown = if self.items.len() > room { (room - 1).max(1) } else { self.items.len() };
        let detail = shown == self.items.len() && room >= 2 * shown;
        for (title, sub, right) in &self.items[..shown] {
            c.round_rect(x as f32, (*y + 3) as f32, 10.0, 10.0, 0.0, self.label_col.unwrap_or(FAINT), 1.0);
            let rw = if right.is_empty() { 0 } else { fonts::SUB.width(right, 0) + 12 };
            c.text(&fonts::SUB, &fit(&fonts::SUB, title, w - 18 - rw), x + 18, *y, TEXT, 0, 1.0);
            if rw > 0 {
                c.text(&fonts::SUB, right, x + w - rw + 12, *y, MUTED, 0, 1.0);
            }
            *y += lh;
            if detail && !sub.is_empty() {
                c.text(&fonts::SUB, &fit(&fonts::SUB, sub, w - 18), x + 18, *y, FAINT, 0, 1.0);
                *y += lh;
            }
        }
        if shown < self.items.len() && shown < room {
            c.text(&fonts::SUB, &format!("+{} more", self.items.len() - shown), x + 18, *y, MUTED, 0, 1.0);
            *y += lh;
        }
        *y += 12;
    }
}

/// Tracked label on the left, grey context on the right.
pub fn header(c: &mut Canvas, label: &str, col: Rgb, context: &str) {
    let (x, w) = (MARGIN as i32, W - 2 * MARGIN as i32);
    c.text(&fonts::TAG, label, x, 22, col, 2, 1.0);
    let lw = fonts::TAG.width(label, 2).max(0) + 16;
    let context = fit(&fonts::SUB, context, w - lw);
    c.text(&fonts::SUB, &context, x + w - fonts::SUB.width(&context, 0), 20, FAINT, 0, 1.0);
}

pub fn draw_button(c: &mut Canvas, label: &str, pressed: bool, col: Rgb) {
    let (x, w) = (MARGIN, W as f32 - 2.0 * MARGIN);
    c.round_rect(x, BUTTON_TOP, w, BUTTON_H, 0.0, if pressed { GREY_HI } else { GREY }, 1.0);
    c.text_centered(&fonts::TITLE, label, W as f32 / 2.0, BUTTON_TOP + BUTTON_H / 2.0, col, 1.0);
}

pub fn draw_row(c: &mut Canvas, r: Rect, row: &Row, pressed: bool, hold: f32) {
    c.round_rect(r.x, r.y, r.w, r.h, 0.0, if pressed { GREY_HI } else { GREY }, 1.0);
    if hold > 0.0 {
        c.round_rect(r.x, r.y, (r.w * hold).round(), 4.0, 0.0, row.marker, 1.0);
    }
    if row.num.is_empty() {
        c.round_rect(r.x + 17.0, r.y + 23.0, 10.0, 10.0, 0.0, row.marker, 1.0);
    } else {
        c.text_centered(&fonts::TITLE, &row.num, r.x + 22.0, r.y + r.h / 2.0, row.marker, 1.0);
    }
    let font = &fonts::TITLE;
    let lines = wrap(font, &row.label, (r.w - 58.0) as i32, 2);
    let lh = font.line_height();
    let block = (lines.len() as i32 - 1) * lh + font.ascent;
    let ty = (r.y + r.h / 2.0) as i32 - block / 2 - 1;
    for (l, line) in lines.iter().enumerate() {
        c.text(font, line, (r.x + 44.0) as i32, ty + l as i32 * lh, TEXT, 0, 1.0);
    }
}

// ---- meters --------------------------------------------------------------------------------------

struct Meter {
    label: String,
    right: String,
    caption: String,
    value: i32,
    marker: i32,
}

#[derive(Default)]
pub struct Meters {
    title: String,
    right: String,
    meters: Vec<Meter>,
    note: String,
    warn: bool,
    accent: Option<Rgb>,
}

impl Meters {
    fn from(sc: &Scene, o: &Obj, accent: Rgb) -> Meters {
        Meters {
            title: o.str("title").to_uppercase(),
            right: o.str("right").into(),
            meters: sc
                .children(&o.id)
                .filter(|k| k.kind == "meter")
                .take(2)
                .map(|k| Meter {
                    label: k.str("label").to_uppercase(),
                    right: k.str("right").into(),
                    caption: k.str("caption").into(),
                    value: k.int("value", 0) as i32,
                    marker: k.int("marker", -1) as i32,
                })
                .collect(),
            note: o.str("note").into(),
            warn: o.flag("warn"),
            accent: Some(accent),
        }
    }

    fn draw(&self, c: &mut Canvas) {
        header(c, &self.title, FAINT, &self.right);
        let (x, w) = (24, W - 48);
        for (i, m) in self.meters.iter().enumerate() {
            let y = 70 + i as i32 * 150;
            let level = match m.value {
                95.. => ERR,
                80.. => WARN,
                _ => self.accent.unwrap_or(FAINT),
            };
            c.text(&fonts::TAG, &m.label, x, y, FAINT, 2, 1.0);
            c.text(&fonts::SUB, &m.right, x + w - fonts::SUB.width(&m.right, 0), y - 2, MUTED, 0, 1.0);
            let big = if m.value >= 80 { level } else { TEXT };
            c.text(&fonts::BIG, &format!("{}%", m.value), x, y + 22, big, 0, 1.0);
            let by = (y + 84) as f32;
            c.round_rect(x as f32, by, w as f32, 12.0, 0.0, GREY, 1.0);
            c.round_rect(x as f32, by, w as f32 * m.value.clamp(0, 100) as f32 / 100.0, 12.0, 0.0, level, 1.0);
            if m.marker >= 0 {
                let mx = x as f32 + w as f32 * m.marker.min(100) as f32 / 100.0;
                c.round_rect(mx - 1.0, by - 5.0, 2.0, 22.0, 0.0, TEXT, 1.0);
            }
            c.text(&fonts::SUB, &m.caption, x, by as i32 + 22, FAINT, 0, 1.0);
        }
        if !self.note.is_empty() {
            let bg = if self.warn { WARN.scale(0.22) } else { GREY };
            c.round_rect(24.0, 384.0, (W - 48) as f32, 72.0, 0.0, bg, 1.0);
            let lines = wrap(&fonts::TITLE, &self.note, W - 80, 2);
            let lh = fonts::TITLE.line_height();
            let y = 420 - lines.len() as i32 * lh / 2;
            for (i, line) in lines.iter().enumerate() {
                c.text(&fonts::TITLE, line, 40, y + i as i32 * lh, if self.warn { WARN } else { TEXT }, 0, 1.0);
            }
        }
    }
}

// ---- chart ---------------------------------------------------------------------------------------

#[derive(Default)]
pub struct Chart {
    title: String,
    total: String,
    sub: String,
    start: usize,
    n: usize,
    /// name, total, values
    series: Vec<(String, String, Vec<u32>)>,
    days_label: String,
    days: Vec<(String, u32)>,
    today: usize,
    accent: Option<Rgb>,
}

fn u32s(v: &Value) -> Vec<u32> {
    v.as_array().into_iter().flatten().map(|x| x.as_u64().unwrap_or(0) as u32).collect()
}

impl Chart {
    fn from(o: &Obj, accent: Rgb) -> Chart {
        Chart {
            title: o.str("title").to_uppercase(),
            total: o.str("total").into(),
            sub: o.str("sub").into(),
            start: o.int("start", 0).max(0) as usize,
            n: o.int("n", 0).clamp(0, 96) as usize,
            series: o
                .list("series")
                .iter()
                .take(theme::SERIES.len())
                .map(|s| {
                    let t = |k: &str| s[k].as_str().unwrap_or("").to_string();
                    (t("name"), t("total"), u32s(&s["values"]))
                })
                .collect(),
            days_label: o.str("days_label").to_uppercase(),
            days: o
                .list("days")
                .iter()
                .take(7)
                .map(|d| (d["label"].as_str().unwrap_or("").into(), d["value"].as_u64().unwrap_or(0) as u32))
                .collect(),
            today: o.int("today", -1).max(-1) as usize,
            accent: Some(accent),
        }
    }

    fn draw(&self, c: &mut Canvas) {
        header(c, &self.title, FAINT, "");
        c.text(&fonts::BIG, &self.total, 24, 44, TEXT, 0, 1.0);
        c.text(&fonts::SUB, &fit(&fonts::SUB, &self.sub, W - 48), 24, 96, MUTED, 0, 1.0);
        let (cx, cw, cy, ch) = (24.0, (W - 48) as f32, 130.0, 150.0);
        let value = |k: usize, i: usize| self.series[k].2.get(i).copied().unwrap_or(0);
        let sum = |i: usize| (0..self.series.len()).map(|k| value(k, i)).sum::<u32>();
        let peak = (0..self.n).map(sum).max().unwrap_or(0).max(1);
        let slot = cw / self.n.max(1) as f32;
        let bw = (slot - 1.0).max(1.0);
        for i in 0..self.n {
            let mut y = cy + ch;
            for (k, colour) in theme::SERIES.iter().enumerate().take(self.series.len()) {
                let h = ch * value(k, i) as f32 / peak as f32;
                if h > 0.0 {
                    c.round_rect(cx + i as f32 * slot, y - h, bw, h, 0.0, *colour, 1.0);
                    y -= h;
                }
            }
        }
        c.round_rect(cx, cy + ch, cw, 1.0, 0.0, GREY_HI, 1.0);
        let step = match self.n.div_ceil(4) {
            0..=6 => 1,
            7..=12 => 2,
            13..=18 => 3,
            _ => 4,
        };
        for h in (0..).step_by(step).take_while(|h| h * 4 < self.n) {
            let label = format!("{:02}", (self.start / 4 + h) % 24);
            c.text(&fonts::TAG, &label, (cx + (h * 4) as f32 * slot) as i32, (cy + ch) as i32 + 6, FAINT, 0, 1.0);
        }
        for (k, ((name, total, _), colour)) in self.series.iter().zip(theme::SERIES).enumerate() {
            let (lx, ly) = (24 + (k as i32 % 2) * 216, 312 + (k as i32 / 2) * 26);
            c.round_rect(lx as f32, (ly + 3) as f32, 10.0, 10.0, 0.0, colour, 1.0);
            c.text(&fonts::SUB, &fit(&fonts::SUB, name, 120), lx + 18, ly - 1, TEXT, 0, 1.0);
            c.text(&fonts::SUB, total, lx + 200 - fonts::SUB.width(total, 0), ly - 1, MUTED, 0, 1.0);
        }
        if self.days.is_empty() {
            return;
        }
        c.text(&fonts::TAG, &self.days_label, 24, 372, FAINT, 2, 1.0);
        let dmax = self.days.iter().map(|d| d.1).max().unwrap_or(0).max(1);
        let dslot = (W - 48) as f32 / self.days.len() as f32;
        for (d, (label, v)) in self.days.iter().enumerate() {
            let h = (52.0 * *v as f32 / dmax as f32).max(1.0);
            let x = 24.0 + d as f32 * dslot;
            let today = d == self.today;
            let col = if today { self.accent.unwrap_or(TEXT) } else { GREY_HI };
            c.round_rect(x + 6.0, 446.0 - h, dslot - 12.0, h, 0.0, col, 1.0);
            let lx = (x + (dslot - fonts::TAG.width(label, 0) as f32) / 2.0) as i32;
            c.text(&fonts::TAG, label, lx, 452, if today { TEXT } else { FAINT }, 0, 1.0);
        }
    }
}

// ---- view ----------------------------------------------------------------------------------------

/// A screen, laid out.
pub enum View {
    Grid(Grid),
    Detail(Box<Detail>),
    Meters(Meters),
    Chart(Chart),
    Empty(String, String),
}

impl View {
    /// The screen on view of `sc`; `None` if the scene has no such screen.
    pub fn compile(sc: &Scene, accent: Rgb) -> Option<View> {
        let o = sc.get(&sc.screen)?;
        Some(match o.kind.as_str() {
            "grid" => {
                let tiles: Vec<Tile> =
                    sc.children(&o.id).filter(|k| k.kind == "tile").map(|k| Tile::from(k, accent)).collect();
                if tiles.is_empty() {
                    View::Empty(o.str("empty").into(), o.str("empty_sub").into())
                } else {
                    View::Grid(Grid::new(tiles))
                }
            }
            "detail" => View::Detail(Box::new(Detail::from(sc, o, accent))),
            "meters" => View::Meters(Meters::from(sc, o, accent)),
            "chart" => View::Chart(Chart::from(o, accent)),
            "empty" => View::Empty(o.str("title").into(), o.str("sub").into()),
            _ => return None,
        })
    }

    pub fn draw_detail(d: &Detail, c: &mut Canvas, touch: Touch) {
        d.draw(c, touch);
    }

    pub fn draw(&self, c: &mut Canvas, page: usize, off: f32, touch: Touch, now: u32) {
        match self {
            View::Grid(g) => g.draw(c, page, off, touch, now),
            View::Detail(d) => d.draw(c, touch),
            View::Meters(m) => m.draw(c),
            View::Chart(k) => k.draw(c),
            View::Empty(a, b) => draw_centered(c, a, b),
        }
    }
}

pub fn draw_centered(c: &mut Canvas, a: &str, b: &str) {
    c.text_centered(&fonts::TITLE, &fit(&fonts::TITLE, a, W - 40), W as f32 / 2.0, 225.0, TEXT, 1.0);
    if !b.is_empty() {
        c.text_centered(&fonts::SUB, &fit(&fonts::SUB, b, W - 40), W as f32 / 2.0, 265.0, MUTED, 1.0);
    }
}
