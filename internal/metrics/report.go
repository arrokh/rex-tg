package metrics

import (
	"context"
	"strings"
	"time"
)

type window struct {
	start, end time.Time
	daily      bool
	step       time.Duration
}

func parseDay(day string, zone *time.Location) (time.Time, error) {
	// Noon exists on every day, midnight does not.
	t, err := time.ParseInLocation(time.DateOnly+" 15", day+" 12", zone)
	return localDay(t, 0), err
}

// dashboardRange bounds both the amount read and the number of points.
// Day queries outside detail retention use one whole reporting day.
func dashboardRange(now time.Time, zone *time.Location, period, day string) (window, error) {
	local := now.In(zone)
	today := localDay(local, 0)
	if day != "" {
		d, err := parseDay(day, zone)
		if err != nil || period != "" || d.After(today) || d.Before(localDay(today, -364)) {
			return window{}, ErrRange
		}
		if !d.Equal(today) {
			end := localDay(d, 1)
			return window{d, end, d.Before(now.Add(-30 * 24 * time.Hour)), end.Sub(d)}, nil
		}
		period = "today"
	}
	switch period {
	case "today":
		return window{today, local, false, interval}, nil
	case "", "24h":
		return window{now.Add(-24 * time.Hour), now, false, interval}, nil
	case "7d":
		return window{now.Add(-7 * 24 * time.Hour), now, false, 30 * time.Minute}, nil
	case "30d":
		return window{now.Add(-30 * 24 * time.Hour), now, false, time.Hour}, nil
	default:
		return window{}, ErrRange
	}
}

