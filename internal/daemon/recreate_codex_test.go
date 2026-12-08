package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/codex"
	"rex-tg/internal/install"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

func TestCodexRecreatePromptsRequireCapturedComposerAndSelectedQuit(t *testing.T) {
	const cwd = "/work/project"
	neutral := capturedCodexNeutralScreen(cwd)
	neutralWithoutTitle := "Worked for <1s • 09:27\n\n\n› Ask Codex to do anything\n\n  GPT-5.5 default · " + cwd + "\n  ← for agents · ? for shortcuts"
	exit := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  gpt-5-codex default · /work/\n  project"
	observedQuit := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  GPT-5.5 default · " + cwd + " · rex-tg-codex-\n  recreate-second-turn. Reply with exactly rex-c…"
	if !codexNeutralEmptyPrompt(neutral, cwd) || !codexNeutralEmptyPrompt(neutralWithoutTitle, cwd) ||
		!codexQuitPrompt(exit, cwd) || !codexQuitPrompt(observedQuit, cwd) {
		t.Fatal("did not recognize the captured native Codex composer and selected /quit")
	}
	for name, screen := range map[string]string{
		"typed composer":               strings.Replace(neutral, "› Ask Codex to do anything", "› pending", 1),
		"missing cwd":                  strings.Replace(neutral, " · "+cwd+" · ", " · ", 1),
		"wrong cwd":                    strings.Replace(neutral, cwd, "/work/other", 1),
		"unknown status":               strings.Replace(neutral, "GPT-5.5 default", "GPT-5.4 default", 1),
		"extra status field":           strings.Replace(neutral, cwd+" · ", cwd+" · extra · ", 1),
		"empty title":                  strings.Replace(neutral, cwd+" · rex-tg-codex-", cwd+" · ", 1),
		"malformed continuation":       strings.Replace(neutral, "  recreate-second-turn", "recreate-second-turn", 1),
		"extra wrapped title row":      strings.Replace(neutral, "  ← for agents", "  more title\n  ← for agents", 1),
		"warning above composer":       "⚠ 1 warning\n" + neutral,
		"unrecognized shortcut footer": strings.Replace(neutral, "  ← for agents · ? for shortcuts", "  ⏎ send   ⇧⏎ newline", 1),
		"extra modal":                  neutral + "\n  Enter to confirm",
	} {
		t.Run(name, func(t *testing.T) {
			if codexNeutralEmptyPrompt(screen, cwd) {
				t.Fatal("accepted an unrecognized neutral composer")
			}
		})
	}
	for name, screen := range map[string]string{
		"no selection":                 strings.Replace(exit, "› /quit  exit Codex", "  /quit  exit Codex", 1),
		"different command selected":   strings.Replace(exit, "› /quit  exit Codex", "› /clear  clear the conversation", 1),
		"changed completion label":     strings.Replace(exit, "exit Codex", "Exit Codex", 1),
		"wrong composer command":       strings.Replace(observedQuit, "› /quit\n\n", "› /clear\n\n", 1),
		"wrong visible CWD":            strings.Replace(observedQuit, "default · "+cwd, "default · /work/other", 1),
		"empty title":                  strings.Replace(observedQuit, " · rex-tg-codex-", " · ", 1),
		"malformed title continuation": strings.Replace(observedQuit, "  recreate-second-turn", "recreate-second-turn", 1),
		"extra control":                observedQuit + "\n  Enter to confirm",
		"warning":                      "warning: attention required\n" + observedQuit,
		"warning symbol":               "⚠ warning\n" + observedQuit,
		"alert":                        codexScreen + "\n" + observedQuit,
	} {
		t.Run("quit/"+name, func(t *testing.T) {
			if codexQuitPrompt(screen, cwd) {
				t.Fatal("accepted an unverified /quit selection screen")
			}
		})
	}
}

func capturedCodexNeutralScreen(cwd string) string {
	return "Worked for <1s • 09:27\n\n\n› Ask Codex to do anything\n\n  GPT-5.5 default · " + cwd +
		" · rex-tg-codex-\n  recreate-second-turn. Reply with exactly rex-c…\n  ← for agents · ? for shortcuts"
}

