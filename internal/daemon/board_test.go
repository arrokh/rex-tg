package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"rex-tg/internal/metrics"
	"rex-tg/internal/registry"
	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
	"rex-tg/internal/telegram/tgtest"
)

func TestBoardEditsOnlyForChangesOrExplicitRefresh(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	d.rx = nil // this test covers board timing, not Rex name refreshes
	d.reg = registry.New(d.st, nil, registry.Options{})
	srv := tgtest.New(t)
	var logs bytes.Buffer
	tg := srv.Client(telegram.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	d.snd = sender.New(d.st, tg, sender.Options{Burst: 20})
	ctx, cancel := context.WithCancel(d.ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = d.snd.Run(ctx) }()
	defer func() { cancel(); <-done }()

	drain := func() {
		d.wg.Wait()
		for len(d.events) > 0 {
			d.handle(<-d.events)
		}
	}
	setState := func(state string) {
		t.Helper()
		if err := d.st.SetPaneState(d.ctx, f.pane.ID, state, "", now); err != nil {
			t.Fatal(err)
		}
		d.boardStatusDirty()
	}
	check := func(edits int, want string) {
		t.Helper()
		drain()
		msgs := srv.Messages(f.th.ChatID)
		if len(msgs) != 1 || len(srv.Calls("editMessageText")) != edits || !strings.Contains(msgs[0].Text, want) {
			t.Fatalf("want one list with %q after %d edits, got %+v", want, edits, msgs)
		}
	}
	if err := d.st.SetThreadName(d.ctx, f.th.ID, f.conv.Title); err != nil {
		t.Fatal(err)
	}
	setState("idle")
	d.sendAgents(f.th.ChatID, 0, nil)
	check(0, "idle · now")
	now = now.Add(5 * time.Minute)
	d.tickBoard(now)
	check(0, "idle · now")
	d.boardDirty() // a scan with no visible changes
	now = now.Add(d.timing.BoardEdit)
	d.tickBoard(now)
	check(0, "idle · now")
	d.refreshAgents(f.th.ChatID, d.board.msg, nil)
	check(1, "idle · 5m")
	now = now.Add(time.Minute)
	setState("working")
	now = now.Add(d.timing.BoardDebounce)
	d.tickBoard(now)
	check(2, "working · now")

	// On restart the stored board still has the same agents and buttons.
	d.board, d.boardLoaded = nil, false
	now = now.Add(time.Hour)
	d.tickBoard(now)
	check(2, "working · now")

	// The same agent, once detached, can keep its name but the Peek button
	// must no longer refer to its old thread.
	if err := d.st.SetThreadStatus(d.ctx, f.th.ID, store.ThreadClosed); err != nil {
		t.Fatal(err)
	}
	now = now.Add(d.timing.BoardRefresh)
	d.tickBoard(now)
	check(3, "working · 1h")
	if d.boardStats.updated != 2 || d.boardStats.unchanged == 0 {
		t.Fatalf("redraw counts: %+v", d.boardStats)
	}
	d.flushBoardStats()
	if d.boardStats != (boardStats{}) {
		t.Fatal("board metrics not reset")
	}
	tg.FlushRequestCounts()
	for _, want := range []string{`"agents_board.editMessageText":2`, `"agents_refresh.editMessageText":1`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing %s in request counts: %s", want, logs.String())
		}
	}

	// The legacy format has only the address. Reconcile it once, including
	// when Telegram says the list is already up to date.
	if err := d.st.Set(d.ctx, boardKey, fmt.Sprintf("%d:%d", d.board.chat, d.board.msg)); err != nil {
		t.Fatal(err)
	}
	d.board, d.boardLoaded = nil, false
	d.tickBoard(now)
	check(4, "working · 1h")
	d.board, d.boardLoaded = nil, false
	now = now.Add(time.Hour)
	d.tickBoard(now)
	check(4, "working · 1h")

	// A single permanent rejection used to cause 120 calls in six
	// minutes without another change, even with the age-free digest.
	srv.FailNext("editMessageText", 1, 400, "Bad Request: can't parse entities", 0)
	setState("idle")
	for range 120 {
		now = now.Add(d.timing.BoardEdit)
		d.boardDirty()
		d.tickBoard(now)
		drain()
	}
	check(5, "working · 1h")
	setState("working")
	now = now.Add(d.timing.BoardEdit + d.timing.BoardDebounce)
	if err := d.st.SetThreadStatus(d.ctx, f.th.ID, store.ThreadLive); err != nil {
		t.Fatal(err)
	}
	d.tickBoard(now)
	check(6, "working · now")
}

func TestBoardDebounceHasDeadline(t *testing.T) {
	d := newRenameFixture(t, false, false).d
	d.board = &board{msg: 1}
	d.timing.BoardDebounce = 12 * time.Second
	start := time.Unix(100, 0)
	now := start
	d.now = func() time.Time { return now }
	for i := 0; i <= 35; i += 5 {
		now = start.Add(time.Duration(i) * time.Second)
		d.boardStatusDirty()
		if got, want := d.board.dirtyAfter.Sub(start), min(i+12, 30); got != time.Duration(want)*time.Second {
			t.Fatalf("%d: redraw after %v", i, got)
		}
	}
	d.boardDirty()
	if !d.board.dirtyAfter.IsZero() || !d.board.dirtyBy.IsZero() {
		t.Fatal("urgent change waited for debounce")
	}
}

type boardMetricsSink struct {
	mu      sync.Mutex
	batches []metrics.Batch
}

