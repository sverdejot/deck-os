package main

import (
	"strings"
	"testing"
	"time"

	"github.com/sverdejot/deck-os/apps/agent-deck/internal/claude"
	"github.com/sverdejot/deck-os/sdk/go/deck"
)

type fake struct {
	scene  deck.Scene
	toasts []string
	badge  string
}

func (f *fake) Scene(s deck.Scene)      { f.scene = s }
func (f *fake) Toast(s string)          { f.toasts = append(f.toasts, s) }
func (f *fake) Badge(state, txt string) { f.badge = state + " " + txt }

// asker is a sample whose question the test controls.
type asker struct {
	*sample
	question string
	answers  []int
}

func (a *asker) Prompt(s claude.Session) (claude.Prompt, bool) {
	return claude.Prompt{Question: a.question, Options: []claude.Option{{N: 1, Label: "Yes"}, {N: 2, Label: "No"}}}, a.question != ""
}

func (a *asker) Answer(_ claude.Session, n int) error { a.answers = append(a.answers, n); return nil }

func options(f *fake) (ids []string) {
	for _, o := range f.scene.Objects {
		if o.Type == "option" {
			ids = append(ids, o.ID)
		}
	}
	return ids
}

func TestAnswersOnlyTheQuestionOnScreen(t *testing.T) {
	f, src := &fake{}, &asker{sample: newSample(), question: "Delete the cache?"}
	a := NewApp(f, src)
	a.Poll()
	a.Handle(deck.ToApp{T: "event", Kind: "hold", Obj: "cli:2"})
	ids := options(f)
	if len(ids) != 2 {
		t.Fatalf("options: %v", ids)
	}
	// the terminal moves on before the tap arrives
	src.question = "Delete the database?"
	a.Handle(deck.ToApp{T: "event", Kind: "tap", Obj: ids[0]})
	if len(src.answers) != 0 {
		t.Fatal("answered a question that was never on the deck")
	}
	if now := options(f); len(now) != 2 || now[0] == ids[0] {
		t.Errorf("the new question reuses the old one's ids: %v", now)
	}
	// and a tap on the old id is refused even later
	a.Handle(deck.ToApp{T: "event", Kind: "tap", Obj: ids[0]})
	if len(src.answers) != 0 {
		t.Fatal("answered with a stale option")
	}
	a.Handle(deck.ToApp{T: "event", Kind: "tap", Obj: options(f)[1]})
	if len(src.answers) != 1 || src.answers[0] != 2 {
		t.Errorf("answers: %v", src.answers)
	}
}

func TestBadgeAndScreens(t *testing.T) {
	f, src := &fake{}, newSample()
	src.start = time.Now().Add(-time.Minute)
	a := NewApp(f, src)
	a.Poll()
	if f.badge != "wait 1 needs you" {
		t.Error(f.badge)
	}
	for _, want := range []string{"limits", "usage", "sessions"} {
		a.Handle(deck.ToApp{T: "event", Kind: "button"})
		if f.scene.Screen != want {
			t.Errorf("screen %s, want %s", f.scene.Screen, want)
		}
	}
	a.Handle(deck.ToApp{T: "event", Kind: "hold", Obj: "cli:0"})
	if f.scene.Screen != "summary" {
		t.Error("no summary")
	}
	a.Handle(deck.ToApp{T: "home"})
	if f.scene.Screen != "sessions" || strings.Contains(f.scene.Screen, "summary") {
		t.Error("home didn't close the summary")
	}
}