// Report uses completed writes and a snapshot of the open bucket. Reads never flush the
// collector, read conversations, or call a network service.
func (c *Collector) Report(ctx context.Context, period, day string) (Report, error) {
	db := c.current.Load()
	if db == nil {
		return Report{}, errUnavailable
	}
	now := time.Now()
	w, err := dashboardRange(now, db.Zone(), period, day)
	if err != nil {
		return Report{}, err
	}
	select {
	case c.queries <- struct{}{}:
		defer func() { <-c.queries }()
	default:
		return Report{}, errUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Cut the durable read at the preview start. If it commits during Read,
	// an overlapping row is filtered below rather than counted twice.
	preview := c.preview.Load()
	watermark := c.lastFlush.Load()
	rows, err := db.Read(ctx, w.start, w.end, w.daily)
	if err != nil {
		return Report{}, err
	}
	eventFrom := now.Add(-dailyRetention)
	var events []IncidentEvent
	var eventErr error
	if w.end.After(eventFrom) {
		events, eventErr = db.ReadIncidentEvents(ctx, eventFrom, w.end)
	}
	anomalyFrom := maxTime(now.Add(-detailRetention), w.start.Add(-24*interval))
	var anomalyRows []Batch
	var anomalyErr error
	anomalyUnavailable := w.daily || !anomalyFrom.Before(w.end)
	if !anomalyUnavailable {
		anomalyRows, anomalyErr = db.Read(ctx, anomalyFrom, w.end, false)
	}
	if !w.daily && preview != nil && preview.Start >= w.start.UnixMilli() && preview.End <= w.end.UnixMilli() {
		for len(rows) > 0 && rows[len(rows)-1].End > preview.Start {
			rows = rows[:len(rows)-1]
		}
		rows = append(rows, *preview)
		events = includePreviewIncidentEvents(events, *preview, eventFrom.UnixMilli(), w.end.UnixMilli())
	}
	r := summarizeForConfig(w, rows, c.pollMS)
	r.Incidents, r.Anomaly = incidentsForReport(w, rows, events, anomalyRows, c.pollMS, now)
	if eventErr != nil {
		r.Incidents = append(r.Incidents, Incident{Category: "telemetry_gap", Status: "unknown", Start: w.start.UnixMilli(), End: w.end.UnixMilli(), Count: 1, Evidence: "incident event storage unavailable"})
		r.Degraded = true
	}
	if anomalyErr != nil {
		r.Anomaly.State = "unavailable"
		r.Degraded = true
	} else if anomalyUnavailable {
		r.Anomaly = AnomalyStatus{State: "unavailable", PollMS: c.pollMS, RequiredSamples: 12}
	}
	r.Schema = 3
	r.Version = c.version
	r.Zone = db.Zone().String()
	r.Now = now.UnixMilli()
	r.UptimeMS = now.Sub(c.start).Milliseconds()
	r.PollMS = c.pollMS
	r.LastFlush = watermark
	r.Dropped = c.dropped.Load()
	r.Degraded = r.Degraded || c.failed.Load() || now.UnixMilli()-max(watermark, c.start.UnixMilli()) > 2*interval.Milliseconds()
	r.ActiveAgents = -1
	r.OutageSince = c.outage.Load()
	return r, nil
}

func includePreviewIncidentEvents(stored []IncidentEvent, preview Batch, from, to int64) []IncidentEvent {
	out := make([]IncidentEvent, 0, len(stored)+len(preview.IncidentEvents))
	for _, event := range stored {
		if event.AtMS < preview.Start {
			out = append(out, event)
		}
	}
	for _, event := range preview.IncidentEvents {
		if event.AtMS >= max(from, preview.Start) && event.AtMS < min(to, preview.End) {
			out = append(out, event)
		}
	}
	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func summarize(w window, rows []Batch) Report {
	return summarizeForConfig(w, rows, -1)
}

// summarizeForConfig keeps Phase 1 totals intact while deriving Phase 2
// efficiency only from windows with both traffic and activity coverage and a
// matching polling configuration. A negative pollMS includes every config for
// deterministic aggregation tests; production reports pass the active config.
func summarizeForConfig(w window, rows []Batch, pollMS int64) Report {
	r := Report{From: w.start.UnixMilli(), To: w.end.UnixMilli(), ResolutionMS: w.step.Milliseconds()}
	// Align chart boundaries with UTC buckets, not the browser request time.
	origin := r.From
	if !w.daily && w.step <= time.Hour {
		origin = w.start.Truncate(w.step).UnixMilli()
	}
	for t := origin; t < r.To; t += r.ResolutionMS {
		r.Series = append(r.Series, Point{Start: max(t, r.From), End: min(t+r.ResolutionMS, r.To)})
	}
	var activityTotals map[string]RuntimeActivity
	for _, b := range rows {
		// Never apportion counts across a cut boundary or relabel an old
		// calendar day. Unrepresentable edge intervals stay uncovered.
		if b.Start < r.From || b.End > r.To || b.End <= b.Start {
			continue
		}
		if w.daily && b.Zone != w.start.Location().String() {
			continue
		}
		p := &r.Series[(b.Start-origin)/r.ResolutionMS]
		p.Attempts += b.Counts.Attempts
		p.Polls += b.Counts.Polls
		p.Limits += b.Counts.Limits
		p.CoveredMS += b.CoveredMS
		r.CoveredMS += b.CoveredMS
		r.Totals.Add(b.Counts)

		activityCovered := min(b.Counts.ActivityCoveredMS, b.End-b.Start)
		p.ActivityCoveredMS += activityCovered
		if activityCovered > 0 {
			addRuntimeActivity(&p.Activity, b.Counts.Activity)
			addRuntimeActivity(&activityTotals, b.Counts.Activity)
			addCountMap(&p.Board, b.Counts.Board)
		}
		if pollMS >= 0 && b.PollMS != pollMS {
			continue
		}
		matched := matchedCounts(b.Counts, b.CoveredMS, b.End-b.Start)
		if w.daily {
			matched = b.Counts.Matched
		}
		if matched.CoveredMS == 0 {
			continue
		}

		p.MatchedCoveredMS += matched.CoveredMS
		p.NonPollAttempts += matched.NonPollAttempts
		p.CompletedTurns += matched.CompletedTurns
		p.ProgressAttempts += matched.ProgressAttempts
		p.BoardEditAttempts += matched.BoardEditAttempts
		p.PollOnlyCoveredMS += matched.PollOnlyCoveredMS
		p.ActiveCoveredMS += matched.ActiveCoveredMS

		r.Efficiency.MatchedCoveredMS += matched.CoveredMS
		r.Efficiency.NonPollAttempts += matched.NonPollAttempts
		r.Efficiency.CompletedTurns += matched.CompletedTurns
		r.Efficiency.ProgressAttempts += matched.ProgressAttempts
		r.Efficiency.Polls += matched.Polls
		r.Efficiency.BoardEditAttempts += matched.BoardEditAttempts
		r.Efficiency.PollOnlyCoveredMS += matched.PollOnlyCoveredMS
		r.Efficiency.ActiveCoveredMS += matched.ActiveCoveredMS
	}
	r.Activity = summarizeActivity(activityTotals)
	e := &r.Efficiency
	if e.MatchedCoveredMS > 0 {
		e.PollsPerCoveredHour = ratio(e.Polls*int64(time.Hour/time.Millisecond), e.MatchedCoveredMS)
	}
	if e.CompletedTurns > 0 && e.MatchedCoveredMS > 0 {
		e.RequestsPerTurn = ratio(e.NonPollAttempts, e.CompletedTurns)
	}
	if e.NonPollAttempts > 0 && e.MatchedCoveredMS > 0 {
		e.ProgressOverhead = ratio(e.ProgressAttempts, e.NonPollAttempts)
	}
	return r
}

func matchedCounts(counts Counts, trafficCoveredMS, spanMS int64) MatchedCounts {
	matchedMS := min(trafficCoveredMS, counts.ActivityCoveredMS, spanMS)
	if matchedMS <= 0 {
		return MatchedCounts{}
	}
	nonPoll := max(0, counts.Attempts-counts.Polls)
	matched := MatchedCounts{
		CoveredMS: matchedMS, NonPollAttempts: nonPoll, CompletedTurns: completedTurns(counts.Activity),
		ProgressAttempts: progressAttempts(counts), Polls: counts.Polls,
		BoardEditAttempts: counts.Sources["agents_board.editMessageText"],
	}
	if nonPoll == 0 {
		if counts.Polls > 0 {
			matched.PollOnlyCoveredMS = matchedMS
		}
	} else {
		matched.ActiveCoveredMS = matchedMS
	}
	return matched
}

func completedTurns(activity map[string]RuntimeActivity) int64 {
	var completed int64
	for _, runtime := range activity {
		for _, outcome := range []string{"final", "error", "interrupted"} {
			completed = addCounter(completed, runtime.Outcomes[outcome])
		}
	}
	return completed
}

func progressAttempts(counts Counts) int64 {
	var total int64
	for source, count := range counts.Sources {
		if strings.HasPrefix(source, "progress.") {
			total = addCounter(total, count)
		}
	}
	return total
}

func summarizeActivity(values map[string]RuntimeActivity) map[string]ActivitySummary {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]ActivitySummary, len(values))
	for runtime, value := range values {
		out[runtime] = ActivitySummary{
			Started: value.Started, Completed: completedTurns(map[string]RuntimeActivity{runtime: value}),
			Outcomes: value.Outcomes, TurnDuration: durationSummary(value.TurnDurationSamples, value.TurnDurations),
			VisibleAnswers: value.VisibleAnswers, VisibleParts: value.VisibleParts,
			Progress: value.Progress, ToolCalls: value.ToolCalls, ToolResults: value.ToolResults,
			ToolDuration: durationSummary(value.ToolDurationSamples, value.ToolDurations),
		}
	}
	return out
}

func durationSummary(samples int64, histogram [8]int64) DurationSummary {
	result := DurationSummary{Samples: samples}
	if samples <= 0 {
		return result
	}
	result.P50MS, result.P50Over5m = durationPercentile(histogram, percentileRank(samples, 50))
	result.P95MS, result.P95Over5m = durationPercentile(histogram, percentileRank(samples, 95))
	return result
}

func percentileRank(samples, percentile int64) int64 {
	if samples <= 0 {
		return 0
	}
	whole := samples / 100 * percentile
	remainder := (samples%100*percentile + 99) / 100
	return max(1, whole+remainder)
}

func durationPercentile(histogram [8]int64, rank int64) (*int64, bool) {
	edges := [...]int64{1000, 2000, 5000, 10000, 30000, 60000, 300000, 300000}
	var seen int64
	for i, count := range histogram {
		seen = addCounter(seen, count)
		if seen >= rank {
			value := edges[i]
			return &value, i == len(histogram)-1
		}
	}
	return nil, false
}

func ratio(numerator, denominator int64) *float64 {
	if denominator <= 0 {
		return nil
	}
	value := float64(numerator) / float64(denominator)
	return &value
}
