package daemon_test

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/store"
)

func schedKeys(e *env) []string {
	keys, _ := e.peek().KeysWithPrefix(context.Background(), "sched:")
	return keys
}

// seedLegacySchedule creates a pre-Automations /at row without asking the
// retired command to create new schedules.
func seedLegacySchedule(e *env, topicID, id int64, text string, at time.Time) {
	e.t.Helper()
	e.withStore(func(st *store.Store) {
		ctx := context.Background()
		th, ok, err := st.ThreadByTopic(ctx, chatID, topicID)
		if err != nil || !ok {
			e.t.Fatalf("find topic %d: %v %v", topicID, ok, err)
		}
		record := struct {
			Thread  int64  `json:"thread"`
			At      int64  `json:"at"`
			Text    string `json:"text"`
			Created int64  `json:"created"`
		}{Thread: th.ID, At: at.Unix(), Text: text, Created: time.Now().Unix()}
		b, err := json.Marshal(record)
		if err != nil {
			e.t.Fatal(err)
		}
		if err := st.Set(ctx, "sched:"+strconv.FormatInt(id, 10), string(b)); err != nil {
			e.t.Fatal(err)
		}
	})
}

func TestAtCreationIsRetired(t *testing.T) {
	e, _, thread := piTopic(t, "pi-at-retired")
	e.say(thread, "/at 2s hello later")
	e.waitText(thread, "New /at schedules are retired")
	if got := schedKeys(e); len(got) != 0 {
		t.Fatalf("new /at schedule was stored: %v", got)
	}
	e.never("a paste from a retired schedule", 2500*time.Millisecond, func() bool { return len(e.pastes()) != 0 })
}

func TestAtListsAndCancelsExistingLegacySchedules(t *testing.T) {
	e, _, thread := piTopic(t, "pi-at-list")
	e.say(thread, "/at")
	e.waitText(thread, "No scheduled messages")
	e.stop()
	now := time.Now()
	seedLegacySchedule(e, thread, 202, "second", now.Add(2*time.Hour))
	seedLegacySchedule(e, thread, 201, "first", now.Add(30*time.Minute))
	e.start()

	e.say(thread, "/at")
	list := e.waitText(thread, "Scheduled messages")
	i1, i2 := strings.Index(list.Text, "first"), strings.Index(list.Text, "second")
	if i1 < 0 || i2 < i1 || !strings.Contains(list.Text, "1. ") {
		t.Errorf("list %q", list.Text)
	}
	e.say(thread, "/at cancel 1")
	e.waitText(thread, "Cancelled: first")
	e.say(thread, "/at cancel 5")
	e.waitText(thread, "Usage: /at cancel")
	if k := schedKeys(e); len(k) != 1 {
		t.Errorf("keys %v, want one", k)
	}
	e.never("a paste from future legacy schedules", 300*time.Millisecond, func() bool { return len(e.pastes()) > 0 })
}

// Existing legacy schedules keep running after restart, with the old late-run
// cutoff and at-most-once queueing rules.
func TestLegacyAtSchedulesContinueAfterRestart(t *testing.T) {
	e, _, thread := piTopic(t, "pi-at-restart")
	e.stop()
	now := time.Now()
	seedLegacySchedule(e, thread, 301, "late one", now.Add(-10*time.Minute))
	seedLegacySchedule(e, thread, 302, "missed one", now.Add(-3*time.Hour))
	e.start()

	e.waitFor("the late one typed", func() bool { return len(e.pastes()) == 1 })
	if got := e.pastes()[0]; got != "late one" {
		t.Errorf("pasted %q", got)
	}
	e.waitText(thread, "late, rex-tg was not running")
	e.waitText(thread, "Missed: missed one")
	e.never("another paste", 2500*time.Millisecond, func() bool { return len(e.pastes()) > 1 })
	if k := schedKeys(e); len(k) != 0 {
		t.Errorf("schedule left: %v", k)
	}
}