func TestCodexStatusMenuRequiresExactFreshNativeBottomSuffix(t *testing.T) {
	const cwd = "/work/project"
	neutral := capturedCodexNeutralScreen(cwd)
	menu := "Worked for <1s • 09:27\n\n› /status      show current session configuration and token usage\n" +
		"  /statusline  configure which items appear in the status line\n\n› /status\n\n  GPT-5.5 default · " + cwd +
		" · rex-tg-codex-\n  recreate-second-turn. Reply with exactly rex-c…"
	if !codexStatusProbeNeutralPrompt(neutral, cwd) || !codexStatusMenuSelected(menu, cwd, neutral) {
		t.Fatal("did not recognize the exact native /status suggestion, typed composer, and anchored title")
	}
	if codexStatusMenuUnexpectedSelection(menu, cwd, neutral) {
		t.Fatal("classified the exact native /status menu as an unexpected command")
	}

	wrongCommand := strings.Replace(menu, "› /status      show current session configuration and token usage", "› /clear      clear the conversation", 1)
	wrongCommand = strings.Replace(wrongCommand, "\n› /status\n\n  GPT-5.5", "\n› /clear\n\n  GPT-5.5", 1)
	staleThenNeutral := menu + "\n" + neutral
	arbitraryAfterMenu := menu + "\nnew prompt text"
	wrongCWD := strings.Replace(menu, "default · "+cwd, "default · /work/other", 1)
	extraSelection := strings.Replace(menu, "\n\n› /status\n\n  GPT-5.5", "\n› /status\n\n› /status\n\n  GPT-5.5", 1)
	extraControl := menu + "\nEnter to select · Esc to cancel"
	for name, screen := range map[string]string{
		"stale menu followed by current neutral composer": staleThenNeutral,
		"arbitrary text after old menu":                   arbitraryAfterMenu,
		"wrong active command":                            wrongCommand,
		"wrong CWD":                                       wrongCWD,
		"duplicate active selection":                      extraSelection,
		"extra control footer":                            extraControl,
		"unselected statusline changed to selected": strings.Replace(menu,
			"  /statusline  configure", "› /statusline configure", 1),
		"bare guessed labels": strings.Replace(menu,
			"› /status      show current session configuration and token usage\n  /statusline  configure which items appear in the status line",
			"› /status\n  /statusline", 1),
		"wrong status description":     strings.Replace(menu, "show current session configuration", "show current session options", 1),
		"wrong statusline description": strings.Replace(menu, "configure which items appear", "configure statusline items", 1),
		"description rows misaligned":  strings.Replace(menu, "› /status      show", "› /status       show", 1),
		"typed composer changed":       strings.Replace(menu, "\n› /status\n\n  GPT-5.5", "\n› /statusline\n\n  GPT-5.5", 1),
		"unknown model status":         strings.Replace(menu, "GPT-5.5 default", "GPT-5.4 default", 1),
		"changed known title":          strings.Replace(menu, "recreate-second-turn", "different-title", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if codexStatusMenuSelected(screen, cwd, neutral) {
				t.Fatal("accepted a menu that did not match the exact active native suffix")
			}
		})
	}
	if codexStatusProbeNeutralPrompt(staleThenNeutral, cwd) {
		t.Fatal("accepted a neutral pre-Paste snapshot with a stale selected command")
	}
	normalizedWhitespace := strings.Replace(menu, "configuration and token", "configuration  and token", 1)
	normalizedWhitespace = strings.Replace(normalizedWhitespace, "which items appear", "which   items appear", 1)
	if !codexStatusMenuSelected(normalizedWhitespace, cwd, neutral) {
		t.Fatal("did not normalize whitespace within the two exact native menu rows")
	}
	if !codexNeutralComposerAtBottom(staleThenNeutral, cwd, neutral) {
		t.Fatal("did not recognize the current neutral composer below stale scrollback")
	}
	if !codexStatusMenuUnexpectedSelection(wrongCommand, cwd, neutral) {
		t.Fatal("did not classify the exact active wrong-command menu as unsafe")
	}
	if codexStatusMenuUnexpectedSelection(staleThenNeutral, cwd, neutral) ||
		codexStatusMenuUnexpectedSelection(arbitraryAfterMenu, cwd, neutral) {
		t.Fatal("stale scrollback or arbitrary current text was classified as an active wrong command")
	}
	if !codexStatusActiveAlert(extraControl) {
		t.Fatal("did not recognize an active menu control footer")
	}
}

