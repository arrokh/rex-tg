package daemon

import (
	"strings"
	"testing"

	"rex-tg/internal/registry"
	"rex-tg/internal/store"
)

func TestWaitNoticeRecoveryCommand(t *testing.T) {
	q := []store.Inbound{{Kind: "text", Body: "/example switch"}, {Kind: "text", Body: "Continue"}}
	for _, reason := range []string{registry.ReasonError, registry.ReasonWorking} {
		got := waitNoticeFor(waitNotice(reason, false), q)
		if !strings.Contains(got, "Cancel all cancels every waiting message") || strings.Contains(got, "recover from an error") != (reason == registry.ReasonError) {
			t.Fatal(got)
		}
	}
	if strings.Contains(waitNoticeFor(waitIdle, q[:1]), "Cancel all") || strings.Contains(waitNoticeFor(waitIdle, q[1:]), "Do not enter") {
		t.Fatal("unexpected command hint")
	}
}

func TestWaitNoticeListsEscapedTruncatedMessagePreviews(t *testing.T) {
	long := strings.Repeat("a", 26)
	got := waitNoticeFor(waitIdle, []store.Inbound{
		{Body: "first\n  <message>"},
		{Body: long},
	})
	want := "⏳ 2 messages wait until the agent is idle." +
		"\n- Message 1: first &lt;message&gt;" +
		"\n- Message 2: " + strings.Repeat("a", 25) + "…"
	if got != want {
		t.Fatalf("notice = %q, want %q", got, want)
	}
}

func TestQueuedPreviewTruncatesByRune(t *testing.T) {
	got := queuedPreview(strings.Repeat("界", 26))
	want := strings.Repeat("界", 25) + "…"
	if got != want {
		t.Fatalf("preview has %d runes: %q, want %q", len([]rune(got)), got, want)
	}
}

// /rename queues the agent's own command for its session. The notice says what
// happens, not a command that the user never sent.
func TestWaitNoticeOfASessionRename(t *testing.T) {
	name := store.Inbound{Kind: kindControl, Body: "/name knb-conn"}
	got := waitNoticeFor(waitIdle, []store.Inbound{name})
	if strings.Contains(got, "/name") || strings.Contains(got, "Do not enter") || !strings.Contains(got, "give the agent's session the name knb-conn") {
		t.Errorf("one rename: %q", got)
	}
	got = waitNoticeFor(waitIdle, []store.Inbound{name, {Kind: "text", Body: "hello"}})
	if strings.Contains(got, "/name") || !strings.Contains(got, "2 messages") || !strings.Contains(got, "Message 2: hello") {
		t.Errorf("a rename and a message: %q", got)
	}
}
