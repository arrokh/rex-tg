package metrics

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"testing"
	"time"
)

// analysisNow is a Wednesday, two minutes past a five-minute boundary.
var analysisNow = time.Date(2026, 6, 17, 12, 2, 0, 0, time.UTC)

type analysisStore struct {
	*Storage
	t testing.TB
	n int
}

func newAnalysisStore(t testing.TB, zone string) *analysisStore {
	t.Helper()
	db, err := OpenStorage(filepath.Join(t.TempDir(), "state", "metrics.db"), zone)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &analysisStore{Storage: db, t: t}
}

// add stores one covered five-minute bucket unless change says otherwise.
func (s *analysisStore) add(version string, at time.Time, change func(*Batch)) {
	s.t.Helper()
	s.n++
	b := Batch{
		Key: fmt.Sprintf("%032x", s.n), Version: version, PollMS: 30_000,
		Start: at.UnixMilli(), End: at.Add(interval).UnixMilli(), CoveredMS: interval.Milliseconds(),
		Counts: Counts{ActivityCoveredMS: interval.Milliseconds()},
	}
	if change != nil {
		change(&b)
	}
	if err := s.Write(s.t.Context(), b); err != nil {
		s.t.Fatal(err)
	}
}

// fill covers [from, to) with quiet buckets and puts attempts in the first.
func (s *analysisStore) fill(version string, from, to time.Time, attempts int64) {
	s.t.Helper()
	for at := from; at.Before(to); at = at.Add(interval) {
		n := attempts
		attempts = 0
		s.add(version, at, func(b *Batch) { b.Counts.Attempts, b.Counts.Initial = n, n })
	}
}

func (s *analysisStore) analyze(q AnalysisQuery) Analysis {
	s.t.Helper()
	a, err := s.Analyze(s.t.Context(), q, analysisNow)
	if err != nil {
		s.t.Fatal(err)
	}
	return a
}

func metric(t testing.TB, a Analysis, key string) MetricComparison {
	t.Helper()
	for _, m := range a.Metrics {
		if m.Key == key {
			return m
		}
	}
	t.Fatalf("metric %q is missing", key)
	return MetricComparison{}
}

func wantNumber(t testing.TB, label string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-9 {
		if got == nil {
			t.Fatalf("%s = nil, want %v", label, want)
		}
		t.Fatalf("%s = %v, want %v", label, *got, want)
	}
}

func hasNotice(a Analysis, code string) bool {
	for _, n := range a.Notices {
		if n.Code == code {
			return true
		}
	}
	return false
}

func TestVersionComparisonNormalizesByCoveredTime(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	s.fill("v1", analysisNow.Truncate(time.Hour).Add(-4*time.Hour), analysisNow.Truncate(time.Hour).Add(-2*time.Hour), 120)
	s.fill("v2", analysisNow.Truncate(time.Hour).Add(-time.Hour), analysisNow.Truncate(time.Hour), 90)

	a := s.analyze(AnalysisQuery{Range: "24h", Base: "version", Version: "v2", BaseVersion: "v1"})
	count := metric(t, a, "attempts")
	wantNumber(t, "v2 attempts", count.Current.Value, 90)
	wantNumber(t, "v1 attempts", count.Baseline.Value, 120)
	rate := metric(t, a, "attempts_per_hour")
	wantNumber(t, "v2 rate", rate.Current.Value, 90)
	wantNumber(t, "v1 rate", rate.Baseline.Value, 60)
	wantNumber(t, "change", rate.Change, 30)
	wantNumber(t, "relative change", rate.Relative, 0.5)
	if a.Current.CoveredMS != time.Hour.Milliseconds() || a.Baseline.CoveredMS != 2*time.Hour.Milliseconds() {
		t.Fatalf("covered time: %d and %d", a.Current.CoveredMS, a.Baseline.CoveredMS)
	}
	if !hasNotice(a, "unequal_coverage") || !hasNotice(a, "partial_coverage") {
		t.Fatalf("unequal and partial coverage are not disclosed: %+v", a.Notices)
	}
}

