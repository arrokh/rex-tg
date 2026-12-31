package daemon_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	}, map[string]map[string]string{"ask": {"1": "said"}, "said": {"0": "gone"}})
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
	// The agent got the reply, so the note closes on the Mac too.
	e.waitFor("the end", func() bool { return strings.Contains(msg().Text, "✅ Chat in main session") && msg().Markup == nil })
	if k := strings.Join(e.keys(), " "); k != "1 enter 0" {
		t.Errorf("keys %q", k)
	}
	e.never("the note again", 300*time.Millisecond, func() bool { return e.countText(thread, noteAsked) > 1 })
}

// The explanation after "Learn more" can take a minute, and the note can be off
// the screen meanwhile. It comes to the same message, also when rex-tg closed
// the message first. A dismissed note stays closed.
func TestNoteExplanationThatComesLate(t *testing.T) {
	var skew atomic.Int64
	e, thread := claudeTopicWith(t, func(opt *daemon.Options) {
		opt.Now = func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
	})
	e.fake.SetScreenMachine("ask", map[string]string{
		"ask": noteScreen(noteAsk, ""), "loading": noteScreen("", ""), "said": noteScreen(noteSaid, ""), "gone": noteScreen("", ""),
	}, map[string]map[string]string{"ask": {"1": "loading"}, "said": {"0": "gone"}})
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	msg := func() tgtest.Message { m, _ := e.message(note.ID); return m }
	explained := func() bool {
		return strings.Contains(msg().Text, "• Refunds need them.") && buttonData(msg(), "Understood") != ""
	}
	captures := func() (n int) {
		for _, c := range e.fake.Calls() {
			if slices.Contains(c.Args, "capture") {
				n++
			}
		}
		return n
	}
	e.pressButton(note, buttonData(note, "Learn more"))
	e.waitFor("the tap", func() bool { return strings.Contains(msg().Text, "✅ Learn more") })
	from := captures()
	e.waitFor("more reads than close a note", func() bool { return captures() >= from+6 })
	e.fake.SetScreenState("said")
	e.waitFor("the explanation", explained)

	// It stays away for longer than that: the message closes, and opens again.
	e.fake.SetScreenState("ask")
	e.waitFor("the first choices again", func() bool { return buttonData(msg(), "Learn more") != "" })
	e.pressButton(msg(), buttonData(msg(), "Learn more"))
	e.waitFor("the second tap", func() bool { return strings.Contains(msg().Text, "✅ Learn more") })
	skew.Store(int64(3 * time.Minute))
	closed := func() bool {
		keys, _ := e.peek().KeysWithPrefix(context.Background(), "note:")
		if len(keys) != 1 {
			return false
		}
		v, _, _ := e.peek().Get(context.Background(), keys[0])
		return strings.Contains(v, `"closed":true`)
	}
	e.waitFor("the message to close", closed)
	e.fake.SetScreenState("said")
	e.setStatus("working", "")
	e.waitFor("the late explanation", explained)
	e.pressButton(msg(), buttonData(msg(), "Dismiss"))
	e.waitFor("the end", func() bool { return strings.Contains(msg().Text, "✅ Dismiss") && closed() })
	e.fake.SetScreenState("said")
	e.setStatus("working", "")
	e.never("a dismissed note opens again", 300*time.Millisecond, func() bool { return msg().Markup != nil })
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

// A reply cannot close a cut note while the Terminal page shows the pane. The
// note closes by itself after that, also when rex-tg was restarted meanwhile.
func TestReplyClosesACutNoteLater(t *testing.T) {
	const cut = "  Heads up · The cleanup deletes old records.\n↓ 2 more\n"
	var mu sync.Mutex
	var e *env
	inUse, asked := true, 0
	var opts daemon.Options
	e, thread := claudeTopicWith(t, func(opt *daemon.Options) {
		opt.TallPane = func(context.Context, string, string, int) (func(), error) {
			mu.Lock()
			defer mu.Unlock()
			asked++
			if inUse {
				return nil, daemon.ErrPaneInUse
			}
			e.fake.SetScreenState(strings.TrimPrefix(e.fake.ScreenState(), "low-"))
			return func() { e.fake.SetScreenState("low-" + e.fake.ScreenState()) }, nil
		}
		opts = *opt
	})
	e.fake.SetScreenMachine("low-ask", map[string]string{
		"low-ask": noteScreen(cut, ""), "ask": noteScreen(noteAsk, ""), "low-gone": noteScreen("", ""), "gone": noteScreen("", ""),
	}, map[string]map[string]string{"ask": {"0": "gone"}})
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	msg := func() tgtest.Message { m, _ := e.message(note.ID); return m }
	e.setStatus("idle", "")
	e.tg.PushReply(chatID, thread, ownerID, note.ID, "deletes old records", "which ones?")
	e.waitFor("the question", func() bool { return len(e.pastes()) == 1 })
	if got, want := e.pastes()[0], "which ones?\n\nIn reply to:\n> deletes old records"; got != want {
		t.Errorf("pasted %q, want %q", got, want)
	}
	tries := func() int { mu.Lock(); defer mu.Unlock(); return asked }
	was := tries()
	e.waitFor("more tries than a note that stays cut gets", func() bool { return tries() > was+5 })
	if k := strings.Join(e.keys(), " "); k != "enter" || strings.Contains(msg().Text, "✅") {
		t.Fatalf("keys %q, message %q", k, msg().Text)
	}
	e.stop()
	mu.Lock()
	inUse = false
	mu.Unlock()
	e.startWith(opts)
	e.waitFor("the end", func() bool { return strings.Contains(msg().Text, "✅ Chat in main session") && msg().Markup == nil })
	if k := strings.Join(e.keys(), " "); k != "enter 0" {
		t.Errorf("keys %q", k)
	}
}

// A reply to an old note leaves the note that is open now alone.
func TestReplyToAnOldNote(t *testing.T) {
	e, thread := claudeTopic(t)
	e.setScreen(noteScreen(noteAsk, ""))
	e.setStatus("working", "")
	old := e.waitText(thread, noteAsked)
	e.setScreen(noteScreen(strings.Replace(noteAsk, "The cleanup deletes old records", "The key is missing", 1), ""))
	now := e.waitText(thread, "The key is missing")
	e.setStatus("idle", "")
	e.tg.PushReply(chatID, thread, ownerID, old.ID, "", "why?")
	e.waitFor("the question", func() bool { return len(e.pastes()) == 1 })
	e.never("a key for the new note", 400*time.Millisecond, func() bool { return strings.Join(e.keys(), " ") == "enter 0" })
	if m, _ := e.message(now.ID); buttonData(m, "Dismiss") == "" {
		t.Errorf("the new note lost its buttons: %+v", m)
	}
}

// A dialog hides the note before it closes. The note opens again after it, and
// a draft in the input only delays the end.
func TestReplyClosesANoteThatWasHidden(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.SetScreenMachine("draft", map[string]string{
		"draft": noteScreen(noteAsk, "half a thought"), "hidden": "a dialog without an input\n", "ask": noteScreen(noteAsk, ""), "gone": noteScreen("", ""),
	}, map[string]map[string]string{"ask": {"0": "gone"}})
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	msg := func() tgtest.Message { m, _ := e.message(note.ID); return m }
	e.reply(thread, note.ID)
	e.never("a key next to a draft", 300*time.Millisecond, func() bool { return strings.Join(e.keys(), " ") != "enter" })
	e.fake.SetScreenState("hidden")
	e.waitFor("the end while it is hidden", func() bool { return strings.Contains(msg().Text, "✅ Chat in main session") })
	e.setStatus("working", "")
	e.fake.SetScreenState("ask")
	e.waitFor("the key", func() bool { return strings.Join(e.keys(), " ") == "enter 0" })
	e.waitFor("the end", func() bool { return strings.Contains(msg().Text, "✅ Chat in main session") && msg().Markup == nil })
}

// A note without "Dismiss" is not closed, and the pane does not get taller again
// and again for it.
func TestReplyToANoteWithoutDismiss(t *testing.T) {
	const cut = "  Heads up · The cleanup deletes old records.\n↓ 2 more\n"
	const other = "  Heads up · The cleanup deletes old records.\n  1: Learn more   0: Close\n"
	var e *env
	var opened atomic.Int32
	e, thread := claudeTopicWith(t, func(opt *daemon.Options) {
		opt.TallPane = func(context.Context, string, string, int) (func(), error) {
			opened.Add(1)
			e.fake.SetScreenState("tall")
			return func() { e.fake.SetScreenState("low") }, nil
		}
	})
	e.fake.SetScreenMachine("low", map[string]string{"low": noteScreen(cut, ""), "tall": noteScreen(other, "")}, nil)
	e.setStatus("working", "")
	note := e.waitText(thread, noteAsked)
	was := opened.Load()
	e.reply(thread, note.ID)
	e.waitFor("three tries", func() bool { return opened.Load() == was+3 })
	e.never("a fourth try, or a key", 400*time.Millisecond, func() bool { return opened.Load() > was+3 || strings.Join(e.keys(), " ") != "enter" })
	if m, _ := e.message(note.ID); buttonData(m, "Close") == "" {
		t.Errorf("the note lost its buttons: %+v", m)
	}
}

// reply answers a note and waits until the agent has it.
func (e *env) reply(thread, note int64) {
	e.t.Helper()
	e.setStatus("idle", "")
	e.tg.PushReply(chatID, thread, ownerID, note, "", "why?")
	e.waitFor("the question", func() bool { return len(e.pastes()) == 1 && strings.Contains(strings.Join(e.keys(), " "), "enter") })
}
