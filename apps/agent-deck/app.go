package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sverdejot/deck-os/apps/agent-deck/internal/claude"
	"github.com/sverdejot/deck-os/sdk/go/deck"
)

// maxSessions shown: what fits in a scene next to the other screens.
const maxSessions = 36

const (
	slowEvery   = 20 * time.Second
	answerPause = 1500 * time.Millisecond
)

// Deck is the part of the SDK the app uses.
type Deck interface {
	Scene(deck.Scene)
	Toast(string)
	Badge(state, text string)
}

// App turns Claude Code's state into scenes.
type App struct {
	d   Deck
	src Source

	mu       sync.Mutex
	screen   string // sessions, limits, usage
	open     string // session whose summary is open
	visible  bool
	sessions []claude.Session
	limits   claude.Limits
	usage    claude.Usage
	usageAt  time.Time // Poll's goroutine only
	usageBig bool      // a usage was read
	sum      claude.Summary
	agents   []claude.Subagent
	prompt   claude.Prompt // as offered on the deck
	key      string        // of the menu it was read from
	pause    time.Time     // just answered: no looking until then
}

// NewApp makes an app showing the sessions.
func NewApp(d Deck, src Source) *App {
	return &App{d: d, src: src, screen: "sessions", limits: claude.Limits{Five: -1, Week: -1}}
}

// Poll reads everything again and sends the scene.
func (a *App) Poll() {
	ss := a.src.Sessions()
	var limits claude.Limits
	var usage claude.Usage
	slow := time.Since(a.usageAt) > slowEvery
	if slow { // outside the lock: it can take a while, and events wait for it
		a.usageAt = time.Now()
		limits, usage = a.src.Limits(), a.src.Usage()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessions = ss[:min(len(ss), maxSessions)]
	if slow {
		a.limits, a.usage, a.usageBig = limits, usage, true
	}
	a.refresh()
	a.render()
}

func (a *App) find(id string) (claude.Session, bool) {
	for _, s := range a.sessions {
		if s.ID == id {
			return s, true
		}
	}
	return claude.Session{}, false
}

// refresh reads the open session's summary and the menu it waits on.
func (a *App) refresh() {
	s, ok := a.find(a.open)
	if !ok {
		a.prompt, a.key = claude.Prompt{}, ""
		return
	}
	a.sum, a.agents = a.src.Summary(s), a.src.Subagents(s)
	if time.Now().Before(a.pause) {
		return
	}
	p, ok := a.src.Prompt(s)
	if !ok {
		a.prompt, a.key = claude.Prompt{}, ""
		return
	}
	if k := p.Key(); k != a.key {
		a.key, a.prompt = k, a.src.Enrich(s, p)
	}
}

// optionID names the question it answers, so a late tap can't answer another one: once the
// question changes the object is gone and deckd drops the event.
func (a *App) optionID(n int) string {
	sum := sha256.Sum256([]byte(a.open + "\x00" + a.key))
	return fmt.Sprintf("opt:%s:%d", hex.EncodeToString(sum[:5]), n)
}

// Handle reacts to deckd.
func (a *App) Handle(m deck.ToApp) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch m.T {
	case "appear":
		a.visible = true
	case "disappear":
		a.visible = false
		a.closeSummary()
		a.screen = "sessions"
	case "home":
		a.closeSummary()
		a.screen = "sessions"
	case "event":
		a.event(m)
	default:
		return
	}
	a.render()
}

func (a *App) closeSummary() { a.open, a.prompt, a.key = "", claude.Prompt{}, "" }

func (a *App) event(m deck.ToApp) {
	switch {
	case m.Kind == "button":
		if a.open != "" {
			a.closeSummary()
			return
		}
		a.screen = map[string]string{"sessions": "limits", "limits": "usage", "usage": "sessions"}[a.screen]
	case m.Kind == "hold":
		if _, ok := a.find(m.Obj); ok {
			a.closeSummary()
			a.open = m.Obj
			a.refresh()
		}
	case m.Kind == "tap" && a.open == "":
		a.focus(m.Obj)
	case m.Kind == "tap" && m.Obj == "open":
		a.focus(a.open)
		a.closeSummary()
	case m.Kind == "tap" && m.Obj == "summary": // outside
		a.closeSummary()
	case m.Kind == "tap" && strings.HasPrefix(m.Obj, "opt:"):
		a.answer(m.Obj)
	}
}

func (a *App) focus(id string) {
	s, ok := a.find(id)
	if !ok {
		return
	}
	go func() {
		if err := a.src.Focus(s); err != nil {
			a.d.Toast("Couldn't open the session")
		}
	}()
}

