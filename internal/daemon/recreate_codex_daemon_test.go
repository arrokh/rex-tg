package daemon_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/codex"
	"rex-tg/internal/install"
	"rex-tg/internal/store"
)

const codexRecreateID = "00000000-0000-4000-8000-000000000120"

func capturedCodexNeutralScreen(cwd string) string {
	return "Worked for <1s • 09:27\n\n\n› Ask Codex to do anything\n\n  GPT-5.5 default · " + cwd +
		" · rex-tg-codex-\n  recreate-second-turn. Reply with exactly rex-c…\n  ← for agents · ? for shortcuts"
}

func capturedCodexStatusMenu(cwd string) string {
	return "Worked for <1s • 09:27\n\n› /status      show current session configuration and token usage\n" +
		"  /statusline  configure which items appear in the status line\n\n› /status\n\n  GPT-5.5 default · " + cwd +
		" · rex-tg-codex-\n  recreate-second-turn. Reply with exactly rex-c…"
}

func managedCodexRecreateTopic(t *testing.T) (*env, int64, store.Conversation, codex.ManagedLaunch) {
	t.Helper()
	e := newEnv(t)
	e.seedOwner()
	// Match the captured native Codex UI while keeping the fake paste bounded.
	e.cfg.Agents.Codex.PasteEnterDelay.Duration = 200 * time.Millisecond
	home, err := filepath.EvalSymlinks(e.home)
	if err != nil {
		t.Fatal(err)
	}
	e.home = home
	profile := filepath.Join(home, "isolated-codex")
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	shim, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim, err = filepath.EvalSymlinks(shim)
	if err != nil {
		t.Fatal(err)
	}
	paths := install.DefaultPaths(home, install.StablePath(shim, install.FileExists))
	paths.CodexHooks = filepath.Join(profile, "hooks.json")
	if _, err := install.InstallCodex(paths); err != nil {
		t.Fatal(err)
	}
	selector := filepath.Join(home, "codex")
	linkTestExecutable(t, selector)
	e.cfg.Agents.Codex.Launch = []string{codex.ManagedDirect, profile, selector}
	launch, err := codex.ResolveManagedLaunch(home, e.cfg.Agents.Codex.Launch)
	if err != nil {
		t.Fatal(err)
	}

	cwd := filepath.Join(home, "project")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptDir := filepath.Join(profile, "sessions", "2026", "11", "11")
	if err := os.MkdirAll(transcriptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(transcriptDir, "rollout-2026-11-11T10-00-00-"+codexRecreateID+".jsonl")
	lines := []string{
		fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"codex-tui","source":"cli"}}`, now(), codexRecreateID, cwd),
		fmt.Sprintf(`{"timestamp":%q,"type":"response_item","payload":{"type":"message","id":"ready-1","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Ready to recreate"}]}}`, now()),
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	e.fake.On([]string{"whoami"}, fmt.Sprintf(`{"principal":{"kind":"peer","transport":"unix","uid":%d},"instance_id":"fake-instance","host_id":"physical-host"}`, os.Getuid()), 0)
	e.fake.On([]string{"new"}, fmt.Sprintf(`{"session_id":%q,"initial_windows":[{"window_id":"W1","block_ids":[%q]}]}`, rexSess, rexBlock), 0)
	setRecreateCodexBlocks(e, false)
	setRecreateCodexProcess(e, rexBlock, cwd, launch.Executable, 5151)
	opt := e.options()
	opt.Timing.RecreateExitWait = 10 * time.Second
	e.startWith(opt)

	e.say(0, "/new codex "+cwd)
	e.waitFor("the managed Codex launcher command", func() bool { return e.rexCommand("new") != nil })
	want := append([]string{"new", "--cwd=" + cwd, "--window=project · codex", "--shell=none", "--json", "--keep-open", e.cfg.Rex.NewSession, "--"}, launch.Argv()...)
	if got := e.rexCommand("new"); !slices.Equal(got, want) {
		t.Fatalf("initial managed launch argv = %q, want %q", got, want)
	}
	st := e.peek()
	e.waitFor("pinned managed Codex launch", func() bool {
		_, found, err := st.Get(t.Context(), "keep_open:physical-host:"+rexSess+":"+rexBlock)
		return err == nil && found
	})

	conv := store.Conversation{Runtime: agents.Codex, NativeID: codexRecreateID, Transcript: transcript, CWD: cwd}
	spoolRecreateCodex(e, rexBlock, "startup", conv)
	e.waitText(0, "Opened pane one")
	topic := e.tg.Topics(chatID)[0].ThreadID
	e.setStatus("idle", "")
	conv, found, err := e.peek().ConversationByNative(context.Background(), agents.Codex, codexRecreateID)
	if err != nil || !found {
		t.Fatalf("read initial Codex conversation: found=%v err=%v", found, err)
	}
	e.waitFor("hook-verified idle Codex pane", func() bool {
		pane, ok, err := e.peek().PaneByConversation(context.Background(), conv.ID)
		return err == nil && ok && pane.Source == store.SourceHook && pane.State == "idle"
	})
	return e, topic, conv, launch
}

func setRecreateCodexBlocks(e *env, withResume bool) {
	blocks := fmt.Sprintf(`{"block_id":%q,"label":"pane one","window_id":"W1","host_id":"physical-host"}`, rexBlock)
	if withResume {
		blocks += `,{"block_id":"B2","window_id":"W2","host_id":"physical-host"}`
	}
	e.fake.On([]string{"block", "ls", "-s", rexSess}, `{"blocks":[`+blocks+`]}`, 0)
}

func spoolRecreateCodex(e *env, block, source string, conv store.Conversation) {
	e.spoolFrom(rexSess, block, "codex", "SessionStart", map[string]any{
		"hook_event_name": "SessionStart", "source": source, "session_id": conv.NativeID,
		"transcript_path": conv.Transcript, "cwd": conv.CWD,
	})
}

func setRecreateCodexProcess(e *env, block, cwd, path string, pid int) {
	info := fmt.Sprintf(`{"pid":%d,"name":"codex","argv0":"codex","path":%q,"cwd":%q}`, pid, path, cwd)
	e.fake.On([]string{"block", "call", "-s", rexSess, "-b", block, "process"},
		fmt.Sprintf(`{"foreground":%s,"child":%s}`, info, info), 0)
}

func setRecreateCodexStatus(e *env, block string, pid int, state string) {
	record := fmt.Sprintf(`{"records":[{"state":%q,"app":"codex","updated_at":%q,"owner":{"pid":%d,"name":"codex"}}]}`,
		state, time.Now().UTC().Format(time.RFC3339Nano), pid)
	e.fake.On([]string{"block", "call", "-s", rexSess, "-b", block, "program_status"}, record, 0)
}

func startRecreateCodexReplacement(t *testing.T, e *env, topic int64, conv store.Conversation, launch codex.ManagedLaunch) {
	t.Helper()
	neutral := capturedCodexNeutralScreen(conv.CWD)
	quit := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  gpt-5-codex default · " + filepath.Dir(conv.CWD) + "/\n  " + filepath.Base(conv.CWD)
	e.setScreen(neutral)
	e.setStatus("idle", "")
	e.say(topic, "/recreate")
	e.waitFor("one literal /quit paste", func() bool { return len(e.pastes()) != 0 })
	e.setScreen(quit)
	e.waitFor("Enter submits the exact /quit selection", func() bool { return len(e.keys()) != 0 })
	e.setScreen(neutral)

	e.fake.On([]string{"window", "new"}, `{"window_id":"W2","block_ids":["B2"]}`, 0)
	setRecreateCodexBlocks(e, true)
	setRecreateCodexProcess(e, "B2", conv.CWD, launch.Executable, 6161)
	e.fake.On([]string{"block", "call", "-s", rexSess, "-b", rexBlock, "process"}, `{"last_exit":{"exit_code":0}}`, 0)
	e.waitFor("one exact Codex resume tab", func() bool { return e.rexCommand("window", "new") != nil })
	e.waitFor("replacement managed Codex provenance", func() bool {
		text, found, err := e.peek().Get(t.Context(), fmt.Sprintf("keep_open:physical-host:%s:B2", rexSess))
		return err == nil && found && strings.Contains(text, `"pid":6161`) && strings.Contains(text, launch.Fingerprint())
	})
}

func TestRecreateCodexAcceptsCompletedPaneAndRefusesWorkingPane(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		ready bool
	}{
		{name: "completed hook-verified turn", state: "done", ready: true},
		{name: "working hook-verified turn", state: "working", ready: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, topic, conv, _ := managedCodexRecreateTopic(t)
			e.setScreen(capturedCodexNeutralScreen(conv.CWD))
			e.setStatus(tc.state, "")
			e.waitPaneState(tc.state)
			e.say(topic, "/recreate")
			if tc.ready {
				e.waitFor("the one literal /quit paste from a completed pane", func() bool { return len(e.pastes()) != 0 })
				if !slices.Equal(e.pastes(), []string{"/quit"}) || len(e.keys()) != 0 {
					t.Fatalf("completed Codex input = pastes %q, keys %q", e.pastes(), e.keys())
				}
				return
			}
			e.waitText(topic, "This needs a live, hook-verified Codex session in an idle pane.")
			if len(e.pastes()) != 0 || len(e.keys()) != 0 {
				t.Fatalf("working Codex pane received input: pastes=%q keys=%q", e.pastes(), e.keys())
			}
		})
	}
}

func TestRecreateCodexRefusesUntrustedPrincipalOrMovedWindowBeforeInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*env)
	}{
		{
			name: "wrong endpoint principal",
			setup: func(e *env) {
				e.fake.On([]string{"whoami"}, fmt.Sprintf(`{"principal":{"kind":"peer","transport":"tcp","uid":%d},"instance_id":"fake-instance","host_id":"physical-host"}`, os.Getuid()), 0)
			},
		},
		{
			name: "block moved to another window",
			setup: func(e *env) {
				e.fake.On([]string{"block", "ls", "-s", rexSess}, fmt.Sprintf(`{"blocks":[{"block_id":%q,"window_id":"W9","host_id":"physical-host"}]}`, rexBlock), 0)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, topic, conv, _ := managedCodexRecreateTopic(t)
			tc.setup(e)
			e.setScreen(capturedCodexNeutralScreen(conv.CWD))
			e.setStatus("idle", "")
			e.say(topic, "/recreate")
			e.waitText(topic, "not proven to have a managed-direct launch")
			if len(e.pastes()) != 0 || len(e.keys()) != 0 {
				t.Fatalf("Codex recreate sent input without current local physical proof: pastes=%q keys=%q", e.pastes(), e.keys())
			}
		})
	}
}

func TestRecreateCodexDoesNotAdoptReplacementMovedToWrongWindow(t *testing.T) {
	e, topic, conv, launch := managedCodexRecreateTopic(t)
	neutral := capturedCodexNeutralScreen(conv.CWD)
	quit := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  gpt-5-codex default · " + filepath.Dir(conv.CWD) + "/\n  " + filepath.Base(conv.CWD)
	e.setScreen(neutral)
	e.setStatus("idle", "")
	e.say(topic, "/recreate")
	e.waitFor("the one literal /quit paste", func() bool { return len(e.pastes()) != 0 })
	e.setScreen(quit)
	e.waitFor("Enter submits the captured /quit selection", func() bool { return len(e.keys()) != 0 })

	e.fake.On([]string{"window", "new"}, `{"window_id":"W2","block_ids":["B2"]}`, 0)
	setRecreateCodexBlocks(e, true)
	setRecreateCodexProcess(e, "B2", conv.CWD, launch.Executable, 6161)
	e.fake.On([]string{"block", "call", "-s", rexSess, "-b", rexBlock, "process"}, `{"last_exit":{"exit_code":0}}`, 0)
	e.waitFor("one exact Codex resume tab", func() bool { return e.rexCommand("window", "new") != nil })
	st := e.peek()
	e.waitFor("replacement Codex provenance", func() bool {
		text, found, err := st.Get(t.Context(), fmt.Sprintf("keep_open:physical-host:%s:B2", rexSess))
		return err == nil && found && strings.Contains(text, `"pid":6161`)
	})

	// The cached provenance remains intact, but Rex now reports the same block ID
	// in another window. Adoption must recheck the authoritative physical block.
	e.fake.On([]string{"block", "ls", "-s", rexSess}, `{"blocks":[{"block_id":"B1","window_id":"W1","host_id":"physical-host"},{"block_id":"B2","window_id":"W9","host_id":"physical-host"}]}`, 0)
	spoolRecreateCodex(e, "B2", "resume", conv)
	e.waitText(topic, "not attached to this topic")
	thread, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || thread.Status != store.ThreadOffline || thread.CurrentConversationID != conv.ID {
		t.Fatalf("wrong-window replacement claimed the original topic: thread=%+v found=%v err=%v", thread, ok, err)
	}
	if e.countText(topic, "Codex resumed the same session") != 0 {
		t.Fatal("wrong-window replacement was reported as resumed")
	}
}

func TestRecreateCodexResumesExactConversationInSameTopic(t *testing.T) {
	e, topic, conv, launch := managedCodexRecreateTopic(t)
	creates := len(e.tg.Calls("createForumTopic"))
	e.waitText(topic, "Ready to recreate")
	neutral := capturedCodexNeutralScreen(conv.CWD)
	quit := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  gpt-5-codex default · " + filepath.Dir(conv.CWD) + "/\n  " + filepath.Base(conv.CWD)
	e.setScreen(neutral)
	e.setStatus("idle", "")
	e.say(topic, "/recreate")
	e.waitFor("one literal /quit paste", func() bool { return len(e.pastes()) != 0 })
	if keys := e.keys(); len(keys) != 0 {
		t.Fatalf("keys before exact /quit prompt = %q", keys)
	}
	intent, ok, err := e.peek().Get(context.Background(), fmt.Sprintf("recreate_operation:%d", conv.ThreadID))
	if err != nil || !ok || !strings.Contains(intent, `"phase":"exit_sent"`) {
		t.Fatalf("durable exit intent missing at paste: found=%v err=%v", ok, err)
	}
	e.setScreen(quit)
	e.waitFor("one Enter submits the captured /quit selection", func() bool { return len(e.keys()) != 0 })
	if !slices.Equal(e.keys(), []string{"enter"}) || !slices.Equal(e.pastes(), []string{"/quit"}) {
		t.Fatalf("Codex exit input: keys=%q pastes=%q", e.keys(), e.pastes())
	}

	e.fake.On([]string{"window", "new"}, `{"window_id":"W2","block_ids":["B2"]}`, 0)
	setRecreateCodexBlocks(e, true)
	setRecreateCodexProcess(e, "B2", conv.CWD, launch.Executable, 6161)
	e.fake.On([]string{"block", "call", "-s", rexSess, "-b", rexBlock, "process"}, `{"last_exit":{"exit_code":0}}`, 0)
	e.waitFor("one exact Codex resume tab", func() bool { return e.rexCommand("window", "new") != nil })
	want := append([]string{"window", "new", "--session=" + rexSess, "--cwd=" + conv.CWD,
		"--shell=none", "--focus=false", "--json", "--keep-open", "recreate · codex", "--"}, launch.ResumeArgv(conv.NativeID)...)
	if got := e.rexCommand("window", "new"); !slices.Equal(got, want) {
		t.Fatalf("Codex resume argv = %q, want %q", got, want)
	}

	st := e.peek()
	e.waitFor("replacement Codex block and PID were pinned", func() bool {
		text, found, err := st.Get(t.Context(), fmt.Sprintf("recreate_operation:%d", conv.ThreadID))
		return err == nil && found && strings.Contains(text, `"new_block":"B2"`)
	})
	proof, found, err := st.Get(t.Context(), "keep_open:physical-host:"+rexSess+":B2")
	if err != nil || !found || !strings.Contains(proof, launch.Fingerprint()) || !strings.Contains(proof, `"pid":6161`) {
		t.Fatalf("replacement managed Codex provenance = %q, found=%v err=%v", proof, found, err)
	}
	// The exact replacement PID is visible, but it is not yet a trusted idle
	// target. Keep the optional status probe input-free while the natural hook
	// arrives; a missing idle proof must not preempt the exact hook adoption.
	setRecreateCodexStatus(e, "B2", 6161, "working")
	spoolRecreateCodex(e, "B2", "resume", conv)
	e.waitText(topic, "Codex resumed the same session")
	thread, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || thread.Status != store.ThreadLive || thread.CurrentConversationID != conv.ID {
		t.Fatalf("original topic after recreate = %+v, found=%v err=%v", thread, ok, err)
	}
	resumed, err := e.peek().Conversation(context.Background(), conv.ID)
	if err != nil || resumed.NativeID != conv.NativeID || resumed.Transcript != conv.Transcript || resumed.CWD != conv.CWD {
		t.Fatalf("resumed conversation identity = %+v, err=%v", resumed, err)
	}
	pane, ok, err := e.peek().PaneByBlock(context.Background(), "local", "B2")
	if err != nil || !ok || pane.ConversationID != conv.ID || pane.PID != 6161 || pane.Source != store.SourceHook {
		t.Fatalf("replacement Codex pane = %+v, found=%v err=%v", pane, ok, err)
	}
	if e.countText(topic, "Ready to recreate") != 1 || len(e.tg.Calls("createForumTopic")) != creates ||
		len(e.tg.Calls("closeForumTopic")) != 0 || e.countRex("window", "new") != 1 {
		t.Fatal("Codex recreate replayed transcript history, changed the original topic, or launched more than once")
	}
	if !slices.Equal(e.pastes(), []string{"/quit"}) || !slices.Equal(e.keys(), []string{"enter"}) {
		t.Fatalf("a status probe without exact idle proof sent input: pastes=%q keys=%q", e.pastes(), e.keys())
	}
}

func TestRecreateCodexStatusCardAdoptsWithoutHook(t *testing.T) {
	e, topic, conv, launch := managedCodexRecreateTopic(t)
	startRecreateCodexReplacement(t, e, topic, conv, launch)
	setRecreateCodexStatus(e, "B2", 6161, "idle")

	e.waitFor("one literal /status paste", func() bool { return len(e.pastes()) == 2 })
	if !slices.Equal(e.pastes(), []string{"/quit", "/status"}) {
		t.Fatalf("Codex status input was replayed or changed: pastes=%q", e.pastes())
	}
	e.setScreen(capturedCodexStatusMenu(conv.CWD))
	e.waitFor("one Enter submits the selected /status command", func() bool { return len(e.keys()) == 2 })
	e.setScreen("Session: " + conv.NativeID + "\n" + capturedCodexNeutralScreen(conv.CWD))
	e.waitText(topic, "Codex resumed the same session")

	thread, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || thread.Status != store.ThreadLive || thread.CurrentConversationID != conv.ID {
		t.Fatalf("original topic after verified status adoption = %+v, found=%v err=%v", thread, ok, err)
	}
	pane, ok, err := e.peek().PaneByBlock(context.Background(), "local", "B2")
	if err != nil || !ok || pane.ConversationID != conv.ID || pane.PID != 6161 || pane.Source != store.SourceVerifiedStatus {
		t.Fatalf("verified status replacement pane = %+v, found=%v err=%v", pane, ok, err)
	}
	if len(e.pastes()) != 2 || len(e.keys()) != 2 || e.countRex("window", "new") != 1 {
		t.Fatalf("status adoption replayed input or launch: pastes=%q keys=%q launches=%d", e.pastes(), e.keys(), e.countRex("window", "new"))
	}
}

func TestRecreateCodexRejectsFalseStatusCardWithoutHook(t *testing.T) {
	e, topic, conv, launch := managedCodexRecreateTopic(t)
	startRecreateCodexReplacement(t, e, topic, conv, launch)
	setRecreateCodexStatus(e, "B2", 6161, "idle")

	e.waitFor("one literal /status paste", func() bool { return len(e.pastes()) == 2 })
	e.setScreen(capturedCodexStatusMenu(conv.CWD))
	e.waitFor("one Enter submits the selected /status command", func() bool { return len(e.keys()) == 2 })
	wrongID := "00000000-0000-4000-8000-000000000121"
	e.setScreen("Session: " + wrongID + "\n" + capturedCodexNeutralScreen(conv.CWD))
	e.waitText(topic, "started in a new tab, but the exact native session and transcript were not confirmed")

	thread, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || thread.Status != store.ThreadOffline || thread.CurrentConversationID != conv.ID {
		t.Fatalf("false status card changed the original topic = %+v, found=%v err=%v", thread, ok, err)
	}
	pane, ok, err := e.peek().PaneByBlock(context.Background(), "local", "B2")
	if err != nil || !ok || pane.ConversationID != 0 || pane.Source != "" {
		t.Fatalf("false status card attached its replacement = %+v, found=%v err=%v", pane, ok, err)
	}
	if !slices.Equal(e.pastes(), []string{"/quit", "/status"}) || !slices.Equal(e.keys(), []string{"enter", "enter"}) || e.countRex("window", "new") != 1 {
		t.Fatalf("false status card caused replay: pastes=%q keys=%q launches=%d", e.pastes(), e.keys(), e.countRex("window", "new"))
	}
}

func TestRecreateCodexHookCanConfirmAfterOneStatusProbe(t *testing.T) {
	e, topic, conv, launch := managedCodexRecreateTopic(t)
	startRecreateCodexReplacement(t, e, topic, conv, launch)
	setRecreateCodexStatus(e, "B2", 6161, "idle")
	e.waitFor("the one literal /status paste", func() bool {
		return slices.Equal(e.pastes(), []string{"/quit", "/status"})
	})

	spoolRecreateCodex(e, "B2", "resume", conv)
	e.waitText(topic, "Codex resumed the same session")
	thread, ok, err := e.peek().ThreadByTopic(context.Background(), chatID, topic)
	if err != nil || !ok || thread.Status != store.ThreadLive || thread.CurrentConversationID != conv.ID {
		t.Fatalf("hook after one status probe did not resume the original topic: thread=%+v found=%v err=%v", thread, ok, err)
	}
	pane, ok, err := e.peek().PaneByBlock(context.Background(), "local", "B2")
	if err != nil || !ok || pane.ConversationID != conv.ID || pane.Source != store.SourceHook {
		t.Fatalf("hook after one status probe did not verify the replacement: pane=%+v found=%v err=%v", pane, ok, err)
	}
	if !slices.Equal(e.pastes(), []string{"/quit", "/status"}) || !slices.Equal(e.keys(), []string{"enter"}) || e.countRex("window", "new") != 1 {
		t.Fatalf("hook after status probe caused repeated input or launch: pastes=%q keys=%q launches=%d", e.pastes(), e.keys(), e.countRex("window", "new"))
	}
}