func (*boardMetricsSink) Zone() *time.Location { return time.UTC }
func (s *boardMetricsSink) Write(_ context.Context, b metrics.Batch) error {
	s.mu.Lock()
	s.batches = append(s.batches, b)
	s.mu.Unlock()
	return nil
}
func (*boardMetricsSink) Read(context.Context, time.Time, time.Time, bool) ([]metrics.Batch, error) {
	return nil, nil
}
func (*boardMetricsSink) Analyze(context.Context, metrics.AnalysisQuery, time.Time) (metrics.Analysis, error) {
	return metrics.Analysis{}, nil
}
func (*boardMetricsSink) ReadIncidentEvents(context.Context, time.Time, time.Time) ([]metrics.IncidentEvent, error) {
	return nil, nil
}
func (*boardMetricsSink) Maintenance(context.Context, time.Time) error { return nil }
func (*boardMetricsSink) Close() error                                 { return nil }

func TestFlushBoardStatsReportsBoundedDecisions(t *testing.T) {
	sink := &boardMetricsSink{}
	collector := metrics.Start("test", time.Minute, func() (metrics.Sink, error) { return sink, nil })
	d := &daemon{
		log:        slog.Default(),
		dashboard:  &dashboardService{Collector: collector},
		boardStats: boardStats{updated: 2, unchanged: 3, obsolete: 4, suppressed: 5, failed: 6},
	}
	d.flushBoardStats()
	time.Sleep(5 * time.Millisecond) // ensure the collector's millisecond watermark advances before its final flush
	collector.Close()

	sink.mu.Lock()
	batches := append([]metrics.Batch(nil), sink.batches...)
	sink.mu.Unlock()
	if len(batches) == 0 {
		t.Fatal("metrics collector did not flush a batch")
	}
	var counts metrics.Counts
	for _, batch := range batches {
		counts.Add(batch.Counts)
	}
	for decision, want := range map[string]int64{"updated": 2, "unchanged": 3, "obsolete": 4, "suppressed": 5, "failed": 6} {
		if counts.Board[decision] != want {
			t.Errorf("board %s count = %d, want %d", decision, counts.Board[decision], want)
		}
	}
}

func TestBoardDebouncesRoutineStatusAndKeepsImportantUpdatesPrompt(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	d.rx = nil // keep the synthetic clock local to this board timing test
	d.timing.BoardEdit = time.Second
	d.timing.BoardDebounce = 12 * time.Second
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	d.reg = registry.New(d.st, nil, registry.Options{})
	srv := tgtest.New(t)
	d.snd = sender.New(d.st, srv.Client(), sender.Options{Burst: 20})
	ctx, cancel := context.WithCancel(d.ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = d.snd.Run(ctx) }()
	defer func() { cancel(); <-done }()
	drain := func() {
		d.wg.Wait()
		for len(d.events) > 0 {
			d.handle(<-d.events)
		}
	}
	if err := d.st.SetThreadName(d.ctx, f.th.ID, f.conv.Title); err != nil {
		t.Fatal(err)
	}
	if err := d.st.SetPaneState(d.ctx, f.pane.ID, "error", "", now); err != nil {
		t.Fatal(err)
	}
	d.sendAgents(f.th.ChatID, 0, nil)
	drain()

	if err := d.st.SetPaneState(d.ctx, f.pane.ID, "working", "", now); err != nil {
		t.Fatal(err)
	}
	d.boardStatusDirty()
	now = now.Add(8 * time.Second)
	if err := d.st.SetPaneState(d.ctx, f.pane.ID, "idle", "", now); err != nil {
		t.Fatal(err)
	}
	d.boardStatusDirty() // the latest churn restarts the debounce
	now = now.Add(3 * time.Second)
	d.tickBoard(now)
	drain()
	if edits := len(srv.Calls("editMessageText")); edits != 0 {
		t.Fatalf("routine status edited before debounce: %d calls", edits)
	}
	now = now.Add(9 * time.Second)
	d.tickBoard(now)
	drain()
	if edits := len(srv.Calls("editMessageText")); edits != 1 {
		t.Fatalf("routine status edits after debounce = %d, want 1", edits)
	}
	if got := srv.Messages(f.th.ChatID)[0].Text; !strings.Contains(got, "idle · now") {
		t.Fatalf("debounced status = %q", got)
	}

	// Waiting-for-you status is important: it skips the routine debounce,
	// while retaining the existing minimum spacing between board edits.
	if err := d.st.SetPaneState(d.ctx, f.pane.ID, "blocked", "", now); err != nil {
		t.Fatal(err)
	}
	if routineBoardStatusChanges([]registry.Change{{Kind: registry.StateChanged, State: "blocked"}}) {
		t.Fatal("blocked status classified as routine")
	}
	d.boardDirty()
	now = now.Add(d.timing.BoardEdit)
	d.tickBoard(now)
	drain()
	if edits := len(srv.Calls("editMessageText")); edits != 2 {
		t.Fatalf("important status edit count = %d, want 2", edits)
	}
	if got := srv.Messages(f.th.ChatID)[0].Text; !strings.Contains(got, "waiting for you") {
		t.Fatalf("important status = %q", got)
	}

	// Explicit refresh is direct and is not held behind a pending debounce.
	if err := d.st.SetPaneState(d.ctx, f.pane.ID, "idle", "", now); err != nil {
		t.Fatal(err)
	}
	d.boardStatusDirty()
	d.refreshAgents(f.th.ChatID, d.board.msg, nil)
	drain()
	if edits := len(srv.Calls("editMessageText")); edits != 3 {
		t.Fatalf("explicit refresh edit count = %d, want 3", edits)
	}
	if got := srv.Messages(f.th.ChatID)[0].Text; !strings.Contains(got, "idle · now") {
		t.Fatalf("explicit refresh did not show current state: %q", got)
	}
}
