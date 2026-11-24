package scene

import (
	"fmt"
	"testing"

	"github.com/sverdejot/deck-os/sdk/go/deck"
)

func grid(titles ...string) deck.Scene {
	s := deck.Scene{Screen: "g"}
	s.Add("g", "grid", "", nil)
	for i, t := range titles {
		s.Add(fmt.Sprint("t", i), "tile", "g", deck.Props{"title": t, "n": i})
	}
	return s
}

func verbs(ls []Line) (out []string) {
	for _, l := range ls {
		out = append(out, l.Verb)
	}
	return out
}

func TestReplace(t *testing.T) {
	var st State
	step := func(s deck.Scene, want ...string) {
		t.Helper()
		ls, err := st.Replace(s)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(verbs(ls)) != fmt.Sprint(want) {
			t.Errorf("got %v, want %v", verbs(ls), want)
		}
	}
	step(grid("a", "b"), "begin", "obj", "obj", "obj", "commit")
	step(grid("a", "b"))
	step(grid("a", "c"), "set")
	step(grid("a", "c", "d"), "add")
	step(grid("a"), "del")
	rev := st.Rev
	// reordered: only a snapshot will do
	s := grid("a", "b")
	step(s, "add")
	s.Objects[1], s.Objects[2] = s.Objects[2], s.Objects[1]
	step(s, "begin", "obj", "obj", "obj", "commit")
	if st.Rev != rev+2 {
		t.Errorf("rev = %d, want %d", st.Rev, rev+2)
	}
}

func TestLimits(t *testing.T) {
	var st State
	many := make([]string, MaxObjects)
	for _, s := range []deck.Scene{
		grid(many...),
		{Objects: []deck.Object{{ID: "a", Type: "tile", Parent: "nope"}}},
		{Objects: []deck.Object{{ID: "a", Type: "grid"}, {ID: "a", Type: "grid"}}},
		{Objects: []deck.Object{{ID: "a", Type: "grid", Props: deck.Props{"x": string(make([]byte, 5000))}}}},
	} {
		if _, err := st.Replace(s); err == nil {
			t.Error("accepted a bad scene")
		}
	}
	if !st.Empty() {
		t.Error("a rejected scene replaced the current one")
	}
}