func TestMidBucketUpgradeAttributesEachCountOnce(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	at := analysisNow.Truncate(time.Hour).Add(-2 * time.Hour)
	split := at.Add(2 * time.Minute)
	s.add("v1", at, func(b *Batch) {
		b.End, b.CoveredMS, b.Counts.ActivityCoveredMS = split.UnixMilli(), 120_000, 120_000
		b.Counts.Attempts = 7
	})
	s.add("v2", split, func(b *Batch) {
		b.End, b.CoveredMS, b.Counts.ActivityCoveredMS = at.Add(interval).UnixMilli(), 180_000, 180_000
		b.Counts.Attempts = 5
	})
	s.add("dev", at.Add(time.Hour), func(b *Batch) { b.Counts.Attempts = 100 })

	a := s.analyze(AnalysisQuery{Range: "24h", Base: "version", Version: "v2", BaseVersion: "v1"})
	attempts := metric(t, a, "attempts")
	wantNumber(t, "new version", attempts.Current.Value, 5)
	wantNumber(t, "old version", attempts.Baseline.Value, 7)
	if a.Current.CoveredMS != 180_000 || a.Baseline.CoveredMS != 120_000 {
		t.Fatalf("split coverage: %d and %d", a.Current.CoveredMS, a.Baseline.CoveredMS)
	}

	all := s.analyze(AnalysisQuery{Range: "24h", Dimension: "version"})
	wantNumber(t, "all versions", metric(t, all, "attempts").Current.Value, 112)
	sum := 0.0
	for _, row := range all.Rows {
		if row.Period == "current" {
			sum += *row.Values[0].Value
		}
	}
	if sum != 112 {
		t.Fatalf("version rows sum to %v, want 112", sum)
	}
	missing := s.analyze(AnalysisQuery{Range: "24h", Base: "version", Version: "v2", BaseVersion: "v0"})
	if missing.Comparable || missing.Baseline.Available || !hasNotice(missing, "no_data") || metric(t, missing, "attempts").Baseline.Value != nil {
		t.Fatalf("a version without telemetry must be not available: %+v", missing.Baseline)
	}
}

func TestZeroBaselineIsNewAndMissingBaselineIsNotAvailable(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	end := analysisNow.Truncate(interval)
	s.fill("v1", end.Add(-24*time.Hour), end, 12)
	missing := metric(t, s.analyze(AnalysisQuery{Range: "24h"}), "attempts")
	if missing.Baseline.Value != nil || missing.Change != nil || missing.Relative != nil || missing.RelativeState != "not_available" {
		t.Fatalf("missing baseline: %+v", missing)
	}

	s.fill("v1", end.Add(-48*time.Hour), end.Add(-24*time.Hour), 0)
	a := s.analyze(AnalysisQuery{Range: "24h"})
	zero := metric(t, a, "attempts")
	wantNumber(t, "zero baseline", zero.Baseline.Value, 0)
	wantNumber(t, "change", zero.Change, 12)
	if zero.Relative != nil || zero.RelativeState != "new" {
		t.Fatalf("relative change from zero: %+v", zero)
	}
	if both := metric(t, a, "retries"); both.RelativeState != "not_available" || *both.Change != 0 {
		t.Fatalf("zero to zero: %+v", both)
	}
	if a.Current.GapCount != 0 || hasNotice(a, "partial_coverage") {
		t.Fatalf("covered quiet time is not a gap: %+v", a.Current)
	}
}

func TestTodayComparesTheSameElapsedTime(t *testing.T) {
	s := newAnalysisStore(t, "Asia/Jakarta") // 19:02 local on 17 June
	midnight := time.Date(2026, 6, 16, 17, 0, 0, 0, time.UTC)
	s.fill("v1", midnight.Add(-24*time.Hour), midnight.Add(-23*time.Hour), 10)
	s.fill("v1", midnight.Add(-2*time.Hour), midnight.Add(-time.Hour), 99) // yesterday evening, later than now
	s.fill("v1", midnight, midnight.Add(time.Hour), 20)
	a := s.analyze(AnalysisQuery{Range: "today"})
	if a.Zone != "Asia/Jakarta" || a.Current.FromUTC != "2026-06-16T17:00:00Z" || a.Current.ToUTC != "2026-06-17T12:00:00Z" ||
		a.Baseline.FromUTC != "2026-06-15T17:00:00Z" || a.Baseline.ToUTC != "2026-06-16T12:00:00Z" {
		t.Fatalf("bounds: %+v %+v", a.Current, a.Baseline)
	}
	wantNumber(t, "yesterday", metric(t, a, "attempts").Baseline.Value, 10)
	if !hasNotice(a, "partial_day") {
		t.Fatal("a partial day needs a notice")
	}
}

