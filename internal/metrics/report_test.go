package metrics

import (
	"context"
	"errors"
	"testing"
	"time"
)

type recorded struct {
	rows []Batch
	fail bool
}

func (s *recorded) Zone() *time.Location                         { return time.UTC }
func (s *recorded) Close() error                                 { return nil }
func (s *recorded) Maintenance(context.Context, time.Time) error { return nil }
func (s *recorded) Read(context.Context, time.Time, time.Time, bool) ([]Batch, error) {
	return s.rows, nil
}
func (s *recorded) Analyze(context.Context, AnalysisQuery, time.Time) (Analysis, error) {
	return Analysis{}, errUnavailable
}
func (s *recorded) ReadIncidentEvents(_ context.Context, from, to time.Time) ([]IncidentEvent, error) {
	var out []IncidentEvent
	for _, batch := range s.rows {
		for _, event := range batch.IncidentEvents {
			if event.AtMS >= from.UnixMilli() && event.AtMS < to.UnixMilli() {
				out = append(out, event)
			}
		}
	}
	return out, nil
}
func (s *recorded) Write(_ context.Context, b Batch) error {
	if s.fail {
		return errors.New("write failed")
	}
	s.rows = append(s.rows, b)
	return nil
}

func TestCollectorReportIncludesIncidentTimelineAndSchema(t *testing.T) {
	now := time.Now().UTC()
	start := now.Truncate(interval).Add(-interval)
	at := start.Add(interval / 2).UnixMilli()
	db := &recorded{rows: []Batch{{
		Key: storageKey("report-incident"), Version: "test", Zone: "UTC", PollMS: 30_000,
		Start: start.UnixMilli(), End: start.Add(interval).UnixMilli(), CoveredMS: interval.Milliseconds(),
		Counts:         Counts{Attempts: 1, ActivityCoveredMS: interval.Milliseconds()},
		IncidentEvents: []IncidentEvent{{AtMS: at, SinceMS: at, Category: "network", State: "opened", Count: 1}},
	}}}
	c := &Collector{version: "test", pollMS: 30_000, start: now.Add(-time.Hour), queries: make(chan struct{}, 2)}
	c.current.Store(&backend{db})
	c.lastFlush.Store(now.Add(-time.Minute).UnixMilli())
	report, err := c.Report(t.Context(), "24h", "")
	if err != nil {
		t.Fatal(err)
	}
	if report.Schema != 3 || len(report.Incidents) == 0 {
		t.Fatalf("report omitted incident schema or coverage timeline: schema=%d incidents=%+v", report.Schema, report.Incidents)
	}
	found := false
	for _, incident := range report.Incidents {
		if incident.Category == "network" && incident.Start == at {
			found = true
		}
	}
	if !found {
		t.Fatalf("network event missing from report: %+v", report.Incidents)
	}
}

