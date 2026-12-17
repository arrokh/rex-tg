package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/inbound"
	"rex-tg/internal/sender"
	"rex-tg/internal/store"
)

// deliveryDaemon is a storeDaemon with the core-loop maps pump,
// onPrepared, and tickSchedules touch, plus one live topic.
func deliveryDaemon(t *testing.T) (*daemon, store.Thread, time.Time) {
	t.Helper()
	d := storeDaemon(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	d.snd = sender.New(d.st, nil, sender.Options{})
	d.joining = map[int64]int64{}
	d.extra = map[int64][]int64{}
	d.actions = map[int64]inbound.Action{}
	d.dirty = map[int64]bool{}
	d.busy = map[int64]bool{}
	d.nextPrep = map[int64]time.Time{}
	d.ctlPending = map[int64]ctlSet{}
	d.sched = map[int64]schedule{}
	conv, err := d.st.UpsertConversation(d.ctx, store.Conversation{Runtime: agents.Pi, NativeID: "c1", FirstSeenAt: now})
	if err != nil {
		t.Fatal(err)
	}
	th, err := d.st.LinkTopic(d.ctx, 7, 11, conv.ID, "topic", now)
	if err != nil {
		t.Fatal(err)
	}
	return d, th, now
}

func queueFrom(t *testing.T, d *daemon, th store.Thread, updateID, fromID int64, now time.Time) {
	t.Helper()
	_, err := d.st.InsertInbound(d.ctx, store.Inbound{
		UpdateID: updateID, ChatID: th.ChatID, MessageThreadID: th.MessageThreadID,
		FromID: fromID, Kind: "text", Body: "do the thing", ThreadID: th.ID,
		State: store.InboundQueued, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.dirty[th.ID] = true
}

func inboundState(t *testing.T, d *daemon, updateID int64) string {
	t.Helper()
	in, ok, err := d.st.InboundByID(context.Background(), updateID)
	if err != nil || !ok {
		t.Fatalf("InboundByID(%d) = %v, %v", updateID, ok, err)
	}
	return in.State
}

// Input queued by an owner who has since been unpaired must not type into
// a pane after the restart: pump delivers nothing while no owner is
// paired, and refuses the old owner's rows once a different owner pairs.
func TestPumpRefusesUnpairedAndOldOwnerInput(t *testing.T) {
	d, th, now := deliveryDaemon(t)
	queueFrom(t, d, th, 100, 7, now)

	d.ownerUser = 0 // unpaired, daemon restarted
	d.pump(now)
	if got := inboundState(t, d, 100); got != store.InboundQueued {
		t.Errorf("while unpaired: state %q, want still queued (not delivered, not refused)", got)
	}
	if d.busy[th.ID] {
		t.Error("while unpaired: delivery started")
	}

	d.ownerUser = 8 // a different account paired
	d.pump(now)
	if got := inboundState(t, d, 100); got != store.InboundRefused {
		t.Errorf("old owner's row after a new owner paired: state %q, want refused", got)
	}
	if d.busy[th.ID] {
		t.Error("old owner's row started delivery")
	}
}

// The last check before typing re-verifies the sender, so a row prepared
// for the old owner is refused rather than typed.
func TestOnPreparedRefusesOldOwnerInput(t *testing.T) {
	d, th, now := deliveryDaemon(t)
	queueFrom(t, d, th, 101, 7, now)
	d.ownerUser = 8
	d.busy[th.ID] = true
	in, _, err := d.st.InboundByID(d.ctx, 101)
	if err != nil {
		t.Fatal(err)
	}
	d.onPrepared(evPrepared{thread: th.ID, in: in, res: prepResult{kind: prepGo, conv: th.CurrentConversationID}})
	if got := inboundState(t, d, 101); got != store.InboundRefused {
		t.Errorf("state %q, want refused", got)
	}
	if d.busy[th.ID] {
		t.Error("thread still busy after refusal")
	}
}

// A legacy /at schedule must not fire while no owner is paired.
func TestTickSchedulesRequiresPairedOwner(t *testing.T) {
	d, th, now := deliveryDaemon(t)
	record := fmt.Sprintf(`{"thread":%d,"at":%d,"text":"queued by the old owner","created":%d}`,
		th.ID, now.Add(-time.Minute).Unix(), now.Add(-time.Hour).Unix())
	if err := d.st.Set(d.ctx, schedKey(5), record); err != nil {
		t.Fatal(err)
	}
	d.ownerUser = 0
	d.tickSchedules(now)
	qs, err := d.st.QueuedInbound(d.ctx, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) != 0 {
		t.Errorf("schedule queued %d rows while unpaired, want none", len(qs))
	}
}