func TestRatesLeaveOutCountsWithoutCoverage(t *testing.T) {
	for _, tc := range []struct {
		name  string
		query AnalysisQuery
		day   time.Time
	}{
		{"detail", AnalysisQuery{Range: "custom", From: "2026-06-15", To: "2026-06-15"}, time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)},
		{"daily", AnalysisQuery{Range: "custom", From: "2026-04-15", To: "2026-04-15"}, time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)},
	} {
		s := newAnalysisStore(t, "UTC")
		s.fill("v1", tc.day, tc.day.Add(time.Hour), 60)
		s.add("v1", tc.day.Add(time.Hour), func(b *Batch) {
			b.CoveredMS, b.Counts.ActivityCoveredMS, b.Counts.Attempts = 0, 0, 40
		})
		a := s.analyze(tc.query)
		if (a.Resolution == "day") != (tc.name == "daily") {
			t.Fatalf("%s: resolution %s", tc.name, a.Resolution)
		}
		wantNumber(t, tc.name+" count", metric(t, a, "attempts").Current.Value, 100)
		wantNumber(t, tc.name+" rate", metric(t, a, "attempts_per_hour").Current.Value, 60)
	}
}

// The A+B/B+C fixture of issue 147: only B has both traffic and turns.
func TestComparisonUsesMatchedCoverageBeforeAndAfterRollup(t *testing.T) {
	for _, day := range []time.Time{time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC), time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)} {
		s := newAnalysisStore(t, "UTC")
		turns := func(n int64) map[string]RuntimeActivity {
			return map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": n}}}
		}
		s.add("v1", day, func(b *Batch) { b.Counts.Attempts, b.Counts.ActivityCoveredMS = 30, 0 })
		s.add("v1", day.Add(interval), func(b *Batch) { b.Counts.Attempts, b.Counts.Activity = 10, turns(2) })
		s.add("v1", day.Add(2*interval), func(b *Batch) { b.CoveredMS, b.Counts.Activity = 0, turns(8) })
		// The day before has traffic only, as before Phase 2.
		s.add("v1", day.Add(-24*time.Hour), func(b *Batch) { b.Counts.Attempts, b.Counts.ActivityCoveredMS = 5, 0 })
		date := day.Format(time.DateOnly)
		a := s.analyze(AnalysisQuery{Range: "custom", From: date, To: date})
		m := metric(t, a, "requests_per_turn")
		wantNumber(t, "requests per turn", m.Current.Value, 5)
		if *m.Current.Numerator != 10 || *m.Current.Denominator != 2 || a.Current.MatchedCoveredMS != interval.Milliseconds() {
			t.Fatalf("matched parts: %+v", m.Current)
		}
		if m.Baseline.Value != nil || m.Change != nil || metric(t, a, "completed_turns").Baseline.Value != nil || !hasNotice(a, "no_activity") {
			t.Fatalf("history before activity must stay unavailable: %+v", m)
		}
	}
}

