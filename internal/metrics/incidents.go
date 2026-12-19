package metrics

import (
	"sort"
	"strconv"
	"time"
)

type timeSpan struct{ start, end int64 }

func incidentsForReport(w window, rows []Batch, events []IncidentEvent, anomalyRows []Batch, pollMS int64, now time.Time) ([]Incident, AnomalyStatus) {
	from, to := w.start.UnixMilli(), min(w.end.UnixMilli(), now.UnixMilli())
	gaps := coverageGaps(w, rows, to)
	incidents := make([]Incident, 0, len(events)+len(gaps))
	incidents = append(incidents, networkIncidents(events, gaps, from, to)...)
	incidents = append(incidents, rateLimitObservations(events, from, to)...)
	incidents = append(incidents, methodCooldowns(events, from, to)...)
	incidents = append(incidents, chatHoldIncidents(events, from, to)...)
	incidents = append(incidents, deliveryUnknownIncidents(events, gaps, from, to)...)
	incidents = append(incidents, gaps...)
	anomalies, status := detectTrafficAnomalies(anomalyRows, pollMS, w, to)
	incidents = append(incidents, anomalies...)
	sort.SliceStable(incidents, func(i, j int) bool {
		if incidents[i].Start != incidents[j].Start {
			return incidents[i].Start < incidents[j].Start
		}
		return incidents[i].Category < incidents[j].Category
	})
	return incidents, status
}

func ReconcileSnapshotIncidents(r *Report) {
	const currentRangeSkewMS = int64(5 * time.Second / time.Millisecond)
	if r == nil || r.To <= 0 || r.Now < r.To || r.Now-r.To > currentRangeSkewMS {
		return
	}
	ensure := func(category string, matches func(Incident) bool, makeIncident func() Incident) *Incident {
		for i := range r.Incidents {
			if r.Incidents[i].Category == category && matches(r.Incidents[i]) {
				return &r.Incidents[i]
			}
		}
		r.Incidents = append(r.Incidents, makeIncident())
		return &r.Incidents[len(r.Incidents)-1]
	}
	if r.OutageSince > 0 {
		status := "active"
		evidence := "current collector state has an unresolved transport failure"
		if r.Degraded || coverageGapAfter(r.Incidents, r.OutageSince, r.To) {
			status = "unknown"
			evidence = "coverage gap or degraded metrics leave recovery unconfirmed"
		}
		i := ensure("network", func(i Incident) bool { return i.Status != "resolved" }, func() Incident {
			return Incident{Category: "network", Status: status, Start: r.OutageSince, Count: 1, Evidence: evidence}
		})
		i.Status, i.Start, i.End, i.Evidence = status, r.OutageSince, 0, evidence
	}
	if r.HoldUntil > r.Now {
		i := ensure("chat_hold", func(i Incident) bool { return i.Status != "resolved" }, func() Incident {
			return Incident{Category: "chat_hold", Status: "active", End: r.HoldUntil, Count: 1, Evidence: "current Telegram hold is active; start observation unavailable"}
		})
		i.Status, i.End = "active", r.HoldUntil
	}
	if r.Gauges != nil {
		var open *Incident
		for i := range r.Incidents {
			if r.Incidents[i].Category == "delivery_unknown" && r.Incidents[i].Status != "resolved" {
				open = &r.Incidents[i]
				break
			}
		}
		if r.Gauges.Unknown > 0 {
			if open == nil {
				r.Incidents = append(r.Incidents, Incident{Category: "delivery_unknown", Status: "active", Count: r.Gauges.Unknown, Evidence: "current aggregate confirms unresolved delivery; start observation unavailable"})
			} else {
				open.Status, open.Count = "active", r.Gauges.Unknown
				open.End = 0
			}
		} else if open != nil && open.Status == "active" {
			open.Status = "unknown"
			open.Count = 0
			open.End = 0
			open.Evidence = "current aggregate is clear, but no committed resolution transition was retained"
		}
	}
	sort.SliceStable(r.Incidents, func(i, j int) bool {
		if r.Incidents[i].Start != r.Incidents[j].Start {
			return r.Incidents[i].Start < r.Incidents[j].Start
		}
		return r.Incidents[i].Category < r.Incidents[j].Category
	})
}

