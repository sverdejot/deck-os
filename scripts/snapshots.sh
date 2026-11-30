#!/bin/sh
# snapshots.sh DIR: goes through the screens with the simulator and sample data, saving one PNG each.
# Needs the simulator built (cargo build --release in crates/deck-sim).
set -eu
cd "$(dirname "$0")/.."
mkdir -p "$1"
out=$(cd "$1" && pwd)
work=$(mktemp -d)
link=127.0.0.1:7170
trap 'kill $deckd $sim 2>/dev/null || true; wait 2>/dev/null || true; rm -rf "$work"' EXIT
sim= deckd=

mkdir -p "$work/config/apps"
for app in macro-pad agent-deck; do
	mkdir -p "$work/config/apps/$app"
	go build -o "$work/config/apps/$app/$app" "./apps/$app"
	cp "apps/$app/manifest.toml" "apps/$app/icon.png" "$work/config/apps/$app/"
done
cp examples/*.toml "$work/config/"
go build -o "$work/deckd" ./host/cmd/deckd

crates/deck-sim/target/release/deck-sim --headless --link $link --control 127.0.0.1:7171 & sim=$!
"$work/deckd" run -sim $link -simulate -config "$work/config" -data "$work/data" & deckd=$!
d() { cmd=$1; shift; "$work/deckd" "$cmd" -data "$work/data" "$@"; }
shot() { sleep 2; d shot "$out/$1.png" >/dev/null; }
home() { d button 1700; sleep 1; }

n=0
until d status 2>/dev/null | grep -q '"text": "control strip"'; do
	n=$((n + 1)); [ $n -lt 30 ] || { echo "deckd did not come up" >&2; exit 1; }
	sleep 1
done
shot launcher
d tap 120 120; shot agent-deck
d tap 120 80 900; shot agent-deck-summary
home
d tap 120 120; sleep 1; d button; shot agent-deck-limits
d button; shot agent-deck-usage
home
d tap 120 360; sleep 8; shot macro-pad
home
d tap 120 120 900; shot app-detail
home
ls "$out"
