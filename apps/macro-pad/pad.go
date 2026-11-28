package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sverdejot/deck-os/sdk/go/deck"
)

const okFor = 3 * time.Second

// Deck is the part of the SDK the pad uses.
type Deck interface {
	Scene(deck.Scene)
	Toast(string)
	Badge(state, text string)
}

// Runner runs an action and returns its output.
type Runner interface {
	Run(a Action) (string, error)
}

// outcome of a button.
type outcome struct {
	busy   bool
	failed bool
	okAt   time.Time
	at     time.Time
	output string
	state  int
}

// Pad is the macro-pad's state; its methods are safe to call from any goroutine.
type Pad struct {
	d   Deck
	r   Runner
	now func() time.Time

	mu      sync.Mutex
	cfg     Config
	cfgErr  string
	app     string // active Mac app
	current int
	manual  bool // the user chose the profile: kept until the active app changes
	visible bool
	detail  string // button whose detail is open
	results map[string]*outcome
}

// NewPad makes a pad with no configuration yet.
func NewPad(d Deck, r Runner) *Pad {
	return &Pad{d: d, r: r, now: time.Now, results: map[string]*outcome{}}
}

// Configure applies a configuration, or shows why there is none.
func (p *Pad) Configure(c Config, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cfgErr = ""
	if err != nil {
		p.cfgErr = err.Error()
		if len(p.cfg.Profiles) > 0 { // keep working with the last good one
			p.d.Toast("macro-pad.toml has an error")
		}
	} else {
		p.cfg, p.manual, p.detail = c, false, ""
		p.current = c.Contextual(p.app)
	}
	p.render()
}

// Front follows the active Mac app.
func (p *Pad) Front(app string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if app == p.app {
		return
	}
	p.app, p.manual = app, false
	p.change(p.cfg.Contextual(app))
}

func (p *Pad) change(to int) {
	if to >= len(p.cfg.Profiles) || to == p.current {
		p.render()
		return
	}
	p.current, p.detail = to, ""
	if p.visible {
		p.d.Toast("Profile: " + p.cfg.Profiles[to].Name)
	}
	p.render()
}

// Handle reacts to deckd.
func (p *Pad) Handle(m deck.ToApp) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch m.T {
	case "appear":
		p.visible = true
	case "disappear":
		p.visible, p.detail = false, ""
		p.render()
	case "home":
		p.detail = ""
		p.render()
	case "event":
		p.event(m)
	}
}

func (p *Pad) event(m deck.ToApp) {
	switch {
	case m.Kind == "button":
		if p.detail != "" {
			p.detail = ""
			p.render()
			return
		}
		if len(p.cfg.Profiles) == 0 {
			return
		}
		rs := p.cfg.Reachable(p.app)
		p.manual = true
		p.change(rs[(slices.Index(rs, p.current)+1)%len(rs)])
	case p.detail != "" && m.Kind == "tap":
		p.detail = "" // the button, or anywhere else
		p.render()
	case m.Kind == "hold":
		if _, ok := p.find(m.Obj); ok {
			p.detail = m.Obj
			p.render()
		}
	case m.Kind == "tap":
		p.press(m.Obj)
	}
}

// id of a button: names what it does, so a tap can never reach a different one after the
// configuration changes.
func id(prof Profile, b Button) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%v\x00%v", prof.Name, b.Label, b.Action, b.States))
	return "b" + hex.EncodeToString(sum[:5])
}

func (p *Pad) find(want string) (Button, bool) {
	if p.current >= len(p.cfg.Profiles) {
		return Button{}, false
	}
	prof := p.cfg.Profiles[p.current]
	for _, b := range prof.Buttons {
		if id(prof, b) == want {
			return b, true
		}
	}
	return Button{}, false
}

func (p *Pad) result(id string) *outcome {
	if p.results[id] == nil {
		p.results[id] = &outcome{}
	}
	return p.results[id]
}

