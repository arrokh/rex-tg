package metrics

import (
	"context"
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
