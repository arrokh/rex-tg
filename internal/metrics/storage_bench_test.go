package metrics

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// BenchmarkDashboardMonth measures a local, fully covered 30-day query.
// Keep fixture setup out of the timed portion. Include SQLite sidecars.
func BenchmarkDashboardMonth(b *testing.B) {
	path := filepath.Join(b.TempDir(), "state", "metrics.db")
	db, err := OpenStorage(path, "UTC")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 30)
	for i := 0; i < 8640; i++ {
		at := start.Add(time.Duration(i) * interval)
		item := Batch{Key: fmt.Sprintf("%032x", i+1), Version: "1.0.0", PollMS: 60000, Start: at.UnixMilli(), End: at.Add(interval).UnixMilli(), CoveredMS: interval.Milliseconds(), Counts: Counts{Attempts: 7, Initial: 7, Polls: 5, Outcomes: map[string]int64{"success": 7}, Routes: map[string]int64{"direct": 7}, Sources: map[string]int64{"polling.getUpdates": 5, "outbox.sendMessage": 2}}}
		if err := db.Write(b.Context(), item); err != nil {
			b.Fatal(err)
		}
	}
	var size int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if f, err := os.Stat(path + suffix); err == nil {
			size += f.Size()
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		rows, err := db.Read(b.Context(), start, end, false)
		if err != nil {
			b.Fatal(err)
		}
		r := summarize(window{start, end, false, time.Hour}, rows)
		if r.Totals.Attempts != 8640*7 || r.CoveredMS != end.Sub(start).Milliseconds() {
			b.Fatal("unexpected totals")
		}
	}
	b.ReportMetric(float64(size), "disk-bytes")
}

func BenchmarkStorageWrite(b *testing.B) {
	s, err := OpenStorage(filepath.Join(b.TempDir(), "state", "metrics.db"), "UTC")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()

	base := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	counts := Counts{
		Attempts: 1,
		Initial:  1,
		Outcomes: map[string]int64{"success": 1},
		Sources:  map[string]int64{"outbox.sendMessage": 1},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		start := base.Add(time.Duration(i) * 5 * time.Minute)
		batch := Batch{
			Key:       fmt.Sprintf("%032x", i+1),
			Version:   "v1.2.3",
			Zone:      "UTC",
			PollMS:    30000,
			Start:     start.UnixMilli(),
			End:       start.Add(5 * time.Minute).UnixMilli(),
			CoveredMS: 5 * 60 * 1000,
			Counts:    counts,
		}
		if err := s.Write(context.Background(), batch); err != nil {
			b.Fatal(err)
		}
	}
}
