package metrics

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func openTestStorage(t *testing.T, zone string) *Storage {
	t.Helper()
	s, err := OpenStorage(filepath.Join(t.TempDir(), "state", "metrics.db"), zone)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close metrics storage: %v", err)
		}
	})
	return s
}

func storageKey(label string) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:16])
}

func storageBatch(key string, start time.Time, counts Counts) Batch {
	return Batch{
		Key:       storageKey(key),
		Version:   "v1.2.3",
		Zone:      "UTC",
		PollMS:    30000,
		Start:     start.UnixMilli(),
		End:       start.Add(5 * time.Minute).UnixMilli(),
		CoveredMS: 5 * 60 * 1000,
		Counts:    counts,
	}
}

func TestOpenStorageZoneAndPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "private", "metrics.db")

	first, err := OpenStorage(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defaultZone := first.Zone().String()
	if defaultZone == "" || defaultZone == "Local" {
		t.Fatalf("stored default zone = %q, want a named timezone", defaultZone)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	for _, want := range []struct {
		path string
		mode uint32
	}{{filepath.Dir(path), 0o700}, {path, 0o600}} {
		fi, err := os.Stat(want.path)
		if err != nil {
			t.Fatal(err)
		}
		if got := uint32(fi.Mode().Perm()); got != want.mode {
			t.Errorf("%s mode = %04o, want %04o", want.path, got, want.mode)
		}
	}

	override, err := OpenStorage(path, "Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	if got := override.Zone().String(); got != "Asia/Tokyo" {
		t.Errorf("override zone = %q", got)
	}
	if err := override.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStorage(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.Zone().String(); got != defaultZone {
		t.Errorf("restored default zone = %q, want %q", got, defaultZone)
	}
	if _, err := OpenStorage(filepath.Join(dir, "invalid.db"), "Not/A-Real-Zone"); err == nil {
		t.Fatal("invalid timezone was accepted")
	}
	if _, err := OpenStorage("relative/metrics.db", "UTC"); err == nil {
		t.Fatal("relative storage path was accepted")
	}
}

func TestStorageWriteReadAndIdempotency(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "metrics.db")
	s, err := OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close metrics storage: %v", err)
		}
	})
	start := time.Date(2025, time.April, 3, 12, 0, 0, 0, time.UTC)
	first := storageBatch("batch-1", start, Counts{
		Attempts: 2,
		Initial:  2,
		Outcomes: map[string]int64{"success": 2},
		Sources:  map[string]int64{"outbox.sendMessage": 2},
		Latency:  [8]int64{1, 0, 0, 0, 0, 0, 0, 0},
	})
	badKey := first
	badKey.Key = "not-an-opaque-hex-key"
	if err := s.Write(context.Background(), badKey); err == nil {
		t.Fatal("non-hex batch key was accepted")
	}
	if err := s.Write(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(context.Background(), first); err != nil {
		t.Fatalf("duplicate committed batch: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(context.Background(), first); err != nil {
		t.Fatalf("duplicate committed batch after reopen: %v", err)
	}

	second := storageBatch("batch-2", start.Add(5*time.Minute), Counts{
		Attempts:   1,
		Retries:    1,
		MaxRetryMS: 500,
		Outcomes:   map[string]int64{"api_error": 1},
		Sources:    map[string]int64{"outbox.sendMessage": 1},
	})
	if err := s.Write(context.Background(), second); err != nil {
		t.Fatal(err)
	}

	from, to := start.Add(-time.Second), start.Add(10*time.Minute)
	detail, err := s.Read(context.Background(), from, to, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail) != 2 || detail[0].Key != first.Key || detail[1].Key != second.Key {
		t.Fatalf("detail records = %+v", detail)
	}
	if !reflect.DeepEqual(detail[0].Counts, first.Counts) || !reflect.DeepEqual(detail[1].Counts, second.Counts) {
		t.Fatalf("detail counts = %+v", detail)
	}

	daily, err := s.Read(context.Background(), start, start.Add(24*time.Hour), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(daily) != 1 {
		t.Fatalf("daily records = %d, want 1: %+v", len(daily), daily)
	}
	want := Counts{
		Attempts:   3,
		Initial:    2,
		Retries:    1,
		MaxRetryMS: 500,
		Outcomes:   map[string]int64{"success": 2, "api_error": 1},
		Sources:    map[string]int64{"outbox.sendMessage": 3},
		Latency:    [8]int64{1, 0, 0, 0, 0, 0, 0, 0},
	}
	if !reflect.DeepEqual(daily[0].Counts, want) {
		t.Fatalf("daily counts = %+v, want %+v", daily[0].Counts, want)
	}
	if daily[0].CoveredMS != 10*60*1000 || daily[0].Zone != "UTC" || daily[0].PollMS != 30000 {
		t.Fatalf("daily attribution = %+v", daily[0])
	}

	changed := first
	changed.Counts.Attempts++
	if err := s.Write(context.Background(), changed); !errors.Is(err, errStorageKeyReuse) {
		t.Fatalf("reused changed key error = %v", err)
	}
	overlap := storageBatch("batch-3", start.Add(time.Minute), Counts{Attempts: 1})
	if err := s.Write(context.Background(), overlap); !errors.Is(err, errStorageOverlap) {
		t.Fatalf("overlapping interval error = %v", err)
	}
	if _, err := s.Read(context.Background(), to, from, false); !errors.Is(err, ErrRange) {
		t.Fatalf("invalid read range error = %v", err)
	}
}

func TestStorageDailyRollupKeepsVersionAndPollSplits(t *testing.T) {
	s := openTestStorage(t, "UTC")
	start := time.Date(2025, time.May, 7, 12, 0, 0, 0, time.UTC)
	first := Batch{
		Key: storageKey("outgoing"), Version: "v1.0.0", Zone: "UTC", PollMS: 30000,
		Start: start.UnixMilli(), End: start.Add(2 * time.Minute).UnixMilli(), CoveredMS: 2 * 60 * 1000,
		Counts: Counts{Attempts: 2, ActivityCoveredMS: 2 * 60 * 1000, Activity: map[string]RuntimeActivity{"pi": {Started: 1, Outcomes: map[string]int64{"final": 1}}}, Board: map[string]int64{"updated": 3}},
	}
	second := Batch{
		Key: storageKey("incoming"), Version: "v1.1.0", Zone: "UTC", PollMS: 45000,
		Start: start.Add(2 * time.Minute).UnixMilli(), End: start.Add(5 * time.Minute).UnixMilli(), CoveredMS: 3 * 60 * 1000,
		Counts: Counts{Attempts: 3, ActivityCoveredMS: 3 * 60 * 1000, Activity: map[string]RuntimeActivity{"codex": {Started: 2, Outcomes: map[string]int64{"interrupted": 1}}}, Board: map[string]int64{"suppressed": 4}},
	}
	for _, batch := range []Batch{first, second} {
		if err := s.Write(context.Background(), batch); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.Read(context.Background(), start, start.Add(24*time.Hour), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("version/config rollups = %+v", rows)
	}
	if rows[0].Version != first.Version || rows[0].PollMS != first.PollMS || rows[0].Counts.Attempts != 2 || rows[0].CoveredMS != first.CoveredMS || rows[0].Counts.ActivityCoveredMS != first.Counts.ActivityCoveredMS || rows[0].Counts.Activity["pi"].Outcomes["final"] != 1 || rows[0].Counts.Board["updated"] != 3 {
		t.Errorf("outgoing rollup = %+v", rows[0])
	}
	if rows[1].Version != second.Version || rows[1].PollMS != second.PollMS || rows[1].Counts.Attempts != 3 || rows[1].CoveredMS != second.CoveredMS || rows[1].Counts.ActivityCoveredMS != second.Counts.ActivityCoveredMS || rows[1].Counts.Activity["codex"].Outcomes["interrupted"] != 1 || rows[1].Counts.Board["suppressed"] != 4 {
		t.Errorf("incoming rollup = %+v", rows[1])
	}
}

func TestCountsAddSumsMapsAndKeepsMaxima(t *testing.T) {
	var total Counts
	total.Add(Counts{
		Attempts: 4, Outages: 1, Recoveries: 1, LatencyMS: 1200,
		MaxRetryMS: 500, LastOutage: 100, LastRecovery: 120, CooldownUntil: 200,
		Latency: [8]int64{1, 2}, Outcomes: map[string]int64{"success": 2},
		Routes: map[string]int64{"direct": 3}, Sources: map[string]int64{"outbox.sendMessage": 2},
		LimitSources: map[string]int64{"outbox.sendMessage": 1}, Delivery: map[string]int64{"sent": 1},
	})
	total.Add(Counts{
		Attempts: 6, Outages: 2, Recoveries: 3, LatencyMS: 800,
		MaxRetryMS: 300, LastOutage: 90, LastRecovery: 130, CooldownUntil: 180,
		Latency: [8]int64{2, 0}, Outcomes: map[string]int64{"success": 1, "timeout": 1},
		Routes: map[string]int64{"proxy": 1}, Sources: map[string]int64{"direct.getMe": 1},
		LimitSources: map[string]int64{"outbox.sendMessage": 2}, Delivery: map[string]int64{"failed": 1},
	})
	want := Counts{
		Attempts: 10, Outages: 3, Recoveries: 4, LatencyMS: 2000,
		MaxRetryMS: 500, LastOutage: 100, LastRecovery: 130, CooldownUntil: 200,
		Latency: [8]int64{3, 2}, Outcomes: map[string]int64{"success": 3, "timeout": 1},
		Routes:       map[string]int64{"direct": 3, "proxy": 1},
		Sources:      map[string]int64{"outbox.sendMessage": 2, "direct.getMe": 1},
		LimitSources: map[string]int64{"outbox.sendMessage": 3},
		Delivery:     map[string]int64{"sent": 1, "failed": 1},
	}
	if !reflect.DeepEqual(total, want) {
		t.Fatalf("Add() = %+v, want %+v", total, want)
	}
}

func TestStorageDailyRollupsUseLocalMidnightAcrossDST(t *testing.T) {
	s := openTestStorage(t, "America/New_York")
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		date string
		want time.Duration
	}{
		{"2025-03-09", 23 * time.Hour},
		{"2025-11-02", 25 * time.Hour},
	} {
		day, err := time.ParseInLocation("2006-01-02", tc.date, loc)
		if err != nil {
			t.Fatal(err)
		}
		batch := storageBatch("dst-"+strings.ReplaceAll(tc.date, "-", ""), day.Add(12*time.Hour), Counts{Attempts: 1})
		batch.Zone = loc.String()
		if err := s.Write(context.Background(), batch); err != nil {
			t.Fatal(err)
		}
		start, end := reportingDay(batch.Start, loc)
		if got := time.Duration(end-start) * time.Millisecond; got != tc.want {
			t.Errorf("%s day length = %s, want %s", tc.date, got, tc.want)
		}
	}
	from := time.Date(2025, time.March, 9, 0, 0, 0, 0, loc)
	to := time.Date(2025, time.November, 3, 0, 0, 0, 0, loc)
	rows, err := s.Read(context.Background(), from, to, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("daily rows = %d, want 2: %+v", len(rows), rows)
	}
}

func TestStorageRequiresPrivateDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "shared")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(filepath.Join(dir, "metrics.db"), "UTC"); err == nil {
		t.Fatal("storage accepted a non-private parent directory")
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o755 {
		t.Fatalf("storage changed existing directory permissions to %04o", got)
	}
}

func TestStorageMaintenanceRetention(t *testing.T) {
	s := openTestStorage(t, "UTC")
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		key string
		at  time.Time
	}{
		{"expired", now.Add(-367 * 24 * time.Hour)},
		{"partial-oldest-day", time.Date(2025, time.January, 2, 10, 0, 0, 0, time.UTC)},
		{"detail-pruned", now.Add(-200 * 24 * time.Hour)},
		{"recent", now.Add(-10 * 24 * time.Hour)},
	}
	for i, tc := range cases {
		b := storageBatch(tc.key, tc.at, Counts{Attempts: int64(i + 1)})
		b.IncidentEvents = []IncidentEvent{{AtMS: b.Start + 1, Category: "telegram_429", State: "observed", Method: "sendMessage", Count: 1}}
		if err := s.Write(context.Background(), b); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Maintenance(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if err := s.Maintenance(context.Background(), now); err != nil {
		t.Fatalf("repeat maintenance: %v", err)
	}

	from, to := now.Add(-370*24*time.Hour), now.Add(time.Hour)
	detail, err := s.Read(context.Background(), from, to, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail) != 1 || detail[0].Key != storageKey("recent") {
		t.Fatalf("retained detail = %+v", detail)
	}
	daily, err := s.Read(context.Background(), from, to, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(daily) != 3 {
		t.Fatalf("retained daily rows = %d: %+v", len(daily), daily)
	}
	incidentRows, err := s.ReadIncidentEvents(context.Background(), from, to)
	if err != nil || len(incidentRows) != 2 {
		t.Fatalf("retained incident events = %+v, %v", incidentRows, err)
	}
	// The receipt survives detail pruning, so a replay cannot inflate a rollup.
	mid := storageBatch("detail-pruned", now.Add(-200*24*time.Hour), Counts{Attempts: 3})
	mid.IncidentEvents = []IncidentEvent{{AtMS: mid.Start + 1, Category: "telegram_429", State: "observed", Method: "sendMessage", Count: 1}}
	if err := s.Write(context.Background(), mid); err != nil {
		t.Fatalf("replay after detail pruning: %v", err)
	}
	dailyAgain, err := s.Read(context.Background(), from, to, true)
	if err != nil {
		t.Fatal(err)
	}
	var attempts int64
	for _, row := range dailyAgain {
		attempts += row.Counts.Attempts
	}
	if attempts != 9 {
		t.Fatalf("daily attempts after duplicate replay = %d, want 9", attempts)
	}
}

func TestStorageBoundsDimensionsAndRejectsNewerSchema(t *testing.T) {
	s := openTestStorage(t, "UTC")
	b := storageBatch("invalid", time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Counts{
		Outcomes: map[string]int64{"private description": 1},
		Sources:  map[string]int64{"private source.privateMethod": 2},
		Delivery: map[string]int64{"private state": 3},
	})
	if err := s.Write(context.Background(), b); err != nil {
		t.Fatalf("write with unknown dimensions: %v", err)
	}
	rows, err := s.Read(context.Background(), time.UnixMilli(b.Start), time.UnixMilli(b.End), false)
	if err != nil {
		t.Fatal(err)
	}
	wantCounts := Counts{
		Outcomes: map[string]int64{"other": 1},
		Sources:  map[string]int64{"other.other": 2},
		Delivery: map[string]int64{"other": 3},
	}
	if len(rows) != 1 || !reflect.DeepEqual(rows[0].Counts, wantCounts) {
		t.Fatalf("normalized dimensions = %+v, want %+v", rows, wantCounts)
	}
	var raw string
	if err := s.db.QueryRow(`SELECT counts_json FROM metrics_detail WHERE key=?`, b.Key).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "private") {
		t.Fatalf("raw dimension persisted: %s", raw)
	}
	tooMany := make(map[string]int64, 4097)
	for i := 0; i < 4097; i++ {
		tooMany[strconv.Itoa(i)] = 1
	}
	large := storageBatch("too-many", time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC), Counts{Outcomes: tooMany})
	if err := s.Write(context.Background(), large); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("unbounded dimension error = %v", err)
	}

	path := filepath.Join(t.TempDir(), "state", "future.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 4`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(path, "UTC"); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("newer schema error = %v", err)
	}
}

