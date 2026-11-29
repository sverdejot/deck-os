package hub

// End to end: real apps, deckd and the simulator (the same UI code as the firmware). What stands in
// for the Mac and for Claude Code is the apps' simulate mode.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sverdejot/deck-os/host/internal/link"
	"github.com/sverdejot/deck-os/host/internal/proc"
)

const root = "../../.."

type rig struct {
	t    *testing.T
	dir  string
	ctl  net.Conn
	r    *bufio.Reader
	hub  *Hub
	lock bool
}

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o755); err != nil {
		t.Fatal(err)
	}
}

const pad = `
[[profile]]
name = "main"
[[profile.button]]
label = "one"
action = { shell = "echo one" }
[[profile.button]]
label = "danger"
confirm = true
action = { shell = "rm" }
[[profile]]
name = "editor"
when = { app = "com.editor" }
[[profile.button]]
label = "save"
action = { keys = "cmd+s" }
`

func start(t *testing.T) *rig {
	t.Helper()
	sim := root + "/crates/deck-sim/target/release/deck-sim"
	if _, err := os.Stat(sim); err != nil {
		t.Skip("no simulator: mise run build")
	}
	dir := t.TempDir()
	for _, a := range []string{"macro-pad", "agent-deck"} {
		d := filepath.Join(dir, "apps", a)
		m, err := os.ReadFile(root + "/apps/" + a + "/manifest.toml")
		if err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(d, "manifest.toml"), string(m))
		ic, _ := os.ReadFile(root + "/apps/" + a + "/icon.png")
		write(t, filepath.Join(d, "icon.png"), string(ic))
		if out, err := exec.Command("go", "build", "-o", filepath.Join(d, a), root+"/apps/"+a).CombinedOutput(); err != nil {
			t.Fatalf("%s: %s", err, out)
		}
	}
	// an app that dies as soon as it starts
	write(t, filepath.Join(dir, "apps", "broken", "manifest.toml"),
		"api=1\nid=\"broken\"\nname=\"broken\"\ncommand=[\"/usr/bin/false\"]\n")
	// and one that never answers
	write(t, filepath.Join(dir, "apps", "stuck", "manifest.toml"),
		"api=1\nid=\"stuck\"\nname=\"stuck\"\ncommand=[\"/bin/sleep\",\"1000\"]\n")
	write(t, filepath.Join(dir, "deckd.toml"), `order = ["agent-deck", "macro-pad"]`)
	write(t, filepath.Join(dir, "macro-pad.toml"), pad)

	lk, ctl := freePort(t), freePort(t)
	c := exec.Command(sim, "--headless", "--link", lk, "--control", ctl)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })

	tm := proc.Default
	tm.BackoffMin, tm.BackoffMax = 50*time.Millisecond, 50*time.Millisecond
	tm.PingEvery, tm.PingTimeout, tm.TermGrace = 200*time.Millisecond, 1500*time.Millisecond, 500*time.Millisecond
	g := &rig{t: t, dir: dir}
	g.hub = New(Options{ConfigDir: dir, DataDir: t.TempDir(), Version: "test", Host: "Mac", Simulate: true, Timing: tm,
		Link: link.Options{TCP: lk}, Locked: func() bool { return false }})
	done, ended := make(chan struct{}), make(chan struct{})
	go func() { g.hub.Run(done); close(ended) }()
	t.Cleanup(func() { close(done); <-ended })

	for range 50 {
		if g.ctl, _ = net.Dial("tcp", ctl); g.ctl != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if g.ctl == nil {
		t.Fatal("no simulator")
	}
	g.r = bufio.NewReader(g.ctl)
	g.until("the launcher shows the apps", func(v view) bool {
		return v.Linked && len(v.View.Tiles) == 4 && v.tile("macro-pad").Sub == "main"
	})
	return g
}

type tile struct{ ID, Title, Sub, State string }

type view struct {
	Linked bool
	App    string
	Bad    int
	View   struct {
		Place, Screen, Toast, Attention string
		Confirm                         bool
		Tiles                           []tile
		Detail                          struct {
			Label, Heading, Context, Button string
			Rows, Blocks                    []string
		}
	}
}

