package daemon_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"rex-tg/internal/metrics"
	"rex-tg/internal/turn"
)

type transcriptLogCapture struct {
	mu sync.Mutex
	b  strings.Builder
}

func (c *transcriptLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.Write(p)
}

func (c *transcriptLogCapture) contains(text string) bool {
	return c.count(text) > 0
}

func (c *transcriptLogCapture) count(text string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Count(c.b.String(), text)
}

func (c *transcriptLogCapture) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(c, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func sqliteExec(t *testing.T, path, query string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Test DDL shares the database with the running daemon. Use one
	// connection with a bounded busy timeout, like the production store.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(t.Context(), "PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func TestBackfillFailureDoesNotAdvanceCursorAndRetries(t *testing.T) {
	e := newEnv(t)
	e.seedOwner()
	p := e.newPi("pi-backfill-recovery")
	p.User("first question")
	p.Final("first backfill answer")
	p.User("second question")
	p.Final("second backfill answer")
	sqliteExec(t, e.cfg.DBPath(), `CREATE TRIGGER fail_backfill BEFORE INSERT ON outbox
		WHEN NEW.kind='backfill' BEGIN SELECT RAISE(ABORT, 'forced backfill failure'); END`)

	logs := &transcriptLogCapture{}
	opt := e.options()
	opt.Logger = logs.logger()
	e.startWith(opt)
	e.hookPi(p, "startup")
	thread := e.openTopic()
	e.waitFor("the backfill transaction to fail", func() bool { return logs.contains("commit transcript backfill") })
	if cur, ok, err := e.peek().Cursor(context.Background(), p.Path); err != nil || ok {
		t.Fatalf("cursor advanced after a failed backfill transaction: %+v, %v, %v", cur, ok, err)
	}
	if e.hasText(thread, "first backfill answer") || e.hasText(thread, "second backfill answer") {
		t.Fatal("backfill was posted even though its transaction failed")
	}

	// A restart loses the in-memory pending-tail intent. With no cursor,
	// startup must retry the configured backfill rather than skip to the end.
	e.stop()
	failuresBeforeRestart := logs.count("commit transcript backfill")
	e.startWith(opt)
	e.waitFor("the restarted backfill transaction to fail", func() bool {
		return logs.count("commit transcript backfill") > failuresBeforeRestart
	})
	if cur, ok, err := e.peek().Cursor(context.Background(), p.Path); err != nil || ok {
		t.Fatalf("cursor advanced after restarted backfill failure: %+v, %v, %v", cur, ok, err)
	}

	sqliteExec(t, e.cfg.DBPath(), `DROP TRIGGER fail_backfill`)
	e.waitText(thread, "first backfill answer")
	e.waitText(thread, "second backfill answer")
	for _, answer := range []string{"first backfill answer", "second backfill answer"} {
		if n := e.countText(thread, answer); n != 1 {
			t.Errorf("%q posted %d times, want 1", answer, n)
		}
	}
	if cur, ok, err := e.peek().Cursor(context.Background(), p.Path); err != nil || !ok || cur.Offset == 0 {
		t.Fatalf("cursor after backfill retry = %+v, %v, %v", cur, ok, err)
	}
}

// rex-tg can stop after it saved the end of a turn and before it saved the
// pane's idle state. The next start must not leave the agent "working": a
// message from Telegram would wait for good.
func TestRestartRestoresTheIdleStateOfAnEndedTurn(t *testing.T) {
	t.Run("the prompt was saved", func(t *testing.T) {
		restartAfterLostState(t, "working", `UPDATE pane SET state='working', state_at=state_at-1`)
	})
	t.Run("nothing was saved", func(t *testing.T) {
		restartAfterLostState(t, "", `UPDATE pane SET state='', state_kind='', state_at=NULL`)
	})
}

// restartAfterLostState ends a turn, sets the pane's saved state to the one a
// stop left behind, and starts again.
func restartAfterLostState(t *testing.T, lost, change string) {
	t.Helper()
	e, p, thread := piTopicCfgSerial(t, "pi-lost-idle", func(*env) {})
	p.User("fix the login page")
	p.Final("fixed the login page")
	e.waitText(thread, "fixed the login page")
	state := func() string {
		pane, _, err := e.peek().PaneByBlock(context.Background(), "local", rexBlock)
		if err != nil {
			t.Fatal(err)
		}
		return pane.State
	}
	e.waitFor("the idle pane", func() bool { return state() == "idle" })
	e.stop()
	sqliteExec(t, e.cfg.DBPath(), change)
	if got := state(); got != lost {
		t.Fatalf("state before the restart = %q", got)
	}
	e.start()
	e.say(thread, "and the reset page?")
	e.waitFor("the paste", func() bool { return len(e.pastes()) == 1 })
}

func TestFailedBatchKeepsAcknowledgedEchoAfterRestart(t *testing.T) {
	e := newEnv(t)
	e.cfg.Display.MacNotice = true
	e.seedOwner()
	p := e.newPi("pi-echo-batch-recovery")
	p.User("initial prompt")
	p.Final("ready")
	logs := &transcriptLogCapture{}
	opt := e.options()
	opt.Logger = logs.logger()
	e.startWith(opt)
	e.hookPi(p, "startup")
	thread := e.openTopic()
	e.waitText(thread, "ready")

	input := e.say(thread, "this request came from Telegram")
	e.waitFor("the input to be delivered", func() bool { return len(e.pastes()) == 1 })
	if m, _ := e.message(input); m.Reaction != "" {
		t.Fatalf("reaction before transcript confirmation = %q", m.Reaction)
	}
	sqliteExec(t, e.cfg.DBPath(), `CREATE TRIGGER reject_echo_snapshot BEFORE INSERT ON kv
		WHEN NEW.key LIKE 'turn:%' BEGIN SELECT RAISE(ABORT, 'blocked echo snapshot'); END`)
	p.User("this request came from Telegram")
	e.waitFor("the acknowledgment before the failed transaction", func() bool { m, _ := e.message(input); return m.Reaction == "👍" })
	e.waitFor("the transcript transaction to fail", func() bool { return logs.contains("commit batch; reading the lines again") })
	e.stop()
	sqliteExec(t, e.cfg.DBPath(), `DROP TRIGGER reject_echo_snapshot`)
	e.startWith(opt)
	e.waitFor("the restarted daemon", func() bool { return len(e.tg.Calls("getMe")) >= 2 })
	p.Final("answer remains visible after echo replay")
	e.waitText(thread, "answer remains visible after echo replay")
}

func TestBatchFailureReplaysTrackerOnceAndRestoresSnapshot(t *testing.T) {
	e := newEnv(t)
	e.seedOwner()
	p := e.newPi("pi-batch-recovery")
	p.User("start")
	p.Final("ready")
	logs := &transcriptLogCapture{}
	opt := e.options()
	opt.Logger = logs.logger()
	e.startWith(opt)
	e.hookPi(p, "startup")
	thread := e.openTopic()
	e.waitText(thread, "ready")

	ctx := context.Background()
	e.say(thread, "/verbose on")
	e.waitText(thread, "/verbose is now on.")
	st := e.peek()
	th, ok, err := st.ThreadByTopic(ctx, chatID, thread)
	if err != nil || !ok {
		t.Fatalf("thread lookup: %+v, %v, %v", th, ok, err)
	}
	before, ok, err := st.Cursor(ctx, p.Path)
	if err != nil || !ok {
		t.Fatalf("initial cursor: %+v, %v, %v", before, ok, err)
	}
	insertTrigger := fmt.Sprintf("fail_turn_insert_%d", th.ID)
	updateTrigger := fmt.Sprintf("fail_turn_update_%d", th.ID)
	sqliteExec(t, e.cfg.DBPath(), fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON kv
		WHEN NEW.key='turn:%d' BEGIN SELECT RAISE(ABORT, 'forced snapshot failure'); END`, insertTrigger, th.ID))
	sqliteExec(t, e.cfg.DBPath(), fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE ON kv
		WHEN NEW.key='turn:%d' BEGIN SELECT RAISE(ABORT, 'forced snapshot failure'); END`, updateTrigger, th.ID))

	p.User("run the test suite")
	p.ToolCall("retry-call", "go test ./internal/daemon")
	e.waitFor("the transcript commit to fail", func() bool { return logs.contains("commit batch; reading the lines again") })
	if cur, ok, err := st.Cursor(ctx, p.Path); err != nil || !ok || cur.Offset != before.Offset {
		t.Fatalf("cursor advanced on a failed snapshot transaction: %+v, %v, %v", cur, ok, err)
	}

	sqliteExec(t, e.cfg.DBPath(), "DROP TRIGGER "+insertTrigger)
	sqliteExec(t, e.cfg.DBPath(), "DROP TRIGGER "+updateTrigger)
	key := fmt.Sprintf("turn:%d", th.ID)
	readSnapshot := func() (turn.Snapshot, bool) {
		value, found, err := st.Get(ctx, key)
		if err != nil || !found {
			return turn.Snapshot{}, false
		}
		var snap turn.Snapshot
		if json.Unmarshal([]byte(value), &snap) != nil {
			return turn.Snapshot{}, false
		}
		return snap, true
	}
	var snapshot turn.Snapshot
	e.waitFor("the replayed snapshot with one tool call", func() bool {
		var found bool
		snapshot, found = readSnapshot()
		return found && len(snapshot.Calls) == 1 && snapshot.Calls[0].ID == "retry-call"
	})
	// The counts are recorded right after the commit; a stop in between would
	// lose them. The progress message comes after both.
	e.waitText(thread, "go test ./internal/daemon")

	e.stop()
	e.startWith(opt)
	e.waitFor("the daemon restart", func() bool { return len(e.tg.Calls("getMe")) >= 2 })
	p.ToolResult("retry-call")
	p.Final("answer after recovery")
	e.waitText(thread, "answer after recovery")
	snapshot, ok = readSnapshot()
	if !ok || len(snapshot.Calls) != 1 || snapshot.Calls[0].ID != "retry-call" {
		t.Fatalf("restored tracker snapshot = %+v, found %v", snapshot, ok)
	}
	e.stop()
	metricStore, err := metrics.OpenStorage(e.cfg.MetricsPath(), e.cfg.Dashboard.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	defer metricStore.Close()
	batches, err := metricStore.Read(ctx, time.Now().Add(-time.Hour), time.Now().Add(time.Second), false)
	if err != nil {
		t.Fatal(err)
	}
	var counts metrics.Counts
	for _, batch := range batches {
		counts.Add(batch.Counts)
	}
	pi := counts.Activity["pi"]
	if pi.Outcomes["final"] != 1 || pi.ToolCalls["shell"] != 1 || pi.ToolResults["ok"] != 1 || pi.VisibleAnswers != 1 {
		t.Fatalf("failed-batch replay or saved-cursor restart duplicated activity: %+v", pi)
	}
}

// A late "working" can start a turn that never was, and rex-tg can stop before
// it saved the end of that turn. The pane is saved as idle, so no later change
// ends the turn: the start must do it, or "Working…" stays in the topic.
func TestRestartEndsATurnThatTheIdlePaneDoesNotHave(t *testing.T) {
	e, p, thread := piTopic(t, "pi-phantom-turn")
	p.User("fix the login page")
	p.Final("fixed the login page")
	e.waitText(thread, "fixed the login page")
	e.waitFor("the idle pane", func() bool {
		pane, _, err := e.peek().PaneByBlock(context.Background(), "local", rexBlock)
		return err == nil && pane.State == "idle"
	})
	ended := func() bool {
		v, _, err := e.peek().Get(context.Background(), "turn:1")
		return err == nil && strings.Contains(v, `"phase":"ended"`)
	}
	e.waitFor("the end of the turn", ended)
	e.stop()
	sqliteExec(t, e.cfg.DBPath(), fmt.Sprintf(`UPDATE kv SET value='{"phase":"active","start":"%s"}' WHERE key='turn:1'`,
		time.Now().UTC().Format(time.RFC3339Nano)))
	e.start()
	e.waitFor("the restart", func() bool { return len(e.tg.Calls("getMe")) >= 2 })
	e.waitFor("the end of the turn that never was", ended)
	p.User("and the reset page?")
	p.Final("fixed the reset page")
	e.waitText(thread, "fixed the reset page")
}
