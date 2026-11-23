// Package deck is the Go SDK for deck-os apps.
//
// An app is a process that talks JSON lines with deckd over stdin and stdout (API version 1). It
// describes a scene, a flat list of objects, and gets events back. It never sees the wire between
// deckd and the deck.
package deck

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

// API is the version of the contract between apps and deckd.
const API = 1

// Object is one element of a scene. Screens have no parent; everything else names its screen.
type Object struct {
	ID     string
	Type   string // screens: grid, detail, meters, chart, empty; inside: tile, block, item, option, button, meter
	Parent string
	Props  Props
}

// Props are an object's properties.
type Props map[string]any

// MarshalJSON flattens the properties next to id, type and parent.
func (o Object) MarshalJSON() ([]byte, error) {
	m := make(map[string]any, len(o.Props)+3)
	for k, v := range o.Props {
		m[k] = v
	}
	m["id"], m["type"] = o.ID, o.Type
	if o.Parent != "" {
		m["parent"] = o.Parent
	}
	return json.Marshal(m)
}

// UnmarshalJSON is the inverse of MarshalJSON.
func (o *Object) UnmarshalJSON(b []byte) error {
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	take := func(k string) string {
		s, _ := m[k].(string)
		delete(m, k)
		return s
	}
	*o = Object{ID: take("id"), Type: take("type"), Parent: take("parent")}
	o.Props = m
	if o.ID == "" || o.Type == "" {
		return errors.New("object without id or type")
	}
	return nil
}

// Scene is everything an app shows or can show.
type Scene struct {
	Screen  string   `json:"screen"` // on view
	Home    string   `json:"home"`   // where home_after goes back to
	Objects []Object `json:"objects"`
}

// Add appends an object.
func (s *Scene) Add(id, typ, parent string, p Props) {
	s.Objects = append(s.Objects, Object{ID: id, Type: typ, Parent: parent, Props: p})
}

// FromApp is a message from an app to deckd.
type FromApp struct {
	T      string   `json:"t"` // scene, set, del, screen, toast, badge, pong
	Scene  *Scene   `json:"scene,omitempty"`
	ID     string   `json:"id,omitempty"`
	IDs    []string `json:"ids,omitempty"`
	Props  Props    `json:"props,omitempty"`
	Text   string   `json:"text,omitempty"`
	State  string   `json:"state,omitempty"`
	Screen string   `json:"screen,omitempty"`
}

// ToApp is a message from deckd to an app.
type ToApp struct {
	T         string            `json:"t"` // init, settings, event, appear, disappear, home, ping
	API       int               `json:"api,omitempty"`
	App       string            `json:"app,omitempty"`
	ConfigDir string            `json:"config_dir,omitempty"`
	DataDir   string            `json:"data_dir,omitempty"`
	Simulate  bool              `json:"simulate,omitempty"`
	Settings  map[string]any    `json:"settings,omitempty"`
	Secrets   map[string]string `json:"secrets,omitempty"`
	Kind      string            `json:"kind,omitempty"` // tap, hold, changed, button
	Obj       string            `json:"obj,omitempty"`
	Rev       uint64            `json:"rev,omitempty"`
	// Stale: the scene changed after the user saw it. The object still exists.
	Stale bool `json:"stale,omitempty"`
}

// App is the app's end of the connection.
type App struct {
	Init ToApp

	mu  sync.Mutex
	out io.Writer
	in  *bufio.Scanner
}

// Connect waits for deckd's init message.
func Connect() (*App, error) { return connect(os.Stdin, os.Stdout) }

func connect(r io.Reader, w io.Writer) (*App, error) {
	a := &App{out: w, in: bufio.NewScanner(r)}
	a.in.Buffer(nil, 1<<20)
	m, err := a.next()
	if err != nil {
		return nil, err
	}
	if m.T != "init" || m.API != API {
		return nil, fmt.Errorf("want init with API %d, got %q with API %d", API, m.T, m.API)
	}
	a.Init = m
	return a, nil
}

func (a *App) next() (ToApp, error) {
	for a.in.Scan() {
		var m ToApp
		if err := json.Unmarshal(a.in.Bytes(), &m); err != nil {
			continue
		}
		return m, nil
	}
	if err := a.in.Err(); err != nil {
		return ToApp{}, err
	}
	return ToApp{}, io.EOF
}

// Run calls handle for every message until deckd closes the connection. Pings are answered here.
func (a *App) Run(handle func(ToApp)) error {
	for {
		m, err := a.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if m.T == "ping" {
			a.send(FromApp{T: "pong"})
			continue
		}
		handle(m)
	}
}

func (a *App) send(m FromApp) {
	b, err := json.Marshal(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, "deck:", err)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	_, _ = a.out.Write(append(b, '\n'))
}

// Scene replaces the whole scene; deckd works out what changed.
func (a *App) Scene(s Scene) { a.send(FromApp{T: "scene", Scene: &s}) }

// Set changes properties of an object; a nil value removes one.
func (a *App) Set(id string, p Props) { a.send(FromApp{T: "set", ID: id, Props: p}) }

// Del removes objects and everything under them.
func (a *App) Del(ids ...string) { a.send(FromApp{T: "del", IDs: ids}) }

// Screen changes the screen on view.
func (a *App) Screen(id string) { a.send(FromApp{T: "screen", Screen: id}) }

// Toast shows a brief message over whatever is on the deck.
func (a *App) Toast(text string) { a.send(FromApp{T: "toast", Text: text}) }

// Badge sets the state (idle, busy, wait, ready, error) and text of the app's tile.
func (a *App) Badge(state, text string) { a.send(FromApp{T: "badge", State: state, Text: text}) }