func coverageGaps(w window, rows []Batch, end int64) []Incident {
	start := w.start.UnixMilli()
	end = min(end, w.end.UnixMilli())
	if end <= start {
		return nil
	}
	if w.daily {
		var covered int64
		zone := w.start.Location().String()
		for _, b := range rows {
			if b.Zone != "" && b.Zone != zone {
				continue
			}
			if b.Start == start && b.End == w.end.UnixMilli() {
				covered = addCounter(covered, b.CoveredMS)
			}
		}
		if covered >= end-start {
			return nil
		}
		return []Incident{{Category: "telemetry_gap", Status: "unknown", Start: start, End: end, Count: 1, Evidence: "daily totals show incomplete coverage; exact gap boundaries unavailable"}}
	}
	var covered []timeSpan
	for _, b := range rows {
		left, right := max(start, b.Start), min(end, b.End)
		if right <= left || b.End <= b.Start || b.CoveredMS < b.End-b.Start {
			continue
		}
		covered = append(covered, timeSpan{left, right})
	}
	sort.Slice(covered, func(i, j int) bool {
		if covered[i].start != covered[j].start {
			return covered[i].start < covered[j].start
		}
		return covered[i].end < covered[j].end
	})
	var merged []timeSpan
	for _, span := range covered {
		if len(merged) == 0 || span.start > merged[len(merged)-1].end {
			merged = append(merged, span)
			continue
		}
		if span.end > merged[len(merged)-1].end {
			merged[len(merged)-1].end = span.end
		}
	}
	var gaps []Incident
	cursor := start
	for _, span := range merged {
		if span.start > cursor {
			gaps = append(gaps, Incident{Category: "telemetry_gap", Status: "unknown", Start: cursor, End: span.start, Count: 1, Evidence: "coverage missing; absence is not zero"})
		}
		cursor = max(cursor, span.end)
	}
	if cursor < end {
		gaps = append(gaps, Incident{Category: "telemetry_gap", Status: "unknown", Start: cursor, End: end, Count: 1, Evidence: "coverage missing; absence is not zero"})
	}
	return gaps
}

func networkIncidents(events []IncidentEvent, gaps []Incident, from, to int64) []Incident {
	ordered := append([]IncidentEvent(nil), events...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].AtMS < ordered[j].AtMS })
	var out []Incident
	var open *Incident
	for _, event := range ordered {
		if event.Category != "network" {
			continue
		}
		switch event.State {
		case "opened":
			start := event.SinceMS
			if start == 0 {
				start = event.AtMS
			}
			if open != nil && open.Start == start {
				continue
			}
			if open != nil {
				open.Status = "unknown"
				open.Evidence = "a new transport failure was observed before recovery was confirmed"
				if clipped, ok := clipIncident(*open, from, to); ok {
					out = append(out, clipped)
				}
			}
			open = &Incident{Category: "network", Status: "active", Start: start, Count: 1, Evidence: "transport failure observed"}
		case "resolved":
			end := event.UntilMS
			if end == 0 {
				end = event.AtMS
			}
			start := event.SinceMS
			if open != nil && (start == 0 || open.Start == start) {
				open.End = end
				open.Status = "resolved"
				open.Evidence = "normal response confirmed"
				if clipped, ok := clipIncident(*open, from, to); ok {
					out = append(out, clipped)
				}
				open = nil
			} else if open == nil && start > 0 {
				resolved := Incident{Category: "network", Status: "resolved", Start: start, End: end, Count: 1, Evidence: "normal response confirmed; opening observation unavailable"}
				if clipped, ok := clipIncident(resolved, from, to); ok {
					out = append(out, clipped)
				}
			}
		}
	}
	if open != nil {
		if coverageGapAfter(gaps, open.Start, to) {
			open.Status = "unknown"
			open.Evidence = "a coverage gap prevents confirming recovery"
		}
		if clipped, ok := clipIncident(*open, from, to); ok {
			out = append(out, clipped)
		}
	}
	return out
}