func TestReportIncludesUnflushedIncidentRecoveryFromPreview(t *testing.T) {
	now := time.Now().UTC()
	previewStart := now.Truncate(interval).Add(-interval).UnixMilli()
	previewEnd := now.UnixMilli()
	openedAt := previewStart - 60_000
	resolvedAt := previewStart + 60_000
	persisted := Batch{
		Key: storageKey("preview-open-row"), Version: "test", Zone: "UTC", PollMS: 30_000,
		Start: previewStart - interval.Milliseconds(), End: previewStart, CoveredMS: interval.Milliseconds(),
		Counts:         Counts{ActivityCoveredMS: interval.Milliseconds()},
		IncidentEvents: []IncidentEvent{{AtMS: openedAt, SinceMS: openedAt, Category: "network", State: "opened", Count: 1}},
	}
	preview := Batch{
		Start: previewStart, End: previewEnd, CoveredMS: previewEnd - previewStart,
		IncidentEvents: []IncidentEvent{{AtMS: resolvedAt, SinceMS: openedAt, UntilMS: resolvedAt, Category: "network", State: "resolved", Count: 1}},
	}
	db := &recorded{rows: []Batch{persisted}}
	c := &Collector{version: "test", pollMS: 30_000, start: now.Add(-time.Hour), queries: make(chan struct{}, 2)}
	c.current.Store(&backend{db})
	c.lastFlush.Store(previewStart)
	c.preview.Store(&preview)
	report, err := c.Report(t.Context(), "24h", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, incident := range report.Incidents {
		if incident.Category == "network" && incident.Start == openedAt {
			if incident.Status != "resolved" || incident.End != resolvedAt {
				t.Fatalf("unflushed recovery was not reflected in timeline: %+v", incident)
			}
			return
		}
	}
	t.Fatalf("network incident with previewed recovery missing: %+v", report.Incidents)
}

func TestReportCoverageAndCrossWindowOutcome(t *testing.T) {
	c := &Collector{version: "A", pollMS: 60000}
	db := &recorded{}
	a := accumulator{start: 240000}
	a.counts.observe(Event{Action: "attempt", Method: "getUpdates", Kind: "initial", Source: "polling", Route: "direct"}, 299990, &a.outage)
	c.flush(db, &a, 300000)
	c.version = "B"
	a.counts.observe(Event{Action: "outcome", Outcome: "success"}, 310000, &a.outage)
	c.flush(db, &a, 360000)
	c.flush(db, &a, 420000) // covered silence
	db.fail = true
	c.flush(db, &a, 480000)
	if !c.failed.Load() || c.lastFlush.Load() != 420000 || c.dropped.Load() != 1 {
		t.Fatal("failed flush not visible")
	}
	span := window{time.UnixMilli(221234), time.UnixMilli(480000), false, interval}
	r := summarize(span, db.rows)
	if len(r.Series) != 2 || r.Series[0].Attempts != 1 || r.Series[1].Attempts != 0 || r.Series[1].CoveredMS != 120000 || r.CoveredMS != 180000 || r.Totals.Outcomes["success"] != 1 || r.Totals.Polls != 1 {
		t.Fatalf("%+v", r)
	}
	if db.rows[0].Version != "A" || db.rows[1].Version != "B" || db.rows[0].Key == db.rows[1].Key {
		t.Fatal("lost version split")
	}
	if r.Series[0].End != 300000 || r.Series[1].Start != 300000 {
		t.Fatal("unaligned points")
	}
}

func TestEfficiencyUsesOnlyMatchedCoverageAndExplainsDenominators(t *testing.T) {
	start := time.UnixMilli(0).UTC()
	rows := []Batch{
		{Version: "v1", PollMS: 30000, Zone: "UTC", Start: 0, End: 300000, CoveredMS: 300000, Counts: Counts{Attempts: 30}},
		{Version: "v1", PollMS: 30000, Zone: "UTC", Start: 300000, End: 600000, CoveredMS: 300000, Counts: Counts{
			Attempts: 10, ActivityCoveredMS: 300000,
			Activity: map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 2}}},
		}},
		{Version: "v1", PollMS: 30000, Zone: "UTC", Start: 600000, End: 900000, Counts: Counts{
			ActivityCoveredMS: 300000,
			Activity:          map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 8}}},
		}},
	}
	span := window{start, start.Add(15 * time.Minute), false, interval}
	r := summarizeForConfig(span, rows, 30000)
	if got := r.Efficiency.MatchedCoveredMS; got != 300000 {
		t.Fatalf("matched coverage = %d, want 300000", got)
	}
	if r.Efficiency.NonPollAttempts != 10 || r.Efficiency.CompletedTurns != 2 || r.Efficiency.RequestsPerTurn == nil || *r.Efficiency.RequestsPerTurn != 5 {
		t.Fatalf("matched requests per turn = %+v", r.Efficiency)
	}
	if r.Efficiency.PollOnlyCoveredMS != 0 || r.Efficiency.ActiveCoveredMS != 300000 {
		t.Fatalf("matched activity intervals = %+v", r.Efficiency)
	}
}

