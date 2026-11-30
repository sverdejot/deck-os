#!/bin/sh
# package.sh VERSION FILE.tar.gz: deckd, the apps and the example configuration, as a release ships them.
# DECK_SIGN is the signing identity (default: ad hoc). The identifiers are fixed, whatever the identity.
set -eu
cd "$(dirname "$0")/.."
version=$1 out=$2
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

build() { # build PACKAGE FILE IDENTIFIER
	go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$2" "$1"
	codesign --force --sign "${DECK_SIGN:--}" --identifier "$3" "$2"
}

build ./host/cmd/deckd "$dir/deckd" com.deck-os.deckd
for app in macro-pad agent-deck; do
	mkdir -p "$dir/apps/$app"
	build "./apps/$app" "$dir/apps/$app/$app" "com.deck-os.$app"
	cp "apps/$app/icon.png" "$dir/apps/$app/"
	sed "s/^version .*/version     = \"$version\"/" "apps/$app/manifest.toml" >"$dir/apps/$app/manifest.toml"
done
mkdir -p "$dir/examples"
cp examples/*.toml "$dir/examples/"
cp LICENSE-MIT LICENSE-APACHE README.md "$dir/"
mkdir -p "$(dirname "$out")"
tar -czf "$out" -C "$dir" .
