package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
	"rex-tg/internal/install"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

func TestClaudeNeutralEmptyPrompt(t *testing.T) {
	rule := strings.Repeat("─", 80)
	frame := rule + "\n❯\u00a0\n" + rule + "\n  "
	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"empty":              {frame + "? for shortcuts", true},
		"manual mode":        {frame + "⏸ manual mode on · ? for shortcuts · ← for agents", true},
		"auto mode":          {frame + "⏵⏵ auto mode on (shift+tab to cycle) · ← for agents", true},
		"auto no agents":     {frame + "⏵⏵ auto mode on (shift+tab to cycle)", false},
		"auto altered":       {frame + "⏵⏵ auto mode on (tab to cycle) · ← for agents", false},
		"auto pending text":  {strings.Replace(frame, "❯\u00a0", "❯\u00a0draft", 1) + "⏵⏵ auto mode on (shift+tab to cycle) · ← for agents", false},
		"auto without frame": {"❯\u00a0\n  ⏵⏵ auto mode on (shift+tab to cycle) · ← for agents", false},
		"auto modal":         {frame + "⏵⏵ auto mode on (shift+tab to cycle) · ← for agents\n  Enter to confirm", false},
		"user input":         {strings.Replace(frame, "❯\u00a0", "❯\u00a0draft", 1) + "? for shortcuts", false},
		"spaces":             {strings.Replace(frame, "❯\u00a0", "❯\u00a0  ", 1) + "? for shortcuts", false},
		"working":            {frame + "esc to interrupt", false},
		"vim visual":         {frame + "-- VISUAL --\n  ? for shortcuts", false},
		"permission":         {"Do you want to proceed?\n❯ 1. Yes\n  2. No\n  Esc to cancel", false},
		"bare glyph":         {"❯\u00a0\n  ? for shortcuts", false},
		"modal":              {frame + "? for shortcuts\n  Enter to confirm", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := claudeNeutralEmptyPrompt(tc.screen); got != tc.want {
				t.Fatalf("neutral prompt = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClaudeExitPromptRequiresExactSelectedExit(t *testing.T) {
	rule := strings.Repeat("─", 80)
	frame := rule + "\n❯\u00a0/exit\n" + rule
	selected := "  ❯ /exit           Exit the CLI\n"
	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"selected":                    {selected + frame, true},
		"manual mode":                 {selected + "    /context     Show what fills the context\n" + frame + "\n  ⏸ manual mode on", true},
		"auto mode exact footer":      {selected + "    /context                    Show what fills the context\n" + frame + "\n  ⏵⏵ auto mode on (shift+tab to cycle)", true},
		"auto mode exact agents hint": {selected + frame + "\n  ⏵⏵ auto mode on (shift+tab to cycle) · ← for agents", true},
		"auto mode altered":           {selected + frame + "\n  ⏵⏵ auto mode on (tab to cycle)", false},
		"auto mode pending text":      {selected + strings.Replace(frame, "❯\u00a0/exit", "❯\u00a0/exitx", 1) + "\n  ⏵⏵ auto mode on (shift+tab to cycle)", false},
		"auto mode modal":             {selected + frame + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n  Enter to confirm", false},
		"auto mode altered agents":    {selected + frame + "\n  ⏵⏵ auto mode on (shift+tab to cycle) · ← for agents · Enter to confirm", false},
		"unselected":                  {"  /exit              Exit the CLI\n" + frame, false},
		"different input":             {selected + strings.Replace(frame, "/exit", "/exit now", 1), false},
		"unknown UI":                  {selected + frame + "\n  ⚠ Enter to confirm", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := claudeExitPrompt(tc.screen); got != tc.want {
				t.Fatalf("exit prompt = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVerifyRecreateTranscriptClaudeRequiresExactIdentity(t *testing.T) {
	const id = "0b0e0000-1234-4abc-9876-123456789abc"
	dir := t.TempDir()
	path := filepath.Join(dir, id+".jsonl")
	binding := store.Conversation{Runtime: agents.Claude, NativeID: id, Transcript: path, CWD: dir}
	for name, tc := range map[string]struct {
		id, cwd string
		want    bool
	}{
		"exact":         {id, dir, true},
		"different ID":  {"0b0e0000-1234-4abc-9876-abcdef000000", dir, false},
		"different CWD": {id, filepath.Join(dir, "different"), false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, fmt.Appendf(nil, `{"sessionId":%q,"cwd":%q}`+"\n", tc.id, tc.cwd), 0o600); err != nil {
				t.Fatal(err)
			}
			err := verifyRecreateTranscript(binding, claude.New())
			if (err == nil) != tc.want {
				t.Fatalf("verify transcript: err=%v want accepted=%v", err, tc.want)
			}
		})
	}
}

type claudeExitRex struct {
	targetRex
	foreground rex.ProcInfo
	block      string
	screen     string
	captures   int
	pasteErr   error
	onCapture  func(int)
}

func (r *claudeExitRex) Process(context.Context, string, string) (rex.Process, error) {
	child := r.foreground
	return rex.Process{Foreground: r.foreground, Child: &child}, nil
}

func (r *claudeExitRex) Whoami(context.Context) (rex.Whoami, error) {
	who := rex.Whoami{InstanceID: "instance", HostID: "physical"}
	uid := os.Getuid()
	who.Principal.Kind, who.Principal.Transport, who.Principal.UID = "peer", "unix", &uid
	return who, nil
}

func (r *claudeExitRex) Blocks(context.Context, string) ([]rex.Block, error) {
	return []rex.Block{{ID: r.block, WindowID: "W1", HostID: "physical"}}, nil
}

func (r *claudeExitRex) Capture(context.Context, string, string) (string, error) {
	r.captures++
	if r.onCapture != nil {
		r.onCapture(r.captures)
	}
	return r.screen, nil
}

func (r *claudeExitRex) Paste(_ context.Context, _, _, _ string) error {
	r.pastes++
	if r.paste != nil {
		r.paste()
	}
	return r.pasteErr
}

func TestClaudeRecreateExitRechecksScreenTargetAndDurableIntent(t *testing.T) {
	const native = "0b0e0000-1234-4abc-9876-123456789abc"
	rule := strings.Repeat("─", 80)
	neutral := rule + "\n❯\u00a0\n" + rule + "\n? for shortcuts"
	exit := "  ❯ /exit  Exit the CLI\n" + rule + "\n❯\u00a0/exit\n" + rule
	for _, change := range []string{"nonneutral", "foreground", "launcher", "binding", "missing operation", "missing draft", "malformed draft", "lost paste reply and block move", "legacy draft after block move"} {
		t.Run(change, func(t *testing.T) {
			f := newRenameFixture(t, false, false)
			d, ctx := f.d, f.d.ctx
			d.timing.VimPoll = time.Millisecond
			d.cfg.Agents.Claude.PasteEnterDelay.Duration = time.Millisecond
			d.rules.ClaudeArgv0 = []string{"claude"}
			var err error
			d.home, err = filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			bin, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			bin, err = filepath.EvalSymlinks(bin)
			if err != nil {
				t.Fatal(err)
			}
			paths := install.DefaultPaths(d.home, bin)
			if _, err := install.InstallClaude(paths); err != nil {
				t.Fatal(err)
			}
			profile := filepath.Dir(paths.ClaudeSettings)
			d.cfg.Agents.Claude.Launch = []string{claude.ManagedDirect, profile, bin}
			launch, err := d.managedClaudeLaunch()
			if err != nil {
				t.Fatal(err)
			}
			project := filepath.Join(profile, "projects", "-synthetic")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			transcript := filepath.Join(project, native+".jsonl")
			if err := os.WriteFile(transcript, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			conv, err := d.st.UpsertConversation(ctx, store.Conversation{Runtime: agents.Claude, NativeID: native,
				Transcript: transcript, CWD: "/synthetic", FirstSeenAt: d.now()})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.st.TakeOver(ctx, f.th.ID, conv.ID); err != nil {
				t.Fatal(err)
			}
			if err := d.st.SetPaneOccupant(ctx, f.pane.ID, conv.ID, 5151, "2.1.302", store.SourceHook); err != nil {
				t.Fatal(err)
			}
			pane, err := d.st.Pane(ctx, f.pane.ID)
			if err != nil {
				t.Fatal(err)
			}
			op := recreateOperation{Version: managedClaudeProvenanceVersion, Phase: recreateExitSent, Runtime: agents.Claude, ThreadID: f.th.ID,
				ChatID: f.th.ChatID, MessageThreadID: f.th.MessageThreadID, ConversationID: conv.ID, PaneID: pane.ID,
				Host: pane.Host, Session: pane.Session, Block: pane.Block, PID: pane.PID, ProcessName: pane.ProcessName,
				NativeID: conv.NativeID, Transcript: conv.Transcript, CWD: conv.CWD, LauncherFingerprint: launch.Fingerprint(), ExpiresAt: d.now().Add(time.Second)}
			if err := d.saveRecreateOperation(op); err != nil {
				t.Fatal(err)
			}
			draftKey, fenceKey := claudeRecreateDraftKeys(op.Block)
			r := &claudeExitRex{screen: neutral, block: pane.Block, foreground: rex.ProcInfo{PID: pane.PID, Name: pane.ProcessName, Path: launch.Executable, Argv0: "claude", CWD: conv.CWD}}
			d.rx = r
			who, _ := r.Whoami(ctx)
			if err := d.rememberManagedClaude(ctx, rex.Started{SessionID: pane.Session, BlockID: pane.Block, WindowID: "W1"}, launch, who, conv.CWD, 0); err != nil {
				t.Fatal(err)
			}
			if change == "legacy draft after block move" {
				legacyKey, legacyFence := claudeRecreateLegacyDraftKeys(op.Session, op.Block)
				body, err := json.Marshal(op)
				if err != nil {
					t.Fatal(err)
				}
				if err := d.st.Set(ctx, legacyKey, string(body)); err != nil {
					t.Fatal(err)
				}
				if err := d.st.Set(ctx, legacyFence, string(body)); err != nil {
					t.Fatal(err)
				}
				r.screen = exit
				moved, err := d.st.UpsertPane(ctx, pane.Host, pane.Block, "session:moved", "", d.now())
				if err != nil {
					t.Fatal(err)
				}
				unlock, err := d.beginPaneInput(ctx, moved.Session, moved.Block)
				if unlock != nil {
					unlock()
				}
				if !errors.Is(err, errClaudeRecreateDraft) {
					t.Fatalf("legacy draft after session move: err=%v", err)
				}
				for _, key := range []string{draftKey, fenceKey} {
					if _, found, err := d.st.Get(ctx, key); err != nil || !found {
						t.Fatalf("legacy guard was not migrated: key=%q found=%v err=%v", key, found, err)
					}
				}
				return
			}
			r.paste = func() {
				for _, key := range []string{draftKey, fenceKey} {
					if _, found, err := d.st.Get(ctx, key); err != nil || !found {
						t.Fatalf("guard not durable at Paste: key=%q found=%v err=%v", key, found, err)
					}
				}
				r.screen = exit
				if change == "lost paste reply and block move" {
					r.pasteErr = errors.New("paste reply was lost")
				}
				if change == "launcher" {
					d.cfg.Agents.Claude.Launch = []string{"claude"}
				}
			}
			r.onCapture = func(n int) {
				if change == "nonneutral" && n == 1 {
					r.screen = strings.Replace(neutral, "❯\u00a0", "❯\u00a0new input", 1)
				}
				// The stable exact /exit capture and slow checks already passed.
				// The final foreground/binding check must catch a target change.
				if n != 4 {
					return
				}
				var err error
				switch change {
				case "foreground":
					r.foreground.PID++
				case "binding":
					err = d.st.TakeOver(ctx, f.th.ID, f.conv.ID)
				case "missing operation":
					err = d.st.Delete(ctx, recreateOperationKey(op.ThreadID))
				case "missing draft":
					err = d.st.Delete(ctx, draftKey)
				case "malformed draft":
					err = d.st.Set(ctx, draftKey, `{}`)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			unlock := d.lockPaneInput(op.Session, op.Block)
			defer unlock()
			err = d.triggerClaudeRecreateExit(ctx, op, pane, func() error { return d.checkRecreateTarget(ctx, op) })
			if err == nil || r.keys != 0 {
				t.Fatalf("changed %s allowed Enter: err=%v, keys=%d", change, err, r.keys)
			}
			if change == "nonneutral" && (!errors.Is(err, errClaudeNeutralBeforeExit) || r.pastes != 0) {
				t.Fatalf("nonneutral editor before Paste: err=%v, pastes=%d", err, r.pastes)
			}
			if change != "nonneutral" && r.pastes != 1 {
				t.Fatalf("expected one paste before change, got %d (err=%v)", r.pastes, err)
			}
			if change != "nonneutral" && !errors.Is(d.checkClaudeRecreateDraft(ctx, op.Session, op.Block), errClaudeRecreateDraft) {
				t.Fatal("uncertain draft stopped blocking subsequent input")
			}
			if change == "lost paste reply and block move" {
				moved, err := d.st.UpsertPane(ctx, pane.Host, pane.Block, "session:moved", "", d.now())
				if err != nil {
					t.Fatal(err)
				}
				if !errors.Is(d.checkClaudeRecreateDraft(ctx, moved.Session, moved.Block), errClaudeRecreateDraft) {
					t.Fatal("lost Paste reply guard did not follow the moved Rex block")
				}
			}
		})
	}
}

func TestClaudePaneInputLockUsesStableBlockID(t *testing.T) {
	d := &daemon{}
	unlock := d.lockPaneInput("session:old", "block:1")
	first, ok := d.paneInputLocks.Load("block:1")
	unlock()
	if !ok {
		t.Fatal("input lock was not recorded")
	}
	unlock = d.lockPaneInput("session:moved", "block:1")
	defer unlock()
	second, ok := d.paneInputLocks.Load("block:1")
	if !ok || first != second {
		t.Fatal("session move created a second input lock for the Rex block")
	}
}
