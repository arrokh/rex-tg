package metrics

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"sync/atomic"
	"time"
)

// Sink is independent of the primary store. Its single writer runs off the
// delivery path. Queries have their own deadline and never trigger a flush.
type Sink interface {
	Zone() *time.Location
	Write(context.Context, Batch) error
	Read(context.Context, time.Time, time.Time, bool) ([]Batch, error)
	Maintenance(context.Context, time.Time) error
	Close() error
}

type observation struct {
	at    int64
	event Event
}

type Collector struct {
	version                    string
	pollMS                     int64
	start                      time.Time
	events                     chan observation
	stop, done                 chan struct{}
	current                    atomic.Pointer[backend]
	preview                    atomic.Pointer[Batch]
	dropped, lastFlush, outage atomic.Int64
	failed                     atomic.Bool
	queries                    chan struct{}
}

type backend struct{ Sink }

// Start returns immediately, even if opening or migrating the metrics file fails.
func Start(version string, poll time.Duration, open func() (Sink, error)) *Collector {
	if version == "" {
		version = "unknown"
	}
	c := &Collector{version: version, pollMS: poll.Milliseconds(), start: time.Now(), events: make(chan observation, 1024), stop: make(chan struct{}), done: make(chan struct{}), queries: make(chan struct{}, 2)}
	go c.run(open)
	return c
}

// Observe never waits for disk or for a consumer. Event labels are constants
// supplied by the instrumented clients, never errors, paths or payloads.
func (c *Collector) Observe(e Event) {
	select {
	case c.events <- observation{time.Now().UnixMilli(), e}:
	default:
		c.dropped.Add(1)
	}
}

// Close is called once, after the producers have stopped.
func (c *Collector) Close() {
	close(c.stop)
	select {
	case <-c.done:
	case <-time.After(time.Second):
	}
}

func inc(m *map[string]int64, key string) {
	if *m == nil {
		*m = make(map[string]int64)
	}
	(*m)[key]++
}

func (c *Counts) observe(e Event, at int64, outage *int64) {
	switch e.Action {
	case "attempt":
		c.Attempts++
		if e.Method == "getUpdates" {
			c.Polls++
		}
		switch e.Kind {
		case "retry":
			c.Retries++
			inc(&c.RetrySources, e.Source+"."+e.Method)
		case "fallback":
			c.Fallback++
			inc(&c.FallbackSources, e.Source+"."+e.Method)
		default:
			c.Initial++
		}
		inc(&c.Sources, e.Source+"."+e.Method)
		inc(&c.Routes, e.Route)
	case "refused":
		c.Refused++
	case "switch":
		c.Switches++
	case "outcome":
		if e.Response {
			c.Responses++
		}
		inc(&c.Outcomes, e.Outcome)
		if e.Limit {
			c.Limits++
			inc(&c.LimitSources, e.Source+"."+e.Method)
			c.MaxRetryMS = max(c.MaxRetryMS, e.RetryMS)
			c.CooldownUntil = max(c.CooldownUntil, at+e.RetryMS)
		}
		failure := e.Failure
		if failure == "" {
			failure = e.Outcome
		}
		switch failure {
		case "dns", "timeout", "connection", "network", "cancelled":
			inc(&c.Network, failure)
		}
		if e.Response && *outage != 0 {
			c.LastRecovery = at
			c.Recoveries++
			*outage = 0
		}
		switch failure {
		case "dns", "timeout", "connection", "network":
			if e.Response {
				break
			}
			if *outage == 0 {
				*outage = at
				c.LastOutage = at
				c.Outages++
			}
		case "success", "api_error", "unknown":
			if *outage != 0 && (e.Outcome != "unknown" || e.Limit) {
				c.LastRecovery = at
				c.Recoveries++
				*outage = 0
			}
		}
	case "delivery":
		inc(&c.Delivery, e.State)
		if e.State == "sent" && e.LatencyMS >= 0 {
			edges := [...]int64{1000, 2000, 5000, 10000, 30000, 60000, 300000}
			c.Latency[sort.Search(len(edges), func(i int) bool { return e.LatencyMS <= edges[i] })]++
			c.LatencyMS += e.LatencyMS
		}
	}
}

