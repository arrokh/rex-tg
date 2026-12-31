package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"rex-tg/internal/miniapp"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

// memoryPane is an in-memory rex.Live.
type memoryPane struct {
	front string // the program in front
	typed []string
	err   error
}

func (m *memoryPane) Events() <-chan rex.LiveEvent {
	c := make(chan rex.LiveEvent)
	close(c)
	return c
}
func (m *memoryPane) Resize(context.Context, int, int) error { return nil }
func (m *memoryPane) Release(context.Context) error          { return nil }
func (m *memoryPane) Close()                                 {}
func (m *memoryPane) Process(context.Context) (rex.Process, error) {
	if m.front == "" {
		return rex.Process{}, errors.New("no answer")
	}
	return rex.Process{Foreground: rex.ProcInfo{PID: 1, Name: m.front}}, nil
}
func (m *memoryPane) Write(_ context.Context, data string) error {
	m.typed = append(m.typed, data)
	return m.err
}

func TestTerminalTypesOnlyToTheAgent(t *testing.T) {
	f := newRenameFixture(t, false, false)
	pane := &memoryPane{front: "node"} // the fixture's agent is process 1, "node"
	term := newPaneTerminal(f.d, f.th, f.pane, pane)
	input := func(what, data string, want miniapp.InputResult, typed ...string) {
		t.Helper()
		pane.typed = nil
		if got := term.Input(data); got != want || !slices.Equal(pane.typed, typed) {
			t.Errorf("%s: result %d, typed %q; want %d, %q", what, got, pane.typed, want, typed)
		}
	}
	input("a key", "a", miniapp.InputTyped, "a")
	if f.d.typedInTerminal(f.th.ID, time.Now()) {
		t.Error("a prompt counts as typed before Enter")
	}
	input("Enter", "\r", miniapp.InputTyped, "\r")
	if now := time.Now(); !f.d.typedInTerminal(f.th.ID, now) || f.d.typedInTerminal(f.th.ID, now.Add(terminalPromptTime+time.Second)) {
		t.Error("the prompt after an Enter, and only soon after it, was typed in the Terminal")
	}
	input("Ctrl+Z", "\x1a", miniapp.InputRefused)
	input("Ctrl+Z in a paste", "a\x1ab", miniapp.InputTyped, "ab")

	pane.err = &rex.CallError{Code: "not_found"}
	input("Rex refuses", "a", miniapp.InputRefused, "a")
	pane.err = errors.New("connection lost")
	input("the connection drops", "a", miniapp.InputUnknown, "a") // once: never again
	pane.err = nil

	pane.front = "zsh"
	input("a shell in front", "rm x\r", miniapp.InputRefused)
	if got := term.Lock(); got != lockStopped {
		t.Errorf("lock %q", got)
	}
	pane.front = ""
	input("Rex does not answer", "a", miniapp.InputRefused)
	pane.front = "node"
	f.d.paused.Store(true)
	input("typing is paused", "a", miniapp.InputRefused)
	f.d.paused.Store(false)
	input("and on again", "a", miniapp.InputTyped, "a")
	term.conv++ // as after /clear
	if got := term.Lock(); got != lockSession {
		t.Errorf("lock after a new session %q", got)
	}
	select {
	case <-term.end: // so that the page connects again
	default:
		t.Error("the Terminal of the old session stays open")
	}
	term.conv--
	input("the page is gone", "a", miniapp.InputRefused)
	term = newPaneTerminal(f.d, f.th, f.pane, pane)
	if err := f.d.st.SetThreadStatus(f.d.ctx, f.th.ID, store.ThreadClosed); err != nil {
		t.Fatal(err)
	}
	input("the topic is unlinked", "a", miniapp.InputRefused)
}

// Only Claude Code has notes, and a page of an earlier session answers nothing.
// (The fixture's Rex panics on a read or a key.)
func TestTerminalAnswersOnlyItsOwnNote(t *testing.T) {
	f := newRenameFixture(t, false, false) // a pi topic
	term := newPaneTerminal(f.d, f.th, f.pane, &memoryPane{front: "node"})
	if got := term.AnswerNote("0", "Dismiss"); got != "Not sent: the agent session changed." {
		t.Errorf("a pi topic: %q", got)
	}
}
