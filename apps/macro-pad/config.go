package main

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// Config is macro-pad.toml.
type Config struct {
	Profiles []Profile `toml:"profile"`
}

// Profile is a set of buttons that comes on as a unit.
type Profile struct {
	Name    string   `toml:"name"`
	Accent  string   `toml:"accent"`
	Pinned  bool     `toml:"pinned"`
	When    When     `toml:"when"`
	Buttons []Button `toml:"button"`
}

// When says which app brings the profile on.
type When struct {
	App string `toml:"app"` // bundle id
}

// Button is one tile.
type Button struct {
	Label   string `toml:"label"`
	Icon    string `toml:"icon"` // one or two characters
	Accent  string `toml:"accent"`
	Action  Action `toml:"action"`
	Confirm bool   `toml:"confirm"`
	// States of a toggle: each tap runs the current one's action and moves on to the next.
	States []ButtonState `toml:"state"`
}

// ButtonState is one state of a toggle.
type ButtonState struct {
	Label  string `toml:"label"`
	Accent string `toml:"accent"`
	Action Action `toml:"action"`
}

// Action is what a button does; exactly one of its fields is set.
type Action struct {
	Shell   string   `toml:"shell"`
	Open    string   `toml:"open"`
	Keys    string   `toml:"keys"`
	Media   string   `toml:"media"` // a key of mediaKeys
	Webhook *Webhook `toml:"webhook"`
}

// Webhook is an HTTP request.
type Webhook struct {
	URL    string `toml:"url"`
	Method string `toml:"method"`
	Body   string `toml:"body"`
}

func (a Action) String() string {
	switch {
	case a.Shell != "":
		return a.Shell
	case a.Open != "":
		return "open " + a.Open
	case a.Keys != "":
		return a.Keys
	case a.Media != "":
		return a.Media
	case a.Webhook != nil:
		return a.Webhook.method() + " " + a.Webhook.URL
	}
	return ""
}

func (w *Webhook) method() string {
	if w.Method == "" {
		return "POST"
	}
	return strings.ToUpper(w.Method)
}

func (a Action) check() error {
	n := 0
	for _, set := range []bool{a.Shell != "", a.Open != "", a.Keys != "", a.Media != "", a.Webhook != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		return errors.New("an action is exactly one of shell, open, keys, media or webhook")
	}
	if a.Keys != "" {
		if _, _, err := parseKeys(a.Keys); err != nil {
			return err
		}
	}
	if _, ok := mediaKeys[a.Media]; a.Media != "" && !ok {
		return fmt.Errorf("unknown media key %q", a.Media)
	}
	if a.Webhook != nil {
		if u, err := url.Parse(a.Webhook.URL); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("bad webhook URL %q", a.Webhook.URL)
		}
	}
	return nil
}

// maxButtons of a profile: what fits in a scene next to the detail screen.
const maxButtons = 45

// Load reads and checks a configuration.
func Load(path string) (Config, error) {
	var c Config
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return c, err
	}
	if u := md.Undecoded(); len(u) > 0 {
		return c, fmt.Errorf("unknown field %q", u[0].String())
	}
	if len(c.Profiles) == 0 {
		return c, errors.New("no profiles")
	}
	for _, p := range c.Profiles {
		if p.Name == "" {
			return c, errors.New("a profile has no name")
		}
		if len(p.Buttons) > maxButtons {
			return c, fmt.Errorf("profile %s has %d buttons, at most %d", p.Name, len(p.Buttons), maxButtons)
		}
		for _, b := range p.Buttons {
			at := func(err error) error { return fmt.Errorf("%s / %s: %w", p.Name, b.Label, err) }
			if b.Label == "" || utf8.RuneCountInString(b.Icon) > 2 {
				return c, at(errors.New("needs a label, and an icon of at most 2 characters"))
			}
			if len(b.States) == 0 {
				if err := b.Action.check(); err != nil {
					return c, at(err)
				}
			}
			for _, s := range b.States {
				if err := s.Action.check(); err != nil {
					return c, at(err)
				}
			}
		}
	}
	return c, nil
}

// Contextual is the profile for the active app: the one that names it, else the first without
// `when` that isn't pinned, else the first.
func (c Config) Contextual(app string) int {
	if i := slices.IndexFunc(c.Profiles, func(p Profile) bool { return app != "" && p.When.App == app }); i >= 0 {
		return i
	}
	if i := slices.IndexFunc(c.Profiles, func(p Profile) bool { return p.When.App == "" && !p.Pinned }); i >= 0 {
		return i
	}
	return max(0, slices.IndexFunc(c.Profiles, func(p Profile) bool { return p.When.App == "" }))
}

// Reachable are the profiles the side button goes through: the contextual one and the pinned.
func (c Config) Reachable(app string) []int {
	out := []int{c.Contextual(app)}
	for i, p := range c.Profiles {
		if p.Pinned && i != out[0] {
			out = append(out, i)
		}
	}
	return out
}