func TestRuntimeActivityIncludesEarlierPollingConfigurations(t *testing.T) {
	start := time.UnixMilli(0).UTC()
	rows := []Batch{
		{Version: "v1", PollMS: 30_000, Zone: "UTC", Start: 0, End: 300_000, CoveredMS: 300_000, Counts: Counts{
			Attempts: 10, ActivityCoveredMS: 300_000,
			Activity: map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 1}}},
		}},
		{Version: "v1", PollMS: 60_000, Zone: "UTC", Start: 300_000, End: 600_000, CoveredMS: 300_000, Counts: Counts{
			Attempts: 20, ActivityCoveredMS: 300_000,
			Activity: map[string]RuntimeActivity{"codex": {Outcomes: map[string]int64{"interrupted": 2}}},
		}},
	}
	r := summarizeForConfig(window{start, start.Add(10 * time.Minute), false, interval}, rows, 60_000)
	if r.Activity["pi"].Completed != 1 || r.Activity["codex"].Completed != 2 {
		t.Fatalf("activity disappeared across polling changes: %+v", r.Activity)
	}
	if r.Efficiency.NonPollAttempts != 20 || r.Efficiency.CompletedTurns != 2 || r.Efficiency.MatchedCoveredMS != 300_000 {
		t.Fatalf("efficiency mixed polling configurations: %+v", r.Efficiency)
	}
}

func TestActivitySummaryUsesMergeableDurationHistograms(t *testing.T) {
	start := time.UnixMilli(0).UTC()
	b := Batch{Version: "v1", PollMS: 30000, Start: 0, End: 300000, CoveredMS: 300000, Counts: Counts{
		ActivityCoveredMS: 300000,
		Activity: map[string]RuntimeActivity{"pi": {
			Started: 7, Outcomes: map[string]int64{"final": 4, "error": 1, "interrupted": 1},
			TurnDurationMS: 12000, TurnDurationSamples: 6, TurnDurations: [8]int64{1, 3, 2},
			VisibleAnswers: 4, VisibleParts: 7,
			ToolCalls: map[string]int64{"shell": 3, "read": 2}, ToolResults: map[string]int64{"ok": 4, "failed": 1},
			ToolDurationMS: 5000, ToolDurationSamples: 5, ToolDurations: [8]int64{2, 2, 1},
			Progress: map[string]int64{"show": 3, "finish": 2},
		}},
	}}
	r := summarizeForConfig(window{start, start.Add(interval), false, interval}, []Batch{b}, 30000)
	pi := r.Activity["pi"]
	if pi.Started != 7 || pi.Completed != 6 || pi.Outcomes["final"] != 4 || pi.Outcomes["error"] != 1 || pi.Outcomes["interrupted"] != 1 {
		t.Fatalf("terminal outcome summary = %+v", pi)
	}
	if pi.TurnDuration.Samples != 6 || pi.TurnDuration.P50MS == nil || *pi.TurnDuration.P50MS != 2000 || pi.TurnDuration.P95MS == nil || *pi.TurnDuration.P95MS != 5000 {
		t.Fatalf("turn duration summary = %+v", pi.TurnDuration)
	}
	if pi.VisibleAnswers != 4 || pi.VisibleParts != 7 || pi.ToolCalls["shell"] != 3 || pi.ToolResults["failed"] != 1 || pi.Progress["show"] != 3 {
		t.Fatalf("activity details = %+v", pi)
	}
}

