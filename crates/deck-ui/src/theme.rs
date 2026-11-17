//! Gruvbox Dark palette.

use crate::gfx::{rgb, Rgb};

pub const BG: Rgb = rgb(0x1d, 0x20, 0x21);
pub const GREY: Rgb = rgb(0x3c, 0x38, 0x36);
pub const GREY_HI: Rgb = rgb(0x50, 0x49, 0x45);
pub const TEXT: Rgb = rgb(0xeb, 0xdb, 0xb2);
pub const TEXT_HI: Rgb = rgb(0xfb, 0xf1, 0xc7);
pub const MUTED: Rgb = rgb(0xbd, 0xae, 0x93);
pub const FAINT: Rgb = rgb(0xa8, 0x99, 0x84);
pub const FAINTER: Rgb = rgb(0x92, 0x83, 0x74);
pub const ACCENT: Rgb = rgb(0x8e, 0xc0, 0x7c);
pub const ON_ACCENT: Rgb = BG;
pub const WARN: Rgb = rgb(0xfa, 0xbd, 0x2f);
pub const ERR: Rgb = rgb(0xfb, 0x49, 0x34);
pub const OK: Rgb = rgb(0xb8, 0xbb, 0x26);

const ORANGE: Rgb = rgb(0xfe, 0x80, 0x19);
const BLUE: Rgb = rgb(0x83, 0xa5, 0x98);
const PURPLE: Rgb = rgb(0xd3, 0x86, 0x9b);
/// agent-deck's own orange; the one accent outside Gruvbox.
const TERRACOTTA: Rgb = rgb(0xd9, 0x77, 0x57);

/// Series colours of a chart, in order.
pub const SERIES: [Rgb; 4] = [ORANGE, BLUE, WARN, PURPLE];

/// An app's accent token; unknown ones get the default, blue.
pub fn accent(token: &str) -> Rgb {
    match token {
        "orange" => ORANGE,
        "yellow" => WARN,
        "green" => OK,
        "aqua" => ACCENT,
        "purple" => PURPLE,
        "terracotta" => TERRACOTTA,
        _ => BLUE,
    }
}

pub fn toast_bg() -> Rgb {
    BG.mix(GREY, 0.7)
}

/// Secondary text on an accent surface.
pub fn on_accent_muted(a: Rgb) -> Rgb {
    BG.mix(a, 0.15)
}