func TestStorageMigratesVersionOneWithoutLosingHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "metrics.db")
	s, err := OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	b := storageBatch("v1-history", time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC), Counts{Attempts: 7, Polls: 2})
	if err := s.Write(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE metrics_incident_event`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	migrated, err := OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	var version int
	if err := migrated.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 3 {
		t.Fatalf("schema version = %d, want 3", version)
	}
	rows, err := migrated.Read(context.Background(), time.UnixMilli(b.Start), time.UnixMilli(b.End), false)
	if err != nil || len(rows) != 1 || rows[0].Counts.Attempts != 7 || rows[0].Counts.Polls != 2 || len(rows[0].Counts.Activity) != 0 {
		t.Fatalf("migrated history = %+v, %v", rows, err)
	}
}

func TestStorageMigratesVersionTwoWithoutLosingHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "metrics.db")
	s, err := OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	b := storageBatch("v2-history", time.Date(2025, 2, 2, 0, 0, 0, 0, time.UTC), Counts{Attempts: 9, Polls: 3})
	if err := s.Write(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE metrics_incident_event`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	migrated, err := OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	var version int
	if err := migrated.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("schema version = %d, %v", version, err)
	}
	rows, err := migrated.Read(context.Background(), time.UnixMilli(b.Start), time.UnixMilli(b.End), false)
	if err != nil || len(rows) != 1 || rows[0].Counts.Attempts != 9 || rows[0].Counts.Polls != 3 {
		t.Fatalf("migrated history = %+v, %v", rows, err)
	}
}