func TestResolutionFollowsDetailRetention(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	today := time.Date(2026, 6, 17, 0, 0, 0, 0, time.UTC)
	for day := 1; day <= 60; day++ {
		s.add("v1", today.AddDate(0, 0, -day), func(b *Batch) { b.Counts.Attempts = 1 })
	}
	if a := s.analyze(AnalysisQuery{Range: "7d", Granularity: "hour"}); a.Resolution != "five_minutes" || a.Heatmap.Clipped || len(a.Heatmap.Cells) != 168 {
		t.Fatalf("recent range: %s %+v", a.Resolution, a.Heatmap)
	}
	a := s.analyze(AnalysisQuery{Range: "30d", Granularity: "day"})
	if a.Resolution != "day" || !hasNotice(a, "range_rounded") || !a.Heatmap.Clipped || len(a.Rows) != 60 {
		t.Fatalf("30 days: %s clipped=%v rows=%d", a.Resolution, a.Heatmap.Clipped, len(a.Rows))
	}
	wantNumber(t, "current", metric(t, a, "attempts").Current.Value, 30)
	wantNumber(t, "baseline", metric(t, a, "attempts").Baseline.Value, 30)
	old := s.analyze(AnalysisQuery{Range: "custom", From: "2026-04-20", To: "2026-05-01"})
	if old.Resolution != "day" || old.Heatmap.Available || len(old.Heatmap.Cells) != 0 {
		t.Fatalf("daily totals must not make a heatmap: %+v", old.Heatmap)
	}
	if _, err := s.Analyze(t.Context(), AnalysisQuery{Range: "30d", Granularity: "hour"}, analysisNow); err != ErrDetail {
		t.Fatalf("hourly rows from daily totals: %v", err)
	}
	if a := s.analyze(AnalysisQuery{Range: "custom", From: "2026-05-20", To: "2026-06-17"}); !hasNotice(a, "today_excluded") || a.Current.ToUTC != "2026-06-17T00:00:00Z" {
		t.Fatalf("a daily comparison must leave out the partial day: %+v", a.Current)
	}
}

func TestHeatmapAndHourlyRowsAcrossClockChanges(t *testing.T) {
	saved := analysisNow
	defer func() { analysisNow = saved }()
	for _, tc := range []struct {
		name, day, kind string
		midnight        time.Time
		hours           int
	}{
		{"autumn", "2026-11-01", "repeated", time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC), 25},
		{"spring", "2026-03-08", "skipped", time.Date(2026, 3, 8, 5, 0, 0, 0, time.UTC), 23},
	} {
		analysisNow = tc.midnight.Add(48 * time.Hour)
		s := newAnalysisStore(t, "America/New_York")
		for hour := range tc.hours {
			s.add("v1", tc.midnight.Add(time.Duration(hour)*time.Hour), func(b *Batch) { b.Counts.Attempts = 1 })
		}
		a := s.analyze(AnalysisQuery{Range: "custom", From: tc.day, To: tc.day, Granularity: "hour"})
		if a.Current.SpanMS != int64(tc.hours)*time.Hour.Milliseconds() || len(a.ClockChanges) != 1 || a.ClockChanges[0].Kind != tc.kind || !hasNotice(a, "unequal_duration") {
			t.Fatalf("%s: span=%d changes=%+v", tc.name, a.Current.SpanMS, a.ClockChanges)
		}
		wantNumber(t, tc.name, metric(t, a, "attempts").Current.Value, float64(tc.hours))
		rows, offsets := 0, map[int]bool{}
		for _, row := range a.Rows {
			if row.Period == "current" {
				rows++
				offsets[row.OffsetSec] = true
			}
		}
		if rows != tc.hours || len(offsets) != 2 {
			t.Fatalf("%s: %d hourly rows with offsets %v", tc.name, rows, offsets)
		}
		for _, cell := range a.Heatmap.Cells {
			want := time.Hour.Milliseconds()
			switch {
			case cell.Day != 6:
				want = 0
			case cell.Hour == 1 && tc.kind == "repeated":
				want *= 2
			case cell.Hour == 2 && tc.kind == "skipped":
				want = 0
			}
			if cell.SpanMS != want {
				t.Fatalf("%s: Sunday %d:00 spans %d ms, want %d", tc.name, cell.Hour, cell.SpanMS, want)
			}
		}
	}
}

func TestHeatmapSeparatesQuietFromMissing(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	monday := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	s.fill("v1", monday, monday.Add(time.Hour), 30)
	s.fill("v1", monday.Add(time.Hour), monday.Add(2*time.Hour), 0)
	a := s.analyze(AnalysisQuery{Range: "7d"})
	wantNumber(t, "09:00", a.Heatmap.Cells[9].Values[0].Value, 30)
	wantNumber(t, "quiet 10:00", a.Heatmap.Cells[10].Values[0].Value, 0)
	if missing := a.Heatmap.Cells[11]; missing.Values[0].Value != nil || missing.SpanMS != time.Hour.Milliseconds() {
		t.Fatalf("missing 11:00: %+v", missing)
	}
}

func TestReportingZoneChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "metrics.db")
	open := func(zone string) *analysisStore {
		db, err := OpenStorage(path, zone)
		if err != nil {
			t.Fatal(err)
		}
		return &analysisStore{Storage: db, t: t}
	}
	s := open("UTC")
	s.add("v1", time.Date(2026, 6, 15, 20, 0, 0, 0, time.UTC), func(b *Batch) { b.Counts.Attempts = 4 })
	s.add("v1", time.Date(2026, 4, 15, 20, 0, 0, 0, time.UTC), func(b *Batch) { b.Counts.Attempts = 9 })
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = open("Asia/Jakarta")
	defer s.Close()
	recent := s.analyze(AnalysisQuery{Range: "custom", From: "2026-06-16", To: "2026-06-16"})
	wantNumber(t, "regrouped detail", metric(t, recent, "attempts").Current.Value, 4)
	old := s.analyze(AnalysisQuery{Range: "custom", From: "2026-04-15", To: "2026-04-15"})
	if old.Comparable || old.Current.Available || !hasNotice(old, "zone_changed") || len(old.Current.Zones) != 1 || old.Current.Zones[0] != "UTC" {
		t.Fatalf("an old day must keep its zone: %+v", old.Current)
	}
	if days := old.Current.StoredDays; len(days) != 1 || days[0].Day != "2026-04-15" || days[0].Zone != "UTC" || days[0].CoveredMS != interval.Milliseconds() {
		t.Fatalf("the original day label is missing: %+v", days)
	}
	_, rows := exportBoth(t, old)
	findRow(t, rows, csvRow{"record": "stored_day", "period": "current", "timezone": "UTC", "item": "2026-04-15"})
	if v := metric(t, old, "attempts"); v.Current.Value != nil || v.Change != nil {
		t.Fatalf("an old daily total was shifted: %+v", v)
	}
}

func TestMixedHistogramsSuppressPercentiles(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	at := analysisNow.Truncate(interval).Add(-time.Hour)
	latency := func(schema int) func(*Batch) {
		return func(b *Batch) {
			b.Counts.HistogramSchema = schema
			b.Counts.Latency[1], b.Counts.LatencyMS = 2, 3000
		}
	}
	s.add("v1", at, latency(0))
	wantNumber(t, "p95", metric(t, s.analyze(AnalysisQuery{}), "latency_p95").Current.Value, 2000)
	s.add("v2", at.Add(interval), latency(1))
	a := s.analyze(AnalysisQuery{})
	p95 := metric(t, a, "latency_p95").Current
	if p95.Value != nil || *p95.Samples != 4 {
		t.Fatalf("mixed histograms gave a percentile: %+v", p95)
	}
	wantNumber(t, "mean", metric(t, a, "latency_mean").Current.Value, 1500)
}

func TestConfigurationAndWorkloadDifferencesAreNamed(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	end := analysisNow.Truncate(interval)
	turns := func(n, polls, poll int64) func(*Batch) {
		return func(b *Batch) {
			b.PollMS, b.Counts.Attempts, b.Counts.Polls = poll, 10, polls
			b.Counts.Activity = map[string]RuntimeActivity{"codex": {Outcomes: map[string]int64{"final": n}}}
		}
	}
	s.add("v1", end.Add(-30*time.Hour), turns(1, 9, 30_000))
	s.add("v2", end.Add(-3*time.Hour), turns(4, 2, 60_000))
	a := s.analyze(AnalysisQuery{Range: "24h"})
	for _, code := range []string{"poll_timeout", "traffic_mix", "workload"} {
		if !hasNotice(a, code) {
			t.Errorf("notice %q is missing: %+v", code, a.Notices)
		}
	}
	wantNumber(t, "poll share, percentage points", metric(t, a, "poll_share").Change, -70)
}

