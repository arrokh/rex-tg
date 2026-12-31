package registry

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/store"
)

// session writes a file of Claude Code's own list of processes.
func (e *env) sessionFile(pid int, id, kind, job, parked string, started time.Time) {
	e.t.Helper()
	writeFile(e.t, filepath.Join(e.home, ".claude", "sessions", fmt.Sprintf("%d.json", pid)),
		fmt.Sprintf(`{"pid":%d,"sessionId":%q,"kind":%q,"jobId":%q,"parkedJobId":%q,"startedAt":%d,"cwd":%q}`, pid, id, kind, job, parked, started.UnixMilli(), cwdA), started)
}

// movedEnv has a topic for c1 in block b1, where cux (200) runs claude (201),
// and another project's session in b2. c1 then goes on in the background as
// c2, and its hooks name b2.
func movedEnv(t *testing.T) (e *env, topic, other store.Thread) {
	e = newEnv(t)
	e.reg.opt.ParentPID = func(pid int) (int, error) {
		return map[int]int{201: 200, 200: 199}[pid], nil
	}
	e.rx.setBlock(sess1, "b1", cuxProc(200, cwdA))
	e.rx.setBlock(sess1, "b2", claudeProc(300, "/w/other"))
	e.claudeHook("b1", "SessionStart", "c1", "startup", e.at(1))
	e.claudeHook("b2", "SessionStart", "o1", "startup", e.at(2))
	topic, other = e.link(e.conv(agents.Claude, "c1")), e.link(e.conv(agents.Claude, "o1"))
	e.sessionFile(201, "c1", "interactive", "", "job1", e.at(0))
	e.sessionFile(300, "o1", "interactive", "", "", e.at(0))
	e.sessionFile(900, "c2", "bg", "job1", "", e.at(10))
	return e, topic, other
}

func TestSessionMovedToTheBackgroundKeepsItsTopic(t *testing.T) {
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		t.Run(event, func(t *testing.T) {
			e, topic, other := movedEnv(t)
			source := ""
			if event == "SessionStart" {
				source = "fork"
			}
			ch := e.claudeHook("b2", event, "c2", source, e.at(12))
			c2 := e.conv(agents.Claude, "c2")
			to := find(t, ch, TakeOver)
			if to.ThreadID != topic.ID || to.ConversationID != c2.ID || to.Divider != "" || !to.Start.FromStart || !to.Start.After.Equal(e.at(10)) {
				t.Errorf("take over = %+v", to)
			}
			if has(ch, TopicOffline) {
				t.Errorf("changes = %v", kinds(ch))
			}
			if e.pane("b1").ConversationID != c2.ID || e.pane("b1").PID != 200 {
				t.Errorf("pane = %+v", e.pane("b1"))
			}
			if e.pane("b2").ConversationID != e.conv(agents.Claude, "o1").ID || e.thread(other.ID).CurrentConversationID != e.conv(agents.Claude, "o1").ID {
				t.Error("the other project lost its pane or its topic")
			}
			// The next report changes only the state.
			if ch := e.claudeHook("b2", "UserPromptSubmit", "c2", "", e.at(20)); has(ch, TakeOver) || has(ch, SessionStarted) {
				t.Errorf("second report = %v", kinds(ch))
			}
			// Back in the terminal's own session.
			find(t, e.claudeHook("b1", "UserPromptSubmit", "c1", "", e.at(30)), Resume)
			e.invariants()
		})
	}
}

// An earlier rex-tg gave the session to the pane that the hook named.
func TestMovedSessionLeavesTheWrongPane(t *testing.T) {
	e, topic, _ := movedEnv(t)
	c2, err := e.st.UpsertConversation(e.ctx, store.Conversation{Runtime: agents.Claude, NativeID: "c2", Transcript: e.claudePath("c2"), CWD: cwdA, FirstSeenAt: e.now})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetPaneOccupant(e.ctx, e.pane("b2").ID, c2.ID, 300, "2.1.322", store.SourceHook); err != nil {
		t.Fatal(err)
	}
	to := find(t, e.claudeHook("b2", "Stop", "c2", "", e.at(12)), TakeOver)
	if to.ThreadID != topic.ID || !to.Start.After.Equal(e.at(10)) || e.pane("b1").ConversationID != c2.ID || e.pane("b2").ConversationID != 0 {
		t.Errorf("take over = %+v, b1 = %+v, b2 = %+v", to, e.pane("b1"), e.pane("b2"))
	}
	e.invariants()
}

// Without one certain pane, a background session changes nothing.
func TestBackgroundSessionWithoutAPane(t *testing.T) {
	for name, change := range map[string]func(e *env){
		"no terminal":        func(e *env) { e.sessionFile(201, "c1", "interactive", "", "", e.at(0)) },
		"two terminals":      func(e *env) { e.sessionFile(300, "o1", "interactive", "", "job1", e.at(0)) },
		"terminal is gone":   func(e *env) { e.reg.opt.ParentPID = func(int) (int, error) { return 0, errTest } },
		"pane has a new one": func(e *env) { e.rx.setBlock(sess1, "b1", cuxProc(777, cwdA)) },
	} {
		t.Run(name, func(t *testing.T) {
			e, topic, _ := movedEnv(t)
			change(e)
			if ch := e.claudeHook("b2", "Stop", "c2", "", e.at(12)); len(ch) != 0 {
				t.Errorf("changes = %v", kinds(ch))
			}
			if _, ok, _ := e.st.ConversationByNative(e.ctx, agents.Claude, "c2"); ok {
				t.Error("the session was registered")
			}
			if e.thread(topic.ID).CurrentConversationID != e.conv(agents.Claude, "c1").ID {
				t.Error("the topic changed")
			}
		})
	}
	t.Run("only the hook knows", func(t *testing.T) {
		e := newEnv(t)
		e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
		ch, err := e.reg.Hook(e.ctx, HookReport{Runtime: agents.Claude, Event: "Stop", At: e.at(5), RexSession: sess1, RexBlock: "b1", Background: true,
			Payload: []byte(fmt.Sprintf(`{"session_id":"x","transcript_path":%q}`, e.claudePath("x")))})
		if err != nil || len(ch) != 0 {
			t.Errorf("changes = %v, %v", kinds(ch), err)
		}
	})
}

// A file that a crash left behind does not hide a session in a terminal.
func TestLeftOverBackgroundFile(t *testing.T) {
	e := newEnv(t)
	e.rx.setBlock(sess1, "b1", claudeProc(100, cwdA))
	e.sessionFile(900, "c1", "bg", "job1", "", e.at(-100))
	e.sessionFile(100, "c1", "interactive", "", "", e.at(1))
	find(t, e.claudeHook("b1", "SessionStart", "c1", "resume", e.at(5)), SessionStarted)
}

// A report has the folder of the agent's last command, not of the session.
func TestMovedSessionKeepsItsFolder(t *testing.T) {
	e, _, _ := movedEnv(t)
	report := func(s float64) {
		t.Helper()
		e.hook(agents.Claude, "Stop", "b2", e.at(s), map[string]any{"session_id": "c2", "transcript_path": e.claudePath("c2"), "cwd": cwdA + "/sub"})
		if got := e.conv(agents.Claude, "c2").CWD; got != cwdA {
			t.Fatalf("folder %q", got)
		}
	}
	report(12)
	c := e.conv(agents.Claude, "c2") // as v0.8.16 saved it
	c.CWD = cwdA + "/sub"
	if _, err := e.st.UpsertConversation(e.ctx, c); err != nil {
		t.Fatal(err)
	}
	report(13)
}
