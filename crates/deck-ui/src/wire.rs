//! Line protocol between deckd and the deck: `seq TAB channel TAB verb TAB json TAB crc16 LF`.
//!
//! The CRC (CCITT-FALSE, four hex digits) covers everything before its TAB. Sequence numbers count
//! per channel and direction. A line that fails the checks is dropped; the gap it leaves is what
//! makes the receiver ask for a snapshot.

use std::collections::HashMap;

use serde_json::Value;

pub const PROTO: u64 = 1;
pub const MAX_LINE: usize = 4096;
pub const SYS: &str = "sys";

pub fn crc16(data: &[u8]) -> u16 {
    let mut crc = 0xFFFFu16;
    for &b in data {
        crc ^= u16::from(b) << 8;
        for _ in 0..8 {
            crc = if crc & 0x8000 != 0 { (crc << 1) ^ 0x1021 } else { crc << 1 };
        }
    }
    crc
}

#[derive(Debug, Clone, PartialEq)]
pub struct Msg {
    pub seq: u32,
    pub channel: String,
    pub verb: String,
    pub body: Value,
}

pub fn encode(seq: u32, channel: &str, verb: &str, body: &Value) -> String {
    let mut s = format!("{seq}\t{channel}\t{verb}\t{body}");
    let crc = crc16(s.as_bytes());
    s.push_str(&format!("\t{crc:04x}\n"));
    s
}

/// Parses a line without its LF; `None` if it is malformed, too long or fails its CRC.
pub fn decode(line: &[u8]) -> Option<Msg> {
    if line.len() + 1 > MAX_LINE {
        return None;
    }
    let tab = line.iter().rposition(|&b| b == b'\t')?;
    let (head, crc) = (&line[..tab], &line[tab + 1..]);
    if crc.len() != 4 {
        return None;
    }
    let crc = u16::from_str_radix(std::str::from_utf8(crc).ok()?, 16).ok()?;
    if crc16(head) != crc {
        return None;
    }
    let mut f = std::str::from_utf8(head).ok()?.splitn(4, '\t');
    let seq = f.next()?.parse().ok()?;
    let channel = f.next().filter(|s| !s.is_empty())?.to_string();
    let verb = f.next().filter(|s| !s.is_empty())?.to_string();
    let body = serde_json::from_str(f.next()?).ok()?;
    Some(Msg { seq, channel, verb, body })
}

/// Splits a byte stream into messages and counts what it had to drop.
#[derive(Default)]
pub struct Decoder {
    buf: Vec<u8>,
    overflow: bool,
    pub good: u32,
    pub bad: u32,
}

impl Decoder {
    pub fn feed(&mut self, data: &[u8], mut f: impl FnMut(Msg)) {
        for &b in data {
            if b == b'\n' {
                let line = self.buf.strip_suffix(b"\r").unwrap_or(&self.buf);
                if self.overflow {
                    self.bad += 1;
                } else if let Some(m) = decode(line) {
                    self.good += 1;
                    f(m);
                } else if !line.is_empty() {
                    self.bad += 1;
                }
                self.buf.clear();
                self.overflow = false;
            } else if self.buf.len() >= MAX_LINE {
                self.overflow = true;
            } else {
                self.buf.push(b);
            }
        }
    }

    pub fn reset(&mut self) {
        self.buf.clear();
        self.overflow = false;
    }
}

/// Numbers outgoing lines, per channel.
#[derive(Default)]
pub struct Encoder {
    seq: HashMap<String, u32>,
}

impl Encoder {
    pub fn line(&mut self, channel: &str, verb: &str, body: &Value) -> String {
        let n = self.seq.entry(channel.to_string()).or_insert(0);
        let s = encode(*n, channel, verb, body);
        *n = n.wrapping_add(1);
        s
    }

    pub fn reset(&mut self) {
        self.seq.clear();
    }
}
