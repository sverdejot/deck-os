// Package scene keeps the current scene of an app and works out what changed (the host
// is the source of truth).
package scene

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/sverdejot/deck-os/sdk/go/deck"
)

const (
	MaxObjects = 64
	MaxBytes   = 64 << 10
	// what fits in a line next to its other fields
	maxObject = 3900
)

// Line is a verb and its body, for an app's channel.
type Line struct {
	Verb string
	Body any
}

// State is an app's current scene.
type State struct {
	Rev     uint64
	Screen  string
	Home    string
	Objects []deck.Object
	set     bool
}

// Empty: the app has sent no scene yet.
func (s *State) Empty() bool { return !s.set }

func (s *State) Has(id string) bool {
	return slices.ContainsFunc(s.Objects, func(o deck.Object) bool { return o.ID == id })
}

// Reset forgets the scene (the app stopped).
func (s *State) Reset() { *s = State{Rev: s.Rev} }

// Snapshot is the whole scene.
func (s *State) Snapshot() []Line {
	if !s.set {
		return nil
	}
	out := []Line{{"begin", map[string]any{"rev": s.Rev, "screen": s.Screen, "home": s.Home}}}
	for _, o := range s.Objects {
		out = append(out, Line{"obj", o})
	}
	return append(out, Line{"commit", map[string]any{}})
}

// Replace takes a new scene and returns the lines that bring the deck up to date.
func (s *State) Replace(n deck.Scene) ([]Line, error) {
	if err := check(n.Objects); err != nil {
		return nil, err
	}
	if n.Home == "" {
		n.Home = n.Screen
	}
	old := *s
	s.Screen, s.Home, s.Objects, s.set = n.Screen, n.Home, normal(n.Objects), true
	lines, ok := diff(&old, s)
	if ok && len(lines) == 0 {
		return nil, nil
	}
	s.Rev++
	if !ok {
		return s.Snapshot(), nil
	}
	for i := range lines {
		lines[i].Body.(map[string]any)["rev"] = s.Rev
	}
	return lines, nil
}

// Set changes properties of one object.
func (s *State) Set(id string, p deck.Props) ([]Line, error) {
	return s.edit(func(objs []deck.Object) ([]deck.Object, error) {
		for i, o := range objs {
			if o.ID != id {
				continue
			}
			props := deck.Props{}
			for k, v := range o.Props {
				props[k] = v
			}
			for k, v := range p {
				if v == nil {
					delete(props, k)
				} else {
					props[k] = v
				}
			}
			objs[i].Props = props
			return objs, nil
		}
		return nil, fmt.Errorf("no object %q", id)
	})
}

// Del removes objects and what hangs from them.
func (s *State) Del(ids []string) ([]Line, error) {
	return s.edit(func(objs []deck.Object) ([]deck.Object, error) {
		return slices.DeleteFunc(objs, func(o deck.Object) bool {
			return slices.Contains(ids, o.ID) || slices.Contains(ids, o.Parent)
		}), nil
	})
}

// Show changes the screen on view.
func (s *State) Show(id string) ([]Line, error) {
	if !s.Has(id) {
		return nil, fmt.Errorf("no screen %q", id)
	}
	return s.Replace(deck.Scene{Screen: id, Home: s.Home, Objects: s.Objects})
}

func (s *State) edit(f func([]deck.Object) ([]deck.Object, error)) ([]Line, error) {
	objs, err := f(slices.Clone(s.Objects))
	if err != nil {
		return nil, err
	}
	return s.Replace(deck.Scene{Screen: s.Screen, Home: s.Home, Objects: objs})
}

func check(objs []deck.Object) error {
	if len(objs) > MaxObjects {
		return fmt.Errorf("%d objects, at most %d", len(objs), MaxObjects)
	}
	seen := map[string]bool{}
	total := 0
	for _, o := range objs {
		if o.ID == "" || o.Type == "" {
			return errors.New("object without id or type")
		}
		if seen[o.ID] {
			return fmt.Errorf("object %q twice", o.ID)
		}
		seen[o.ID] = true
		b, err := json.Marshal(o)
		if err != nil {
			return err
		}
		if len(b) > maxObject {
			return fmt.Errorf("object %q takes %d bytes, at most %d", o.ID, len(b), maxObject)
		}
		total += len(b)
	}
	for _, o := range objs {
		if o.Parent != "" && !seen[o.Parent] {
			return fmt.Errorf("object %q has no parent %q", o.ID, o.Parent)
		}
	}
	if total > MaxBytes {
		return fmt.Errorf("scene takes %d bytes, at most %d", total, MaxBytes)
	}
	return nil
}

// normal gives every value its JSON type, so scenes compare whether they came from Go or from JSON.
func normal(objs []deck.Object) []deck.Object {
	b, _ := json.Marshal(objs)
	var out []deck.Object
	_ = json.Unmarshal(b, &out)
	return out
}

// diff returns the deltas from a to b; false if only a snapshot will do.
func diff(a, b *State) ([]Line, bool) {
	if !a.set || a.Home != b.Home {
		return nil, false
	}
	was := map[string]deck.Object{}
	for _, o := range a.Objects {
		was[o.ID] = o
	}
	is := map[string]bool{}
	for _, o := range b.Objects {
		is[o.ID] = true
	}
	// under each parent, what stays must keep its order and what is new must come after it
	stays := map[string][]string{}
	for _, o := range a.Objects {
		if is[o.ID] {
			stays[o.Parent] = append(stays[o.Parent], o.ID)
		}
	}
	added := map[string]bool{}
	var adds, sets []Line
	for _, o := range b.Objects {
		old, ok := was[o.ID]
		if !ok {
			added[o.Parent] = true
			adds = append(adds, Line{"add", map[string]any{"obj": o}})
			continue
		}
		next := stays[o.Parent]
		if old.Type != o.Type || old.Parent != o.Parent || added[o.Parent] || len(next) == 0 || next[0] != o.ID {
			return nil, false
		}
		stays[o.Parent] = next[1:]
		if p := changed(old.Props, o.Props); len(p) > 0 {
			sets = append(sets, Line{"set", map[string]any{"id": o.ID, "props": p}})
		}
	}
	var out []Line
	var gone []string
	for _, o := range a.Objects {
		if !is[o.ID] {
			gone = append(gone, o.ID)
		}
	}
	if len(gone) > 0 {
		out = append(out, Line{"del", map[string]any{"ids": gone}})
	}
	out = append(append(out, sets...), adds...)
	if a.Screen != b.Screen {
		out = append(out, Line{"screen", map[string]any{"id": b.Screen}})
	}
	// many small deltas show intermediate states: a snapshot is atomic
	if len(out) > 8 && len(out) > len(b.Objects)/2 {
		return nil, false
	}
	return out, true
}

func changed(a, b deck.Props) deck.Props {
	p := deck.Props{}
	for k, v := range b {
		if w, ok := a[k]; !ok || !reflect.DeepEqual(v, w) {
			p[k] = v
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			p[k] = nil
		}
	}
	return p
}
