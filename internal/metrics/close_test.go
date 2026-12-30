package metrics

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// The last events before a stop often come in the millisecond of the stop: the
// open long poll ends with an error. The last batch must keep them, and all
// other counts with them.
func TestCloseKeepsEventsOfItsLastMillisecond(t *testing.T) {
	for i := range 20 {
		path := filepath.Join(t.TempDir(), "state", "metrics.db")
		opened := make(chan struct{})
		c := Start("v1", time.Second, func() (Sink, error) {
			defer close(opened)
			return OpenStorage(path, "Asia/Jakarta")
		})
		<-opened
		time.Sleep(2 * time.Millisecond)
		c.Observe(Event{Action: "turn_started", Runtime: "pi"})
		c.Observe(Event{Action: "outcome", Method: "getUpdates", Outcome: "timeout", Failure: "timeout"})
		c.Close()

		db, err := OpenStorage(path, "Asia/Jakarta")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		batches, err := db.Read(context.Background(), now.Add(-time.Hour), now.Add(time.Second), false)
		if err != nil {
			t.Fatal(err)
		}
		events, err := db.ReadIncidentEvents(context.Background(), now.Add(-time.Hour), now.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		if len(batches) != 1 || batches[0].Counts.Activity["pi"].Started != 1 || len(events) != 1 {
			t.Fatalf("round %d: batches %+v, incident events %+v", i, batches, events)
		}
	}
}
