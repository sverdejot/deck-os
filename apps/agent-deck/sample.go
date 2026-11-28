package main

import (
	"fmt"
	"sync"
	"time"

	"github.com/sverdejot/deck-os/apps/agent-deck/internal/claude"
)

// sample is a made-up Claude Code for the simulator: nothing here touches the Mac.
type sample struct {
	mu       sync.Mutex
	start    time.Time
	answered time.Time
	opened   string
}

func newSample() *sample { return &sample{start: time.Now()} }

// asking: the third session asks from 20 s on, and again a minute after each answer.
func (s *sample) asking() bool {
	if s.answered.IsZero() {
		return time.Since(s.start) > 20*time.Second
	}
	return time.Since(s.answered) > time.Minute
}

func (s *sample) Sessions() []claude.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	ask := "busy"
	if s.asking() {
		ask = "wait"
	}
	type row struct {
		state, title, place, age string
		agents                   int
	}
	var out []claude.Session
	for i, r := range []row{
		{"busy", "Add Stripe webhooks to the checkout", "storefront", "", 3},
		{"ready", "Move sign-in to OAuth 2.1", "billing-api", "now", 0},
		{ask, "Flaky login test on CI", "mobile-app", "", 1},
		{"idle", "Review open pull requests", "platform", "19 h ago", 0},
		{"idle", "DNS failure on staging", "infra", "11 h ago", 0},
	} {
		if r.state == "wait" {
			r.age = "now"
		}
		out = append(out, claude.Session{
			ID: fmt.Sprintf("cli:%d", i), SessionID: fmt.Sprint(i), State: r.state, Title: r.title,
			Place: r.place, Age: r.age, Agents: r.agents, TmuxPane: "%0",
		})
	}
	return out
}

func (s *sample) Context(id string) int {
	base := map[string]int{"0": 30, "1": 85, "2": 12, "3": -1, "4": 40}[id]
	if id == "0" { // the working session fills up
		base = 30 + int(time.Since(s.start)/(10*time.Second))%50
	}
	return base
}

func (s *sample) Summary(x claude.Session) claude.Summary {
	sum := claude.Summary{
		Meta:   "Started 2 h ago · 14 messages · " + x.Place + " · active now",
		You:    "Checkout hangs after paying with a saved card, can you find out why?",
		Claude: "The webhook waits for an order that is only created after the redirect. I'll create the order first and let the webhook mark it as paid.",
	}
	if x.State == "busy" {
		sum.Tool = "Editing src/checkout/webhooks.ts"
	}
	return sum
}

func (s *sample) Subagents(x claude.Session) []claude.Subagent {
	all := []claude.Subagent{
		{Type: "Explore", Description: "Find slow API calls", Age: "3 min", Now: "Grep: fetch("},
		{Type: "general-purpose", Description: "Profile the checkout page load", Age: "2 min", Now: "Bash: npm run lighthouse"},
		{Type: "Plan", Description: "Review the JS bundle size", Age: "40 s"},
	}
	return all[:min(len(all), x.Agents)]
}

func (s *sample) Prompt(x claude.Session) (claude.Prompt, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x.SessionID != "2" || !s.asking() {
		return claude.Prompt{}, false
	}
	return claude.Prompt{Question: "How should we fix the flaky login test?", Options: []claude.Option{
		{N: 1, Label: "Wait for the network to go idle"},
		{N: 2, Label: "Mock the auth server in tests"},
		{N: 3, Label: "Retry the test up to 3 times"},
	}}, true
}

func (s *sample) Enrich(_ claude.Session, p claude.Prompt) claude.Prompt { return p }

func (s *sample) Answer(claude.Session, int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answered = time.Now()
	return nil
}

func (s *sample) Focus(x claude.Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened = x.ID
	return nil
}

func (s *sample) Limits() claude.Limits {
	return claude.Limits{
		Five: 64, FiveReset: "resets 16:40", FiveElapsed: 90, Week: 52, WeekReset: "resets Fri 22:00", WeekElapsed: 39,
		Projection: "At this pace: 100% at 16:10", Updated: "now",
	}
}

func (s *sample) Usage() claude.Usage {
	u := claude.Usage{Start: 32, N: 36, Total: 1_800_000}
	for k, n := range []string{"storefront", "billing-api", "others"} {
		se := claude.Series{Name: n, Total: int64(1_300_000 / (k + 1))}
		for i := range u.N {
			se.Values = append(se.Values, int64((i*37+(k+1)*11)%90)*1000/int64(k+1))
		}
		u.Series = append(u.Series, se)
	}
	for i, v := range []int64{259, 390, 71, 2585, 2325, 1776, 1800} {
		u.Days = append(u.Days, claude.Day{Label: string("TWTFSSM"[i]), Tokens: v * 1000})
	}
	return u
}
