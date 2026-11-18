# Wire protocol (deckd ↔ deck)

Internal and versioned as a whole (`proto` 1). Apps never see it: their contract is
[sdk/go/deck](../sdk/go/deck/deck.go). Implementations: `host/internal/wire` and
`host/internal/hub` (Go), `crates/deck-ui/src/{wire,scene,os}.rs` (Rust). Shared test vectors:
`testdata/wire.json`.

```
seq TAB channel TAB verb TAB json TAB crc16 LF
```

At most 4096 bytes. `crc16` is CCITT-FALSE over everything before its TAB, four hex digits. `seq`
counts per channel and direction, from 0 after each handshake. The channel is an app id or `sys`.
Damaged lines are dropped (the boot ROM prints to the same port).

USB: 460800 8N1, DTR and RTS untouched. Bluetooth LE: UART-like service
`6465636b-6f73-4001-b5a3-f393e0a9e50e` (RX `…4002…`, TX `…4003…`), encrypted.

## Handshake

deckd sends `sys hello {proto, version, host}`; the deck answers `sys hello {device: "deck-os",
proto, fw, w, h, widgets, caps, icons, ack: true}`. Both start their sequences over. Without a link
the deck sends `hello` with `ack: false` every 2 s, which makes deckd start. If `proto` differs the
deck shows which side to update and takes no apps.

## deckd → deck, `sys`

| Verb | Body |
|---|---|
| `ping` | `{seq: {channel: next}}` every 3 s; the deck finds lines lost at the tail |
| `apps.begin`, `app`…, `apps.commit` | the launcher, in order; a lone `app` updates one |
| `icon` | `{hash, off, data}`: 64×64 then 48×48 coverage, base64 |
| `toast` / `attention` | `{app, text}` |
| `power` | `{locked}` |
| `shot`, `touch {x, y}`, `button {down}` | debugging |

## deckd → deck, an app's channel

| Verb | Body |
|---|---|
| `begin` | `{rev, screen, home}`; opens a snapshot |
| `obj` | `{id, type, parent?, …properties}` |
| `commit` | shows the snapshot; until then the previous scene stays |
| `set` | `{id, rev, props}`; a null removes a property |
| `add` / `del` / `screen` | `{obj, rev}` / `{ids, rev}` / `{id, rev}` |

A gap in the sequence makes the deck ask `sys resync {channel}` and ignore the channel, and touches
on it, until the next `begin`.

## deck → deckd

| Channel | Verb | Body |
|---|---|---|
| `sys` | `pong`, `stats`, `shot` | |
| `sys` | `open` / `close` / `restart` | `{app}` |
| `sys` | `resync` | `{channel}` |
| app | `ev` | `{obj, kind, rev}`: `tap`, `hold` or `button`, with the revision on view when the finger landed |
| app | `home` | nobody touched it for `home_after` away from its first screen |

Nothing is kept while there is no link, and nothing is sent twice. The link is down after 7 s of
silence.

## Scene objects

| Type | Where | Properties |
|---|---|---|
| `grid` | screen | `empty`, `empty_sub` |
| `tile` | grid | `title`, `sub`, `header`, `mono`, `accent`, `state`, `marks`, `bar`, `confirm` |
| `detail` | screen | `label`, `tone`, `context`, `heading`, `meta`, `list` |
| `block` / `item` / `option` / `button` | detail | `label`, `text`, `lines` / `title`, `sub`, `right` / `num`, `label`, `confirm` / `label` |
| `meters` / `meter` | screen / meters | `title`, `right`, `note`, `warn` / `label`, `value`, `right`, `marker`, `caption` |
| `chart` | screen | `title`, `total`, `sub`, `start`, `n`, `series`, `days_label`, `days`, `today` |
| `empty` | screen | `title`, `sub` |

A tap outside a detail's controls comes with the screen's own id.
