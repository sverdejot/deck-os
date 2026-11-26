package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstallBundle(t *testing.T) {
	from, config := t.TempDir(), t.TempDir()
	put := func(s string, p ...string) {
		t.Helper()
		f := filepath.Join(p...)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put("new", from, "apps", "macro-pad", "macro-pad")
	put("example", from, "examples", "deckd.toml")
	put("example", from, "examples", "macro-pad.toml")
	put("old", config, "apps", "macro-pad", "macro-pad")
	put("mine", config, "apps", "mine", "mine")
	put("mine", config, "macro-pad.toml")
	if err := installBundle(from, config); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]string{
		"apps/macro-pad/macro-pad": "new", "apps/mine/mine": "mine", "macro-pad.toml": "mine", "deckd.toml": "example",
	} {
		if b, _ := os.ReadFile(filepath.Join(config, f)); string(b) != want {
			t.Errorf("%s = %q, want %q", f, b, want)
		}
	}
	if err := installBundle(t.TempDir(), config); err != nil {
		t.Errorf("without a bundle: %v", err)
	}
}