func TestEfficiencyUsesIssueFixtureAndActualProgressAttempts(t *testing.T) {
	start := time.UnixMilli(0).UTC()
	b := Batch{Version: "v1", PollMS: 30000, Start: 0, End: 300000, CoveredMS: 300000, Counts: Counts{
		Attempts: 48, Polls: 8, ActivityCoveredMS: 300000,
		Sources:  map[string]int64{"progress.sendChatAction": 8, "agents_board.editMessageText": 3},
		Activity: map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 10}}},
	}}
	r := summarizeForConfig(window{start, start.Add(interval), false, interval}, []Batch{b}, 30000)
	if r.Efficiency.NonPollAttempts != 40 || r.Efficiency.CompletedTurns != 10 || r.Efficiency.RequestsPerTurn == nil || *r.Efficiency.RequestsPerTurn != 4 {
		t.Fatalf("requests/turn fixture = %+v", r.Efficiency)
	}
	if r.Efficiency.ProgressAttempts != 8 || r.Efficiency.ProgressOverhead == nil || *r.Efficiency.ProgressOverhead != 0.2 {
		t.Fatalf("progress overhead fixture = %+v", r.Efficiency)
	}
	if r.Efficiency.BoardEditAttempts != 3 || r.Efficiency.Polls != 8 || r.Efficiency.PollsPerCoveredHour == nil || *r.Efficiency.PollsPerCoveredHour != 96 {
		t.Fatalf("board/poll fixture = %+v", r.Efficiency)
	}
}

func TestIssueMatchedCoverageFixtureSurvivesDailyRollup(t *testing.T) {
	storage := openTestStorage(t, "UTC")
	start := time.Date(2025, 5, 7, 10, 0, 0, 0, time.UTC)
	batches := []Batch{
		storageBatch("traffic-a", start, Counts{Attempts: 30}),
		storageBatch("matched-b", start.Add(5*time.Minute), Counts{
			Attempts: 12, Polls: 2, ActivityCoveredMS: interval.Milliseconds(),
			Sources:  map[string]int64{"progress.sendChatAction": 2, "agents_board.editMessageText": 1},
			Activity: map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 2}}},
		}),
		storageBatch("activity-c", start.Add(10*time.Minute), Counts{
			ActivityCoveredMS: interval.Milliseconds(),
			Activity:          map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 8}}},
		}),
	}
	batches[2].CoveredMS = 0
	disjointStart := start.AddDate(0, 0, 1)
	disjoint := []Batch{
		storageBatch("disjoint-traffic-a", disjointStart, Counts{Attempts: 30}),
		storageBatch("disjoint-activity-c", disjointStart.Add(5*time.Minute), Counts{
			ActivityCoveredMS: interval.Milliseconds(),
			Activity:          map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 2}}},
		}),
	}
	disjoint[1].CoveredMS = 0
	for _, batch := range append(batches, disjoint...) {
		if err := storage.Write(context.Background(), batch); err != nil {
			t.Fatal(err)
		}
	}

	end := start.Add(15 * time.Minute)
	detail, err := storage.Read(context.Background(), start, end, false)
	if err != nil {
		t.Fatal(err)
	}
	before := summarizeForConfig(window{start, end, false, interval}, detail, 30_000)
	if before.Efficiency.MatchedCoveredMS != interval.Milliseconds() || before.Efficiency.NonPollAttempts != 10 || before.Efficiency.CompletedTurns != 2 || before.Efficiency.RequestsPerTurn == nil || *before.Efficiency.RequestsPerTurn != 5 || before.Efficiency.ProgressAttempts != 2 || before.Efficiency.ProgressOverhead == nil || *before.Efficiency.ProgressOverhead != 0.2 || before.Efficiency.Polls != 2 || before.Efficiency.PollsPerCoveredHour == nil || *before.Efficiency.PollsPerCoveredHour != 24 || before.Efficiency.BoardEditAttempts != 1 {
		t.Fatalf("A+B traffic and B+C turn fixture = %+v", before.Efficiency)
	}
	if before.Activity["pi"].Completed != 10 {
		t.Fatalf("activity must include turns from B and C: %+v", before.Activity)
	}
	disjointEnd := disjointStart.Add(10 * time.Minute)
	disjointRows, err := storage.Read(context.Background(), disjointStart, disjointEnd, false)
	if err != nil {
		t.Fatal(err)
	}
	disjointBefore := summarizeForConfig(window{disjointStart, disjointEnd, false, interval}, disjointRows, 30_000)
	if disjointBefore.Efficiency.MatchedCoveredMS != 0 || disjointBefore.Efficiency.RequestsPerTurn != nil {
		t.Fatalf("disjoint detail coverage must be N/A: %+v", disjointBefore.Efficiency)
	}

	if err := storage.Maintenance(context.Background(), disjointStart.Add(40*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	dayStart := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)
	daily, err := storage.Read(context.Background(), dayStart, dayEnd, true)
	if err != nil {
		t.Fatal(err)
	}
	after := summarizeForConfig(window{dayStart, dayEnd, true, 24 * time.Hour}, daily, 30_000)
	if after.Efficiency.MatchedCoveredMS != before.Efficiency.MatchedCoveredMS || after.Efficiency.NonPollAttempts != 10 || after.Efficiency.CompletedTurns != 2 || after.Efficiency.RequestsPerTurn == nil || *after.Efficiency.RequestsPerTurn != 5 || after.Efficiency.ProgressAttempts != 2 || after.Efficiency.ProgressOverhead == nil || *after.Efficiency.ProgressOverhead != 0.2 || after.Efficiency.Polls != 2 || after.Efficiency.PollsPerCoveredHour == nil || *after.Efficiency.PollsPerCoveredHour != 24 || after.Efficiency.BoardEditAttempts != 1 {
		t.Fatalf("daily rollup lost matched B coverage: before=%+v after=%+v rows=%+v", before.Efficiency, after.Efficiency, daily)
	}
	if after.Activity["pi"].Completed != 10 {
		t.Fatalf("daily activity changed across B+C rollup: %+v", after.Activity)
	}

	disjointDayStart := time.Date(disjointStart.Year(), disjointStart.Month(), disjointStart.Day(), 0, 0, 0, 0, time.UTC)
	disjointDayEnd := disjointDayStart.AddDate(0, 0, 1)
	disjointDaily, err := storage.Read(context.Background(), disjointDayStart, disjointDayEnd, true)
	if err != nil {
		t.Fatal(err)
	}
	disjointAfter := summarizeForConfig(window{disjointDayStart, disjointDayEnd, true, 24 * time.Hour}, disjointDaily, 30_000)
	if disjointAfter.Efficiency.MatchedCoveredMS != 0 || disjointAfter.Efficiency.RequestsPerTurn != nil {
		t.Fatalf("disjoint daily coverage must remain N/A: %+v", disjointAfter.Efficiency)
	}
}