func TestCodexRecreateExitPastesOnceAndSubmitsOnlyCapturedSelection(t *testing.T) {
	const nativeID = "00000000-0000-4000-8000-000000000120"
	f := newRenameFixture(t, false, false)
	d, ctx := f.d, f.d.ctx
	d.timing.VimPoll = time.Millisecond
	d.cfg.Agents.Codex.PasteEnterDelay.Duration = time.Millisecond
	d.rules.CodexNames = []string{"codex"}
	d.home, _ = filepath.EvalSymlinks(t.TempDir())
	shim, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim, err = filepath.EvalSymlinks(shim)
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(d.home, "isolated-codex")
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := install.DefaultPaths(d.home, install.StablePath(shim, install.FileExists))
	paths.CodexHooks = filepath.Join(profile, "hooks.json")
	if _, err := install.InstallCodex(paths); err != nil {
		t.Fatal(err)
	}
	selector := filepath.Join(d.home, "codex")
	if err := os.Symlink(shim, selector); err != nil {
		t.Fatal(err)
	}
	d.cfg.Agents.Codex.Launch = []string{codex.ManagedDirect, profile, selector}
	launch, err := d.managedCodexLaunch()
	if err != nil {
		t.Fatal(err)
	}
	cwd := "/work/project"
	transcript := filepath.Join(profile, "sessions", "2026", "11", "11", "rollout-test-"+nativeID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, fmt.Appendf(nil, `{"type":"session_meta","payload":{"id":%q,"cwd":%q,"originator":"codex-tui","source":"cli"}}`+"\n", nativeID, cwd), 0o600); err != nil {
		t.Fatal(err)
	}
	conv, err := d.st.UpsertConversation(ctx, store.Conversation{Runtime: agents.Codex, NativeID: nativeID,
		Transcript: transcript, CWD: cwd, FirstSeenAt: d.now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.st.TakeOver(ctx, f.th.ID, conv.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.st.SetPaneOccupant(ctx, f.pane.ID, conv.ID, 5151, "codex", store.SourceHook); err != nil {
		t.Fatal(err)
	}
	pane, err := d.st.Pane(ctx, f.pane.ID)
	if err != nil {
		t.Fatal(err)
	}
	neutral := capturedCodexNeutralScreen(cwd)
	exit := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  gpt-5-codex default · /work/\n  project"
	r := &claudeExitRex{screen: neutral, block: pane.Block, foreground: rex.ProcInfo{
		PID: pane.PID, Name: "codex", Path: launch.Executable, Argv0: "codex", CWD: cwd,
	}}
	r.paste = func() { r.screen = exit }
	d.rx = r
	who, _ := r.Whoami(ctx)
	if err := d.rememberManagedCodex(ctx, rex.Started{SessionID: pane.Session, BlockID: pane.Block, WindowID: "W1"}, launch, who, cwd, 0); err != nil {
		t.Fatal(err)
	}
	op := recreateOperation{Version: managedCodexProvenanceVersion, Phase: recreateExitSent, Runtime: agents.Codex,
		ThreadID: f.th.ID, ChatID: f.th.ChatID, MessageThreadID: f.th.MessageThreadID, ConversationID: conv.ID, PaneID: pane.ID,
		Host: pane.Host, Session: pane.Session, Block: pane.Block, PID: pane.PID, ProcessName: pane.ProcessName,
		NativeID: nativeID, Transcript: transcript, CWD: cwd, LauncherFingerprint: launch.Fingerprint(), ExpiresAt: d.now().Add(time.Second)}
	if err := d.saveRecreateOperation(op); err != nil {
		t.Fatal(err)
	}
	unlock := d.lockPaneInput(op.Session, op.Block)
	defer unlock()
	if err := d.triggerCodexRecreateExit(ctx, op, pane, func() error { return d.checkRecreateTarget(ctx, op) }); err != nil {
		t.Fatalf("checked Codex /quit exit: %v", err)
	}
	if r.pastes != 1 || r.keys != 1 {
		t.Fatalf("Codex exit input = pastes %d, keys %d", r.pastes, r.keys)
	}
	draftKey, draftFence := codexRecreateDraftKeys(op.Block)
	for _, key := range []string{draftKey, draftFence} {
		if _, found, err := d.st.Get(ctx, key); err != nil || !found {
			t.Fatalf("Codex partially-pasted-draft guard missing at %q: found=%v err=%v", key, found, err)
		}
	}
	if !errors.Is(d.checkCodexRecreateDraft(ctx, op.Session, op.Block), errCodexRecreateDraft) {
		t.Fatal("possible /quit draft did not block further pane input")
	}
}
