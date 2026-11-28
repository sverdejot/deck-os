package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sverdejot/deck-os/sdk/go/deck"
)

type fake struct {
	scene  deck.Scene
	toasts []string
}

func (f *fake) Scene(s deck.Scene)   { f.scene = s }
func (f *fake) Toast(s string)       { f.toasts = append(f.toasts, s) }
func (f *fake) Badge(string, string) {}

type slow struct{ runs chan Action }

func (s slow) Run(a Action) (string, error) { s.runs <- a; select {} }

func load(t *testing.T, s string) (Config, error) {
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestExampleIsValid(t *testing.T) {
	if _, err := Load("../../examples/macro-pad.toml"); err != nil {
		t.Fatal(err)
	}
}

func TestBadConfigurations(t *testing.T) {
	for _, s := range []string{
		``,
		"[[profile]]\nname=\"a\"\n[[profile.button]]\nlabel=\"x\"\n",
		"[[profile]]\nname=\"a\"\n[[profile.button]]\nlabel=\"x\"\naction={shell=\"a\",open=\"b\"}\n",
		"[[profile]]\nname=\"a\"\n[[profile.button]]\nlabel=\"x\"\naction={keys=\"cmd+nope\"}\n",
		"[[profile]]\nname=\"a\"\n[[profile.button]]\nlabel=\"x\"\naction={webhook={url=\"file:///etc/passwd\"}}\n",
		"[[profile]]\nname=\"a\"\n[[profile.button]]\nlabel=\"x\"\naction={media=\"warp\"}\n",
		"[[profile]]\nname=\"a\"\ntypo=1\n",
	} {
		if _, err := load(t, s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}

const three = `
[[profile]]
name = "base"
[[profile.button]]
label = "b"
action = { shell = "true" }
[[profile]]
name = "ed"
when = { app = "com.ed" }
[[profile.button]]
label = "e"
action = { shell = "true" }
[[profile]]
name = "pin"
pinned = true
[[profile.button]]
label = "p"
action = { shell = "true" }
`

func TestProfiles(t *testing.T) {
	c, err := load(t, three)
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{}
	p := NewPad(f, slow{})
	p.Configure(c, nil)
	on := func(want string) {
		t.Helper()
		if got := f.scene.Objects[1].Props["title"]; got != want {
			t.Errorf("on view: %v, want %s", got, want)
		}
	}
	on("b")
	p.Front("com.ed")
	on("e")
	p.Handle(deck.ToApp{T: "event", Kind: "button"})
	on("p")
	p.Front("com.ed") // same app: the choice stays
	on("p")
	p.Front("com.other")
	on("b")
	if len(f.toasts) != 0 {
		t.Errorf("toasts while hidden: %v", f.toasts)
	}
}

func TestOneRunAtATime(t *testing.T) {
	c, _ := load(t, three)
	f := &fake{}
	r := slow{make(chan Action, 4)}
	p := NewPad(f, r)
	p.Configure(c, nil)
	id := f.scene.Objects[1].ID
	for range 3 {
		p.Handle(deck.ToApp{T: "event", Kind: "tap", Obj: id})
	}
	p.Handle(deck.ToApp{T: "event", Kind: "tap", Obj: "nope"})
	time.Sleep(50 * time.Millisecond)
	if n := len(r.runs); n != 1 {
		t.Errorf("%d runs, want 1", n)
	}
}

func TestShell(t *testing.T) {
	out, err := real{5 * time.Second}.Run(Action{Shell: "echo hi; exit 3"})
	if strings.TrimSpace(out) != "hi" || err == nil || err.Error() != "exit status 3" {
		t.Errorf("%q, %v", out, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	from := time.Now()
	if _, err := command(ctx, "/bin/sh", "-c", "sleep 30 & sleep 30"); err == nil || time.Since(from) > 3*time.Second {
		t.Errorf("timeout: %v after %s", err, time.Since(from))
	}
}

func TestKeys(t *testing.T) {
	m, k, err := parseKeys("cmd + alt+K")
	if err != nil || m != 1<<20|1<<19 || k != 40 {
		t.Errorf("%x %d %v", m, k, err)
	}
}
