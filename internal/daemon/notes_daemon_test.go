package daemon_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"rex-tg/internal/daemon"
	"rex-tg/internal/telegram/tgtest"
)

const (
	noteEdge  = "────────────────────────────────────────"
	noteAsk   = "  Heads up · The cleanup deletes old records.\n  1: Learn more   2: Knew this already   0: Dismiss\n"
	noteSaid  = "  Heads up · The cleanup deletes old records.\n\n  - Refunds need them.\n\n  1: Understood   2: Chat in main session   0: Dismiss\n"
	noteAsked = "Heads up</b> · The cleanup deletes old records."
)

func noteScreen(note, input string) string {
	return "✻ Baking… (4s)\n\n" + note + "\n" + noteEdge + "\n❯ " + input + "\n" + noteEdge + "\n  ? for shortcuts\n"
}

func callbackHas(e *env, part string) bool {
	return strings.Contains(strings.Join(e.callbackTexts(), "\n"), part)
}

// A note comes with sound. "Learn more" presses its digit and the same message
// gets the explanation; a reply to it goes to the agent with the whole note.
func TestNoteOfClaudeCode(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.SetScreenMachine("ask", map[string]string{
		"ask": noteScreen(noteAsk, ""), "typed": noteScreen(noteAsk, "1"), "said": noteScreen(noteSaid, ""), "gone": noteScreen("", ""),
	}, map[string]map[string]string{"ask": {"1": "said"}, "said": {"1": "gone"}})
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	for _, c := range e.tg.Calls("sendMessage") {
		if text, _ := c.Params["text"].(string); strings.Contains(text, noteAsked) && c.Params["disable_notification"] == true {
			t.Error("the note came without a sound")
		}
	}
	msg := func() tgtest.Message { m, _ := e.message(note.ID); return m }
	old := buttonData(note, "Learn more")
	e.pressButton(note, old)
	e.waitFor("the explanation in the same message", func() bool {
		return strings.Contains(msg().Text, "• Refunds need them.") && buttonData(msg(), "Understood") != ""
	})
	e.pressButton(note, old) // an old button
	e.waitFor("the refusal", func() bool { return callbackHas(e, "This note has expired.") })
	e.pressButton(msg(), buttonData(msg(), "Chat in main session"))
	e.waitFor("the help", func() bool { return callbackHas(e, "Reply to this message") })
	if k := strings.Join(e.keys(), " "); k != "1" {
		t.Fatalf("keys %q, want one 1", k)
	}
	e.setStatus("idle", "")
	e.tg.PushReply(chatID, thread, ownerID, note.ID, "", "do refunds matter here?")
	e.waitFor("the question with the note", func() bool { return len(e.pastes()) == 1 })
	if got, want := e.pastes()[0], "do refunds matter here?\n\nIn reply to:\n> Heads up · The cleanup deletes old records.\n>\n> • Refunds need them."; got != want {
		t.Errorf("pasted %q, want %q", got, want)
	}
	e.pressButton(msg(), buttonData(msg(), "Understood"))
	e.waitFor("the end", func() bool { return strings.Contains(msg().Text, "✅ Understood") && msg().Markup == nil })
	e.never("the note again", 300*time.Millisecond, func() bool { return e.countText(thread, noteAsked) > 1 })
}

// With text in the input on the Mac, no digit is pressed.
func TestNoteWithADraftOnTheMac(t *testing.T) {
	e, thread := claudeTopic(t)
	e.setScreen(noteScreen(noteAsk, "half a thought"))
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	e.pressButton(note, buttonData(note, "Dismiss"))
	e.waitFor("the refusal", func() bool { return callbackHas(e, "has text in it") })
	if len(e.keys()) != 0 {
		t.Errorf("keys %v", e.keys())
	}
	// The note ends on the Mac: its buttons go.
	e.setScreen(noteScreen("", ""))
	e.waitFor("the end", func() bool {
		m, _ := e.message(note.ID)
		return strings.Contains(m.Text, "✖ Closed") && m.Markup == nil
	})
}

