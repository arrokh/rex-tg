package daemon_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
	"rex-tg/internal/install"
	"rex-tg/internal/store"
)

const (
	claudeRecreateID   = "0b0e0000-1234-4abc-9876-123456789abc"
	claudeRecreateRule = "────────────────────────────────────────────────────────────────────────────────"
	claudeNeutralView  = claudeRecreateRule + "\n❯\u00a0\n" + claudeRecreateRule + "\n  ⏸ manual mode on · ? for shortcuts · ← for agents"
	claudeExitView     = "  ❯ /exit                       Exit the CLI\n    /context                    Show what fills the context\n" +
		claudeRecreateRule + "\n❯\u00a0/exit\n" + claudeRecreateRule + "\n  ⏸ manual mode on"
)

func managedClaudeRecreateTopic(t *testing.T, mode string, recreateExitWait ...time.Duration) (*env, int64, store.Conversation, claude.ManagedLaunch) {
	t.Helper()
	e := newEnv(t)
	e.seedOwner()
	// Give the fake screen time to respond to the observed paste.
	e.cfg.Agents.Claude.PasteEnterDelay.Duration = 200 * time.Millisecond
	home, err := filepath.EvalSymlinks(e.home)
	if err != nil {
		t.Fatal(err)
	}
	e.home = home
	profile := filepath.Join(home, ".claude")
	shim, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim, err = filepath.EvalSymlinks(shim)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := install.InstallClaude(install.DefaultPaths(home, shim)); err != nil {
		t.Fatal(err)
	}
	selector := filepath.Join(home, "claude")
	linkTestExecutable(t, selector)
	var launch claude.ManagedLaunch
	managedCux := mode == "managed cux"
	if mode != "default" {
		e.cfg.Agents.Claude.Launch = []string{claude.ManagedDirect, profile, selector}
		command := e.cfg.Agents.Claude.Launch
		if managedCux {
			cux := filepath.Join(home, "cux")
			if err := os.Link(shim, cux); err != nil {
				t.Fatal(err)
			}
			cfg := filepath.Join(home, ".config", "cux")
			if err := os.MkdirAll(cfg, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cfg, "config.json"), []byte(`{"auto_resume":false,"auto_message":""}`), 0o600); err != nil {
				t.Fatal(err)
			}
			command = []string{claude.ManagedCux, profile, cux, selector}
			e.cfg.Agents.CuxLaunch = command
		}
		launch, err = claude.ResolveManagedLaunch(home, command)
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(home, "project")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(profile, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(dir, "-"))
	if err := os.MkdirAll(projects, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(projects, claudeRecreateID+".jsonl")
	line := fmt.Sprintf(`{"type":"assistant","uuid":"a1","sessionId":%q,"cwd":%q,"timestamp":%q,"message":{"id":"m-1","role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Ready to recreate"}]}}`+"\n", claudeRecreateID, dir, now())
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	e.fake.On([]string{"whoami"}, fmt.Sprintf(`{"principal":{"kind":"peer","transport":"unix","uid":%d},"instance_id":"fake-instance","host_id":"physical-host"}`, os.Getuid()), 0)
	e.fake.On([]string{"new"}, fmt.Sprintf(`{"session_id":%q,"initial_windows":[{"window_id":"W1","block_ids":[%q]}]}`, rexSess, rexBlock), 0)
	setClaudeRexBlocks(e, false)
	if managedCux {
		setRecreateProcess(e, rexBlock, dir, launch.Executable, "cux", "cux", 5151)
	} else {
		setRecreateClaudeProcess(e, rexBlock, dir, shim, 5151)
	}
	if mode == "legacy" {
		// Even a matching launcher hash must not make a v1 Rex pane eligible.
		v1 := fmt.Sprintf(`{"version":1,"instance":"fake-instance","host":"physical-host","session":%q,"block":%q,"runtime":"claude","launcher":%q,"window":"W1","pid":5151}`, rexSess, rexBlock, launch.Fingerprint())
		e.withStore(func(st *store.Store) {
			if err := st.Set(t.Context(), "keep_open:physical-host:"+rexSess+":"+rexBlock, v1); err != nil {
				t.Fatal(err)
			}
		})
	}
	opt := e.options()
	opt.Timing.RecreateExitWait = 10 * time.Second
	if len(recreateExitWait) > 0 {
		opt.Timing.RecreateExitWait = recreateExitWait[0]
	}
	opt.HasProgram = func(program string) bool { return program == "cux" }
	e.startWith(opt)
	launcher := "claude"
	if mode == "cux" || mode == "legacy" || managedCux {
		launcher = "cux"
	}
	e.say(0, "/new "+launcher+" "+dir)
	e.waitFor("the launcher command", func() bool { return e.rexCommand("new") != nil })
	got := e.rexCommand("new")
	if managed := mode == "managed" || managedCux; slices.Contains(got, "--keep-open") != managed || slices.Contains(got, "--shell=none") != managed || slices.Contains(got, "--interactive") == managed {
		t.Fatalf("launch %s flags = %q", mode, got)
	}
	if mode == "managed" || managedCux {
		want := append([]string{"new", "--cwd=" + dir, "--window=project · " + launcher, "--shell=none", "--json", "--keep-open", e.cfg.Rex.NewSession, "--"}, launch.Argv("")...)
		if !slices.Equal(got, want) {
			t.Fatalf("initial launch argv = %q, want %q", got, want)
		}
		st := e.peek()
		e.waitFor("pinned Claude launch", func() bool {
			_, found, err := st.Get(t.Context(), "keep_open:physical-host:"+rexSess+":"+rexBlock)
			return err == nil && found
		})
	}
	conv := store.Conversation{Runtime: agents.Claude, NativeID: claudeRecreateID, Transcript: path, CWD: dir}
	spoolRecreateClaude(e, rexBlock, "SessionStart", "startup", conv)
	e.waitText(0, "Opened pane one")
	topic := e.tg.Topics(chatID)[0].ThreadID
	spoolRecreateClaude(e, rexBlock, "Stop", "", conv)
	conv, found, err := e.peek().ConversationByNative(context.Background(), agents.Claude, claudeRecreateID)
	if err != nil || !found {
		t.Fatalf("read initial conversation: found=%v err=%v", found, err)
	}
	e.waitFor("hook-verified idle Claude pane", func() bool {
		pane, ok, err := e.peek().PaneByConversation(context.Background(), conv.ID)
		return err == nil && ok && pane.Source == store.SourceHook && pane.State == "idle"
	})
	return e, topic, conv, launch
}

func setClaudeRexBlocks(e *env, withResume bool) {
	blocks := fmt.Sprintf(`{"block_id":%q,"label":"pane one","window_id":"W1","host_id":"physical-host"}`, rexBlock)
	if withResume {
		blocks += `,{"block_id":"B2","window_id":"W2","host_id":"physical-host"},{"block_id":"other","window_id":"W3","host_id":"physical-host"}`
	}
	e.fake.On([]string{"block", "ls", "-s", rexSess}, `{"blocks":[`+blocks+`]}`, 0)
}

func spoolRecreateClaude(e *env, block, event, source string, conv store.Conversation) {
	e.spoolFrom(rexSess, block, "claude", event, map[string]any{
		"hook_event_name": event, "source": source, "session_id": conv.NativeID, "transcript_path": conv.Transcript, "cwd": conv.CWD,
	})
}

func setRecreateClaudeProcess(e *env, block, cwd, path string, pid int) {
	setRecreateProcess(e, block, cwd, path, "2.1.302", "claude", pid)
}

func setRecreateProcess(e *env, block, cwd, path, name, argv0 string, pid int) {
	info := fmt.Sprintf(`{"pid":%d,"name":%q,"argv0":%q,"path":%q,"cwd":%q}`, pid, name, argv0, path, cwd)
	e.fake.On([]string{"block", "call", "-s", rexSess, "-b", block, "process"},
		fmt.Sprintf(`{"foreground":%s,"child":%s}`, info, info), 0)
}

func TestRecreateClaudeResumesExactConversationInSameTopic(t *testing.T) {
	for _, mode := range []string{"managed", "managed cux"} {
		t.Run(mode, func(t *testing.T) { testRecreateClaudeResumesExactConversation(t, mode) })
	}
}

func testRecreateClaudeResumesExactConversation(t *testing.T, mode string) {
	t.Helper()
	e, topic, conv, launch := managedClaudeRecreateTopic(t, mode, 10*time.Second)
	process := func(block, path string, pid int) {
		if mode == "managed cux" {
			setRecreateProcess(e, block, conv.CWD, path, "cux", "cux", pid)
		} else {
			setRecreateClaudeProcess(e, block, conv.CWD, path, pid)
		}
	}
	creates := len(e.tg.Calls("createForumTopic"))
	e.waitText(topic, "Ready to recreate")
	e.setScreen(claudeNeutralView)
	// Claude's Stop hook reports a completed turn as done, which is safely
	// ready just like idle when Ready confirms the timing.
	e.setStatus("done", "")
	e.waitPaneState("done")
	e.say(topic, "/recreate")
	e.waitFor("a literal /exit paste", func() bool { return len(e.pastes()) != 0 })
	if keys := e.keys(); len(keys) != 0 {
		t.Fatalf("keys before exact exit prompt = %q", keys)
	}
	intent, ok, err := e.peek().Get(context.Background(), fmt.Sprintf("recreate_operation:%d", conv.ThreadID))
	if err != nil || !ok || !strings.Contains(intent, `"phase":"exit_sent"`) {
		t.Fatalf("durable exit intent missing at paste: found=%v err=%v", ok, err)
	}
	e.setScreen(claudeExitView)
	e.waitFor("one Enter submits /exit", func() bool { return len(e.keys()) != 0 })
	if !slices.Equal(e.keys(), []string{"enter"}) || !slices.Equal(e.pastes(), []string{"/exit"}) {
		t.Fatalf("exit input: keys=%q pastes=%q", e.keys(), e.pastes())
	}
	e.fake.On([]string{"window", "new"}, `{"window_id":"W2","block_ids":["B2"]}`, 0)
	setClaudeRexBlocks(e, true)
	process("B2", launch.Executable, 6161)
	e.fake.On([]string{"block", "call", "-s", rexSess, "-b", rexBlock, "process"}, `{"last_exit":{"exit_code":0}}`, 0)
	e.waitFor("one exact Claude resume tab", func() bool { return e.rexCommand("window", "new") != nil })
	want := append([]string{"window", "new", "--session=" + rexSess, "--cwd=" + conv.CWD,
		"--shell=none", "--focus=false", "--json", "--keep-open", "recreate · claude", "--"}, launch.Argv(conv.NativeID)...)
	if got := e.rexCommand("window", "new"); !slices.Equal(got, want) {
		t.Fatalf("resume argv = %q, want %q", got, want)
	}
	opKey := fmt.Sprintf("recreate_operation:%d", conv.ThreadID)
	st := e.peek()
	e.waitFor("replacement block and PID were pinned", func() bool {
		intent, found, err := st.Get(t.Context(), opKey)
		return err == nil && found && strings.Contains(intent, `"new_block":"B2"`)
	})
	// An exact transcript hook from the wrong block, PID, or executable
	// must not attach; only the pinned direct child can reclaim the topic.
	process("other", launch.Executable, 6162)
	spoolRecreateClaude(e, "other", "SessionStart", "resume", conv)
	for _, wrong := range []struct {
		path string
		pid  int
	}{{launch.Executable, 5151}, {"/unproven/claude", 6161}} {
		process("B2", wrong.path, wrong.pid)
		spoolRecreateClaude(e, "B2", "SessionStart", "resume", conv)
		e.waitFor("wrong-target hooks to be processed", func() bool {
			pending, err := os.ReadDir(e.cfg.SpoolDir())
			return err == nil && len(pending) == 0
		})
		if th, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic); err != nil || !ok || th.Status != store.ThreadOffline {
			t.Fatalf("wrong process reclaimed the topic: %+v found=%v err=%v", th, ok, err)
		}
	}
	process("B2", launch.Executable, 6161)
	spoolRecreateClaude(e, "B2", "SessionStart", "resume", conv)
	e.waitText(topic, "Claude Code resumed the same session")
	th, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || th.Status != store.ThreadLive || th.CurrentConversationID != conv.ID {
		t.Fatalf("original topic after recreate = %+v, found=%v err=%v", th, ok, err)
	}
	pane, ok, err := e.peek().PaneByBlock(context.Background(), "local", "B2")
	if err != nil || !ok || pane.ConversationID != conv.ID || pane.PID != 6161 || pane.Source != store.SourceHook {
		t.Fatalf("replacement pane = %+v, found=%v err=%v", pane, ok, err)
	}
	if e.countText(topic, "Ready to recreate") != 1 || len(e.tg.Calls("createForumTopic")) != creates ||
		len(e.tg.Calls("closeForumTopic")) != 0 || e.countRex("window", "new") != 1 {
		t.Fatal("recreate did not preserve the original topic or launched more than once")
	}
}

