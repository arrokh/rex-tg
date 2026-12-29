package daemon_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/telegram/tgtest"
	"rex-tg/internal/turn"
)

// macHoldTopic is a pi topic with the hold of Mac turns on.
func macHoldTopic(t *testing.T, id string) (*env, *piLog, int64) {
	t.Helper()
	return piTopicCfg(t, id, func(e *env) { e.cfg.Display.MacNotice = true })
}

// macHoldTopicSerial keeps the restart/paste window free from concurrent race-test load.
func macHoldTopicSerial(t *testing.T, id string) (*env, *piLog, int64) {
	t.Helper()
	return piTopicCfgSerial(t, id, func(e *env) { e.cfg.Display.MacNotice = true })
}

func TestMacTurnsShowOneNoticeUntilTelegramWrites(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-hold")
	before := len(e.botMessages(thread))

	// Two turns typed on the Mac: one silent notice, edited, and nothing else.
	p.User("fix the login page")
	n := e.waitText(thread, "In use on the Mac")
	if !n.Silent || !strings.Contains(n.Text, "fix the login page") {
		t.Errorf("notice = %+v, want a silent notice with the prompt", n)
	}
	p.ToolCall("c1", "ls")
	p.ToolResult("c1")
	p.Final("fixed the login page")
	e.waitFor("the notice gets its Last answer button", func() bool {
		m, _ := e.message(n.ID)
		return m.Markup != nil
	})
	m, _ := e.message(n.ID)
	if m.Text != n.Text {
		t.Fatalf("Working/Done edited the static notice: %q, initial %q", m.Text, n.Text)
	}
	p.User("now the signup page")
	e.waitFor("the notice shows the second prompt", func() bool {
		m, _ := e.message(n.ID)
		return strings.Contains(m.Text, "now the signup page")
	})
	beforeSecondDone, _ := e.message(n.ID)
	p.Final("fixed the signup page")
	waitHeldTurnSaved(e, n.ID)
	m, _ = e.message(n.ID)
	if m.Text != beforeSecondDone.Text || m.Edits != beforeSecondDone.Edits {
		t.Fatalf("Working/Done edited the static notice: before=%+v after=%+v", beforeSecondDone, m)
	}
	e.never("a post of the Mac turns", 400*time.Millisecond, func() bool {
		return len(e.botMessages(thread)) != before+1 || e.hasText(thread, "You (on Mac)") || e.hasText(thread, "fixed the")
	})

	// "📄 Last answer" posts the newest held answer, once.
	m, _ = e.message(n.ID)
	e.pressButton(m, m.Markup.InlineKeyboard[0][0].CallbackData)
	e.waitText(thread, "fixed the signup page")
	e.pressButton(m, m.Markup.InlineKeyboard[0][0].CallbackData)
	e.never("a second copy", 400*time.Millisecond, func() bool { return e.countText(thread, "fixed the signup page") > 1 })

	// A message from Telegram ends the hold: its turn is shown as usual.
	e.say(thread, "and the reset page?")
	e.waitFor("the paste", func() bool { return len(e.pastes()) == 1 })
	p.User("and the reset page?")
	p.Final("reset page done")
	e.waitText(thread, "reset page done")

	// Back at the Mac: a new notice at the bottom of the topic, without the
	// answer of the old hold behind a button.
	p.User("one more on the mac")
	e.waitFor("a second notice", func() bool { return e.countText(thread, "In use on the Mac") == 2 })
	var n2 tgtest.Message
	for _, m := range e.botMessages(thread) {
		if strings.Contains(m.Text, "In use on the Mac") {
			n2 = m
		}
	}
	if n2.Markup != nil {
		t.Errorf("the new notice offers the old hold's answer: %+v", n2.Markup)
	}
	e.waitFor("the old notice loses its button", func() bool { m, _ := e.message(n.ID); return m.Markup == nil })
}