// A digit that the note does not take is removed from the input.
func TestNoteThatDoesNotTakeTheDigit(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.SetScreenMachine("ask", map[string]string{"ask": noteScreen(noteAsk, ""), "typed": noteScreen(noteAsk, "0")},
		map[string]map[string]string{"ask": {"0": "typed"}, "typed": {"backspace": "ask"}})
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	e.pressButton(note, buttonData(note, "Dismiss"))
	e.waitFor("the refusal", func() bool { return callbackHas(e, "did not take the answer") })
	if k := strings.Join(e.keys(), " "); k != "0 backspace" {
		t.Errorf("keys %q", k)
	}
}

// In vim's NORMAL mode the digit goes nowhere, so rex-tg starts INSERT first.
func TestNoteInVimNormalMode(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.SetScreenMachine("normal", map[string]string{"normal": noteScreen(noteAsk, ""), "insert": noteScreen(noteAsk, ""), "gone": noteScreen("", "")},
		map[string]map[string]string{"normal": {"i": "insert"}, "insert": {"0": "gone"}})
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	e.pressButton(note, buttonData(note, "Dismiss"))
	e.waitFor("the end", func() bool { m, _ := e.message(note.ID); return strings.Contains(m.Text, "✅ Dismiss") })
	if k := strings.Join(e.keys(), " "); k != "0 h i 0" {
		t.Errorf("keys %q", k)
	}
}

// A note that does not fit in the pane hides its choices. rex-tg makes the pane
// taller for a moment, so the message has the whole note and its buttons, and a
// button works. Each time, the pane gets its size back.
func TestNoteThatDoesNotFitInThePane(t *testing.T) {
	const cut = "  Heads up · The cleanup deletes old records.\n↓ 9 more\n"
	var mu sync.Mutex
	var e *env
	tall, opened := false, 0
	e, thread := claudeTopicWith(t, func(opt *daemon.Options) {
		opt.TallPane = func(_ context.Context, _, _ string, rows int) (func(), error) {
			mu.Lock()
			defer mu.Unlock()
			tall, opened = true, opened+1
			if rows < 60 {
				t.Errorf("rows = %d", rows)
			}
			e.fake.SetScreenState(strings.TrimPrefix(e.fake.ScreenState(), "low-"))
			return func() {
				mu.Lock()
				defer mu.Unlock()
				tall = false
				e.fake.SetScreenState("low-" + e.fake.ScreenState())
			}, nil
		}
	})
	e.fake.SetScreenMachine("low-ask", map[string]string{
		"low-ask": noteScreen(cut, ""), "ask": noteScreen(noteAsk, ""),
		"low-said": noteScreen(cut, ""), "said": noteScreen(noteSaid, ""),
		"low-gone": noteScreen("", ""), "gone": noteScreen("", ""),
	}, map[string]map[string]string{"ask": {"1": "said"}, "said": {"0": "gone"}})
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	msg := func() tgtest.Message { m, _ := e.message(note.ID); return m }
	if strings.Contains(note.Text, "do not fit") || buttonData(note, "Learn more") == "" {
		t.Fatalf("first message = %+v", note)
	}
	e.never("the pane made tall again for the same note", 300*time.Millisecond, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return opened > 1
	})
	e.pressButton(note, buttonData(note, "Learn more"))
	e.waitFor("the explanation in the same message", func() bool {
		return strings.Contains(msg().Text, "• Refunds need them.") && buttonData(msg(), "Dismiss") != ""
	})
	e.pressButton(msg(), buttonData(msg(), "Dismiss"))
	e.waitFor("the end", func() bool { return strings.Contains(msg().Text, "✅ Dismiss") && msg().Markup == nil })
	if k := strings.Join(e.keys(), " "); k != "1 0" {
		t.Errorf("keys %q", k)
	}
	mu.Lock()
	defer mu.Unlock()
	if tall {
		t.Error("the pane did not get its size back")
	}
}