func rateLimitObservations(events []IncidentEvent, from, to int64) []Incident {
	type grouped struct {
		start, end, count int64
		method            string
	}
	groups := make(map[string]grouped)
	for _, event := range events {
		if event.Category != "telegram_429" || event.AtMS < from || event.AtMS >= to {
			continue
		}
		bucket := event.AtMS / interval.Milliseconds()
		key := event.Method + ":" + strconv.FormatInt(bucket, 10)
		g := groups[key]
		if g.count == 0 {
			g = grouped{start: event.AtMS, end: event.AtMS, method: event.Method}
		}
		g.start = min(g.start, event.AtMS)
		g.end = max(g.end, event.AtMS)
		g.count = addCounter(g.count, event.Count)
		groups[key] = g
	}
	out := make([]Incident, 0, len(groups))
	for _, g := range groups {
		out = append(out, Incident{Category: "telegram_429", Status: "observed", Method: g.method, Start: g.start, End: g.end, Count: g.count, StartedInRange: true, Evidence: "Telegram returned HTTP 429"})
	}
	return out
}

func methodCooldowns(events []IncidentEvent, from, to int64) []Incident {
	type cooldown struct {
		start, end, count int64
		method            string
	}
	var intervals []cooldown
	for _, event := range events {
		if event.Category != "method_cooldown" || event.UntilMS <= 0 {
			continue
		}
		start := event.SinceMS
		if start == 0 {
			start = event.AtMS
		}
		if event.UntilMS <= start {
			continue
		}
		intervals = append(intervals, cooldown{start: start, end: event.UntilMS, count: event.Count, method: event.Method})
	}
	sort.Slice(intervals, func(i, j int) bool {
		if intervals[i].method != intervals[j].method {
			return intervals[i].method < intervals[j].method
		}
		return intervals[i].start < intervals[j].start
	})
	var merged []cooldown
	for _, next := range intervals {
		if len(merged) == 0 || merged[len(merged)-1].method != next.method || next.start > merged[len(merged)-1].end {
			merged = append(merged, next)
		} else {
			last := &merged[len(merged)-1]
			last.end = max(last.end, next.end)
			last.count = addCounter(last.count, next.count)
		}
	}
	var out []Incident
	for _, span := range merged {
		status := "resolved"
		if span.end > to {
			status = "active"
		}
		i := Incident{Category: "method_cooldown", Status: status, Method: span.method, Start: span.start, End: span.end, Count: span.count, Evidence: "429 retry_after deadline"}
		if clipped, ok := clipIncident(i, from, to); ok {
			out = append(out, clipped)
		}
	}
	return out
}

func chatHoldIncidents(events []IncidentEvent, from, to int64) []Incident {
	type hold struct {
		start, end int64
		method     string
	}
	var holds []hold
	for _, event := range events {
		if event.Category != "chat_hold" {
			continue
		}
		start := event.SinceMS
		if start == 0 {
			start = event.AtMS
		}
		end := event.UntilMS
		if end == 0 && event.State == "resolved" {
			end = event.AtMS
		}
		holds = append(holds, hold{start: start, end: end, method: event.Method})
	}
	sort.Slice(holds, func(i, j int) bool { return holds[i].start < holds[j].start })
	var merged []hold
	for _, next := range holds {
		if len(merged) == 0 || next.start > merged[len(merged)-1].end {
			merged = append(merged, next)
		} else {
			last := &merged[len(merged)-1]
			last.end = max(last.end, next.end)
			if next.method != "" {
				last.method = next.method
			}
		}
	}
	var out []Incident
	for _, span := range merged {
		status := "active"
		if span.end == 0 {
			status = "unknown"
		} else if span.end <= to {
			status = "resolved"
		}
		i := Incident{Category: "chat_hold", Status: status, Method: span.method, Start: span.start, End: span.end, Count: 1, Evidence: "Telegram chat hold deadline"}
		if clipped, ok := clipIncident(i, from, to); ok {
			out = append(out, clipped)
		}
	}
	return out
}