func (p *Pad) press(id string) {
	b, ok := p.find(id)
	if !ok {
		return
	}
	o := p.result(id)
	if o.busy { // one at a time
		return
	}
	label, action := b.Label, b.Action
	if n := len(b.States); n > 0 {
		s := b.States[o.state%n]
		label, action = s.Label, s.Action
	}
	o.busy, o.failed = true, false
	p.render()
	go func() {
		out, err := p.r.Run(action)
		p.mu.Lock()
		defer p.mu.Unlock()
		o.busy, o.at, o.output = false, p.now(), strings.TrimSpace(out)
		if err != nil {
			o.failed = true
			o.output = strings.TrimSpace(err.Error() + "\n" + o.output)
			p.d.Toast(label + ": " + err.Error())
		} else {
			o.okAt = p.now()
			if n := len(b.States); n > 0 {
				o.state = (o.state + 1) % n
			}
			p.d.Toast(label + ": " + firstLine(o.output))
			time.AfterFunc(okFor, p.Refresh)
		}
		p.render()
	}()
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if r := []rune(s); len(r) > 24 {
		s = string(r[:24]) + "…"
	}
	if s == "" {
		return "ok"
	}
	return s
}

// Refresh draws again.
func (p *Pad) Refresh() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.render()
}

// render sends the scene: deckd works out what changed.
func (p *Pad) render() {
	s := deck.Scene{Screen: "grid", Home: "grid"}
	if p.current >= len(p.cfg.Profiles) {
		msg := p.cfgErr
		if msg == "" {
			msg = "Create macro-pad.toml"
		}
		s.Add("grid", "grid", "", deck.Props{"empty": "No buttons", "empty_sub": msg})
		p.d.Badge("idle", "no buttons")
		p.d.Scene(s)
		return
	}
	prof := p.cfg.Profiles[p.current]
	s.Add("grid", "grid", "", deck.Props{"empty": "No buttons in " + prof.Name})
	busy, failed := false, false
	seen := map[string]bool{}
	for _, b := range prof.Buttons {
		bid := id(prof, b)
		if seen[bid] {
			continue
		}
		seen[bid] = true
		o := p.result(bid)
		label, accent, state := b.Label, b.Accent, "idle"
		if n := len(b.States); n > 0 {
			st := b.States[o.state%n]
			label = st.Label
			if st.Accent != "" {
				accent = st.Accent
			}
			if o.state > 0 {
				state = "ready"
			}
		}
		if accent == "" {
			accent = prof.Accent
		}
		icon := b.Icon
		if icon == "" {
			icon = strings.ToUpper(string([]rune(b.Label)[:1]))
		}
		sub := ""
		switch {
		case o.busy:
			state, sub, busy = "busy", "running…", true
		case o.failed:
			state, sub, failed = "error", "failed", true
		case !o.okAt.IsZero() && p.now().Sub(o.okAt) < okFor:
			state, sub = "ready", "done"
		}
		s.Add(bid, "tile", "grid", deck.Props{
			"title": label, "mono": icon, "accent": accent, "state": state, "sub": sub, "confirm": b.Confirm,
		})
	}
	if b, ok := p.find(p.detail); ok && p.detail != "" {
		p.addDetail(&s, b)
	}
	state := "idle"
	if busy {
		state = "busy"
	} else if failed {
		state = "error"
	}
	p.d.Badge(state, prof.Name)
	p.d.Scene(s)
}

func (p *Pad) addDetail(s *deck.Scene, b Button) {
	o := p.result(p.detail)
	label, tone, last := "READY", "accent", "never"
	if !o.at.IsZero() {
		last = o.at.Format("15:04:05")
	}
	switch {
	case o.busy:
		label = "RUNNING"
	case o.failed:
		label, tone = "FAILED", "error"
	}
	action := b.Action
	if n := len(b.States); n > 0 {
		action = b.States[o.state%n].Action
	}
	s.Screen = "detail"
	s.Add("detail", "detail", "", deck.Props{
		"label": label, "tone": tone, "context": "last run: " + last, "heading": b.Label,
	})
	s.Add("d.action", "block", "detail", deck.Props{"label": "ACTION", "text": cut(action.String(), 300), "lines": 4})
	if o.output != "" {
		s.Add("d.output", "block", "detail", deck.Props{"label": "OUTPUT", "text": cut(o.output, 800), "lines": 9})
	}
	s.Add("d.back", "button", "detail", deck.Props{"label": "Back"})
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
