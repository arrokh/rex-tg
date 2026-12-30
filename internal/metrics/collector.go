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
	ReadIncidentEvents(context.Context, time.Time, time.Time) ([]IncidentEvent, error)
	Analyze(context.Context, AnalysisQuery, time.Time) (Analysis, error)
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
	queries, analyses          chan struct{}
}

type backend struct{ Sink }

// Start returns immediately, even if opening or migrating the metrics file fails.
func Start(version string, poll time.Duration, open func() (Sink, error)) *Collector {
	if version == "" {
		version = "unknown"
	}
	c := &Collector{version: version, pollMS: poll.Milliseconds(), start: time.Now(), events: make(chan observation, 1024), stop: make(chan struct{}), done: make(chan struct{}), queries: make(chan struct{}, 2), analyses: make(chan struct{}, 2)}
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

func addMetricCount(m *map[string]int64, key string, count int64) {
	if count <= 0 {
		return
	}
	if *m == nil {
		*m = make(map[string]int64)
	}
	(*m)[key] = addCounter((*m)[key], count)
}

func (c *Counts) updateActivity(runtime string, update func(*RuntimeActivity)) {
	if c.Activity == nil {
		c.Activity = make(map[string]RuntimeActivity)
	}
	runtime = normalizeRuntime(runtime)
	activity := c.Activity[runtime]
	update(&activity)
	c.Activity[runtime] = activity
}

func eventCount(count int64) int64 {
	if count <= 0 {
		return 1
	}
	return count
}

func normalizeRuntime(runtime string) string {
	switch runtime {
	case "pi", "claude", "codex", "other":
		return runtime
	default:
		return "other"
	}
}

func normalizeEnum(value string, allowed ...string) string {
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return "other"
}

func durationBucket(durationMS int64) int {
	edges := [...]int64{1000, 2000, 5000, 10000, 30000, 60000, 300000}
	return sort.Search(len(edges), func(i int) bool { return durationMS <= edges[i] })
}

func (c *Counts) observe(e Event, at int64, outage *int64) {
	switch e.Action {
	case "turn_started":
		c.updateActivity(e.Runtime, func(activity *RuntimeActivity) {
			activity.Started = addCounter(activity.Started, 1)
		})
	case "turn_outcome":
		c.updateActivity(e.Runtime, func(activity *RuntimeActivity) {
			addMetricCount(&activity.Outcomes, normalizeEnum(e.Outcome, "final", "error", "interrupted", "other"), 1)
			if e.DurationMS >= 0 {
				bucket := durationBucket(e.DurationMS)
				activity.TurnDurationMS = addCounter(activity.TurnDurationMS, e.DurationMS)
				activity.TurnDurationSamples = addCounter(activity.TurnDurationSamples, 1)
				activity.TurnDurations[bucket] = addCounter(activity.TurnDurations[bucket], 1)
			}
		})
	case "tool_call":
		c.updateActivity(e.Runtime, func(activity *RuntimeActivity) {
			addMetricCount(&activity.ToolCalls, normalizeEnum(e.Method, "read", "edit", "shell", "search", "web", "subagent", "plan", "other"), eventCount(e.Count))
		})
	case "tool_result":
		c.updateActivity(e.Runtime, func(activity *RuntimeActivity) {
			outcome := normalizeEnum(e.Outcome, "ok", "failed", "other")
			addMetricCount(&activity.ToolResults, outcome, eventCount(e.Count))
			if e.DurationMS >= 0 {
				bucket := durationBucket(e.DurationMS)
				activity.ToolDurationMS = addCounter(activity.ToolDurationMS, e.DurationMS)
				activity.ToolDurationSamples = addCounter(activity.ToolDurationSamples, 1)
				activity.ToolDurations[bucket] = addCounter(activity.ToolDurations[bucket], 1)
			}
		})
	case "answer_queued":
		c.updateActivity(e.Runtime, func(activity *RuntimeActivity) {
			activity.VisibleAnswers = addCounter(activity.VisibleAnswers, eventCount(e.Count))
			activity.VisibleParts = addCounter(activity.VisibleParts, max(0, e.Parts))
		})
	case "progress":
		c.updateActivity(e.Runtime, func(activity *RuntimeActivity) {
			addMetricCount(&activity.Progress, normalizeEnum(e.Method, "show", "normalize", "finish", "remove", "other"), eventCount(e.Count))
		})
	case "board":
		addMetricCount(&c.Board, normalizeEnum(e.State, "updated", "unchanged", "obsolete", "suppressed", "failed", "other"), eventCount(e.Count))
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
	start          int64
	last           int64 // when the newest observation was made
	counts         Counts
	outage         int64
	drops          int64
	incidentEvents []IncidentEvent
}

func (c *Collector) appendIncident(a *accumulator, event IncidentEvent) {
	if len(a.incidentEvents) >= maxIncidentEventsPerBatch {
		c.dropped.Add(1)
		return
	}
	a.incidentEvents = append(a.incidentEvents, event)
}

func (c *Collector) consumeObservation(a *accumulator, o observation) {
	if o.at < a.start {
		c.dropped.Add(1)
		return
	}
	a.last = max(a.last, o.at)
	previousOutage := a.outage
	a.counts.observe(o.event, o.at, &a.outage)
	if previousOutage == 0 && a.outage != 0 {
		c.appendIncident(a, IncidentEvent{AtMS: o.at, SinceMS: a.outage, Category: "network", State: "opened", Count: 1})
	} else if previousOutage != 0 && a.outage == 0 {
		c.appendIncident(a, IncidentEvent{AtMS: o.at, SinceMS: previousOutage, UntilMS: o.at, Category: "network", State: "resolved", Count: 1})
	}
	switch {
	case o.event.Action == "outcome" && o.event.Limit:
		c.appendIncident(a, IncidentEvent{AtMS: o.at, Category: "telegram_429", State: "observed", Method: o.event.Method, Count: 1})
		if o.event.RetryMS > 0 && o.event.RetryMS <= int64((365*24*time.Hour)/time.Millisecond) {
			c.appendIncident(a, IncidentEvent{AtMS: o.at, SinceMS: o.at, UntilMS: o.at + o.event.RetryMS, Category: "method_cooldown", State: "observed", Method: o.event.Method, Count: 1})
		}
	case o.event.Action == "chat_hold":
		state := normalizeEnum(o.event.State, "opened", "extended", "resolved")
		c.appendIncident(a, IncidentEvent{AtMS: o.at, SinceMS: o.event.SinceMS, UntilMS: o.event.UntilMS, Category: "chat_hold", State: state, Method: o.event.Method, Count: 1})
	case o.event.Action == "delivery" && o.event.State == "unknown" && o.event.PreviousState != "unknown":
		c.appendIncident(a, IncidentEvent{AtMS: o.at, Category: "delivery_unknown", State: "opened", Count: eventCount(o.event.Count)})
	case (o.event.Action == "delivery" && o.event.PreviousState == "unknown" && (o.event.State == "sent" || o.event.State == "failed")) || (o.event.Action == "delivery_resolution" && o.event.PreviousState == "unknown"):
		c.appendIncident(a, IncidentEvent{AtMS: o.at, Category: "delivery_unknown", State: "resolved", Count: eventCount(o.event.Count)})
	}
	c.outage.Store(a.outage)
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
	counts := a.counts
	counts.ActivityCoveredMS = covered
	b := Batch{Key: hex.EncodeToString(key[:]), Start: a.start, End: end, CoveredMS: covered, Version: c.version, PollMS: c.pollMS, Zone: db.Zone().String(), Counts: counts, IncidentEvents: append([]IncidentEvent(nil), a.incidentEvents...)}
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
	a.incidentEvents = nil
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
		c.consumeObservation(&a, o)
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
				b.Counts.ActivityCoveredMS = b.CoveredMS
				b.IncidentEvents = append([]IncidentEvent(nil), a.incidentEvents...)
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
			// The end of a batch is not part of it, and the last observations are
			// often made in this very millisecond, by the requests that the stop
			// ends. One outside its batch would make the store refuse all of it.
			end := max(time.Now().UnixMilli(), a.last) + 1
			advance(end)
			c.flush(db, &a, end)
			return
		}
	}
}

