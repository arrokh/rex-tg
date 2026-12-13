package registry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/store"
)

func TestRecentMessagesReadsVerifiedConversationAndKeepsOnlyConversationText(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.home, "session.jsonl")
	var transcript strings.Builder
	fmt.Fprintln(&transcript, `{"type":"session","id":"session-1","cwd":"/w/proj"}`)
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&transcript, `{"type":"message","id":"user-%d","timestamp":"2026-11-11T10:00:00Z","message":{"role":"user","content":"prompt %d"}}%s`, i, i, "\n")
		fmt.Fprintf(&transcript, `{"type":"message","id":"think-%d","message":{"role":"assistant","content":[{"type":"thinking","thinking":"private reasoning"}],"stopReason":"stop"}}%s`, i, "\n")
		fmt.Fprintf(&transcript, `{"type":"message","id":"tool-%d","message":{"role":"assistant","content":[{"type":"toolCall","id":"call-%d","name":"bash","arguments":{"command":"private command"}}],"stopReason":"toolUse"}}%s`, i, i, "\n")
		fmt.Fprintf(&transcript, `{"type":"message","id":"assistant-%d","timestamp":"2026-11-11T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"answer %d"}],"stopReason":"stop"}}%s`, i, i, "\n")
	}
	secret := "sk-" + strings.Repeat("a", 32)
	fmt.Fprintf(&transcript, `{"type":"message","id":"last","message":{"role":"assistant","content":[{"type":"text","text":"%s"}],"stopReason":"stop"}}%s`, secret, "\n")
	if err := os.WriteFile(path, []byte(transcript.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	conv, err := e.st.UpsertConversation(e.ctx, store.Conversation{
		Runtime: agents.Pi, NativeID: "session-1", Transcript: path, CWD: "/w/proj",
		FirstSeenAt: time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := e.reg.RecentMessages(e.ctx, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxPeekMessages {
		t.Fatalf("messages = %d, want %d: %+v", len(got), maxPeekMessages, got)
	}
	if got[0].Role != "assistant" || got[0].Text != "answer 7" {
		t.Errorf("first retained message = %+v", got[0])
	}
	if got[len(got)-2].Role != "assistant" || got[len(got)-2].Text != "answer 11" {
		t.Errorf("penultimate message = %+v", got[len(got)-2])
	}
	if got[len(got)-1].Role != "assistant" || strings.Contains(got[len(got)-1].Text, secret) {
		t.Errorf("last message was not redacted: %+v", got[len(got)-1])
	}
	for _, m := range got {
		if strings.Contains(m.Text, "private reasoning") || strings.Contains(m.Text, "private command") {
			t.Errorf("peek included internal content: %+v", m)
		}
	}
}

func TestRecentMessagesRejectsTranscriptForDifferentSession(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.home, "replaced.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"session","id":"replacement","cwd":"/w/proj"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conv, err := e.st.UpsertConversation(e.ctx, store.Conversation{
		Runtime: agents.Pi, NativeID: "expected", Transcript: path, CWD: "/w/proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.RecentMessages(context.Background(), conv.ID); err == nil {
		t.Fatal("history for a replacement session was returned")
	}
}

func TestRecentMessagesRejectsTranscriptWhenHeaderScanExceedsLimit(t *testing.T) {
	e := newEnv(t)
	path := filepath.Join(e.home, "overlong-header.jsonl")
	var transcript strings.Builder
	fmt.Fprintln(&transcript, `{"type":"session","id":"session-1","cwd":"/w/proj"}`)
	fmt.Fprintf(&transcript, `{"type":"session_info","name":"%s"}`+"\n", strings.Repeat("x", maxPeekHeaderBytes))
	fmt.Fprintln(&transcript, `{"type":"message","id":"user-1","message":{"role":"user","content":"prompt"}}`)
	fmt.Fprintln(&transcript, `{"type":"message","id":"assistant-1","message":{"role":"assistant","content":[{"type":"text","text":"answer"}]}}`)
	if err := os.WriteFile(path, []byte(transcript.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	conv, err := e.st.UpsertConversation(e.ctx, store.Conversation{
		Runtime: agents.Pi, NativeID: "session-1", Transcript: path, CWD: "/w/proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.RecentMessages(e.ctx, conv.ID); err == nil {
		t.Fatal("a transcript with an over-budget header scan was accepted")
	}
}

func TestRecentMessagesRejectsNonRegularTranscript(t *testing.T) {
	e := newEnv(t)
	conv, err := e.st.UpsertConversation(e.ctx, store.Conversation{
		Runtime: agents.Pi, NativeID: "session-1", Transcript: e.home, CWD: "/w/proj",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.reg.RecentMessages(e.ctx, conv.ID); !errors.Is(err, errPeekUnavailable) {
		t.Fatalf("directory transcript error = %v, want unavailable", err)
	}
}
