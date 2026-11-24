// Package manifest reads the apps' manifests and deckd's own configuration.
package manifest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/sverdejot/deck-os/sdk/go/deck"
)

// Manifest describes an app (manifest.toml).
type Manifest struct {
	API         int       `toml:"api"`
	ID          string    `toml:"id"`
	Name        string    `toml:"name"`
	ShortName   string    `toml:"short_name"`
	Description string    `toml:"description"`
	Version     string    `toml:"version"`
	Accent      string    `toml:"accent"`
	Icon        string    `toml:"icon"`
	Monogram    string    `toml:"monogram"`
	Command     []string  `toml:"command"`
	Lifecycle   string    `toml:"lifecycle"`
	Button      string    `toml:"button"`
	HomeAfter   string    `toml:"home_after"`
	Settings    []Setting `toml:"settings"`

	Dir string `toml:"-"`
}

// Setting is a declared setting of an app.
type Setting struct {
	ID      string   `toml:"id"`
	Type    string   `toml:"type"`
	Name    string   `toml:"name"`
	Default any      `toml:"default"`
	Options []string `toml:"options"` // for choice
}

// Accents are the tokens an app may use.
var Accents = []string{"orange", "yellow", "green", "aqua", "blue", "purple", "terracotta"}

var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// Load reads and checks dir/manifest.toml.
func Load(dir string) (Manifest, error) {
	m := Manifest{Accent: "blue", Lifecycle: "always", Button: "event", Dir: dir}
	md, err := toml.DecodeFile(filepath.Join(dir, "manifest.toml"), &m)
	if err != nil {
		return m, err
	}
	if u := md.Undecoded(); len(u) > 0 {
		return m, fmt.Errorf("unknown field %q", u[0].String())
	}
	return m, m.check()
}

func (m *Manifest) check() error {
	var errs []error
	bad := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }
	oneOf := func(field, v string, ok ...string) {
		if !slices.Contains(ok, v) {
			bad("%s = %q, want one of %v", field, v, ok)
		}
	}
	atMost := func(field, v string, n int) {
		if utf8.RuneCountInString(v) > n {
			bad("%s is longer than %d characters", field, n)
		}
	}
	if m.API != deck.API {
		bad("api = %d, this deckd speaks %d", m.API, deck.API)
	}
	if !idRE.MatchString(m.ID) || m.ID == "sys" {
		bad("bad id %q", m.ID)
	}
	if m.Name == "" {
		bad("no name")
	}
	if len(m.Command) == 0 {
		bad("no command")
	}
	atMost("name", m.Name, 15)
	atMost("short_name", m.ShortName, 9)
	atMost("description", m.Description, 140)
	atMost("version", m.Version, 10)
	atMost("monogram", m.Monogram, 2)
	oneOf("accent", m.Accent, Accents...)
	oneOf("lifecycle", m.Lifecycle, "always", "foreground")
	oneOf("button", m.Button, "event", "next-page", "none")
	if m.HomeAfter != "" {
		if d, err := time.ParseDuration(m.HomeAfter); err != nil || d <= 0 {
			bad("bad home_after %q", m.HomeAfter)
		}
	}
	for _, s := range m.Settings {
		oneOf("type of setting "+s.ID, s.Type, "text", "number", "toggle", "color", "choice", "secret")
	}
	return errors.Join(errs...)
}

// HomeAfterMS is home_after in milliseconds, 0 for never.
func (m *Manifest) HomeAfterMS() int64 {
	d, _ := time.ParseDuration(m.HomeAfter)
	return d.Milliseconds()
}

// Resolve merges the values given for the app's settings with their defaults. Secrets are left out.
func (m *Manifest) Resolve(given map[string]any) (map[string]any, error) {
	out := map[string]any{}
	var errs []error
	known := map[string]bool{}
	for _, s := range m.Settings {
		known[s.ID] = true
		if s.Type == "secret" {
			if _, ok := given[s.ID]; ok {
				errs = append(errs, fmt.Errorf("%s is a secret: use deckd secret set", s.ID))
			}
			continue
		}
		v, ok := given[s.ID]
		if !ok {
			v = s.Default
		}
		if v == nil {
			continue
		}
		if err := s.valid(v); err != nil {
			errs = append(errs, err)
			continue
		}
		out[s.ID] = v
	}
	for k := range given {
		if !known[k] {
			errs = append(errs, fmt.Errorf("unknown setting %q", k))
		}
	}
	return out, errors.Join(errs...)
}

func (s *Setting) valid(v any) error {
	ok := true
	switch s.Type {
	case "text":
		_, ok = v.(string)
	case "toggle":
		_, ok = v.(bool)
	case "number":
		switch v.(type) {
		case int64, float64, int:
		default:
			ok = false
		}
	case "color":
		c, isStr := v.(string)
		ok = isStr && slices.Contains(Accents, c)
	case "choice":
		c, isStr := v.(string)
		ok = isStr && slices.Contains(s.Options, c)
	}
	if !ok {
		return fmt.Errorf("setting %s: %v is not a valid %s", s.ID, v, s.Type)
	}
	return nil
}

// Secrets are the ids of the settings kept in the Keychain.
func (m *Manifest) Secrets() (ids []string) {
	for _, s := range m.Settings {
		if s.Type == "secret" {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// Config is deckd.toml.
type Config struct {
	Order []string             `toml:"order"`
	Apps  map[string]AppConfig `toml:"apps"`
}

// AppConfig is an app's table in deckd.toml.
type AppConfig struct {
	Attention *bool          `toml:"attention"`
	Settings  map[string]any `toml:"settings"`
}

// Attention: whether app may interrupt (the default).
func (c Config) Attention(app string) bool {
	a := c.Apps[app].Attention
	return a == nil || *a
}

// LoadConfig reads deckd.toml; a missing file is an empty configuration.
func LoadConfig(dir string) (Config, error) {
	var c Config
	md, err := toml.DecodeFile(filepath.Join(dir, "deckd.toml"), &c)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if u := md.Undecoded(); len(u) > 0 {
		return c, fmt.Errorf("deckd.toml: unknown field %q", u[0].String())
	}
	return c, nil
}

// LoadAll reads every app under dir/apps, in the configured order (the rest by id). Apps that
// don't load come back as errors.
func LoadAll(dir string, c Config) (apps []Manifest, errs []error) {
	es, err := os.ReadDir(filepath.Join(dir, "apps"))
	if err != nil {
		return nil, []error{err}
	}
	seen := map[string]bool{}
	for _, e := range es {
		p := filepath.Join(dir, "apps", e.Name())
		if _, err := os.Stat(filepath.Join(p, "manifest.toml")); err != nil {
			continue
		}
		m, err := Load(p)
		if err == nil && seen[m.ID] {
			err = fmt.Errorf("id %q is taken", m.ID)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		seen[m.ID] = true
		apps = append(apps, m)
	}
	rank := func(id string) int {
		if i := slices.Index(c.Order, id); i >= 0 {
			return i
		}
		return len(c.Order)
	}
	slices.SortStableFunc(apps, func(a, b Manifest) int { return rank(a.ID) - rank(b.ID) })
	return apps, errs
}