// answer types the option into the session, if the menu it was offered from is still on screen.
func (a *App) answer(obj string) {
	s, ok := a.find(a.open)
	n, err := strconv.Atoi(obj[strings.LastIndex(obj, ":")+1:])
	if !ok || err != nil || obj != a.optionID(n) {
		return
	}
	p, ok := a.src.Prompt(s)
	if !ok || p.Key() != a.key {
		a.d.Toast("The question has changed")
		a.refresh()
		return
	}
	offered := false
	for _, o := range a.prompt.Options {
		offered = offered || o.N == n
	}
	if !offered {
		return
	}
	if err := a.src.Answer(s, n); err != nil {
		a.d.Toast("Couldn't answer")
		return
	}
	a.d.Toast("Answer sent")
	a.pause = time.Now().Add(answerPause)
	a.prompt, a.key = claude.Prompt{}, ""
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func (a *App) render() {
	s := deck.Scene{Screen: a.screen, Home: "sessions"}
	s.Add("sessions", "grid", "", deck.Props{"empty": "No open sessions", "empty_sub": "Start Claude Code in a terminal"})
	wait, busy := 0, 0
	for _, x := range a.sessions {
		switch x.State {
		case "wait":
			wait++
		case "busy":
			busy++
		}
		s.Add(x.ID, "tile", "sessions", deck.Props{
			"title": cut(x.Title, 90), "header": cut(x.Place, 40), "sub": x.Age, "state": x.State,
			"marks": x.Agents, "bar": a.src.Context(x.SessionID),
		})
	}
	a.addLimits(&s)
	a.addUsage(&s)
	if x, ok := a.find(a.open); ok {
		a.addSummary(&s, x)
		s.Screen = "summary"
	} else {
		a.open = ""
	}
	switch {
	case wait == 1:
		a.d.Badge("wait", "1 needs you")
	case wait > 1:
		a.d.Badge("wait", fmt.Sprintf("%d need you", wait))
	case busy > 0:
		a.d.Badge("busy", fmt.Sprintf("%d working", busy))
	case len(a.sessions) > 0:
		a.d.Badge("idle", fmt.Sprintf("%d sessions", len(a.sessions)))
	default:
		a.d.Badge("idle", "no sessions")
	}
	a.d.Scene(s)
}

func (a *App) addSummary(s *deck.Scene, x claude.Session) {
	label := map[string]string{"busy": "Working", "wait": "Needs you", "ready": "Ready"}[x.State]
	tone := "accent"
	if label == "" {
		label, tone = "Idle", "faint"
	}
	if a.prompt.Question != "" && len(a.prompt.Options) > 0 {
		s.Add("summary", "detail", "", deck.Props{
			"label": label, "tone": tone, "context": cut(x.Title, 40), "heading": cut(a.prompt.Question, 300),
		})
		for _, o := range a.prompt.Options[:min(6, len(a.prompt.Options))] {
			s.Add(a.optionID(o.N), "option", "summary", deck.Props{"num": strconv.Itoa(o.N), "label": cut(o.Label, 80)})
		}
	} else {
		s.Add("summary", "detail", "", deck.Props{
			"label": label, "tone": tone, "context": x.Age, "heading": cut(x.Title, 90), "meta": cut(a.sum.Meta, 150),
			"list": "subagents",
		})
		block := func(id, label, text string, lines int) {
			if text != "" {
				s.Add(id, "block", "summary", deck.Props{"label": label, "text": cut(text, 500), "lines": lines})
			}
		}
		block("s.now", "NOW", a.sum.Tool, 2)
		block("s.you", "YOU", a.sum.You, 3)
		block("s.claude", "CLAUDE", a.sum.Claude, 6)
		for i, g := range a.agents[:min(6, len(a.agents))] {
			title := g.Description
			sub := []string{}
			if title == "" {
				title = g.Type
			} else if g.Type != "" {
				sub = append(sub, g.Type)
			}
			if g.Now != "" {
				sub = append(sub, g.Now)
			}
			s.Add(fmt.Sprintf("s.a%d", i), "item", "summary", deck.Props{
				"title": cut(title, 100), "sub": cut(strings.Join(sub, " · "), 120), "right": g.Age,
			})
		}
	}
	s.Add("open", "button", "summary", deck.Props{"label": "Open session"})
}

func (a *App) addLimits(s *deck.Scene) {
	l := a.limits
	if l.Five < 0 {
		s.Add("limits", "empty", "", deck.Props{"title": "No limits data yet", "sub": "It comes from Claude Code's statusline"})
		return
	}
	right := ""
	if l.Updated != "" {
		right = "updated " + l.Updated
	}
	s.Add("limits", "meters", "", deck.Props{
		"title": "Limits", "right": right, "note": l.Projection,
		"warn": strings.Contains(l.Projection, "100% at") || strings.Contains(l.Projection, "reached"),
	})
	meter := func(id, label string, v int, reset string, gone int) {
		s.Add(id, "meter", "limits", deck.Props{
			"label": label, "value": v, "right": reset, "marker": gone,
			"caption": fmt.Sprintf("%d%% of the window gone by", gone),
		})
	}
	meter("l.five", "Session · 5 h", l.Five, l.FiveReset, l.FiveElapsed)
	if l.Week >= 0 {
		meter("l.week", "Week", l.Week, l.WeekReset, l.WeekElapsed)
	}
}

func (a *App) addUsage(s *deck.Scene) {
	u := a.usage
	if !a.usageBig {
		s.Add("usage", "empty", "", deck.Props{"title": "Calculating usage…"})
		return
	}
	sub := "tokens today"
	if len(u.Series) > 0 {
		sub += " · top: " + cut(u.Series[0].Name, 24)
	}
	var series, days []map[string]any
	for _, x := range u.Series {
		vs := make([]int64, len(x.Values))
		for i, v := range x.Values {
			vs[i] = v / 1000
		}
		series = append(series, map[string]any{"name": cut(x.Name, 24), "total": claude.HumanTokens(x.Total), "values": vs})
	}
	for _, d := range u.Days {
		days = append(days, map[string]any{"label": d.Label, "value": d.Tokens / 1000})
	}
	s.Add("usage", "chart", "", deck.Props{
		"title": "Usage today", "total": claude.HumanTokens(u.Total), "sub": sub, "start": u.Start, "n": u.N,
		"series": series, "days_label": "Last 7 days", "days": days, "today": len(u.Days) - 1,
	})
}
