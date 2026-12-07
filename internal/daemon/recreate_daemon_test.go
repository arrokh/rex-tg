package daemon_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/store"
)

func TestRecreateCodexRefusesUnmanagedExternalConversationBeforeInput(t *testing.T) {
	e := newEnv(t)
	e.seedOwner()
	e.setProcess("codex", "codex", 6161)
	path := filepath.Join(e.home, ".codex", "sessions", "2026", "11", "11", "rollout-cdx-old.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":"cdx-old","cwd":%q,"originator":"codex-tui","source":"cli"}}`+"\n", now(), paneCWD)
	if err := os.WriteFile(path, []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	// This conversation came from the default ~/.codex profile, not a managed-direct launch.
	e.start()
	e.spool("codex", "SessionStart", map[string]any{
		"hook_event_name": "SessionStart", "source": "startup", "session_id": "cdx-old", "transcript_path": path, "cwd": paneCWD,
	})
	thread := e.openTopic()
	e.say(thread, "/recreate")
	e.waitText(thread, "pinned CODEX_HOME. Nothing was sent.")
	if len(e.keys()) != 0 || len(e.pastes()) != 0 || e.rexCommand("window", "new") != nil {
		t.Fatalf("unmanaged Codex recreate sent input or launched: keys=%q pastes=%q new=%q", e.keys(), e.pastes(), e.rexCommand("window", "new"))
	}
}

func TestRecreatePiResumesExactConversationInSameTopic(t *testing.T) {
	e, p, topic := piTopic(t, "pi-recreate-exact")
	addSyntheticPiKeepOpenProvenance(t, e, p)
	beforeCreates := len(e.tg.Calls("createForumTopic"))
	conv, found, err := e.peek().ConversationByNative(context.Background(), agents.Pi, p.ID)
	if err != nil || !found {
		t.Fatalf("load original conversation: found=%v err=%v", found, err)
	}
	pane, found, err := e.peek().PaneByConversation(context.Background(), conv.ID)
	if err != nil || !found {
		t.Fatalf("load original pane: found=%v err=%v", found, err)
	}

	// Pi is idle at its known, empty prompt. A screen that cannot prove this
	// exact state is rejected before Ctrl+D is sent.
	e.setScreen("working complete\n> ")
	e.say(topic, "/recreate")
	e.waitFor("the one graceful Pi exit key", func() bool {
		for _, key := range e.keys() {
			if key == "ctrl+d" {
				return true
			}
		}
		return false
	})
	if got := e.keys(); strings.Join(got, ",") != "ctrl+d" {
		t.Fatalf("keys = %v, want one ctrl+d", got)
	}
	e.say(topic, "/recreate")
	e.waitText(topic, "needs an idle topic")
	if got := e.keys(); strings.Join(got, ",") != "ctrl+d" {
		t.Fatalf("duplicate request pressed more keys: %v", got)
	}

	// Once Ctrl+D has been issued, Rex reports that the exact old process
	// exited but leaves its pane open. The operation may then create one
	// structured tab in the same Rex session.
	e.setExitedProcessAt(rexSess, rexBlock, "zsh", "-zsh", 777)
	e.fake.On([]string{"window", "new"}, `{"window_id":"W2","block_ids":["B2"]}`, 0)
	e.waitFor("the exact-session resume tab", func() bool { return e.rexCommand("window", "new") != nil })
	want := []string{"window", "new", "--session=" + rexSess, "--cwd=" + conv.CWD,
		"--interactive", "--focus=false", "--json", "--keep-open", "recreate · pi", "--", "pi", "--session", conv.Transcript}
	if got := e.rexCommand("window", "new"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rex window new = %q, want %q", got, want)
	}

	// The new pane reports the same Pi native ID and exact transcript path
	// from its hook, with a different PID. A different ID must never attach.
	e.setRexWithBlocks(rexSess, []string{rexBlock, "B2"})
	e.setProcessAt(rexSess, "B2", "node", "pi", 6161)
	e.spoolFrom(rexSess, "B2", "pi", "session_start", map[string]any{
		"hook_event_name": "session_start", "reason": "resume", "session_file": conv.Transcript,
		"cwd": conv.CWD, "session_id": conv.NativeID,
	})
	e.waitFor("the exact resumed Pi session to reclaim its original topic", func() bool {
		th, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
		if err != nil || !ok || th.Status != store.ThreadLive || th.CurrentConversationID != conv.ID {
			return false
		}
		newPane, ok, err := e.peek().PaneByBlock(context.Background(), "local", "B2")
		return err == nil && ok && newPane.ConversationID == conv.ID && newPane.PID == 6161 && newPane.PID != pane.PID
	})
	if got := len(e.tg.Calls("createForumTopic")); got != beforeCreates {
		t.Fatalf("recreation made %d Telegram topics; count changed from %d", got-beforeCreates, beforeCreates)
	}
	if got := len(e.tg.Calls("closeForumTopic")); got != 0 {
		t.Fatalf("expected graceful exit closed %d Telegram topics", got)
	}
	if got := e.countText(topic, "ready"); got != 1 {
		t.Fatalf("old topic history has %d copies of the existing answer, want one", got)
	}
	if filepath.Clean(conv.Transcript) != filepath.Clean(p.Path) {
		t.Fatalf("conversation transcript changed: %q != %q", conv.Transcript, p.Path)
	}
	e.waitText(topic, "Pi resumed the same session")
	e.spoolFrom(rexSess, "B2", "pi", "agent_end", map[string]any{
		"session_file": conv.Transcript, "cwd": conv.CWD, "session_id": conv.NativeID,
	})
	e.waitFor("the replacement Pi to be idle", func() bool {
		p, found, err := e.peek().PaneByConversation(context.Background(), conv.ID)
		return err == nil && found && p.Block == "B2" && p.State == "idle"
	})
	e.say(topic, "/recreate")
	e.waitFor("a second graceful Pi exit using the persisted replacement launch proof", func() bool {
		return strings.Join(e.keys(), ",") == "ctrl+d,ctrl+d"
	})
}

func TestRecreateRecoveryKeepsExpectedOfflineTopic(t *testing.T) {
	for _, phase := range []string{"exit_observed", "launch_issued"} {
		t.Run(phase, func(t *testing.T) {
			e, _, topic := piTopic(t, "pi-recreate-recovery-"+phase)
			th, found, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
			if err != nil || !found {
				t.Fatalf("load original topic: found=%v err=%v", found, err)
			}
			conv, found, err := e.peek().ConversationByNative(context.Background(), agents.Pi, "pi-recreate-recovery-"+phase)
			if err != nil || !found {
				t.Fatalf("load original conversation: found=%v err=%v", found, err)
			}
			pane, found, err := e.peek().PaneByConversation(context.Background(), conv.ID)
			if err != nil || !found {
				t.Fatalf("load original pane: found=%v err=%v", found, err)
			}
			e.stop()
			e.setExitedProcessAt(rexSess, rexBlock, "zsh", "-zsh", 777)
			e.withStore(func(st *store.Store) {
				ctx := context.Background()
				if err := st.SetThreadStatus(ctx, th.ID, store.ThreadOffline); err != nil {
					t.Fatal(err)
				}
				if err := st.SetPaneOccupant(ctx, pane.ID, 0, 0, "", ""); err != nil {
					t.Fatal(err)
				}
				record, err := json.Marshal(map[string]any{
					"version": 1, "phase": phase, "thread_id": th.ID, "chat_id": chatID,
					"message_thread_id": th.MessageThreadID, "conversation_id": conv.ID, "pane_id": pane.ID,
					"host": pane.Host, "session": pane.Session, "block": pane.Block, "pid": pane.PID,
					"process_name": pane.ProcessName, "runtime": agents.Pi, "native_id": conv.NativeID,
					"transcript": conv.Transcript, "cwd": conv.CWD, "launcher_fingerprint": "test-fingerprint",
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := st.Set(ctx, fmt.Sprintf("recreate_operation:%d", th.ID), string(record)); err != nil {
					t.Fatal(err)
				}
			})

			if phase == "launch_issued" {
				e.setRexWithBlocks(rexSess, []string{rexBlock, "unexpected"})
				e.setProcessAt(rexSess, "unexpected", "node", "pi", 6162)
				spoolExactPiRecreateHook(e, "unexpected", conv)
			}
			closes := len(e.tg.Calls("closeForumTopic"))
			e.start()
			e.never("startup closing the topic for a durable exact recreate", time.Second, func() bool {
				return len(e.tg.Calls("closeForumTopic")) > closes
			})
			if phase == "launch_issued" {
				e.waitFor("startup processing the hook without knowing the replacement block", func() bool {
					_, found, err := e.peek().PaneByBlock(context.Background(), "local", "unexpected")
					return err == nil && found
				})
				if len(e.keys()) != 0 || e.countRex("window", "new") != 0 {
					t.Fatal("recovery replayed exit input or window creation")
				}
			}

			got, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
			if err != nil || !ok || got.Status != store.ThreadOffline {
				t.Fatalf("recreate topic after restart = %+v ok=%v err=%v", got, ok, err)
			}
			if _, ok, err := e.peek().Get(context.Background(), fmt.Sprintf("recreate_operation:%d", th.ID)); err != nil || !ok {
				t.Fatalf("durable operation was not retained: ok=%v err=%v", ok, err)
			}
		})
	}
}

func TestExpiredRecreateExitSentRecoveryChecksOldProcessAndKeepsFence(t *testing.T) {
	for _, tc := range []struct {
		name       string
		confirmed  bool
		oldProcess bool
	}{
		{name: "confirmed exit", confirmed: true},
		{name: "uncertain exit"},
		{name: "old process still foreground", oldProcess: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, p, topic := piTopic(t, "pi-expired-recreate-"+strings.ReplaceAll(tc.name, " ", "-"))
			th, found, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
			if err != nil || !found {
				t.Fatalf("load original topic: found=%v err=%v", found, err)
			}
			conv, found, err := e.peek().ConversationByNative(context.Background(), agents.Pi, p.ID)
			if err != nil || !found {
				t.Fatalf("load original conversation: found=%v err=%v", found, err)
			}
			pane, found, err := e.peek().PaneByConversation(context.Background(), conv.ID)
			if err != nil || !found {
				t.Fatalf("load original pane: found=%v err=%v", found, err)
			}
			e.stop()
			if tc.confirmed {
				e.setExitedProcessAt(rexSess, rexBlock, "zsh", "-zsh", 777)
			} else if tc.oldProcess {
				e.setProcessAt(rexSess, rexBlock, pane.ProcessName, pane.ProcessName, pane.PID)
			} else {
				e.setProcessAt(rexSess, rexBlock, "zsh", "-zsh", 777)
			}
			e.setRexWithBlocks(rexSess, []string{rexBlock, "B2"})
			e.setProcessAt(rexSess, "B2", "node", "pi", 6162)
			e.withStore(func(st *store.Store) {
				ctx := context.Background()
				if err := st.SetThreadStatus(ctx, th.ID, store.ThreadOffline); err != nil {
					t.Fatal(err)
				}
				if err := st.SetPaneOccupant(ctx, pane.ID, 0, 0, "", ""); err != nil {
					t.Fatal(err)
				}
				record, err := json.Marshal(map[string]any{
					"version": 1, "phase": "exit_sent", "thread_id": th.ID, "chat_id": chatID,
					"message_thread_id": th.MessageThreadID, "conversation_id": conv.ID, "pane_id": pane.ID,
					"host": pane.Host, "session": pane.Session, "block": pane.Block, "pid": pane.PID,
					"process_name": pane.ProcessName, "runtime": agents.Pi, "native_id": conv.NativeID,
					"transcript": conv.Transcript, "cwd": conv.CWD, "launcher_fingerprint": "test-fingerprint",
					"expires_at": time.Now().Add(-time.Hour),
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := st.Set(ctx, fmt.Sprintf("recreate_operation:%d", th.ID), string(record)); err != nil {
					t.Fatal(err)
				}
			})

			key := fmt.Sprintf("recreate_operation:%d", th.ID)
			beforeGets := len(e.tg.Calls("getMe"))
			e.start()
			e.waitFor("first expired exit intent recovery", func() bool {
				return len(e.tg.Calls("getMe")) > beforeGets
			})
			text, ok, err := e.peek().Get(context.Background(), key)
			if tc.oldProcess {
				if err != nil || ok {
					t.Fatalf("proven old foreground process retained its operation: ok=%v err=%v", ok, err)
				}
				if len(e.keys()) != 0 || e.countRex("window", "new") != 0 {
					t.Fatalf("old-process recovery replayed input or created a tab: keys=%v new-tabs=%d", e.keys(), e.countRex("window", "new"))
				}
				return
			}
			if err != nil || !ok {
				t.Fatalf("recovered operation: ok=%v err=%v", ok, err)
			}
			var op struct {
				Phase     string    `json:"phase"`
				ExpiresAt time.Time `json:"expires_at"`
			}
			if err := json.Unmarshal([]byte(text), &op); err != nil {
				t.Fatal(err)
			}
			wantPhase := "exit_sent"
			if tc.confirmed {
				wantPhase = "exit_observed"
			}
			if op.Phase != wantPhase || !op.ExpiresAt.IsZero() {
				t.Fatalf("first recovery operation = phase %q expires %v; want phase %q with no expiry", op.Phase, op.ExpiresAt, wantPhase)
			}

			// A later startup must keep an already-zero-expiry uncertain intent fenced.
			e.stop()
			beforeGets = len(e.tg.Calls("getMe"))
			e.start()
			e.waitFor("second recovery of the zero-expiry operation", func() bool {
				return len(e.tg.Calls("getMe")) > beforeGets
			})
			text, ok, err = e.peek().Get(context.Background(), key)
			if err != nil || !ok {
				t.Fatalf("second recovery dropped operation: ok=%v err=%v", ok, err)
			}
			if err := json.Unmarshal([]byte(text), &op); err != nil {
				t.Fatal(err)
			}
			if op.Phase != wantPhase || !op.ExpiresAt.IsZero() {
				t.Fatalf("second recovery operation = phase %q expires %v; want phase %q with no expiry", op.Phase, op.ExpiresAt, wantPhase)
			}

			spoolExactPiRecreateHook(e, "B2", conv)
			e.never("expired recovery permissively adopted an unconfirmed resume", 500*time.Millisecond, func() bool {
				got, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
				return err == nil && ok && got.Status == store.ThreadLive
			})
			got, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
			if err != nil || !ok || got.Status != store.ThreadOffline {
				t.Fatalf("topic after exact hook on an unconfirmed replacement = %+v ok=%v err=%v", got, ok, err)
			}
			if len(e.keys()) != 0 || e.countRex("window", "new") != 0 {
				t.Fatalf("recovery replayed input or created a tab: keys=%v new-tabs=%d", e.keys(), e.countRex("window", "new"))
			}
		})
	}
}

func TestRecreateRecoveryWriteFailureStopsStartupWithoutReplay(t *testing.T) {
	e, _, topic := piTopic(t, "pi-recreate-recovery-write-failure")
	th, found, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !found {
		t.Fatalf("load original topic: found=%v err=%v", found, err)
	}
	conv, found, err := e.peek().ConversationByNative(context.Background(), agents.Pi, "pi-recreate-recovery-write-failure")
	if err != nil || !found {
		t.Fatalf("load original conversation: found=%v err=%v", found, err)
	}
	pane, found, err := e.peek().PaneByConversation(context.Background(), conv.ID)
	if err != nil || !found {
		t.Fatalf("load original pane: found=%v err=%v", found, err)
	}
	e.stop()
	e.setExitedProcessAt(rexSess, rexBlock, "zsh", "-zsh", 777)
	e.withStore(func(st *store.Store) {
		ctx := context.Background()
		if err := st.SetThreadStatus(ctx, th.ID, store.ThreadOffline); err != nil {
			t.Fatal(err)
		}
		if err := st.SetPaneOccupant(ctx, pane.ID, 0, 0, "", ""); err != nil {
			t.Fatal(err)
		}
		record, err := json.Marshal(map[string]any{
			"version": 1, "phase": "exit_sent", "thread_id": th.ID, "chat_id": chatID,
			"message_thread_id": th.MessageThreadID, "conversation_id": conv.ID, "pane_id": pane.ID,
			"host": pane.Host, "session": pane.Session, "block": pane.Block, "pid": pane.PID,
			"process_name": pane.ProcessName, "runtime": agents.Pi, "native_id": conv.NativeID,
			"transcript": conv.Transcript, "cwd": conv.CWD, "launcher_fingerprint": "test-fingerprint",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Set(ctx, fmt.Sprintf("recreate_operation:%d", th.ID), string(record)); err != nil {
			t.Fatal(err)
		}
	})
	sqliteExec(t, e.cfg.DBPath(), fmt.Sprintf(`CREATE TRIGGER fail_recreate_observed BEFORE UPDATE ON kv
		WHEN NEW.key='recreate_operation:%d' BEGIN SELECT RAISE(ABORT, 'forced recreate recovery write failure'); END`, th.ID))

	closes := len(e.tg.Calls("closeForumTopic"))
	e.start()
	e.mu.Lock()
	done, cancel := e.done, e.cancel
	e.mu.Unlock()
	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("daemon did not fail startup after recreate recovery write failure")
	}
	e.mu.Lock()
	e.done, e.cancel = nil, nil
	e.mu.Unlock()
	if runErr == nil || !strings.Contains(runErr.Error(), "persist observed exit") {
		t.Fatalf("daemon startup error = %v, want failed exit_observed persistence", runErr)
	}
	if got := len(e.tg.Calls("closeForumTopic")); got != closes {
		t.Fatalf("startup closed the original topic after recovery write failure: closes=%d want %d", got, closes)
	}
	if got := e.keys(); len(got) != 0 {
		t.Fatalf("recovery replayed keys after persistence failure: %v", got)
	}
	if got := e.rexCommand("window", "new"); got != nil {
		t.Fatalf("recovery launched a new tab after persistence failure: %v", got)
	}
	got, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || got.Status != store.ThreadOffline {
		t.Fatalf("original topic after failed recovery = %+v ok=%v err=%v", got, ok, err)
	}
}

func TestRecreatePiRefusesDeletedTopic(t *testing.T) {
	e, _, topic := piTopic(t, "pi-recreate-deleted-topic")
	creates := len(e.tg.Calls("createForumTopic"))
	e.tg.DeleteTopic(chatID, topic)
	e.say(topic, "/recreate")
	e.waitFor("deleted topic detachment", func() bool {
		th, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
		return err == nil && ok && th.Status == store.ThreadClosed
	})
	if len(e.keys()) != 0 {
		t.Fatalf("deleted-topic recreation sent keys: %v", e.keys())
	}
	if got := e.countRex("window", "new"); got != 0 {
		t.Fatalf("deleted-topic recreation started %d tabs", got)
	}
	if got := len(e.tg.Calls("createForumTopic")); got != creates {
		t.Fatalf("deleted-topic recreation created a replacement topic: %d calls, want %d", got, creates)
	}
	th, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || th.Status != store.ThreadClosed {
		t.Fatalf("deleted topic was not detached: %+v ok=%v err=%v", th, ok, err)
	}
}

func TestRecreatePiRefusesUnknownScreen(t *testing.T) {
	e, p, topic := piTopic(t, "pi-recreate-unknown-screen")
	addSyntheticPiKeepOpenProvenance(t, e, p)
	e.setScreen("some output\nthere is no verified empty prompt")
	e.say(topic, "/recreate")
	e.waitText(topic, "Could not verify")
	e.never("Ctrl+D on an unknown screen", time.Second, func() bool {
		for _, key := range e.keys() {
			if key == "ctrl+d" {
				return true
			}
		}
		return false
	})
	if got := e.countRex("window", "new"); got != 0 {
		t.Fatalf("unknown screen started %d resume tabs", got)
	}
}

func TestRecreatePiRejectsFreshNativeID(t *testing.T) {
	e, _, topic := piTopic(t, "pi-recreate-fresh-id")
	addSyntheticPiKeepOpenProvenance(t, e, nil)
	old, found, err := e.peek().ConversationByNative(context.Background(), agents.Pi, "pi-recreate-fresh-id")
	if err != nil || !found {
		t.Fatalf("load original conversation: found=%v err=%v", found, err)
	}
	creates := len(e.tg.Calls("createForumTopic"))
	e.setScreen("Working complete\n> ")
	e.say(topic, "/recreate")
	e.waitFor("the graceful exit key", func() bool {
		for _, key := range e.keys() {
			if key == "ctrl+d" {
				return true
			}
		}
		return false
	})
	e.setExitedProcessAt(rexSess, rexBlock, "zsh", "-zsh", 777)
	e.fake.On([]string{"window", "new"}, `{"window_id":"W3","block_ids":["B3"]}`, 0)
	e.waitFor("the exact-session resume launch", func() bool { return e.rexCommand("window", "new") != nil })
	e.setRexWithBlocks(rexSess, []string{rexBlock, "B3"})
	e.setProcessAt(rexSess, "B3", "node", "pi", 7171)
	e.waitFor("the new Rex pane", func() bool {
		_, ok, err := e.peek().PaneByBlock(context.Background(), "local", "B3")
		return err == nil && ok
	})
	fresh := e.newPi("pi-recreate-fresh-session")
	e.spoolFrom(rexSess, "B3", "pi", "session_start", map[string]any{
		"hook_event_name": "session_start", "reason": "startup", "session_file": fresh.Path,
		"cwd": paneCWD, "session_id": fresh.ID,
	})
	e.waitText(topic, "exact native session and transcript were not confirmed")
	th, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || th.Status != store.ThreadOffline || th.CurrentConversationID != old.ID {
		t.Fatalf("fresh session took over the original topic: %+v ok=%v err=%v", th, ok, err)
	}
	newPane, ok, err := e.peek().PaneByBlock(context.Background(), "local", "B3")
	if err != nil || !ok || newPane.ConversationID == 0 {
		t.Fatalf("fresh session was not registered separately: %+v ok=%v err=%v", newPane, ok, err)
	}
	freshConv, err := e.peek().Conversation(context.Background(), newPane.ConversationID)
	if err != nil || freshConv.NativeID != fresh.ID || freshConv.ThreadID != 0 {
		t.Fatalf("fresh session was attached to prior history: %+v err=%v", freshConv, err)
	}
	if got := len(e.tg.Calls("createForumTopic")); got != creates {
		t.Fatalf("failed exact resume created another topic: calls %d, want %d", got, creates)
	}

	// Even after the worker returns, only B3 is authorized to adopt old.
	key := fmt.Sprintf("recreate_operation:%d", th.ID)
	if _, found, err := e.peek().Get(context.Background(), key); err != nil || !found {
		t.Fatalf("timed-out resume lost its operation: found=%v err=%v", found, err)
	}
	e.setRexWithBlocks(rexSess, []string{rexBlock, "B3", "late"})
	e.setProcessAt(rexSess, "late", "node", "pi", 8181)
	spoolExactPiRecreateHook(e, "late", old)
	e.waitFor("the late wrong-block hook to be processed", func() bool {
		pending, err := os.ReadDir(e.cfg.SpoolDir())
		return err == nil && len(pending) == 0
	})
	th, ok, err = e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || th.Status != store.ThreadOffline || th.CurrentConversationID != old.ID {
		t.Fatalf("late wrong-block hook reclaimed the old topic: %+v ok=%v err=%v", th, ok, err)
	}

	// Confirmation can still arrive late from B3, without launching again.
	spoolExactPiRecreateHook(e, "B3", old)
	e.waitFor("a late exact hook completing the durable operation", func() bool {
		_, pending, err := e.peek().Get(context.Background(), key)
		if err != nil || pending {
			return false
		}
		resumed, found, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
		return err == nil && found && resumed.Status == store.ThreadLive && resumed.CurrentConversationID == old.ID
	})
	if got := e.countRex("window", "new"); got != 1 {
		t.Fatalf("late confirmation started %d tabs, want one", got)
	}
}

func spoolExactPiRecreateHook(e *env, block string, conv store.Conversation) {
	e.spoolFrom(rexSess, block, "pi", "session_start", map[string]any{
		"reason": "resume", "session_file": conv.Transcript, "cwd": conv.CWD, "session_id": conv.NativeID,
	})
}

// setProcessAt scripts process() for any Rex session/block pair.
// addSyntheticPiKeepOpenProvenance records the explicit launch proof a normal
// keep-open Pi start would persist, for fixtures that exercise later checks.
func addSyntheticPiKeepOpenProvenance(t *testing.T, e *env, p *piLog) {
	t.Helper()
	if p == nil {
		p = e.pi
	}
	if p == nil {
		t.Fatal("Pi launch fixture is missing")
	}
	command := e.cfg.Input(agents.Pi).Launch
	encoded, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(encoded))
	provenance, err := json.Marshal(map[string]any{
		"version": 1, "instance": "fake-instance", "host": "physical-host",
		"session": rexSess, "block": rexBlock, "runtime": agents.Pi,
		"launcher": fingerprint,
	})
	if err != nil {
		t.Fatal(err)
	}
	key := "keep_open:physical-host:" + rexSess + ":" + rexBlock
	e.withStore(func(st *store.Store) {
		if err := st.Set(context.Background(), key, string(provenance)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRecreatePiRejectsWrongInstanceKeepOpenProvenance(t *testing.T) {
	e, p, topic := piTopic(t, "pi-recreate-wrong-instance")
	addSyntheticPiKeepOpenProvenance(t, e, p)
	key := "keep_open:physical-host:" + rexSess + ":" + rexBlock
	e.withStore(func(st *store.Store) {
		if err := st.Set(context.Background(), key, `{"version":1,"instance":"other-instance","host":"physical-host","session":"`+rexSess+`","block":"`+rexBlock+`","runtime":"pi","launcher":"wrong"}`); err != nil {
			t.Fatal(err)
		}
	})
	e.setScreen("working complete\\n> ")
	e.say(topic, "/recreate")
	e.waitText(topic, "not proven to stay open")
	if got := e.keys(); len(got) != 0 {
		t.Fatalf("wrong instance provenance sent keys: %v", got)
	}
}

func TestRecreatePiRejectsMissingKeepOpenProvenance(t *testing.T) {
	e, _, topic := piTopic(t, "pi-recreate-no-provenance")
	e.setScreen("working complete\\n> ")
	e.say(topic, "/recreate")
	e.waitText(topic, "not proven to stay open")
	if got := e.keys(); len(got) != 0 {
		t.Fatalf("missing provenance sent keys: %v", got)
	}
	if got := e.countRex("window", "new"); got != 0 {
		t.Fatalf("missing provenance started %d resume tabs", got)
	}
}

func (e *env) setProcessAt(sess, block, name, argv0 string, pid int) {
	e.fake.On([]string{"block", "call", "-s", sess, "-b", block, "process"},
		fmt.Sprintf(`{"foreground":{"pid":%d,"name":%q,"argv0":%q,"cwd":%q},"ancestors":[]}`, pid, name, argv0, paneCWD), 0)
}

func (e *env) setExitedProcessAt(sess, block, name, argv0 string, pid int) {
	e.fake.On([]string{"block", "call", "-s", sess, "-b", block, "process"},
		fmt.Sprintf(`{"foreground":{"pid":%d,"name":%q,"argv0":%q,"cwd":%q},"ancestors":[],"last_exit":{"exit_code":0}}`, pid, name, argv0, paneCWD), 0)
}

// setRexWithBlocks scripts one Rex session containing all listed blocks.
func (e *env) setRexWithBlocks(sess string, blocks []string) {
	var b strings.Builder
	b.WriteString(`{"blocks":[`)
	for i, block := range blocks {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"block_id":%q,"label":"pane"}`, block)
	}
	b.WriteString(`]}`)
	e.fake.On([]string{"block", "ls", "-s", sess}, b.String(), 0)
}
