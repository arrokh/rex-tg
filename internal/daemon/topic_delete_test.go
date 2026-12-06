package daemon

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
)

func TestVerifiedTopicDeletionResponse(t *testing.T) {
	api := func(method string, code int, description string) error {
		return &telegram.APIError{Method: method, Code: code, Description: description}
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"explicit topic deleted", api("editForumTopic", 400, "Bad Request: TOPIC_DELETED"), true},
		{"exact stored binding missing", api("editForumTopic", 400, "Bad Request: message thread not found"), true},
		{"topic closed", api("editForumTopic", 400, "Bad Request: TOPIC_CLOSED"), false},
		{"invalid topic id", api("editForumTopic", 400, "Bad Request: TOPIC_ID_INVALID"), false},
		{"missing text is not exact", api("editForumTopic", 400, "other: message thread not found"), false},
		{"wrong method", api("sendMessage", 400, "Bad Request: TOPIC_DELETED"), false},
		{"server failure", api("editForumTopic", 500, "TOPIC_DELETED"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := verifiedTopicDeletionResponse(tc.err); got != tc.want {
				t.Fatalf("verifiedTopicDeletionResponse(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func deletedTopicFixture(t *testing.T) (*store.Store, store.Thread, store.Conversation, store.Pane) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	conv, err := st.UpsertConversation(ctx, store.Conversation{
		Runtime: agents.Pi, NativeID: "deleted-topic", Transcript: "/tmp/deleted-topic.jsonl", CWD: "/work", FirstSeenAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	pane, err := st.UpsertPane(ctx, "local", "block:deleted-topic", "session:deleted-topic", "pane", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPaneOccupant(ctx, pane.ID, conv.ID, 123, "node", store.SourceHook); err != nil {
		t.Fatal(err)
	}
	pane, err = st.Pane(ctx, pane.ID)
	if err != nil {
		t.Fatal(err)
	}
	th, err := st.LinkTopic(ctx, 100, 77, conv.ID, "topic", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return st, th, conv, pane
}

func TestDeletedTopicDetachesAndRecordsPanePreservation(t *testing.T) {
	ctx := context.Background()
	st, th, conv, pane := deletedTopicFixture(t)
	var logs bytes.Buffer
	d := &daemon{
		ctx: ctx, st: st, events: make(chan any, 2),
		log: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	binding, ok := d.topicBinding(th.ID, conv.ID)
	if !ok {
		t.Fatal("could not capture the topic binding")
	}
	if !d.detachDeletedTopic(binding) {
		t.Fatal("verified deleted topic was not scheduled for local detachment")
	}
	value, ok, err := st.Get(ctx, topicDeletionKey(th.ID))
	if err != nil || !ok || value != topicDeletionMarker {
		t.Fatalf("deletion marker = %q, ok=%v, err=%v", value, ok, err)
	}
	if !strings.Contains(logs.String(), "compatibility blocker") || !strings.Contains(logs.String(), "preserving pane") {
		t.Fatalf("missing clear compatibility blocker log: %s", logs.String())
	}
	ev, ok := (<-d.events).(evCloseTopicLink)
	if !ok || ev.threadID != th.ID || ev.convID != conv.ID {
		t.Fatalf("detach event = %#v", ev)
	}
	gotPane, err := st.Pane(ctx, pane.ID)
	if err != nil || gotPane.ID != pane.ID || gotPane.PID != pane.PID || gotPane.ProcessName != pane.ProcessName || !gotPane.GoneAt.IsZero() {
		t.Fatalf("deleted-topic cleanup changed the pane: %+v, err=%v", gotPane, err)
	}
}

func TestDeletedTopicDetachDoesNotAffectTakeover(t *testing.T) {
	ctx := context.Background()
	st, th, first, pane := deletedTopicFixture(t)
	d := &daemon{
		ctx: ctx, st: st, events: make(chan any, 2),
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	binding, ok := d.topicBinding(th.ID, first.ID)
	if !ok {
		t.Fatal("could not capture the original topic binding")
	}
	second, err := st.UpsertConversation(ctx, store.Conversation{
		Runtime: agents.Pi, NativeID: "takeover", Transcript: "/tmp/takeover.jsonl", CWD: "/work", FirstSeenAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.TakeOver(ctx, th.ID, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPaneOccupant(ctx, pane.ID, second.ID, 456, "node", store.SourceHook); err != nil {
		t.Fatal(err)
	}
	if d.detachDeletedTopic(binding) {
		t.Fatal("a stale topic binding was detached after takeover")
	}
	if len(d.events) != 0 {
		t.Fatal("stale deletion emitted a detach event")
	}
	if _, ok, err := st.Get(ctx, topicDeletionKey(th.ID)); err != nil || ok {
		t.Fatalf("stale deletion recorded a marker: ok=%v err=%v", ok, err)
	}
	current, err := st.Thread(ctx, th.ID)
	if err != nil || current.Status != store.ThreadLive || current.CurrentConversationID != second.ID {
		t.Fatalf("takeover topic = %+v, err=%v", current, err)
	}
}
