//! Text fitting: cut with "…" to a width, or word-wrap into lines.

use crate::gfx::Font;

/// `s` cut with "…" so it fits in `max_w` pixels.
pub fn fit(f: &Font, s: &str, max_w: i32) -> String {
    fit_tracked(f, s, max_w, 0)
}

/// Same, with letter spacing.
pub fn fit_tracked(f: &Font, s: &str, max_w: i32, tracking: i32) -> String {
    if f.width(s, tracking) <= max_w {
        return s.to_string();
    }
    // one pass over what fits: apps may send long texts
    let room = max_w - f.width("…", tracking);
    if room < 0 {
        return String::new();
    }
    let (mut end, mut width) = (0, 0);
    for (i, ch) in s.char_indices() {
        width += f.glyph(ch).map_or(0, |g| g.adv as i32 + tracking);
        if width > room {
            break;
        }
        end = i + ch.len_utf8();
    }
    format!("{}…", s[..end].trim_end())
}

/// Word-wraps `s` into at most `max_lines` lines of `max_w` pixels; the last line ends in "…" if
/// text is left over. Line breaks in `s` are kept.
pub fn wrap(f: &Font, s: &str, max_w: i32, max_lines: usize) -> Vec<String> {
    let mut lines: Vec<String> = Vec::new();
    for part in s.split('\n').filter(|p| !p.trim().is_empty()) {
        if lines.len() == max_lines {
            // something is left out: say so
            if let Some(last) = lines.last_mut().filter(|l| !l.ends_with('…')) {
                *last = fit(f, &format!("{last} …"), max_w);
            }
            break;
        }
        lines.extend(wrap_line(f, part, max_w, max_lines - lines.len()));
    }
    lines
}

fn wrap_line(f: &Font, s: &str, max_w: i32, max_lines: usize) -> Vec<String> {
    let mut lines = Vec::new();
    let mut rest = s.trim_start();
    while !rest.is_empty() && lines.len() < max_lines {
        // longest prefix that fits, preferring to break at a space
        let (mut end, mut last_space) = (0, None);
        let mut width = 0;
        for (i, ch) in rest.char_indices() {
            let adv = f.glyph(ch).map_or(0, |g| g.adv as i32);
            if width + adv > max_w && end > 0 {
                break;
            }
            width += adv;
            if ch == ' ' {
                last_space = Some(i);
            }
            end = i + ch.len_utf8();
        }
        if end == 0 {
            break;
        }
        let more = end < rest.len();
        if more && !rest[end..].starts_with(' ') {
            if let Some(sp) = last_space.filter(|&sp| sp > 0) {
                end = sp; // break at the last space
            }
        }
        if lines.len() == max_lines - 1 && end < rest.len() {
            lines.push(fit(f, rest, max_w)); // last allowed line: cut with …
            return lines;
        }
        lines.push(rest[..end].trim_end().to_string());
        rest = rest[end..].trim_start();
    }
    lines
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::gfx::fonts;

    /// The plain definition: the longest prefix that fits with "…".
    fn slow(f: &Font, s: &str, max_w: i32, t: i32) -> String {
        if f.width(s, t) <= max_w {
            return s.into();
        }
        let mut out = s.to_string();
        while let Some((i, _)) = out.char_indices().last() {
            out.truncate(i);
            let c = format!("{}…", out.trim_end());
            if f.width(&c, t) <= max_w {
                return c;
            }
        }
        String::new()
    }

    #[test]
    fn fit_is_the_longest_prefix() {
        for s in [
            "a",
            "hello world and more words",
            "ñandú · año  con   espacios",
            "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
        ] {
            for t in [0, 2] {
                for w in 0..300 {
                    assert_eq!(fit_tracked(&fonts::SUB, s, w, t), slow(&fonts::SUB, s, w, t), "{s} {w} {t}");
                }
            }
        }
    }
}