const interval = 5 * time.Minute

// Persist at UTC five-minute boundaries. A short initial segment establishes
// a watermark and avoids a full interval of cold start.
type accumulator struct {
	start  int64
	counts Counts
	outage int64
	drops  int64
}

func (c *Collector) flush(db Sink, a *accumulator, end int64) {
	if end <= a.start {
		return
	}
	dropped := c.dropped.Load()
	covered := end - a.start
	if dropped != a.drops || covered > interval.Milliseconds() {
		covered = 0
	}
	var key [16]byte
	rand.Read(key[:])
	b := Batch{Key: hex.EncodeToString(key[:]), Start: a.start, End: end, CoveredMS: covered, Version: c.version, PollMS: c.pollMS, Zone: db.Zone().String(), Counts: a.counts}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	err := db.Write(ctx, b)
	cancel()
	c.failed.Store(err != nil)
	if err == nil {
		c.lastFlush.Store(end)
	} else {
		c.dropped.Add(1)
	}
	a.start = end
	a.counts = Counts{}
	a.drops = dropped
}

func (c *Collector) run(open func() (Sink, error)) {
	defer close(c.done)
	var db Sink
	for {
		var err error
		db, err = open()
		if err == nil {
			break
		}
		c.failed.Store(true)
		select {
		case <-c.stop:
			return
		case <-time.After(time.Minute):
		}
	}
	outage, err := c.restoreOutage(db, time.Now())
	if err != nil {
		c.failed.Store(true)
	}
	c.outage.Store(outage)
	c.current.Store(&backend{db})
	defer db.Close()
	defer c.current.Store(nil)
	a := accumulator{start: c.start.UnixMilli(), outage: outage}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var maintenance time.Time
	advance := func(ms int64) {
		width := interval.Milliseconds()
		boundary := (a.start/width + 1) * width
		if c.lastFlush.Load() == 0 {
			boundary = min(boundary, a.start+5000)
		}
		if ms >= boundary {
			c.flush(db, &a, boundary)
			c.preview.Store(nil)
			// Never synthesize the intervening intervals after a sleep.
			if ms-boundary >= width || ms/width != boundary/width {
				a.start = ms
			}
		}
	}
	consume := func(o observation) {
		advance(o.at)
		if o.at < a.start {
			c.dropped.Add(1)
			return
		}
		a.counts.observe(o.event, o.at, &a.outage)
		c.outage.Store(a.outage)
	}
	for {
		select {
		case o := <-c.events:
			consume(o)
		case <-tick.C:
			now := time.Now()
			// Drain only the bounded snapshot ahead of this watermark.
			for range len(c.events) {
				consume(<-c.events)
			}
			advance(now.UnixMilli())
			if end := now.UnixMilli(); end > a.start {
				b := &Batch{Start: a.start, End: end, CoveredMS: end - a.start}
				if a.drops != c.dropped.Load() {
					b.CoveredMS = 0
				}
				b.Counts.Add(a.counts)
				c.preview.Store(b)
			}
			if !now.Before(maintenance) {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				err := db.Maintenance(ctx, now)
				cancel()
				if err != nil {
					c.failed.Store(true)
				}
				maintenance = now.Add(time.Hour)
			}
		case <-c.stop:
			for range len(c.events) {
				consume(<-c.events)
			}
			now := time.Now().UnixMilli()
			advance(now)
			c.flush(db, &a, now)
			return
		}
	}
}

// Restore connectivity evidence without replaying observations or counting it
// again. The daily rows survive detail retention and explicit zone changes.
func (c *Collector) restoreOutage(db Sink, now time.Time) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rows, err := db.Read(ctx, now.Add(-dailyRetention), now.Add(time.Millisecond), true)
	if err != nil {
		return 0, err
	}
	var began, recovered int64
	for _, b := range rows {
		began = max(began, b.Counts.LastOutage)
		recovered = max(recovered, b.Counts.LastRecovery)
	}
	if began > recovered {
		return began, nil
	}
	return 0, nil
}

var errUnavailable = errors.New("metrics unavailable")