func deliveryUnknownIncidents(events []IncidentEvent, gaps []Incident, from, to int64) []Incident {
	ordered := append([]IncidentEvent(nil), events...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].AtMS < ordered[j].AtMS })
	var out []Incident
	var openCount, opened int64
	var start int64
	for _, event := range ordered {
		if event.Category != "delivery_unknown" {
			continue
		}
		switch event.State {
		case "opened":
			if openCount == 0 {
				start = event.AtMS
				opened = 0
			}
			count := event.Count
			if count <= 0 {
				count = 1
			}
			openCount = addCounter(openCount, count)
			opened = addCounter(opened, count)
		case "resolved":
			count := event.Count
			if count <= 0 {
				count = 1
			}
			openCount = max(0, openCount-count)
			if openCount == 0 && start != 0 {
				i := Incident{Category: "delivery_unknown", Status: "resolved", Start: start, End: event.AtMS, Count: opened, Evidence: "committed delivery state transition"}
				if clipped, ok := clipIncident(i, from, to); ok {
					out = append(out, clipped)
				}
				start, opened = 0, 0
			}
		}
	}
	if openCount > 0 && start != 0 {
		status := "active"
		evidence := "aggregate unknown-delivery count remains open"
		if coverageGapAfter(gaps, start, to) {
			status = "unknown"
			evidence = "delivery state may have changed during a telemetry gap"
		}
		i := Incident{Category: "delivery_unknown", Status: status, Start: start, Count: openCount, Evidence: evidence}
		if clipped, ok := clipIncident(i, from, to); ok {
			out = append(out, clipped)
		}
	}
	return out
}

func coverageGapAfter(incidents []Incident, after, to int64) bool {
	for _, incident := range incidents {
		if incident.Category == "telemetry_gap" && incident.Status == "unknown" && incident.End > after && incident.Start < to {
			return true
		}
	}
	return false
}

func clipIncident(incident Incident, from, to int64) (Incident, bool) {
	if to <= from {
		return Incident{}, false
	}
	start := incident.Start
	end := incident.End
	if incident.Status == "active" && end == 0 {
		end = to
	}
	if incident.Status == "unknown" && end == 0 {
		end = to
	}
	if end == 0 {
		end = start
	}
	if end < from || start >= to {
		return Incident{}, false
	}
	if start > end {
		return Incident{}, false
	}
	incident.StartedInRange = start >= from && start < to
	if incident.Status == "unknown" {
		incident.DurationMS = 0
	} else {
		incident.DurationMS = max(0, min(end, to)-max(start, from))
	}
	return incident, true
}

type anomalySample struct{ start, end, value int64 }

type anomalyTracker struct {
	pollMS         int64
	history        []anomalySample
	breachRun      int
	candidateStart int64
	active         bool
	activeIncident Incident
	normalRun      int
	lastGapEnd     int64
	lastCoveredEnd int64
	completed      []Incident
}

func detectTrafficAnomalies(rows []Batch, currentPoll int64, w window, to int64) ([]Incident, AnomalyStatus) {
	ordered := append([]Batch(nil), rows...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Start != ordered[j].Start {
			return ordered[i].Start < ordered[j].Start
		}
		return ordered[i].End < ordered[j].End
	})
	var out []Incident
	var tracker *anomalyTracker
	var previousEnd int64
	var latestPoll int64
	for _, b := range ordered {
		if b.End > to || b.Start >= to {
			continue
		}
		if tracker == nil || b.PollMS != latestPoll {
			if tracker != nil {
				out = append(out, tracker.completed...)
				tracker.completed = nil
			}
			if tracker != nil && tracker.active {
				tracker.activeIncident.Status = "unknown"
				tracker.activeIncident.Evidence = "polling configuration changed; no recovery sample"
				out = append(out, tracker.activeIncident)
			}
			tracker = &anomalyTracker{pollMS: b.PollMS}
			latestPoll = b.PollMS
			previousEnd = 0
		}
		if previousEnd != 0 && b.Start > previousEnd {
			tracker.gap(b.Start)
		}
		previousEnd = b.End
		if b.End-b.Start != interval.Milliseconds() || b.CoveredMS != interval.Milliseconds() || b.Start%interval.Milliseconds() != 0 {
			tracker.gap(b.End)
			continue
		}
		tracker.lastGapEnd = 0
		tracker.lastCoveredEnd = b.End
		tracker.observe(b)
		out = append(out, tracker.completed...)
		tracker.completed = nil
	}
	if tracker != nil && tracker.pollMS != currentPoll {
		if tracker.active {
			tracker.activeIncident.Status = "unknown"
			tracker.activeIncident.Evidence = "polling configuration changed; no recovery sample"
			out = append(out, tracker.activeIncident)
		}
		tracker = nil
	}
	if tracker != nil && tracker.lastCoveredEnd > 0 && tracker.lastCoveredEnd < to/interval.Milliseconds()*interval.Milliseconds() {
		tracker.gap(to)
	}
	if tracker != nil && tracker.active {
		active := tracker.activeIncident
		if tracker.lastGapEnd > tracker.lastCoveredEnd {
			active.Status = "unknown"
			active.Evidence = "coverage gap; no recovery sample"
		} else {
			active.Status = "active"
			active.Evidence = "two consecutive covered 5-minute buckets met the proposed observation threshold"
		}
		out = append(out, active)
	}
	status := AnomalyStatus{State: "cold_start", PollMS: currentPoll, RequiredSamples: 12}
	if tracker != nil && tracker.pollMS == currentPoll {
		status.ValidSamples = tracker.validHistory(to)
		switch {
		case tracker.lastGapEnd > tracker.lastCoveredEnd:
			status.State = "unknown"
		case tracker.active:
			if tracker.normalRun == 1 {
				status.State = "recovering"
			} else {
				status.State = "active"
			}
		case tracker.breachRun > 0:
			status.State = "candidate"
		case status.ValidSamples >= status.RequiredSamples:
			status.State = "normal"
		}
	}
	var filtered []Incident
	for _, incident := range out {
		if clipped, ok := clipIncident(incident, w.start.UnixMilli(), to); ok {
			filtered = append(filtered, clipped)
		}
	}
	return filtered, status
}