func TestSnapshotIsReproducibleUntilALateWrite(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	end := analysisNow.Truncate(interval)
	s.add("v1", end.Add(-time.Hour), func(b *Batch) { b.Counts.Attempts = 3 })
	first := s.analyze(AnalysisQuery{Range: "24h"})
	s.add("v1", end, nil) // a newer bucket does not change an older range
	later := analysisNow.Add(20 * time.Minute)
	again, err := s.Analyze(t.Context(), first.Filters, later)
	if err != nil || again.Snapshot != first.Snapshot || again.GeneratedAt == first.GeneratedAt {
		t.Fatalf("replayed snapshot %q, want %q (%v)", again.Snapshot, first.Snapshot, err)
	}
	s.add("v1", end.Add(-2*time.Hour), nil)
	if revised, err := s.Analyze(t.Context(), first.Filters, later); err != nil || revised.Snapshot == first.Snapshot {
		t.Fatalf("a late write must change the snapshot (%v)", err)
	}
	if _, err := s.Analyze(t.Context(), first.Filters, analysisNow.Add(2*time.Hour)); err != ErrStale {
		t.Fatalf("old as-of time: %v", err)
	}
}

func TestAnalysisRejectsInvalidQueries(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	for name, q := range map[string]AnalysisQuery{
		"range":            {Range: "1y"},
		"base":             {Base: "other"},
		"dimension":        {Dimension: "session"},
		"granularity":      {Granularity: "minute"},
		"no version":       {Base: "version", Version: "v1"},
		"same version":     {Base: "version", Version: "v1", BaseVersion: "v1"},
		"bad version":      {Version: "a b"},
		"reversed":         {Range: "custom", From: "2026-06-10", To: "2026-06-09"},
		"future":           {Range: "custom", From: "2026-06-10", To: "2026-06-18"},
		"beyond retention": {Range: "custom", From: "2025-06-17", To: "2026-06-01"},
		"stray dates":      {Range: "24h", From: "2026-06-10"},
		"future as-of":     {AsOf: analysisNow.Truncate(interval).Add(interval).UnixMilli()},
		"unaligned as-of":  {AsOf: analysisNow.UnixMilli()},
	} {
		if _, err := s.Analyze(t.Context(), q, analysisNow); err != ErrRange {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAnalysisLimitsAndCancellation(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	end := analysisNow.Truncate(interval)
	sources := map[string]int64{}
	for _, source := range []string{"direct", "outbox", "progress", "dialog", "alert"} {
		for _, method := range []string{"sendMessage", "editMessageText", "deleteMessage", "sendPhoto", "getFile", "sendDocument", "sendChatAction"} {
			sources[source+"."+method] = 1
		}
	}
	s.add("v1", end.Add(-time.Hour), func(b *Batch) { b.Counts.Sources = sources })
	s.add("v1", end.Add(-20*24*time.Hour), func(b *Batch) { b.Counts.Sources = sources })
	if _, err := s.Analyze(t.Context(), AnalysisQuery{Range: "7d", Dimension: "source", Granularity: "hour"}, analysisNow); err != nil {
		t.Fatal(err)
	}
	custom := AnalysisQuery{Range: "custom", From: "2026-06-04", To: "2026-06-17", Dimension: "source", Granularity: "hour"}
	if _, err := s.Analyze(t.Context(), custom, analysisNow); err != ErrTooLarge {
		t.Fatalf("an oversized breakdown must be rejected whole: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Analyze(ctx, AnalysisQuery{}, analysisNow); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read: %v", err)
	}
}

// The comparison and the Phase 1 and 2 summary must agree on the same data.
func TestAnalysisReconcilesWithSummary(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	end := analysisNow.Truncate(interval)
	for i := range 36 {
		s.add("v1", end.Add(-time.Duration(i+1)*20*time.Minute), func(b *Batch) {
			n := int64(i)
			b.Counts.Attempts, b.Counts.Polls, b.Counts.Retries, b.Counts.Limits = 10+n, n, n%3, n%2
			b.Counts.Outcomes = map[string]int64{"success": 8, "api_error": n % 2, "timeout": 1, "cancelled": 1}
			b.Counts.Activity = map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": 1, "error": n % 2}}}
		})
	}
	rows, err := s.Read(t.Context(), end.Add(-24*time.Hour), end, false)
	if err != nil {
		t.Fatal(err)
	}
	r := summarize(window{end.Add(-24 * time.Hour), end, false, interval}, rows)
	a := s.analyze(AnalysisQuery{Range: "24h"})
	for key, want := range map[string]int64{
		"attempts": r.Totals.Attempts, "polls": r.Totals.Polls, "retries": r.Totals.Retries, "rate_limits": r.Totals.Limits,
		"failures": r.Totals.Outcomes["api_error"] + r.Totals.Outcomes["timeout"], "completed_turns": r.Activity["pi"].Completed,
	} {
		wantNumber(t, key, metric(t, a, key).Current.Value, float64(want))
	}
	wantNumber(t, "requests per turn", metric(t, a, "requests_per_turn").Current.Value, *r.Efficiency.RequestsPerTurn)
	if a.Current.CoveredMS != r.CoveredMS {
		t.Fatalf("covered %d, want %d", a.Current.CoveredMS, r.CoveredMS)
	}
}

// In these zones a clock change skips or repeats local midnight.
func TestDaysWithoutOneLocalMidnight(t *testing.T) {
	for _, tc := range []struct{ zone, day, start, end string }{
		{"America/Santiago", "2026-09-05", "2026-09-05T04:00:00Z", "2026-09-06T04:00:00Z"},
		{"America/Santiago", "2026-09-06", "2026-09-06T04:00:00Z", "2026-09-07T03:00:00Z"},
		{"America/Havana", "2026-03-08", "2026-03-08T05:00:00Z", "2026-03-09T04:00:00Z"},
		{"America/Havana", "2025-11-02", "2025-11-02T04:00:00Z", "2025-11-03T05:00:00Z"},
	} {
		zone, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		start, _ := time.Parse(time.RFC3339, tc.start)
		end, _ := time.Parse(time.RFC3339, tc.end)
		for _, at := range []time.Time{start, start.Add(90 * time.Minute), end.Add(-time.Minute)} {
			if from, to := reportingDay(at.UnixMilli(), zone); from != start.UnixMilli() || to != end.UnixMilli() {
				t.Errorf("%s %s at %s: %s to %s", tc.zone, tc.day, at.Format(time.RFC3339), stampUTC(from), stampUTC(to))
			}
		}
		now := end.Add(100 * time.Hour)
		if w, err := dashboardRange(now, zone, "", tc.day); err != nil || !w.start.Equal(start) || !w.end.Equal(end) {
			t.Errorf("%s summary of %s: %s to %s (%v)", tc.zone, tc.day, w.start.UTC(), w.end.UTC(), err)
		}
		if t.Failed() {
			continue // the ranges below would not end
		}
		s := newAnalysisStore(t, tc.zone)
		s.fill("v1", start, end, 24)
		for _, now := range []time.Time{now, end.Add(60 * 24 * time.Hour)} {
			a, err := s.Analyze(t.Context(), AnalysisQuery{Range: "custom", From: tc.day, To: tc.day, Granularity: "day"}, now)
			if err != nil {
				t.Fatal(err)
			}
			if a.Current.SpanMS != end.Sub(start).Milliseconds() || a.Current.CoveredMS != a.Current.SpanMS || a.Current.GapCount != 0 {
				t.Errorf("%s %s (%s): %+v", tc.zone, tc.day, a.Resolution, a.Current)
			}
		}
	}
}

// The page compares the first listed version with the next one.
func TestVersionsOfOneDayAreListedNewestFirst(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	day := time.Date(analysisNow.Year(), analysisNow.Month(), analysisNow.Day()-1, 0, 0, 0, 0, time.UTC)
	s.fill("0.9.0", day, day.Add(time.Hour), 1)
	s.fill("0.10.0", day.Add(time.Hour), day.Add(2*time.Hour), 1)
	a := s.analyze(AnalysisQuery{})
	if len(a.Versions) != 2 || a.Versions[0].Version != "0.10.0" || a.Versions[1].Version != "0.9.0" {
		t.Fatalf("versions = %+v", a.Versions)
	}
}
