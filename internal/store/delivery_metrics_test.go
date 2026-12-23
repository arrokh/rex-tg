package store

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/metrics"
)

func TestDeliveryMetricsObserveCommittedLogicalSentTransition(t *testing.T) {
	s := newStore(t)
	th, _ := topic(t, s, 101)
	now := t0
	s.now = func() time.Time { return now }

	var id int64
	var events []metrics.Event
	s.SetDeliveryMetrics(func(event metrics.Event) {
		row, err := s.OutboxRow(ctx, id)
		if err != nil {
			t.Errorf("read row from callback: %v", err)
			return
		}
		if event.State == OutboxSent && row.State != OutboxSent {
			t.Errorf("callback ran before sent state committed: %q", row.State)
		}
		events = append(events, event)
	})

	var inserted bool
	var err error
	id, inserted, err = s.Enqueue(ctx, item(th.ID, "multipart", "part one", "part two", "part three"))
	noErr(t, err)
	if !inserted || len(events) != 0 {
		t.Fatalf("enqueue inserted=%v events=%+v", inserted, events)
	}

	for i, at := range []time.Duration{5 * time.Second, 12 * time.Second, 27 * time.Second} {
		now = t0.Add(at)
		noErr(t, s.MarkPartSent(ctx, id, i, int64(500+i)))
		if i < 2 && len(events) != 0 {
			t.Fatalf("part %d emitted a logical outcome: %+v", i, events)
		}
	}
	if len(events) != 1 {
		t.Fatalf("events = %+v, want one", events)
	}
	want := metrics.Event{Action: "delivery", State: OutboxSent, PreviousState: OutboxPending, LatencyMS: 27_000}
	if events[0] != want {
		t.Fatalf("event = %+v, want %+v", events[0], want)
	}

	// Recomputing an unchanged parent must not count it again, and sent_at
	// remains the first recorded confirmation time.
	now = t0.Add(time.Minute)
	noErr(t, s.MarkPartSent(ctx, id, 2, 502))
	if len(events) != 1 {
		t.Fatalf("unchanged parent emitted another outcome: %+v", events)
	}
}

func TestDeliveryMetricsObserveRecoveredUnknownOutcomeOnce(t *testing.T) {
	s := newStore(t)
	th, _ := topic(t, s, 105)
	id := must(mustID(s.Enqueue(ctx, item(th.ID, "recovery", "first", "second"))))
	for part := 0; part < 2; part++ {
		if ok := must(s.ClaimPart(ctx, id, part, -1)); !ok {
			t.Fatalf("part %d was not claimed", part)
		}
	}

	var events []metrics.Event
	s.SetDeliveryMetrics(func(event metrics.Event) {
		row, err := s.OutboxRow(ctx, id)
		if err != nil {
			t.Errorf("read row from callback: %v", err)
			return
		}
		if event.State == OutboxUnknown && row.State != OutboxUnknown {
			t.Errorf("callback ran before unknown state committed: %q", row.State)
		}
		events = append(events, event)
	})

	parts := must(s.RecoverSending(ctx))
	if len(parts) != 2 || len(events) != 1 || events[0] != (metrics.Event{Action: "delivery", State: OutboxUnknown, PreviousState: OutboxPending, LatencyMS: -1}) {
		t.Fatalf("recovered parts=%+v events=%+v", parts, events)
	}
	if got := must(s.RecoverSending(ctx)); len(got) != 0 || len(events) != 1 {
		t.Fatalf("repeat recovery returned %+v and events %+v", got, events)
	}
}

func TestDeliveryMetricsCountStateTransitionsAndSkipOnce(t *testing.T) {
	s := newStore(t)
	th, _ := topic(t, s, 102)
	var events []metrics.Event
	s.SetDeliveryMetrics(func(event metrics.Event) { events = append(events, event) })

	skip := item(th.ID, "skip", "not sent")
	skip.Skip = true
	_, inserted, err := s.Enqueue(ctx, skip)
	noErr(t, err)
	if !inserted {
		t.Fatal("skip was not inserted")
	}
	_, inserted, err = s.Enqueue(ctx, skip)
	noErr(t, err)
	if inserted || len(events) != 1 || events[0] != (metrics.Event{Action: "delivery", State: OutboxSkipped, LatencyMS: -1}) {
		t.Fatalf("duplicate skip events: inserted=%v events=%+v", inserted, events)
	}

	id := must(mustID(s.Enqueue(ctx, item(th.ID, "unknown-then-failed", "answer"))))
	noErr(t, s.MarkPartUnknown(ctx, id, 0))
	noErr(t, s.MarkPartUnknown(ctx, id, 0)) // an unchanged logical state is not another transition
	if resent := must(s.ResendPart(ctx, id, 0)); !resent {
		t.Fatal("unknown part was not reset")
	}
	noErr(t, s.MarkPartUnknown(ctx, id, 0))
	if resent := must(s.ResendPart(ctx, id, 0)); !resent {
		t.Fatal("second unknown part was not reset")
	}
	noErr(t, s.MarkPartFailed(ctx, id, 0, "synthetic failure"))
	noErr(t, s.MarkPartFailed(ctx, id, 0, "synthetic failure"))

	want := []metrics.Event{
		{Action: "delivery", State: OutboxSkipped, LatencyMS: -1},
		{Action: "delivery", State: OutboxUnknown, PreviousState: OutboxPending, LatencyMS: -1},
		{Action: "delivery_resolution", State: "resent", PreviousState: OutboxUnknown},
		{Action: "delivery", State: OutboxUnknown, PreviousState: OutboxPending, LatencyMS: -1},
		{Action: "delivery_resolution", State: "resent", PreviousState: OutboxUnknown},
		{Action: "delivery", State: OutboxFailed, PreviousState: OutboxPending, LatencyMS: -1},
	}
	if len(events) != len(want) {
		t.Fatalf("events = %+v, want %+v", events, want)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("event %d = %+v, want %+v", i, events[i], want[i])
		}
	}
}

