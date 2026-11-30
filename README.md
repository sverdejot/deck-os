# deck-os

[![CI](https://github.com/sverdejot/deck-os/actions/workflows/ci.yml/badge.svg)](https://github.com/sverdejot/deck-os/actions/workflows/ci.yml)
[![License: MIT OR Apache-2.0](https://img.shields.io/badge/license-MIT%20OR%20Apache--2.0-blue.svg)](#license)

Turns a [SenseCAP Indicator D1](https://www.seeedstudio.com/SenseCAP-Indicator-D1-p-5643.html) into
a touch launcher for apps that run on your Mac. One firmware draws; `deckd` runs the apps and tells
the deck what to show. Adding an app is copying a folder, and the side button always brings you home.

<p align="center">
  <img src="docs/images/launcher.png" width="240" alt="Launcher">
  <img src="docs/images/agent-deck.png" width="240" alt="agent-deck">
  <img src="docs/images/macro-pad.png" width="240" alt="macro-pad">
</p>

Apps included: **macro-pad** (buttons for the Mac app in front, set up in TOML) and **agent-deck**
(your Claude Code sessions, adapted from [agent-deck](https://github.com/sverdejot/agent-deck)).

Early days: personal tool, built in the open.

## Try it without a deck

Needs Go, Rust and [mise](https://mise.jdx.dev).

```sh
mise run sim     # simulator window, deckd and the apps on sample data: nothing acts on your Mac
```

The mouse is the finger, SPACE the side button (hold it for home), S saves a screenshot.

## On the deck

Needs a Mac; the deck connects over USB, or over Bluetooth LE.

**Firmware**: flash it from Chrome or Edge at
**[sverdejot.github.io/deck-os](https://sverdejot.github.io/deck-os/)**, or build it with
`mise run fw:flash`. Stop `agent-deck` first if you use it (`agent-deck uninstall`): only one program
can hold the port. A [custom start screen](docs/splash.md) stays if you build it yourself.

**Mac**:

```sh
mise use -g github:sverdejot/deck-os   # or download it from the latest release
deckd install                          # copies the apps and runs at login
```

To upgrade: `mise up deck-os && deckd install`. It replaces the included apps and leaves your
configuration and other apps alone. Binaries are signed ad hoc, not notarized: macOS may ask again
for the permissions below after an upgrade.

| Permission | For |
|---|---|
| Accessibility | macro-pad's `keys` and `media` |
| Automation | bringing a Claude Code session's terminal to the front |
| Bluetooth | the deck without a cable; `deckd run -transport usb` does without |

Configuration lives in `~/.config/deck-os`: `deckd.toml`, `macro-pad.toml` and `apps/<id>/`
(see [examples](examples)). `deckd check` validates it; `deckd status`, `deckd shot FILE.png`,
`deckd tap X Y` and `deckd button` inspect and drive a connected deck.

**Bluetooth**: the first Mac to pair keeps the deck; "Forget Bluetooth host" in the deck's System
screen and `deckd forget-deck` start over.

An installed app is trusted code: it runs as you, with no sandbox. The link never defines commands:
the deck only sends back the ids of what you touched.

## Development

```
firmware/          ESP32-S3 shell: panel, touch, button, links (Rust, esp-idf)
crates/deck-ui/    wire, scenes, widgets, launcher, system layer (Rust, no hardware)
crates/deck-sim/   simulator
host/              deckd (Go)
sdk/go/deck/       SDK and the contract between apps and deckd
apps/              macro-pad, agent-deck
scripts/           packaging and screenshots
docs/              protocol, start screen format, web flasher
```

`mise install && mise run setup` installs the pinned tools and `mise run check` runs what CI runs: the
apps, deckd and the simulator end to end, no hardware. `mise run deck:sim` drives a real deck with
sample data, and `mise run snapshots` draws every screen. `host/cmd/linkbench` measures the USB link.

Commits follow [Conventional Commits](https://www.conventionalcommits.org): semantic-release cuts a
version for deckd, the apps and the firmware together when CI passes on `main`. Compatibility is
separate: `api` between apps and deckd, `proto` between deckd and the deck.

## License

[Apache-2.0](LICENSE-APACHE) or [MIT](LICENSE-MIT), at your option. JetBrains Mono is under the
[SIL Open Font License](crates/deck-ui/assets/fonts/OFL.txt). The display init sequence follows Seeed
Studio's [SenseCAP_Indicator_ESP32](https://github.com/Seeed-Solution/SenseCAP_Indicator_ESP32).