func TestMacNoticeSkipsObsoleteEditAfterRateLimit(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-obsolete-edit")
	p.User("first prompt")
	note := e.waitText(thread, "In use on the Mac")
	e.waitFor("the board Mac marker", func() bool {
		for _, m := range e.botMessages(0) {
			if strings.Contains(m.Text, "Active agents") && strings.Contains(m.Text, "on the Mac") {
				return true
			}
		}
		return false
	})
	e.tg.FailNext("editMessageText", 1, 429, "Too Many Requests", 3)
	p.Final("answer")
	e.waitFor("the rate-limited Last answer edit", func() bool {
		m, _ := e.message(note.ID)
		return len(macNoticeEdits(e, note.ID)) == 1 && m.Markup == nil
	})

	// The old optional edit is waiting for the sender's rate-limit hold. Newer
	// prompts replace it, and the old text must not be sent on recovery.
	p.User("obsolete prompt")
	e.waitFor("the obsolete prompt saved", func() bool { return hasMacPromptSnapshot(e, "obsolete prompt") })
	p.User("latest prompt")
	e.waitFor("the latest Mac prompt saved", func() bool { return hasMacPromptSnapshot(e, "latest prompt") })
	e.waitFor("the latest prompt sent after recovery", func() bool {
		m, _ := e.message(note.ID)
		return strings.Contains(m.Text, "latest prompt")
	})
	calls := macNoticeEdits(e, note.ID)
	if len(calls) != 2 {
		t.Fatalf("notice edit requests = %d, want the failed old edit and one current edit: %+v", len(calls), calls)
	}
	for _, call := range calls {
		if text, _ := call.Params["text"].(string); strings.Contains(text, "obsolete prompt") {
			t.Fatalf("obsolete prompt was sent after recovery: %q", text)
		}
	}
}

func hasMacPromptSnapshot(e *env, want string) bool {
	st := e.peek()
	keys, err := st.KeysWithPrefix(context.Background(), "turn:")
	if err != nil {
		return false
	}
	for _, key := range keys {
		v, ok, err := st.Get(context.Background(), key)
		if err != nil || !ok {
			continue
		}
		var snap turn.Snapshot
		if json.Unmarshal([]byte(v), &snap) == nil && snap.MacPrompt == want {
			return true
		}
	}
	return false
}

func macNoticeEdits(e *env, messageID int64) []tgtest.Call {
	var out []tgtest.Call
	for _, call := range e.tg.Calls("editMessageText") {
		if id, _ := call.Params["message_id"].(float64); int64(id) == messageID {
			out = append(out, call)
		}
	}
	return out
}

func TestLastCommandPostsHeldMacAnswerOnce(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-last")
	p.User("finish the fix")
	note := e.waitText(thread, "In use on the Mac")
	p.Final("the latest answer")
	e.waitFor("the held answer button", func() bool {
		m, _ := e.message(note.ID)
		return m.Markup != nil
	})

	m, _ := e.message(note.ID)
	e.say(thread, "/last")
	e.waitText(thread, "the latest answer")
	if got := e.countText(thread, "the latest answer"); got != 1 {
		t.Fatalf("last answer count after /last = %d, want 1", got)
	}
	if len(e.pastes()) != 0 {
		t.Fatalf("/last was sent to the agent: %q", e.pastes())
	}

	// The old notice's button cannot post the answer again.
	e.waitText(thread, "come here until you type on the Mac")
	e.pressButton(m, m.Markup.InlineKeyboard[0][0].CallbackData)
	e.never("a duplicate from the button", 400*time.Millisecond, func() bool {
		return e.countText(thread, "the latest answer") > 1
	})
}

// A held answer that cannot be queued is kept, for /last and for the button.
func TestLastCommandKeepsTheAnswerItCannotQueue(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-last-fails")
	p.User("finish the fix")
	note := e.waitText(thread, "In use on the Mac")
	p.Final("the latest answer")
	e.waitFor("the held answer button", func() bool {
		m, _ := e.message(note.ID)
		return m.Markup != nil
	})
	sqliteExec(t, e.cfg.DBPath(), `CREATE TRIGGER fail_answer BEFORE INSERT ON outbox
		WHEN NEW.kind='answer' BEGIN SELECT RAISE(ABORT, 'forced answer failure'); END`)
	e.say(thread, "/last")
	e.waitText(thread, "Could not post the answer now. Send /last again.")
	if m, _ := e.message(note.ID); m.Markup == nil {
		t.Error("the notice lost its button")
	}
	sqliteExec(t, e.cfg.DBPath(), `DROP TRIGGER fail_answer`)
	e.say(thread, "/last")
	e.waitText(thread, "the latest answer")
	e.waitText(thread, "come here until you type on the Mac")
	if got := e.countText(thread, "the latest answer"); got != 1 {
		t.Errorf("the answer was posted %d times, want 1", got)
	}
}