func (v view) tile(id string) tile {
	for _, t := range v.View.Tiles {
		if t.ID == id || t.Title == id {
			return t
		}
	}
	return tile{}
}

func (g *rig) cmd(c map[string]any) []byte {
	g.t.Helper()
	b, _ := json.Marshal(c)
	if _, err := g.ctl.Write(append(b, '\n')); err != nil {
		g.t.Fatal(err)
	}
	out, err := g.r.ReadBytes('\n')
	if err != nil {
		g.t.Fatal(err)
	}
	return out
}

func (g *rig) view() (v view) {
	g.t.Helper()
	if err := json.Unmarshal(g.cmd(map[string]any{"cmd": "state"}), &v); err != nil {
		g.t.Fatal(err)
	}
	return v
}

func (g *rig) until(what string, ok func(view) bool) {
	g.t.Helper()
	g.within(12*time.Second, what, ok)
}

func (g *rig) within(d time.Duration, what string, ok func(view) bool) {
	g.t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if ok(g.view()) {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	g.t.Fatalf("never: %s; on view: %+v", what, g.view())
}

func (g *rig) press(x, y int, d time.Duration) {
	g.cmd(map[string]any{"cmd": "touch", "x": x, "y": y})
	time.Sleep(d)
	g.cmd(map[string]any{"cmd": "lift"})
	time.Sleep(50 * time.Millisecond)
}

func (g *rig) tap(x, y int) { g.press(x, y, 60*time.Millisecond) }

func (g *rig) button(d time.Duration) {
	g.cmd(map[string]any{"cmd": "button", "down": true})
	time.Sleep(d)
	g.cmd(map[string]any{"cmd": "button", "down": false})
}

func (g *rig) log() string {
	b, _ := os.ReadFile(filepath.Join(g.hub.o.DataDir, "log", "macro-pad.log"))
	return string(b)
}

// The four apps make a 2x2 grid, agent-deck first.
func (g *rig) open(app string) {
	g.t.Helper()
	x := map[string]int{"agent-deck": 120, "macro-pad": 360}[app]
	g.tap(x, 120)
	g.until(app+" opens", func(v view) bool { return v.App == app && v.View.Screen != "" })
	time.Sleep(250 * time.Millisecond)
}

func TestMacroPad(t *testing.T) {
	g := start(t)
	g.open("macro-pad")
	g.tap(240, 120)
	g.until("the button runs", func(v view) bool { return v.tile("one").State == "busy" })
	g.until("and says it ended", func(v view) bool { return v.tile("one").State == "ready" && strings.HasPrefix(v.View.Toast, "one:") })
	g.tap(240, 360)
	g.until("a dangerous one asks first", func(v view) bool { return v.View.Confirm })
	g.press(240, 370, 600*time.Millisecond)
	g.until("and runs after the hold", func(v view) bool { return v.tile("danger").State == "busy" })
	g.press(240, 120, 600*time.Millisecond)
	g.until("a hold shows the last run", func(v view) bool {
		return v.View.Screen == "detail" && v.View.Detail.Heading == "one" && strings.Contains(strings.Join(v.View.Detail.Blocks, " "), "echo one")
	})
	g.tap(240, 430)
	g.until("back", func(v view) bool { return v.View.Screen == "grid" })
	write(t, filepath.Join(g.dir, "front-app"), "com.editor\n")
	g.until("the profile follows the Mac app", func(v view) bool { return v.tile("save").ID != "" && v.View.Toast == "Profile: editor" })
	write(t, filepath.Join(g.dir, "macro-pad.toml"), strings.Replace(pad, `"save"`, `"save all"`, 1))
	g.until("the configuration reloads", func(v view) bool { return v.tile("save all").ID != "" })
	g.button(1600 * time.Millisecond)
	g.until("home", func(v view) bool { return v.View.Place == "apps" })
}

func TestAgentDeckQuestion(t *testing.T) {
	g := start(t)
	g.open("macro-pad")
	g.within(35*time.Second, "a session asks while another app is on view", func(v view) bool { return v.View.Attention == "agent-deck needs you" })
	if g.view().App != "macro-pad" {
		t.Fatal("it switched by itself")
	}
	g.tap(240, 420)
	g.until("the notice opens the app", func(v view) bool { return v.App == "agent-deck" && len(v.View.Tiles) == 5 })
	time.Sleep(250 * time.Millisecond)
	g.press(100, 240, 600*time.Millisecond)
	g.until("the question", func(v view) bool { return len(v.View.Detail.Rows) == 3 })
	g.tap(240, 310)
	g.until("it is answered", func(v view) bool { return v.View.Toast == "Answer sent" && len(v.View.Detail.Rows) == 0 })
	g.button(120 * time.Millisecond)
	g.until("back to the sessions", func(v view) bool { return v.View.Screen == "sessions" })
	for _, s := range []string{"limits", "usage", "sessions"} {
		g.button(120 * time.Millisecond)
		g.until(s, func(v view) bool { return v.View.Screen == s })
	}
}

func TestCutCable(t *testing.T) {
	g := start(t)
	g.open("macro-pad")
	g.cmd(map[string]any{"cmd": "cut"})
	g.until("the deck notices", func(v view) bool { return !v.Linked })
	g.tap(240, 120) // must never run
	write(t, filepath.Join(g.dir, "macro-pad.toml"), strings.Replace(pad, `"one"`, `"uno"`, 1))
	time.Sleep(2500 * time.Millisecond)
	g.cmd(map[string]any{"cmd": "mend"})
	from := time.Now()
	g.until("the scene that changed meanwhile", func(v view) bool { return v.Linked && v.tile("uno").ID != "" })
	if d := time.Since(from); d > 4*time.Second { // up to 2 s is deckd's own retry
		t.Errorf("reconnecting took %s", d)
	}
	time.Sleep(1500 * time.Millisecond)
	if v := g.view(); v.tile("uno").State != "idle" || v.App != "macro-pad" {
		t.Errorf("a tap made offline ran, or the app was lost: %+v", v)
	}
}

func TestDamagedLines(t *testing.T) {
	g := start(t)
	g.open("macro-pad")
	g.cmd(map[string]any{"cmd": "corrupt", "lines": 2})
	g.tap(240, 120)
	g.until("it recovers", func(v view) bool { return v.Bad >= 1 && v.tile("one").State == "ready" })
}

func TestFailingApps(t *testing.T) {
	g := start(t)
	g.until("crashing is given up on", func(v view) bool { return v.tile("broken").State == "error" })
	g.until("hanging too", func(v view) bool { return v.tile("stuck").State == "error" })
	if s := g.view().tile("macro-pad").State; s != "idle" {
		t.Errorf("macro-pad is %s", s)
	}
	out, _ := exec.Command("pgrep", "-f", "/bin/sleep 1000").Output()
	if len(strings.Fields(string(out))) > 0 {
		t.Errorf("a hung process is still there: %s", out)
	}
}

func TestSecretsStayOffTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "seen")
	write(t, filepath.Join(dir, "apps", "s", "run.sh"),
		fmt.Sprintf("#!/bin/sh\nread line\necho \"$line\" > %s.in\n(env; echo \"$@\") > %s\ncat >/dev/null\n", out, out))
	write(t, filepath.Join(dir, "apps", "s", "manifest.toml"),
		"api=1\nid=\"s\"\nname=\"s\"\ncommand=[\"./run.sh\"]\n[[settings]]\nid=\"token\"\ntype=\"secret\"\nname=\"T\"\n")
	h := New(Options{ConfigDir: dir, DataDir: t.TempDir(), Link: link.Options{TCP: "127.0.0.1:1"},
		Locked: func() bool { return false },
		Secret: func(app, field string) (string, error) { return "hunter2-" + app + field, nil }})
	done, ended := make(chan struct{}), make(chan struct{})
	go func() { h.Run(done); close(ended) }()
	defer func() { close(done); <-ended }()
	for range 100 {
		if b, err := os.ReadFile(out); err == nil && len(b) > 0 {
			if strings.Contains(string(b), "hunter2") {
				t.Error("the secret is in the environment or the arguments")
			}
			in, _ := os.ReadFile(out + ".in")
			if !strings.Contains(string(in), "hunter2-stoken") {
				t.Errorf("the app didn't get it: %s", in)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the app never ran")
}
