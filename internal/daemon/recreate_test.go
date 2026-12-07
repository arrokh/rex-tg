package daemon

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"

	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

func TestDelayedOfflineEventDoesNotCloseResumedTopic(t *testing.T) {
	ctx := context.Background()
	st, th, conv, pane := deletedTopicFixture(t)
	if err := st.SetPaneOccupant(ctx, pane.ID, 0, 0, "", ""); err != nil {
		t.Fatal(err)
	}
	if changed, err := st.SetThreadStatusIf(ctx, th.ID, store.ThreadLive, store.ThreadOffline); err != nil || !changed {
		t.Fatalf("record offline registry event: changed=%v err=%v", changed, err)
	}
	stale := registry.Change{
		Kind: registry.TopicOffline, PaneID: pane.ID, ConversationID: conv.ID,
		ThreadID: th.ID, Reason: registry.ReasonAgentExited,
	}

	// The exact conversation resumes before the core consumes its old offline event.
	if err := st.SetPaneOccupant(ctx, pane.ID, conv.ID, pane.PID+1, pane.ProcessName, store.SourceHook); err != nil {
		t.Fatal(err)
	}
	if changed, err := st.SetThreadStatusIf(ctx, th.ID, store.ThreadOffline, store.ThreadLive); err != nil || !changed {
		t.Fatalf("record exact resume: changed=%v err=%v", changed, err)
	}
	d := &daemon{ctx: ctx, st: st, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	d.topicOffline(stale)

	got, err := st.Thread(ctx, th.ID)
	if err != nil || got.Status != store.ThreadLive || got.CurrentConversationID != conv.ID {
		t.Fatalf("delayed offline event changed resumed topic: %+v err=%v", got, err)
	}
	if _, ok, err := st.Get(ctx, topicClosePendingKey(th.ID)); err != nil || ok {
		t.Fatalf("delayed offline event scheduled a close: pending=%v err=%v", ok, err)
	}
}

func TestPiResumeCommandUsesExactTranscript(t *testing.T) {
	launch := []string{"pi", "--mode", "auto"}
	got := piResumeCommand(launch, "/sessions/exact.jsonl")
	want := []string{"pi", "--mode", "auto", "--session", "/sessions/exact.jsonl"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resume argv = %q, want %q", got, want)
	}
	got[0] = "changed"
	if launch[0] != "pi" {
		t.Fatalf("builder modified configured launch argv: %q", launch)
	}
}

func TestPiNeutralEmptyPrompt(t *testing.T) {
	for name, screen := range map[string]string{
		"plain empty prompt":                "Working complete\n> ",
		"boxed empty prompt":                "Working complete\n│ > │\n",
		"Pi 1.8 neutral editor with footer": "────────────────────────────────────────────────────────────────────────────────\n\n────────────────────────────────────────────────────────────────────────────────\n/Users/test/project\n12.8%/4.1k (auto)                                               recreate-fixture",
	} {
		t.Run(name, func(t *testing.T) {
			if !piNeutralEmptyPrompt(screen) {
				t.Fatalf("did not accept neutral prompt %q", screen)
			}
		})
	}
	for name, screen := range map[string]string{
		"empty capture":                "",
		"no prompt":                    "output only\n",
		"prompt has user input":        "Working complete\n> do not exit",
		"input plus tool text":         "Working complete\n> text",
		"open numbered prompt":         "Choose one\n  1. Yes\n  2. No\nEnter to select\n> ",
		"unknown screen below prompt":  "Working complete\n[unknown modal]\n",
		"footer without framed editor": "/Users/test/project\n12.8%/4.1k (auto) recreate-fixture",
		"typed input in framed editor": "────────────────────────────────────────────────────────────────────────────────\n\nhello────────────────────────────────────────────────────────────────────────────────\n/Users/test/project\n12.8%/4.1k (auto) recreate-fixture",
	} {
		t.Run(name, func(t *testing.T) {
			if piNeutralEmptyPrompt(screen) {
				t.Fatalf("accepted unverified screen %q", screen)
			}
		})
	}
}

func TestRecreateExitRequiresObservedProcessExit(t *testing.T) {
	for name, tc := range map[string]struct {
		proc rex.Process
		want bool
	}{
		"old process exited": {
			proc: rex.Process{Foreground: rex.ProcInfo{PID: 88, Name: "zsh"}, LastExit: &rex.Exit{Code: 0}}, want: true,
		},
		"old process still foreground": {
			proc: rex.Process{Foreground: rex.ProcInfo{PID: 42, Name: "node"}, LastExit: &rex.Exit{Code: 0}}, want: false,
		},
		"old process still ancestor": {
			proc: rex.Process{Foreground: rex.ProcInfo{PID: 88, Name: "zsh"}, Ancestors: []rex.ProcInfo{{PID: 42}}, LastExit: &rex.Exit{Code: 0}}, want: false,
		},
		"old process still child": {
			proc: rex.Process{Foreground: rex.ProcInfo{PID: 88, Name: "zsh"}, Child: &rex.ProcInfo{PID: 42}, LastExit: &rex.Exit{Code: 0}}, want: false,
		},
		"no Rex exit record": {
			proc: rex.Process{Foreground: rex.ProcInfo{PID: 88, Name: "zsh"}}, want: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := recreateExitConfirmed(tc.proc, 42); got != tc.want {
				t.Fatalf("recreateExitConfirmed = %v, want %v", got, tc.want)
			}
		})
	}
}
