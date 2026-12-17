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
func (s *recorded) Write(_ context.Context, b Batch) error {
	if s.fail {
		return errors.New("write failed")
	}
	s.rows = append(s.rows, b)
	return nil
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