func TestRecreateClaudeRefusalsDoNotSendInput(t *testing.T) {
	for _, tc := range []struct{ name, mode, message, state string }{
		{"default shell", "default", "needs a managed-direct launch", ""},
		{"cux", "cux", "not proven to have a managed-direct launch", ""},
		{"cux replay enabled", "managed cux", "needs a managed-cux launch", ""},
		{"legacy argv-only proof", "legacy", "not proven to have a managed-direct launch", ""},
		{"changed launcher selector", "managed", "not proven to have a managed-direct launch", ""},
		{"different actual executable", "managed", "process is no longer in front", ""},
		{"pending editor text", "managed", "neutral empty idle prompt", ""},
		{"working status", "managed", "idle pane", "working"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, topic, conv, _ := managedClaudeRecreateTopic(t, tc.mode)
			screen := claudeNeutralView
			switch tc.name {
			case "cux replay enabled":
				cfg := filepath.Join(e.home, ".config", "cux", "config.json")
				if err := os.WriteFile(cfg, []byte(`{"auto_resume":true,"auto_message":""}`), 0o600); err != nil {
					t.Fatal(err)
				}
			case "changed launcher selector":
				selector := e.cfg.Agents.Claude.Launch[2]
				if err := os.Remove(selector); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/bin/sleep", selector); err != nil {
					t.Fatal(err)
				}
			case "different actual executable":
				setRecreateClaudeProcess(e, rexBlock, conv.CWD, "/unproven/claude", 5151)
			case "pending editor text":
				screen = strings.Replace(claudeNeutralView, "❯\u00a0", "❯\u00a0pending text", 1)
			}
			e.setScreen(screen)
			if tc.state != "" {
				e.setStatus(tc.state, "")
				e.waitPaneState(tc.state)
			}
			e.say(topic, "/recreate")
			e.waitText(topic, tc.message)
			assertNoClaudeRecreateActions(t, e)
			if _, found, err := e.peek().Get(t.Context(), fmt.Sprintf("recreate_operation:%d", conv.ThreadID)); err != nil || found {
				t.Fatalf("refused Claude operation left restart intent: found=%v err=%v", found, err)
			}
		})
	}
}

