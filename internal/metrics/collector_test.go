package metrics

import (
	"testing"
	"time"
)

func TestTrafficAndDelivery(t *testing.T) {
	var c Counts
	var outage int64
	for i := 0; i < 13; i++ {
		e := Event{Action: "attempt", Source: "polling", Method: "getUpdates", Kind: "initial", Route: "direct"}
		if i >= 10 {
			e.Kind = "retry"
		}
		if i == 12 {
			e.Kind = "fallback"
			e.Route = "proxy"
		}
		c.observe(e, 1000, &outage)
	}
	for range 4 {
		c.observe(Event{Action: "refused"}, 1100, &outage)
	}
	if c.Attempts != 13 || c.Polls != 13 || c.Initial != 10 || c.Retries != 2 || c.Fallback != 1 || c.Refused != 4 || c.Routes["proxy"] != 1 || c.RetrySources["polling.getUpdates"] != 2 || c.FallbackSources["polling.getUpdates"] != 1 {
		t.Fatal(c)
	}
	c.observe(Event{Action: "outcome", Outcome: "dns"}, 2000, &outage)
	c.observe(Event{Action: "outcome", Outcome: "timeout"}, 3000, &outage)
	c.observe(Event{Action: "outcome", Outcome: "cancelled"}, 3100, &outage)
	if outage != 2000 || c.Outages != 1 {
		t.Fatal(outage, c)
	}
	c.observe(Event{Action: "outcome", Outcome: "unknown", Response: true}, 3500, &outage)
	if outage != 0 || c.Recoveries != 1 || c.Outcomes["unknown"] != 1 || c.Responses != 1 {
		t.Fatal(c, outage)
	}
	c.observe(Event{Action: "outcome", Outcome: "dns"}, 3600, &outage)
	c.observe(Event{Action: "outcome", Outcome: "unknown", Limit: true, RetryMS: 5000, Source: "outbox", Method: "sendMessage"}, 4000, &outage)
	if outage != 0 || c.Recoveries != 2 || c.LastRecovery != 4000 || c.Limits != 1 || c.MaxRetryMS != 5000 || c.CooldownUntil != 9000 || c.Outcomes["unknown"] != 2 || c.Attempts != 13 {
		t.Fatal(c)
	}
	for _, lat := range []int64{-1, 0, 1000, 1001, 300001} {
		c.observe(Event{Action: "delivery", State: "sent", LatencyMS: lat}, 5000, &outage)
	}
	c.observe(Event{Action: "delivery", State: "unknown"}, 5100, &outage)
	if c.Delivery["sent"] != 5 || c.Latency[0] != 2 || c.Latency[1] != 1 || c.Latency[7] != 1 || c.LatencyMS != 302002 {
		t.Fatal(c)
	}
}

func TestDashboardRange(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		day   string
		hours int
	}{{"2026-03-08", 23}, {"2026-11-01", 25}} {
		now := time.Date(2026, 11, 10, 14, 0, 0, 0, zone)
		span, err := dashboardRange(now, zone, "", tc.day)
		if err != nil || span.daily != (tc.day == "2026-03-08") || span.end.Sub(span.start) != time.Duration(tc.hours)*time.Hour {
			t.Fatal(span, err)
		}
	}
	now := time.Date(2026, 11, 1, 23, 13, 0, 0, zone)
	for _, q := range [][2]string{{"24h", "2026-11-01"}, {"1y", ""}, {"", "2026-02-30"}, {"", "2026-11-02"}, {"", "2020-01-01"}} {
		if _, err := dashboardRange(now, zone, q[0], q[1]); err != ErrRange {
			t.Fatal(q, err)
		}
	}
	span, _ := dashboardRange(now, zone, "today", "")
	if span.start.Hour() != 0 || span.end.Sub(span.start) != 24*time.Hour+13*time.Minute {
		t.Fatal(span)
	}
}

func TestDropRatherThanWait(t *testing.T) {
	c := &Collector{events: make(chan observation, 1)}
	c.Observe(Event{Action: "attempt"})
	c.Observe(Event{Action: "attempt"})
	if c.dropped.Load() != 1 {
		t.Fatal("saturated queue must drop")
	}
}