func TestDailyEfficiencyDoesNotInferOverlapFromIndependentTotals(t *testing.T) {
	start := time.Date(2025, 5, 7, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	rows := []Batch{{Version: "v1", PollMS: 30_000, Zone: "UTC", Start: start.UnixMilli(), End: end.UnixMilli(), CoveredMS: 12 * 60 * 60 * 1000, Counts: Counts{
		Attempts: 30, ActivityCoveredMS: 12 * 60 * 60 * 1000,
		Activity: map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 2}}},
	}}}
	r := summarizeForConfig(window{start, end, true, 24 * time.Hour}, rows, 30_000)
	if r.Efficiency.MatchedCoveredMS != 0 || r.Efficiency.RequestsPerTurn != nil {
		t.Fatalf("daily totals without aligned components were treated as matched: %+v", r.Efficiency)
	}
}

func TestEfficiencyComponentsSurviveDailyRollup(t *testing.T) {
	storage := openTestStorage(t, "UTC")
	start := time.Date(2025, 5, 7, 12, 0, 0, 0, time.UTC)
	b := storageBatch("daily-efficiency", start, Counts{
		Attempts: 48, Polls: 8, ActivityCoveredMS: interval.Milliseconds(),
		Sources:  map[string]int64{"progress.sendChatAction": 8},
		Activity: map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 10}}},
	})
	before := summarizeForConfig(window{start, start.Add(interval), false, interval}, []Batch{b}, b.PollMS)
	if err := storage.Write(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if err := storage.Maintenance(context.Background(), start.Add(40*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	dayStart := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.AddDate(0, 0, 1)
	rows, err := storage.Read(context.Background(), dayStart, dayEnd, true)
	if err != nil {
		t.Fatal(err)
	}
	after := summarizeForConfig(window{dayStart, dayEnd, true, 24 * time.Hour}, rows, b.PollMS)
	if len(rows) != 1 || before.Efficiency.MatchedCoveredMS != after.Efficiency.MatchedCoveredMS || before.Efficiency.NonPollAttempts != after.Efficiency.NonPollAttempts || before.Efficiency.CompletedTurns != after.Efficiency.CompletedTurns || before.Efficiency.RequestsPerTurn == nil || after.Efficiency.RequestsPerTurn == nil || *before.Efficiency.RequestsPerTurn != *after.Efficiency.RequestsPerTurn || before.Efficiency.ProgressAttempts != after.Efficiency.ProgressAttempts {
		t.Fatalf("daily rollup changed matched efficiency: before=%+v after=%+v rows=%+v", before.Efficiency, after.Efficiency, rows)
	}
}

func TestEfficiencyRatiosUseMeasuredZeroAndReturnNAForZeroDenominators(t *testing.T) {
	start := time.UnixMilli(0).UTC()
	span := window{start, start.Add(interval), false, interval}
	zeroNumerator := Batch{Version: "v1", PollMS: 30000, Start: 0, End: 300000, CoveredMS: 300000, Counts: Counts{
		ActivityCoveredMS: 300000,
		Activity:          map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 2}}},
	}}
	r := summarizeForConfig(span, []Batch{zeroNumerator}, 30000)
	if r.Efficiency.RequestsPerTurn == nil || *r.Efficiency.RequestsPerTurn != 0 {
		t.Fatalf("measured zero numerator ratio = %+v", r.Efficiency)
	}
	zeroDenominators := Batch{Version: "v1", PollMS: 30000, Start: 0, End: 300000, CoveredMS: 300000, Counts: Counts{ActivityCoveredMS: 300000}}
	r = summarizeForConfig(span, []Batch{zeroDenominators}, 30000)
	if r.Efficiency.RequestsPerTurn != nil || r.Efficiency.ProgressOverhead != nil {
		t.Fatalf("zero denominators must be N/A: %+v", r.Efficiency)
	}
	noIntersection := Batch{Version: "v1", PollMS: 30000, Start: 0, End: 300000, CoveredMS: 300000, Counts: Counts{Attempts: 10}}
	r = summarizeForConfig(span, []Batch{noIntersection}, 30000)
	if r.Efficiency.MatchedCoveredMS != 0 || r.Efficiency.RequestsPerTurn != nil {
		t.Fatalf("disjoint coverage must be N/A: %+v", r.Efficiency)
	}
}

func TestSlowMetricsOpenDoesNotBlockProducers(t *testing.T) {
	release := make(chan struct{})
	c := Start("test", time.Minute, func() (Sink, error) { <-release; return &recorded{}, nil })
	for i := 0; i < cap(c.events)+1; i++ {
		c.Observe(Event{Action: "attempt"})
	}
	if c.dropped.Load() != 1 {
		t.Error("expected one dropped event")
	}
	if _, err := c.Report(t.Context(), "24h", ""); !errors.Is(err, errUnavailable) {
		t.Error(err)
	}
	close(release)
	c.Close()
}

func TestHistoricalDayDoesNotRelabelDifferentZone(t *testing.T) {
	w := window{time.UnixMilli(0).UTC(), time.UnixMilli(86400000).UTC(), true, 24 * time.Hour}
	r := summarize(w, []Batch{{Zone: "Asia/Jakarta", Start: 0, End: 86400000, CoveredMS: 86400000, Counts: Counts{Attempts: 4}}})
	if r.CoveredMS != 0 || r.Totals.Attempts != 0 {
		t.Fatal("relabeled foreign reporting day")
	}
}