// A file button that fails does not hold back the answer or the focus.
func TestLastCommandPostsTheAnswerWithoutItsFileButton(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-last-file")
	path := filepath.Join(e.home, "report.pdf")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.User("write the report")
	note := e.waitText(thread, "In use on the Mac")
	p.Final("the report is in " + path)
	e.waitFor("the held answer button", func() bool {
		m, _ := e.message(note.ID)
		return m.Markup != nil
	})
	sqliteExec(t, e.cfg.DBPath(), `CREATE TRIGGER fail_files BEFORE INSERT ON outbox
		WHEN NEW.event_key LIKE '%:files' BEGIN SELECT RAISE(ABORT, 'forced file button failure'); END`)
	e.say(thread, "/last")
	e.waitText(thread, "the report is in")
	e.waitText(thread, "come here until you type on the Mac")
}

// /last moves the focus: a held turn that still runs shows its answer. The
// next prompt typed on the Mac takes the focus back, also after a restart, and
// for good: no command is needed.
func TestLastCommandHoldsAgainWhenTheMacIsUsed(t *testing.T) {
	e, p, thread := macHoldTopicSerial(t, "pi-mac-follow")
	p.User("first on the mac")
	e.waitText(thread, "In use on the Mac")
	e.say(thread, "/last")
	e.waitText(thread, "come here until you type on the Mac")
	p.Final("first answer")
	e.waitText(thread, "first answer")

	e.stop()
	e.start()
	notices := func(n int) func() bool {
		return func() bool { return e.countText(thread, "In use on the Mac") == n }
	}
	p.User("second on the mac")
	e.waitFor("the hold is back", notices(2))
	p.Final("second answer")
	p.User("third on the mac")
	p.Final("third answer")
	e.never("a chat of the Mac", 400*time.Millisecond, func() bool {
		return e.hasText(thread, "second answer") || e.hasText(thread, "third answer") || e.hasText(thread, "You (on Mac)")
	})
	e.say(thread, "/last off")
	e.waitText(thread, "Nothing to stop")
}

// A prompt typed on the Mac while the turn of /last still runs joins it. The
// answer that /last promised still comes; the next turn is held.
func TestLastCommandKeepsTheAnswerOfAJoinedTurn(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-joined")
	p.User("a long task on the mac")
	e.waitText(thread, "In use on the Mac")
	e.say(thread, "/last")
	e.waitText(thread, "come here until you type on the Mac")
	time.Sleep(5 * time.Millisecond) // later than /last
	p.User("one more thing")
	p.Final("the answer that was promised")
	e.waitText(thread, "the answer that was promised")
	p.User("the next task")
	p.Final("an answer for the mac")
	e.never("a chat of the Mac", 400*time.Millisecond, func() bool { return e.hasText(thread, "an answer for the mac") })
}

// A prompt from Telegram keeps the focus of /last, and /last off ends it.
func TestLastCommandKeepsTheFocusForTelegram(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-focus")
	e.say(thread, "/last")
	e.waitText(thread, "come here until you type on the Mac")
	e.say(thread, "from the phone")
	e.waitFor("the paste", func() bool { return len(e.pastes()) == 1 })
	p.User("from the phone")
	p.Final("answer for the phone")
	e.waitText(thread, "answer for the phone")
	e.say(thread, "/last off")
	e.waitText(thread, "no longer move here")
}

// Without a hold, /last reads the session's transcript. It sends the answer
// again when the topic has it already, once per command.
func TestLastCommandSendsTheAnswerAgain(t *testing.T) {
	e, p, thread := piTopic(t, "pi-last-empty")
	p.User("a turn already shown in the topic")
	p.Final("the answer already in the topic")
	e.waitText(thread, "the answer already in the topic")
	for want := 2; want <= 3; want++ {
		e.say(thread, "/last")
		e.waitFor("another copy", func() bool { return e.countText(thread, "the answer already in the topic") == want })
	}

	// While the agent works, the answer is the one before, and /last says so.
	p.User("a long job")
	p.ToolCall("c1", "make")
	e.setStatus("working", "")
	e.waitText(thread, "⏳ Working…")
	e.say(thread, "/last")
	e.waitText(thread, "still working; this is its last finished answer")
	e.never("an extra copy", 300*time.Millisecond, func() bool { return e.countText(thread, "the answer already in the topic") != 4 })

	if err := os.Rename(p.Path, p.Path+".moved"); err != nil {
		t.Fatal(err)
	}
	e.say(thread, "/last")
	e.waitText(thread, "Could not read this session's transcript")
	e.say(0, "/last")
	e.waitText(0, "Use this inside a topic")
	if len(e.pastes()) != 0 {
		t.Fatalf("/last was sent to the agent: %q", e.pastes())
	}

	found := false
	for _, cmd := range e.tg.Commands() {
		found = found || cmd.Command == "last"
	}
	if !found {
		t.Fatal("/last is missing from the bot command menu")
	}
}