func TestStoragePersistsBoundedIncidentEventsIdempotently(t *testing.T) {
	s := openTestStorage(t, "UTC")
	start := time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC)
	b := storageBatch("incident-events", start, Counts{Attempts: 1})
	b.IncidentEvents = []IncidentEvent{
		{AtMS: b.Start + 1_000, Category: "network", State: "opened", Count: 1},
		{AtMS: b.Start + 2_000, Category: "method_cooldown", State: "observed", Method: "sendMessage", UntilMS: b.Start + 5_000, Count: 1},
	}
	if err := s.Write(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	events, err := s.ReadIncidentEvents(context.Background(), start, start.Add(5*time.Minute))
	if err != nil || len(events) != 2 || events[0].Category != "network" || events[1].Method != "sendMessage" {
		t.Fatalf("incident events = %+v, %v", events, err)
	}

	private := storageBatch("incident-private-label", start.Add(5*time.Minute), Counts{})
	private.IncidentEvents = []IncidentEvent{{AtMS: private.Start + 1, Category: "PRIVATE_CATEGORY", State: "PRIVATE_STATE", Method: "PRIVATE_METHOD", Count: 1}}
	if err := s.Write(context.Background(), private); err != nil {
		t.Fatal(err)
	}
	clean, err := s.ReadIncidentEvents(context.Background(), start.Add(5*time.Minute), start.Add(10*time.Minute))
	if err != nil || len(clean) != 1 || clean[0].Category != "other" || clean[0].State != "other" || clean[0].Method != "other" {
		t.Fatalf("unbounded incident labels = %+v, %v", clean, err)
	}
}

func TestStorageWriteHasBoundedSQLiteLockWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "lock.db")
	s, err := OpenStorage(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	locker, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	tx, err := locker.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO metrics_metadata(key,value) VALUES('lock-test','1')`); err != nil {
		t.Fatal(err)
	}
	batch := storageBatch("locked", time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC), Counts{Attempts: 1})
	started := time.Now()
	err = s.Write(context.Background(), batch)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("write succeeded while another transaction held the SQLite lock")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("locked write waited %s, want bounded wait under 2s", elapsed)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(context.Background(), batch); err != nil {
		t.Fatalf("write after releasing lock: %v", err)
	}
}