func TestRecreateClaudeDoesNotSubmitUnverifiedExitPaste(t *testing.T) {
	e, topic, _, _ := managedClaudeRecreateTopic(t, "managed")
	e.setScreen(claudeNeutralView)
	e.say(topic, "/recreate")
	// The fake editor never confirms the paste; it must not receive Enter.
	e.waitText(topic, "its exit is unknown")
	e.say(topic, "/recreate")
	e.waitText(topic, "earlier /recreate has an unresolved outcome")
	if got := e.pastes(); !slices.Equal(got, []string{"/exit"}) {
		t.Fatalf("pastes = %q, want one /exit", got)
	}
	if len(e.keys()) != 0 || e.countRex("window", "new") != 0 {
		t.Fatal("unverified exit paste sent a key or launched a new tab")
	}
}

func assertNoClaudeRecreateActions(t *testing.T, e *env) {
	t.Helper()
	if len(e.keys()) != 0 || len(e.pastes()) != 0 || e.countRex("window", "new") != 0 {
		t.Fatalf("refused recreate typed or launched: keys=%q pastes=%q new=%q", e.keys(), e.pastes(), e.rexCommand("window", "new"))
	}
}

func TestRecreateClaudeHoldsQueuedInputAcrossRecoveryAfterFailedPaste(t *testing.T) {
	e, topic, conv, _ := managedClaudeRecreateTopic(t, "managed")
	e.setScreen(claudeNeutralView)
	pasteRPC := []string{"api", "call", "-s", rexSess, "block.event"}
	e.fake.OnError(pasteRPC, "exit paste reply was lost", 1)
	e.say(topic, "/recreate")
	e.waitFor("the failed /exit paste", func() bool { return len(e.pastes()) == 1 })
	// The event took effect even though the RPC returned an error.
	e.setScreen(claudeExitView)
	e.waitText(topic, "its exit is unknown")
	e.fake.On(pasteRPC, "{}", 0)
	const queued = "message waiting after /exit"
	e.say(topic, queued)
	e.waitText(topic, "possible Claude /exit draft to be cleared in Rex")
	e.say(topic, "/key enter")
	e.waitText(topic, "a Claude /exit draft may still be in this pane")
	if got := e.pastes(); !slices.Equal(got, []string{"/exit"}) || len(e.keys()) != 0 {
		t.Fatalf("input crossed the draft guard: pastes=%q keys=%q", got, e.keys())
	}

	e.stop()
	e.start()
	// Recovery can erase the operation when it finds the old PID still in
	// front, but that does not authorize input or replay the exit/launch.
	st := e.peek()
	e.waitFor("recovery removed the separate restart operation", func() bool {
		_, found, err := st.Get(t.Context(), fmt.Sprintf("recreate_operation:%d", conv.ThreadID))
		return err == nil && !found
	})
	e.say(topic, "/key enter")
	e.waitFor("the recovered pane still rejects keys", func() bool {
		return e.countText(topic, "a Claude /exit draft may still be in this pane") == 2
	})
	if got := e.pastes(); !slices.Equal(got, []string{"/exit"}) || len(e.keys()) != 0 || e.countRex("window", "new") != 0 {
		t.Fatalf("input or launch during recovery: pastes=%q keys=%q", got, e.keys())
	}
	qs, err := st.QueuedInbound(t.Context(), conv.ThreadID)
	if err != nil || len(qs) != 1 || qs[0].Body != queued {
		t.Fatalf("waiting input after recovery: %+v, err=%v", qs, err)
	}

	e.setScreen(claudeNeutralView)
	e.waitFor("the waiting message submitted once after manual cleanup", func() bool { return len(e.keys()) == 1 })
	if got := e.pastes(); !slices.Equal(got, []string{"/exit", queued}) || !slices.Equal(e.keys(), []string{"enter"}) {
		t.Fatalf("input after manual cleanup: pastes=%q keys=%q", got, e.keys())
	}
}
