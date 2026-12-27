package metrics

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

// BenchmarkDashboardYearAnalysis measures a year of daily totals (two builds
// a day) with 30 days of detail for the heatmap, up to the encoded CSV.
func BenchmarkDashboardYearAnalysis(b *testing.B) {
	s := newAnalysisStore(b, "UTC")
	now := time.Date(2026, 6, 17, 12, 0, 0, 0, time.UTC)
	today := now.Truncate(24 * time.Hour)
	counts := func(b *Batch) {
		b.Counts.Attempts, b.Counts.Initial, b.Counts.Polls = 40, 40, 5
		b.Counts.Outcomes = map[string]int64{"success": 39, "timeout": 1}
		b.Counts.Sources = map[string]int64{}
		for _, source := range []string{"polling", "outbox", "progress", "agents_board"} {
			for _, method := range []string{"getUpdates", "sendMessage", "editMessageText", "deleteMessage"} {
				b.Counts.Sources[source+"."+method] = 2
			}
		}
		b.Counts.Activity = map[string]RuntimeActivity{}
		for _, runtime := range []string{"pi", "claude", "codex"} {
			b.Counts.Activity[runtime] = RuntimeActivity{Started: 1, Outcomes: map[string]int64{"final": 1}, ToolCalls: map[string]int64{"read": 3, "shell": 2}}
		}
	}
	for day := 30; day <= 364; day++ {
		s.add("v1", today.AddDate(0, 0, -day), counts)
		s.add("v2", today.AddDate(0, 0, -day).Add(12*time.Hour), counts)
	}
	for at := today.AddDate(0, 0, -29); at.Before(now); at = at.Add(interval) {
		s.add("v2", at, counts)
	}
	query := AnalysisQuery{
		Range: "custom", From: today.AddDate(0, 0, -364).Format(time.DateOnly), To: today.Format(time.DateOnly),
		Base: "version", Version: "v2", BaseVersion: "v1", Dimension: "source", Granularity: "day",
	}
	var before, sample runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	stop, done := make(chan struct{}), make(chan struct{})
	var peak uint64
	go func() {
		defer close(done)
		for {
			runtime.ReadMemStats(&sample)
			peak = max(peak, sample.HeapInuse)
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	size := 0
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		a, err := s.Analyze(b.Context(), query, now)
		if err != nil {
			b.Fatal(err)
		}
		raw, err := Export(a, "csv")
		if err != nil {
			b.Fatal(err)
		}
		size = len(raw)
	}
	b.StopTimer()
	close(stop)
	<-done
	b.ReportMetric(float64(size), "csv-bytes")
	b.ReportMetric(float64(peak-min(peak, before.HeapInuse)), "peak-heap-bytes")
}