func (t *anomalyTracker) observe(b Batch) {
	start := b.Start - 24*interval.Milliseconds()
	t.history = trimSamples(t.history, start)
	sampleCount := len(t.history)
	baseline := medianSamples(t.history)
	threshold := maxFloat(20, 3*baseline)
	actual := max(0, b.Counts.Attempts-b.Counts.Polls)
	if sampleCount < 12 {
		t.breachRun, t.candidateStart, t.normalRun = 0, 0, 0
		t.history = append(t.history, anomalySample{b.Start, b.End, actual})
		return
	}
	breach := actual >= 20 && float64(actual) >= threshold
	if breach {
		if !t.active {
			if t.breachRun == 0 {
				t.candidateStart = b.Start
			}
			t.breachRun++
			if t.breachRun >= 2 {
				t.active = true
				t.activeIncident = Incident{Category: "traffic_anomaly", Status: "active", Start: t.candidateStart, Count: int64(t.breachRun), Actual: actual, Baseline: baseline, Threshold: threshold, SampleSize: sampleCount, PollMS: t.pollMS, Evidence: "non-poll attempts exceeded 3x the preceding covered-bucket median"}
			}
		} else {
			t.activeIncident.Count = addCounter(t.activeIncident.Count, 1)
			t.activeIncident.Actual = actual
			t.activeIncident.Baseline = baseline
			t.activeIncident.Threshold = threshold
			t.activeIncident.SampleSize = sampleCount
		}
		t.normalRun = 0
	} else {
		t.breachRun, t.candidateStart = 0, 0
		if t.active {
			t.normalRun++
			if t.normalRun >= 2 {
				t.activeIncident.End = b.End
				t.activeIncident.Status = "resolved"
				t.activeIncident.Evidence = "two covered normal buckets confirmed recovery"
				t.history = append(t.history, anomalySample{b.Start, b.End, actual})
				t.completed = append(t.completed, t.activeIncident)
				t.active, t.normalRun = false, 0
				t.activeIncident = Incident{}
				return
			}
		}
	}
	t.history = append(t.history, anomalySample{b.Start, b.End, actual})
}

func (t *anomalyTracker) gap(end int64) {
	t.breachRun, t.candidateStart, t.normalRun = 0, 0, 0
	t.lastGapEnd = end
}

func (t *anomalyTracker) validHistory(to int64) int {
	return len(trimSamples(t.history, to-24*interval.Milliseconds()))
}

func trimSamples(values []anomalySample, start int64) []anomalySample {
	out := values[:0]
	for _, value := range values {
		if value.start >= start {
			out = append(out, value)
		}
	}
	return out
}

func medianSamples(values []anomalySample) float64 {
	if len(values) == 0 {
		return 0
	}
	copyValues := append([]anomalySample(nil), values...)
	sort.Slice(copyValues, func(i, j int) bool { return copyValues[i].value < copyValues[j].value })
	mid := len(copyValues) / 2
	if len(copyValues)%2 == 1 {
		return float64(copyValues[mid].value)
	}
	return (float64(copyValues[mid-1].value) + float64(copyValues[mid].value)) / 2
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}
