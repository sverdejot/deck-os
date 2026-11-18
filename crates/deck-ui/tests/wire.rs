//! The vectors in testdata/wire.json also run against deckd's implementation.

use deck_ui::wire::{crc16, decode, encode, Decoder};
use serde_json::{json, Value};

#[test]
fn vectors() {
    let raw = std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/../../testdata/wire.json")).unwrap();
    let v: Value = serde_json::from_str(&raw).unwrap();
    for c in v["crc"].as_array().unwrap() {
        assert_eq!(format!("{:04x}", crc16(c[0].as_str().unwrap().as_bytes())), c[1].as_str().unwrap());
    }
    for l in v["lines"].as_array().unwrap() {
        let name = l["name"].as_str().unwrap();
        let pad = l["pad"].as_u64().unwrap_or(0) as usize;
        let mut line = l["line"].as_str().unwrap_or("").to_string();
        if pad > 0 {
            let base = "0\ta\tb\t\"\"";
            line = format!("0\ta\tb\t\"{}\"", "x".repeat(pad - base.len() - 6));
        }
        let crc = l["crc"].as_str().map_or_else(|| format!("{:04x}", crc16(line.as_bytes())), String::from);
        line = l["raw"].as_str().map_or(format!("{line}\t{crc}"), String::from);
        let m = decode(line.as_bytes());
        assert_eq!(m.is_some(), l["ok"].as_bool().unwrap(), "{name}");
        let Some(m) = m.filter(|_| pad == 0) else { continue };
        assert_eq!(json!(m.seq), l["seq"], "{name}");
        assert_eq!(
            (m.channel.as_str(), m.verb.as_str()),
            (l["channel"].as_str().unwrap(), l["verb"].as_str().unwrap())
        );
        assert_eq!(m.body, l["body"], "{name}");
        let again = encode(m.seq, &m.channel, &m.verb, &m.body);
        assert_eq!(decode(again.trim_end().as_bytes()), Some(m), "{name}");
    }
}

#[test]
fn decoder_resynchronises() {
    let mut d = Decoder::default();
    let good = encode(1, "sys", "ping", &json!({}));
    let mut seen = 0;
    let noise = "x".repeat(10_000);
    let stream = format!("garbage\n{good}{noise}\n\n{good}");
    for chunk in stream.as_bytes().chunks(7) {
        d.feed(chunk, |_| seen += 1);
    }
    assert_eq!((seen, d.good, d.bad), (2, 2, 2));
}