func TestDeliveryMetricsAreNotEmittedForRolledBackInsert(t *testing.T) {
	s := newStore(t)
	th, _ := topic(t, s, 103)
	events := 0
	s.SetDeliveryMetrics(func(metrics.Event) { events++ })

	skip := item(th.ID, "rollback-skip", "not sent")
	skip.Skip = true
	bad := item(th.ID, "bad", "invalid format")
	bad.Parts[0].Format = "invalid"
	if _, err := s.CommitBatch(ctx, Cursor{Transcript: "/synthetic", DevIno: "1:2", Offset: 1, UpdatedAt: t0}, []OutboxItem{skip, bad}); err == nil {
		t.Fatal("batch with invalid part succeeded")
	}
	if events != 0 {
		t.Fatalf("rolled-back transaction emitted %d events", events)
	}
	if _, found, err := s.OutboxIDByKey(ctx, th.ID, skip.Key); err != nil || found {
		t.Fatalf("rolled-back skip exists: found=%v err=%v", found, err)
	}
}

func TestDashboardGaugesCountCurrentActiveTurnsWithoutSnapshotContent(t *testing.T) {
	s := newStore(t)
	active, _ := topic(t, s, 106)
	ending, _ := topic(t, s, 107)
	noErr(t, s.Set(ctx, "turn:"+strconv.FormatInt(active.ID, 10), `{"phase":"active","commentary":"SYNTHETIC_PRIVATE_TURN"}`))
	noErr(t, s.Set(ctx, "turn:"+strconv.FormatInt(ending.ID, 10), `{"phase":"ending"}`))

	got, err := s.DashboardGauges(ctx)
	noErr(t, err)
	if got.ActiveTurns != 2 {
		t.Fatalf("active turns = %d, want 2", got.ActiveTurns)
	}
	encoded, err := json.Marshal(got)
	noErr(t, err)
	if strings.Contains(string(encoded), "SYNTHETIC_PRIVATE_TURN") || strings.Contains(string(encoded), strconv.FormatInt(active.ID, 10)) {
		t.Fatalf("gauge contains turn content or identifier: %s", encoded)
	}
}

func TestDashboardGaugesCountLogicalQueues(t *testing.T) {
	s := newStore(t)
	th, _ := topic(t, s, 104)
	for i, state := range []string{InboundQueued, InboundQueued, InboundTyping, InboundDelivered} {
		_, err := s.InsertInbound(ctx, Inbound{
			UpdateID: int64(i + 1), ChatID: th.ChatID, FromID: 9, Kind: "text", Body: "synthetic",
			ThreadID: th.ID, State: state, CreatedAt: t0,
		})
		noErr(t, err)
	}

	must(mustID(s.Enqueue(ctx, item(th.ID, "pending", "one"))))
	sending := must(mustID(s.Enqueue(ctx, item(th.ID, "sending", "one", "two"))))
	if ok := must(s.ClaimPart(ctx, sending, 0, -1)); !ok {
		t.Fatal("first sending part was not claimed")
	}
	if ok := must(s.ClaimPart(ctx, sending, 1, -1)); !ok {
		t.Fatal("second sending part was not claimed")
	}
	unknown := must(mustID(s.Enqueue(ctx, item(th.ID, "unknown", "one"))))
	noErr(t, s.MarkPartUnknown(ctx, unknown, 0))
	failed := must(mustID(s.Enqueue(ctx, item(th.ID, "failed", "one"))))
	noErr(t, s.MarkPartFailed(ctx, failed, 0, "synthetic failure"))
	sent := must(mustID(s.Enqueue(ctx, item(th.ID, "sent", "one"))))
	noErr(t, s.MarkPartSent(ctx, sent, 0, 505))
	skipped := item(th.ID, "skipped", "one")
	skipped.Skip = true
	must(mustID(s.Enqueue(ctx, skipped)))

	got, err := s.DashboardGauges(ctx)
	noErr(t, err)
	want := metrics.Gauges{Queued: 2, Typing: 1, Pending: 1, Sending: 1, Unknown: 1, Failed: 1}
	if got != want {
		t.Fatalf("gauges = %+v, want %+v", got, want)
	}
}