// Restore connectivity evidence without replaying observations or counting it
// again. The daily rows survive detail retention and explicit zone changes.
func (c *Collector) restoreOutage(db Sink, now time.Time) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	end := now.Add(time.Millisecond)
	var began, recovered int64
	for _, span := range []struct {
		from  time.Time
		daily bool
	}{{now.Add(-dailyRetention), true}, {now.Add(-detailRetention), false}} {
		rows, err := db.Read(ctx, span.from, end, span.daily)
		if err != nil {
			return 0, err
		}
		for _, b := range rows {
			began = max(began, b.Counts.LastOutage)
			recovered = max(recovered, b.Counts.LastRecovery)
		}
	}
	events, eventErr := db.ReadIncidentEvents(ctx, now.Add(-dailyRetention), end)
	for _, event := range events {
		if event.Category != "network" {
			continue
		}
		switch event.State {
		case "opened":
			start := event.SinceMS
			if start == 0 {
				start = event.AtMS
			}
			began = max(began, start)
		case "resolved":
			end := event.UntilMS
			if end == 0 {
				end = event.AtMS
			}
			recovered = max(recovered, end)
		}
	}
	if began > recovered {
		return began, eventErr
	}
	return 0, eventErr
}

var errUnavailable = errors.New("metrics unavailable")