// A Telegram message whose prompt line does not match the typed text (the
// agent changed it) must not be held: its answer goes to Telegram.
func TestTypedMessageIsNotHeldWhenItsEchoIsMissed(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-miss")
	p.User("on the mac")
	e.waitText(thread, "In use on the Mac")
	p.Final("mac answer")

	e.say(thread, "check the logs")
	e.waitFor("the paste", func() bool { return len(e.pastes()) == 1 })
	p.User("[expanded by the agent] something else entirely")
	p.Final("the logs are fine")
	e.waitText(thread, "the logs are fine")
}

// waitHeldTurnSaved waits until a held turn ended: its static notice has the
// "📄 Last answer" button, and the tracker's state is saved with the lines
// read (a stop before that reads the lines again after the start).
func waitHeldTurnSaved(e *env, notice int64) {
	e.t.Helper()
	e.waitFor("the static notice has its button", func() bool {
		m, _ := e.message(notice)
		return strings.Contains(m.Text, "In use on the Mac") && m.Markup != nil
	})
	e.waitFor("the ended turn saved", func() bool {
		st := e.peek()
		keys, _ := st.KeysWithPrefix(context.Background(), "turn:")
		for _, k := range keys {
			if v, ok, _ := st.Get(context.Background(), k); ok && strings.Contains(v, `"phase":"ended"`) && strings.Contains(v, `"on_mac":true`) {
				return true
			}
		}
		return false
	})
	// The pane's state is saved just after the turn. A stop between the two
	// would leave the pane "working" for the next daemon.
	e.waitFor("the idle pane saved", func() bool {
		pane, ok, err := e.peek().PaneByBlock(context.Background(), "local", rexBlock)
		return err == nil && ok && pane.State == "idle"
	})
}

// A restart during a hold keeps the notice. The Telegram message that ends
// the hold then removes its "📄 Last answer" button, though the new daemon
// never edited the notice.
func TestMacNoticeLosesItsButtonAfterARestart(t *testing.T) {
	e, p, thread := macHoldTopicSerial(t, "pi-mac-restart")
	p.User("fix the login page")
	n := e.waitText(thread, "In use on the Mac")
	p.Final("fixed the login page")
	waitHeldTurnSaved(e, n.ID)
	e.stop()
	e.start()

	e.say(thread, "and the reset page?")
	e.waitFor("the paste", func() bool { return len(e.pastes()) == 1 })
	p.User("and the reset page?")
	p.Final("reset page done")
	e.waitText(thread, "reset page done")
	e.waitFor("the old notice loses its button", func() bool { m, _ := e.message(n.ID); return m.Markup == nil })
}

// Turning MacNotice off and restarting removes the button of a notice from
// before, and with it the held answer.
func TestMacNoticeOffAfterARestartClearsTheHold(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-mac-off")
	p.User("fix the login page")
	n := e.waitText(thread, "In use on the Mac")
	p.Final("fixed the login page")
	waitHeldTurnSaved(e, n.ID)
	old, _ := e.message(n.ID)
	e.stop()
	e.cfg.Display.MacNotice = false
	e.start()

	e.waitFor("the notice loses its button", func() bool { m, _ := e.message(n.ID); return m.Markup == nil })
	e.pressButton(old, old.Markup.InlineKeyboard[0][0].CallbackData) // a tap that was on its way
	e.waitFor("the refusal", func() bool {
		for _, s := range e.callbackTexts() {
			if strings.Contains(s, "no longer in use") {
				return true
			}
		}
		return false
	})
	e.never("the old answer posted", 400*time.Millisecond, func() bool { return e.hasText(thread, "fixed the login page") })
}

// After a restart, /agents still marks an agent in use on the Mac: the
// trackers are restored before the board is drawn.
func TestBoardKeepsMacMarksAfterARestart(t *testing.T) {
	e, p, thread := macHoldTopic(t, "pi-board-restart")
	p.User("fix the login page")
	n := e.waitText(thread, "In use on the Mac")
	p.Final("Fixed it.")
	waitHeldTurnSaved(e, n.ID)
	e.stop()
	e.start()
	e.say(0, "/agents")
	e.waitFor("the board with the Mac mark", func() bool {
		for _, m := range e.botMessages(0) {
			if strings.Contains(m.Text, "Active agents") && strings.Contains(m.Text, "on the Mac") {
				return true
			}
		}
		return false
	})
}
