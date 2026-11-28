package main

import (
	"errors"

	"github.com/sverdejot/deck-os/apps/agent-deck/internal/claude"
	"github.com/sverdejot/deck-os/apps/agent-deck/internal/macos"
)

// Source is where the sessions come from.
type Source interface {
	Sessions() []claude.Session
	Context(sessionID string) int
	Summary(claude.Session) claude.Summary
	Subagents(claude.Session) []claude.Subagent
	// Prompt is the menu a session waits on, read from the screen; ok is false if there is none.
	Prompt(claude.Session) (p claude.Prompt, ok bool)
	// Enrich completes a prompt with what the transcript says.
	Enrich(claude.Session, claude.Prompt) claude.Prompt
	Answer(s claude.Session, n int) error
	Focus(claude.Session) error
	Limits() claude.Limits
	Usage() claude.Usage
}

// live reads this Mac's Claude Code.
type live struct{}

func (live) Sessions() []claude.Session              { return claude.Sessions() }
func (live) Context(id string) int                   { return claude.ContextOf(id) }
func (live) Summary(s claude.Session) claude.Summary { return claude.Summarize(s) }
func (live) Limits() claude.Limits                   { return claude.ReadLimits() }
func (live) Usage() claude.Usage                     { return claude.ReadUsage() }
func (live) Focus(s claude.Session) error            { return macos.Focus(s.TmuxPane, s.TTY) }

func (live) Subagents(s claude.Session) []claude.Subagent {
	return claude.Subagents(s.SessionID, s.State, true)
}

func (live) Prompt(s claude.Session) (claude.Prompt, bool) {
	if s.TmuxPane == "" {
		return claude.Prompt{}, false
	}
	screen, err := macos.Screen(s.TmuxPane)
	if err != nil {
		return claude.Prompt{}, false
	}
	return claude.ParseMenu(screen)
}

func (live) Enrich(s claude.Session, p claude.Prompt) claude.Prompt { return claude.Enrich(s, p) }

func (live) Answer(s claude.Session, n int) error {
	if s.TmuxPane == "" {
		return errors.New("not in tmux")
	}
	return macos.Answer(s.TmuxPane, n)
}
