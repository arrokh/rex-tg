package metrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReportingZoneSurvivesTravelAndDetectionFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "metrics.db")
	failed := func() (string, error) { return "", errors.New("no system zone") }
	first, err := openStorage(path, "Asia/Tokyo", failed)
	if err != nil {
		t.Fatal(err)
	}
	if first.Zone().String() != "Asia/Tokyo" {
		t.Fatal(first.Zone())
	}
	var n int
	if err := first.db.QueryRow("SELECT count(*) FROM metrics_metadata WHERE key='default_zone'").Scan(&n); err != nil || n != 0 {
		t.Fatal("override must not replace undetected Mac default", n, err)
	}
	first.Close()
	local := time.Local
	home := func() (string, error) { return "America/New_York", nil }
	second, err := openStorage(path, "", home)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
	travel := func() (string, error) { return "Europe/London", nil }
	third, err := openStorage(path, "Asia/Jakarta", travel)
	if err != nil {
		t.Fatal(err)
	}
	third.Close()
	fourth, err := openStorage(path, "", failed)
	if err != nil {
		t.Fatal(err)
	}
	defer fourth.Close()
	if fourth.Zone().String() != "America/New_York" || time.Local != local {
		t.Fatal("default or scheduler timezone changed")
	}
}

func TestOutageRestoredAcrossRestart(t *testing.T) {
	db := openTestStorage(t, "UTC")
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	first := storageBatch("outage", now.Add(-10*time.Minute), Counts{Outages: 1, LastOutage: now.Add(-9 * time.Minute).UnixMilli()})
	if err := db.Write(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	var c Collector
	outage, err := c.restoreOutage(db, now)
	if err != nil || outage != first.Counts.LastOutage {
		t.Fatal(outage, err)
	}
	var counts Counts
	counts.observe(Event{Action: "outcome", Outcome: "api_error"}, now.UnixMilli(), &outage)
	if outage != 0 || counts.Recoveries != 1 {
		t.Fatal(counts, outage)
	}
	recovery := storageBatch("recovery", now, counts)
	if err := db.Write(t.Context(), recovery); err != nil {
		t.Fatal(err)
	}
	if active, err := c.restoreOutage(db, now.Add(5*time.Minute)); err != nil || active != 0 {
		t.Fatal(active, err)
	}
}

func TestIncidentTimelineSurvivesRestartAcrossRepeatedDSTHourAndLockedReplay(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	var dayStart, dayEnd time.Time
	for days := 0; days <= 365; days++ {
		candidate := now.AddDate(0, 0, -days)
		start := time.Date(candidate.Year(), candidate.Month(), candidate.Day(), 0, 0, 0, 0, loc)
		end := start.AddDate(0, 0, 1)
		if !end.After(now) && end.Sub(start) == 25*time.Hour {
			dayStart, dayEnd = start, end
			break
		}
	}
	if dayStart.IsZero() {
		t.Fatal("no repeated-hour local day found in the retained window")
	}
	prevDayStart := dayStart.AddDate(0, 0, -1)
	openedAt := dayStart.Add(-15 * time.Minute)
	resolvedAt := time.Date(dayStart.Year(), dayStart.Month(), dayStart.Day(), 2, 0, 0, 0, loc).Add(-30 * time.Minute)
	if got := resolvedAt.In(loc).Hour(); got != 1 {
		t.Fatalf("recovery time local hour = %d, want repeated 01:00 hour", got)
	}
	if elapsed := resolvedAt.Sub(openedAt); elapsed != 165*time.Minute {
		t.Fatalf("incident elapsed time = %s, want 2h45m across the DST change", elapsed)
	}

	path := filepath.Join(t.TempDir(), "state", "metrics.db")
	db, err := OpenStorage(path, loc.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if db != nil {
			_ = db.Close()
		}
	}()
	makeBatch := func(label string, at time.Time) Batch {
		b := storageBatch(label, at.Truncate(interval), Counts{})
		b.Zone = loc.String()
		return b
	}
	openBatch := makeBatch("dst-open", openedAt)
	openBatch.IncidentEvents = []IncidentEvent{{
		AtMS: openedAt.UnixMilli(), SinceMS: openedAt.UnixMilli(), Category: "network", State: "opened", Count: 1,
	}}
	resolvedBatch := makeBatch("dst-resolved", resolvedAt)
	resolvedBatch.IncidentEvents = []IncidentEvent{{
		AtMS: resolvedAt.UnixMilli(), SinceMS: openedAt.UnixMilli(), UntilMS: resolvedAt.UnixMilli(), Category: "network", State: "resolved", Count: 1,
	}}
	for bucket := prevDayStart; bucket.Before(dayEnd); bucket = bucket.Add(interval) {
		if bucket.Equal(time.UnixMilli(resolvedBatch.Start)) {
			continue
		}
		batch := makeBatch(fmt.Sprintf("dst-bucket-%d", bucket.UnixMilli()), bucket)
		if bucket.Equal(time.UnixMilli(openBatch.Start)) {
			batch.IncidentEvents = openBatch.IncidentEvents
		}
		if err := db.Write(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}

	locker, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	locker.SetMaxOpenConns(1)
	tx, err := locker.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO metrics_metadata(key,value) VALUES('incident-lock-test','1')`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := db.Write(t.Context(), resolvedBatch); err == nil {
		t.Fatal("incident recovery write succeeded while the metrics database was locked")
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("locked incident write waited %s, want bounded wait under 2s", elapsed)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := db.Write(t.Context(), resolvedBatch); err != nil {
		t.Fatalf("replay recovery after unlocking metrics database: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = nil

	db, err = OpenStorage(path, loc.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Write(t.Context(), resolvedBatch); err != nil {
		t.Fatalf("idempotent recovery replay after restart: %v", err)
	}
	from := prevDayStart.Add(-time.Hour)
	events, err := db.ReadIncidentEvents(t.Context(), from, dayEnd)
	if err != nil || len(events) != 2 {
		t.Fatalf("persisted incident transitions = %+v, %v; want one open and one recovery", events, err)
	}

	dailyRows, err := db.Read(t.Context(), prevDayStart, dayEnd, true)
	if err != nil || len(dailyRows) != 2 {
		t.Fatalf("daily rows across DST = %+v, %v", dailyRows, err)
	}
	if dailyRows[0].Start != prevDayStart.UnixMilli() || dailyRows[0].End-dailyRows[0].Start != int64(24*time.Hour/time.Millisecond) ||
		dailyRows[1].Start != dayStart.UnixMilli() || dailyRows[1].End-dailyRows[1].Start != int64(25*time.Hour/time.Millisecond) ||
		dailyRows[0].CoveredMS != int64(24*time.Hour/time.Millisecond) || dailyRows[1].CoveredMS != int64(25*time.Hour/time.Millisecond) {
		t.Fatalf("local-day rollups = %+v; want full 24h then 25h UTC coverage", dailyRows)
	}

	byDay := func(w window, rows []Batch, eventEnd time.Time, wantStatus string, wantStart time.Time, wantEnd int64, wantDuration time.Duration) Incident {
		t.Helper()
		dayEvents, err := db.ReadIncidentEvents(t.Context(), from, eventEnd)
		if err != nil {
			t.Fatal(err)
		}
		incidents, _ := incidentsForReport(w, rows, dayEvents, nil, 30_000, eventEnd)
		for _, incident := range incidents {
			if incident.Category == "network" {
				if incident.Status != wantStatus || incident.Start != wantStart.UnixMilli() || incident.End != wantEnd || incident.DurationMS != wantDuration.Milliseconds() {
					t.Fatalf("daily network incident = %+v; want status=%s start=%s end=%d duration=%s", incident, wantStatus, wantStart, wantEnd, wantDuration)
				}
				return incident
			}
		}
		t.Fatalf("daily network incident missing: %+v", incidents)
		return Incident{}
	}

	prevRows, err := db.Read(t.Context(), prevDayStart, dayStart, true)
	if err != nil {
		t.Fatal(err)
	}
	byDay(window{start: prevDayStart, end: dayStart, daily: true, step: 24 * time.Hour}, prevRows, dayStart, "active", openedAt, 0, dayStart.Sub(openedAt))
	targetRows, err := db.Read(t.Context(), dayStart, dayEnd, true)
	if err != nil {
		t.Fatal(err)
	}
	byDay(window{start: dayStart, end: dayEnd, daily: true, step: 25 * time.Hour}, targetRows, dayEnd, "resolved", openedAt, resolvedAt.UnixMilli(), resolvedAt.Sub(dayStart))

	fullWindow := window{start: prevDayStart, end: dayEnd, daily: true, step: dayEnd.Sub(prevDayStart)}
	full, _ := incidentsForReport(fullWindow, dailyRows, events, nil, 30_000, dayEnd)
	var network []Incident
	for _, incident := range full {
		if incident.Category == "network" {
			network = append(network, incident)
		}
	}
	if len(network) != 1 || network[0].Status != "resolved" || network[0].Start != openedAt.UnixMilli() || network[0].End != resolvedAt.UnixMilli() || network[0].DurationMS != 165*time.Minute.Milliseconds() {
		t.Fatalf("recovered cross-midnight incident = %+v; want exactly one 2h45m incident", network)
	}
}

func TestTrafficAnomalyRemainsStableAfterStorageRestartAndReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "metrics.db")
	db, err := OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(interval).Add(-14 * interval)
	batches := make([]Batch, 14)
	for i := range batches {
		attempts := int64(4)
		if i >= 12 {
			attempts = 20
		}
		b := anomalyBatch(start, i, 30_000, attempts, interval.Milliseconds())
		b.Key = storageKey(fmt.Sprintf("anomaly-replay-%d", i))
		b.Version, b.Zone = "test", "UTC"
		batches[i] = b
		if err := db.Write(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	w := window{start: start.Add(12 * interval), end: start.Add(14 * interval), step: interval}
	firstIncidents, firstStatus := detectTrafficAnomalies(batches, 30_000, w, w.end.UnixMilli())
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, b := range batches[12:] {
		if err := db.Write(t.Context(), b); err != nil {
			t.Fatalf("idempotent anomaly-bucket replay: %v", err)
		}
	}

	for attempt := 0; attempt < 3; attempt++ {
		lastEnd := time.UnixMilli(batches[len(batches)-1].End)
		for lastEnd.Before(time.Now().UTC().Truncate(interval)) {
			i := len(batches)
			b := anomalyBatch(start, i, 30_000, 20, interval.Milliseconds())
			b.Key = storageKey(fmt.Sprintf("anomaly-replay-%d", i))
			b.Version, b.Zone = "test", "UTC"
			if err := db.Write(t.Context(), b); err != nil {
				t.Fatal(err)
			}
			batches = append(batches, b)
			lastEnd = time.UnixMilli(b.End)
		}
		fresh := &Collector{version: "test", pollMS: 30_000, start: time.Now().Add(-time.Hour), queries: make(chan struct{}, 2)}
		fresh.current.Store(&backend{db})
		report, err := fresh.Report(t.Context(), "24h", "")
		if err != nil {
			t.Fatal(err)
		}
		if report.Anomaly.State == "active" {
			var anomalies []Incident
			for _, incident := range report.Incidents {
				if incident.Category == "traffic_anomaly" {
					anomalies = append(anomalies, incident)
				}
			}
			if len(anomalies) != 1 || anomalies[0].Status != "active" || anomalies[0].Start != batches[12].Start ||
				anomalies[0].Actual != 20 || anomalies[0].Baseline != 4 || anomalies[0].Threshold != 20 ||
				report.Anomaly.ValidSamples < report.Anomaly.RequiredSamples || report.Anomaly.RequiredSamples != 12 {
				t.Fatalf("fresh collector anomaly report = %+v, state=%+v", anomalies, report.Anomaly)
			}
			persisted, err := db.Read(t.Context(), start, time.UnixMilli(batches[len(batches)-1].End), false)
			if err != nil || len(persisted) != len(batches) {
				t.Fatalf("retained anomaly buckets = %d, %v; want %d", len(persisted), err, len(batches))
			}
			replayedIncidents, replayedStatus := detectTrafficAnomalies(persisted, 30_000, w, w.end.UnixMilli())
			if len(firstIncidents) != 1 || len(replayedIncidents) != 1 || firstIncidents[0] != replayedIncidents[0] || firstStatus != replayedStatus ||
				replayedIncidents[0].Status != "active" || replayedIncidents[0].Start != batches[12].Start || replayedStatus.State != "active" {
				t.Fatalf("anomaly changed after restart/replay: before=%+v %+v after=%+v %+v", firstIncidents, firstStatus, replayedIncidents, replayedStatus)
			}
			return
		}
	}
	t.Fatal("fresh collector did not rebuild the active anomaly from retained buckets")
}

func TestOutageRestoredFromIncidentEventsBeforeDailyRollup(t *testing.T) {
	db := openTestStorage(t, "UTC")
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	start := now.Add(-4 * time.Minute).UnixMilli()
	opened := storageBatch("recent-outage-open", now.Add(-5*time.Minute), Counts{})
	opened.IncidentEvents = []IncidentEvent{{AtMS: start, SinceMS: start, Category: "network", State: "opened", Count: 1}}
	if err := db.Write(t.Context(), opened); err != nil {
		t.Fatal(err)
	}
	var c Collector
	if got, err := c.restoreOutage(db, now); err != nil || got != start {
		t.Fatalf("restored outage = %d, %v; want %d", got, err, start)
	}

	resolvedAt := now.Add(time.Minute).UnixMilli()
	resolved := storageBatch("recent-outage-resolved", now, Counts{})
	resolved.IncidentEvents = []IncidentEvent{{AtMS: resolvedAt, SinceMS: start, UntilMS: resolvedAt, Category: "network", State: "resolved", Count: 1}}
	if err := db.Write(t.Context(), resolved); err != nil {
		t.Fatal(err)
	}
	if got, err := c.restoreOutage(db, now.Add(2*time.Minute)); err != nil || got != 0 {
		t.Fatalf("restored resolved outage = %d, %v", got, err)
	}
}

func TestStoredAttachmentLabelsAndSyntheticPrivacy(t *testing.T) {
	db := openTestStorage(t, "UTC")
	b := storageBatch("safe-attachments", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Counts{
		Sources: map[string]int64{"outbox.sendDocument": 1, "outbox.sendPhoto": 1, "synthetic-private-id.private-command": 1},
		Network: map[string]int64{"timeout": 1, "private-host": 1},
	})
	if err := db.Write(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Read(t.Context(), time.UnixMilli(b.Start), time.UnixMilli(b.End), false)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	counts := rows[0].Counts
	if counts.Sources["outbox.sendDocument"] != 1 || counts.Sources["outbox.sendPhoto"] != 1 || counts.Sources["other.other"] != 1 || counts.Network["other"] != 1 {
		t.Fatal(counts)
	}
	var raw string
	if err := db.db.QueryRow("SELECT counts_json FROM metrics_detail").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "private") {
		t.Fatal("sensitive classification retained")
	}
}

func TestFullMetricsStorageDropsOnlyTelemetry(t *testing.T) {
	db := openTestStorage(t, "UTC")
	var pages int
	if err := db.db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(fmt.Sprintf("PRAGMA max_page_count=%d", pages)); err != nil {
		t.Fatal(err)
	}
	c := Collector{version: "dev", pollMS: 60000}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	for i := range 100 {
		a := accumulator{start: start + int64(i)*300000, counts: Counts{Attempts: 1, Initial: 1, Sources: map[string]int64{"outbox.sendMessage": 1}}}
		c.flush(db, &a, a.start+300000)
		if c.failed.Load() {
			break
		}
	}
	if !c.failed.Load() || c.dropped.Load() == 0 {
		t.Fatal("expected isolated SQLite page-limit failure")
	}
}

func TestDailySummaryAgreesWithCommittedBuckets(t *testing.T) {
	db := openTestStorage(t, "UTC")
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 8 {
		b := storageBatch(fmt.Sprint("daily-", i), day.Add(time.Duration(i)*interval), Counts{Attempts: int64(i + 1), Initial: int64(i + 1), Sources: map[string]int64{"outbox.sendMessage": int64(i + 1)}})
		if err := db.Write(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	w := window{day, day.AddDate(0, 0, 1), false, interval}
	detail, err := db.Read(t.Context(), w.start, w.end, false)
	if err != nil {
		t.Fatal(err)
	}
	buckets := summarize(w, detail)
	w.daily = true
	w.step = 24 * time.Hour
	rows, err := db.Read(t.Context(), w.start, w.end, true)
	if err != nil {
		t.Fatal(err)
	}
	daily := summarize(w, rows)
	if daily.Totals.Attempts != 36 || daily.Totals.Attempts != buckets.Totals.Attempts || daily.CoveredMS != buckets.CoveredMS {
		t.Fatal(daily, buckets)
	}
}

func TestBuildHandoffLateFlushAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "metrics.db")
	db, err := OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	// This launcher is replaced while A is still running. Only startup build
	// labels enter the same flush path used by the daemon.
	cli := filepath.Join(t.TempDir(), "rex-tg")
	if err := os.Symlink("build-A", cli); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC).UnixMilli()
	a := Collector{version: "A", pollMS: 60000}
	aa := accumulator{start: start, counts: Counts{Attempts: 2, Initial: 2}}
	if err := os.Remove(cli); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("build-B", cli); err != nil {
		t.Fatal(err)
	}
	b := Collector{version: "B", pollMS: 30000}
	bb := accumulator{start: start + 60000, counts: Counts{Attempts: 3, Initial: 3}}
	b.flush(db, &bb, start+120000)
	a.flush(db, &aa, start+60000) // outgoing flush arrives after incoming B
	if a.failed.Load() || b.failed.Load() {
		t.Fatal("handoff write failed")
	}
	db.Close()
	db, err = OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, daily := range []bool{false, true} {
		rows, err := db.Read(context.Background(), time.UnixMilli(start), time.UnixMilli(start+300000), daily)
		if err != nil || len(rows) != 2 {
			t.Fatal(rows, err)
		}
		var counts Counts
		var covered int64
		versions := map[string]int64{}
		for _, r := range rows {
			counts.Add(r.Counts)
			covered += r.CoveredMS
			versions[r.Version] = r.Counts.Attempts
		}
		if counts.Attempts != 5 || covered != 120000 || versions["A"] != 2 || versions["B"] != 3 {
			t.Fatal(counts, covered, versions)
		}
	}
	for i, label := range []string{"", "dev"} {
		unknown := Collector{version: label, pollMS: 60000}
		acc := accumulator{start: start + int64(2+i)*60000}
		unknown.flush(db, &acc, acc.start+60000)
	}
	rows, err := db.Read(t.Context(), time.UnixMilli(start), time.UnixMilli(start+300000), false)
	if err != nil || len(rows) != 4 || rows[2].Version != "unknown" || rows[3].Version != "dev" {
		t.Fatal(rows, err)
	}
}
