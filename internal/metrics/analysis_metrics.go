package metrics

import "time"

// MetricValue keeps the parts of a number, so that a reader can reproduce it.
// A nil value means not available, never zero. The denominator of an hourly
// rate is covered time in milliseconds.
type MetricValue struct {
	Value       *float64 `json:"value"`
	Numerator   *int64   `json:"numerator,omitempty"`
	Denominator *int64   `json:"denominator,omitempty"`
	Samples     *int64   `json:"samples,omitempty"`
	OverLimit   bool     `json:"over_limit,omitempty"` // above the last histogram edge
}

// MetricComparison holds unrounded numbers. Change is in the metric's unit,
// or in percentage points for the unit "ratio".
type MetricComparison struct {
	Key           string      `json:"key"`
	Label         string      `json:"label"`
	Unit          string      `json:"unit"`
	Current       MetricValue `json:"current"`
	Baseline      MetricValue `json:"baseline"`
	Change        *float64    `json:"change"`
	ChangeUnit    string      `json:"change_unit"`
	Relative      *float64    `json:"relative"`
	RelativeState string      `json:"relative_state"` // "ok", "new" or "not_available"
}

// MetricSpec names one metric of a breakdown row or a heatmap cell.
type MetricSpec struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Unit  string `json:"unit"` // "count", "per_hour", "ratio", "per_turn" or "ms"
	value func(*aggregate) MetricValue
}

// TrafficCounts are the additive counts used as numerators of hourly rates.
type TrafficCounts struct {
	Attempts int64 `json:"attempts"`
	Polls    int64 `json:"polls"`
	Retries  int64 `json:"retries"`
	Limits   int64 `json:"limits"`
	Failures int64 `json:"failures"`
}

func trafficCounts(c Counts) TrafficCounts {
	return TrafficCounts{Attempts: c.Attempts, Polls: c.Polls, Retries: c.Retries, Limits: c.Limits, Failures: failedOutcomes(c)}
}

func (t *TrafficCounts) add(other TrafficCounts) {
	t.Attempts = addCounter(t.Attempts, other.Attempts)
	t.Polls = addCounter(t.Polls, other.Polls)
	t.Retries = addCounter(t.Retries, other.Retries)
	t.Limits = addCounter(t.Limits, other.Limits)
	t.Failures = addCounter(t.Failures, other.Failures)
}

// failedOutcomes matches the dashboard's "Observed failures": API errors and
// transport failures, without cancelled and unresolved attempts.
func failedOutcomes(c Counts) int64 {
	var n int64
	for _, outcome := range []string{"api_error", "dns", "timeout", "connection", "network"} {
		n = addCounter(n, c.Outcomes[outcome])
	}
	return n
}

func number(n int64) *float64 {
	value := float64(n)
	return &value
}

func quotient(numerator, denominator int64) MetricValue {
	return MetricValue{Value: ratio(numerator, denominator), Numerator: &numerator, Denominator: &denominator}
}

func hourly(count, coveredMS int64) MetricValue {
	v := MetricValue{Numerator: &count, Denominator: &coveredMS}
	if coveredMS > 0 {
		rate := float64(count) * float64(time.Hour/time.Millisecond) / float64(coveredMS)
		v.Value = &rate
	}
	return v
}

func traffic(key, label string, count func(Counts) int64) MetricSpec {
	return MetricSpec{key, label, "count", func(g *aggregate) MetricValue {
		if g.coveredMS == 0 {
			return MetricValue{}
		}
		return MetricValue{Value: number(count(g.counts))}
	}}
}

func activity(key, label string, count func(Counts) int64) MetricSpec {
	return MetricSpec{key, label, "count", func(g *aggregate) MetricValue {
		if g.counts.ActivityCoveredMS == 0 {
			return MetricValue{}
		}
		return MetricValue{Value: number(count(g.counts))}
	}}
}

// trafficRate drops counts of buckets without coverage from the numerator.
func trafficRate(key, label string, count func(TrafficCounts) int64) MetricSpec {
	return MetricSpec{key, label, "per_hour", func(g *aggregate) MetricValue {
		return hourly(max(0, count(trafficCounts(g.counts))-count(g.counts.Uncovered)), g.coveredMS)
	}}
}

func share(key, label string, parts func(Counts) (int64, int64)) MetricSpec {
	return MetricSpec{key, label, "ratio", func(g *aggregate) MetricValue {
		return quotient(parts(g.counts))
	}}
}

func latency(key, label string, percentile int64) MetricSpec {
	return MetricSpec{key, label, "ms", func(g *aggregate) MetricValue {
		var samples int64
		for _, n := range g.counts.Latency {
			samples = addCounter(samples, n)
		}
		v := MetricValue{Samples: &samples}
		if samples == 0 {
			return v
		}
		if percentile == 0 {
			v = quotient(g.counts.LatencyMS, samples)
			v.Samples = &samples
			return v
		}
		if g.counts.HistogramSchema != 0 {
			return v
		}
		edge, over := durationPercentile(g.counts.Latency, percentileRank(samples, percentile))
		if edge != nil {
			v.Value, v.OverLimit = number(*edge), over
		}
		return v
	}}
}

func nonPoll(c Counts) int64 { return max(0, c.Attempts-c.Polls) }

func outcomeCount(outcome string) func(Counts) int64 {
	return func(c Counts) int64 {
		var n int64
		for _, runtime := range c.Activity {
			n = addCounter(n, runtime.Outcomes[outcome])
		}
		return n
	}
}

var (
	attemptsMetric = traffic("attempts", "Outbound attempts", func(c Counts) int64 { return c.Attempts })
	pollsMetric    = traffic("polls", "Long polls", func(c Counts) int64 { return c.Polls })
	nonPollMetric  = traffic("non_poll_attempts", "Non-poll requests", nonPoll)
	retriesMetric  = traffic("retries", "Retries", func(c Counts) int64 { return c.Retries })
	limitsMetric   = traffic("rate_limits", "Telegram 429 responses", func(c Counts) int64 { return c.Limits })
	failuresMetric = traffic("failures", "Observed failures", failedOutcomes)
	turnsMetric    = activity("completed_turns", "Completed turns", func(c Counts) int64 { return completedTurns(c.Activity) })
	attemptsRate   = trafficRate("attempts_per_hour", "Outbound attempts per covered hour", func(t TrafficCounts) int64 { return t.Attempts })
	nonPollRate    = trafficRate("non_poll_per_hour", "Non-poll requests per covered hour", func(t TrafficCounts) int64 { return t.Attempts - t.Polls })
	failuresRate   = trafficRate("failures_per_hour", "Failures per covered hour", func(t TrafficCounts) int64 { return t.Failures })
	turnsRate      = MetricSpec{"turns_per_hour", "Completed turns per covered hour", "per_hour", func(g *aggregate) MetricValue {
		return hourly(g.counts.Matched.CompletedTurns, g.counts.Matched.CoveredMS)
	}}
	requestsPerTurn = MetricSpec{"requests_per_turn", "Non-poll requests per completed turn", "per_turn", func(g *aggregate) MetricValue {
		return quotient(g.counts.Matched.NonPollAttempts, g.counts.Matched.CompletedTurns)
	}}
	heatMetrics       = []MetricSpec{attemptsRate, nonPollRate, turnsRate, failuresRate}
	totalMetrics      = []MetricSpec{attemptsMetric, nonPollMetric, pollsMetric, turnsMetric, failuresMetric, retriesMetric, limitsMetric, requestsPerTurn}
	comparisonMetrics = []MetricSpec{
		attemptsMetric, attemptsRate, nonPollMetric, nonPollRate, pollsMetric,
		trafficRate("polls_per_hour", "Long polls per covered hour", func(t TrafficCounts) int64 { return t.Polls }),
		share("poll_share", "Long polls / outbound attempts", func(c Counts) (int64, int64) { return c.Polls, c.Attempts }),
		turnsMetric, turnsRate, requestsPerTurn,
		{"progress_overhead", "Progress attempts / non-poll requests", "ratio", func(g *aggregate) MetricValue {
			return quotient(g.counts.Matched.ProgressAttempts, g.counts.Matched.NonPollAttempts)
		}},
		failuresMetric, failuresRate,
		share("failure_share", "Failures / resolved outcomes", func(c Counts) (int64, int64) {
			failed := failedOutcomes(c)
			return failed, addCounter(failed, c.Outcomes["success"])
		}),
		retriesMetric,
		trafficRate("retries_per_hour", "Retries per covered hour", func(t TrafficCounts) int64 { return t.Retries }),
		share("retry_share", "Retries / outbound attempts", func(c Counts) (int64, int64) { return c.Retries, c.Attempts }),
		limitsMetric,
		trafficRate("rate_limits_per_hour", "Telegram 429 responses per covered hour", func(t TrafficCounts) int64 { return t.Limits }),
		traffic("sent", "Messages recorded as sent", func(c Counts) int64 { return c.Delivery["sent"] }),
		latency("latency_mean", "Delivery latency, mean", 0),
		latency("latency_p50", "Delivery latency, p50 (bucket upper edge)", 50),
		latency("latency_p95", "Delivery latency, p95 (bucket upper edge)", 95),
	}
	runtimeMetrics = []MetricSpec{
		activity("started_turns", "Started turns", func(c Counts) int64 { return sumActivity(c, func(r RuntimeActivity) int64 { return r.Started }) }),
		turnsMetric,
		activity("errored_turns", "Errored turns", outcomeCount("error")),
		activity("interrupted_turns", "Interrupted turns", outcomeCount("interrupted")),
		activity("queued_answers", "Queued visible answers", func(c Counts) int64 {
			return sumActivity(c, func(r RuntimeActivity) int64 { return r.VisibleAnswers })
		}),
		activity("tool_calls", "Tool calls", func(c Counts) int64 {
			return sumActivity(c, func(r RuntimeActivity) int64 {
				var n int64
				for _, calls := range r.ToolCalls {
					n = addCounter(n, calls)
				}
				return n
			})
		}),
	}
	sourceMetrics = []MetricSpec{attemptsMetric, retriesMetric, traffic("fallback", "Fallback attempts", func(c Counts) int64 { return c.Fallback }), limitsMetric}
)

func sumActivity(c Counts, count func(RuntimeActivity) int64) int64 {
	var n int64
	for _, runtime := range c.Activity {
		n = addCounter(n, count(runtime))
	}
	return n
}

// breakdownMetrics gives the order of the values in a breakdown row.
func breakdownMetrics(dimension string) []MetricSpec {
	switch dimension {
	case "source":
		return sourceMetrics
	case "runtime":
		return runtimeMetrics
	default:
		return totalMetrics
	}
}

func evaluate(specs []MetricSpec, g *aggregate) []MetricValue {
	out := make([]MetricValue, len(specs))
	if g.coveredMS == 0 {
		return out
	}
	for i, spec := range specs {
		out[i] = spec.value(g)
	}
	return out
}

// evaluateItem narrows an aggregate to one source or runtime, then uses the
// same metric definitions.
func evaluateItem(dimension, item string, specs []MetricSpec, g *aggregate) []MetricValue {
	switch dimension {
	case "source":
		c := g.counts
		g = &aggregate{coveredMS: g.coveredMS, counts: Counts{
			Attempts: c.Sources[item], Retries: c.RetrySources[item], Fallback: c.FallbackSources[item], Limits: c.LimitSources[item],
		}}
	case "runtime":
		c := g.counts
		g = &aggregate{coveredMS: g.coveredMS, counts: Counts{
			ActivityCoveredMS: c.ActivityCoveredMS, Activity: map[string]RuntimeActivity{item: c.Activity[item]},
		}}
	}
	return evaluate(specs, g)
}

func compareSides(a Analysis, current, baseline aggregate) []MetricComparison {
	out := make([]MetricComparison, len(comparisonMetrics))
	for i, spec := range comparisonMetrics {
		var now, before MetricValue
		if a.Current.Available {
			now = spec.value(&current)
		}
		if a.Baseline.Available {
			before = spec.value(&baseline)
		}
		out[i] = compare(spec, now, before)
	}
	return out
}

func compare(spec MetricSpec, current, baseline MetricValue) MetricComparison {
	m := MetricComparison{
		Key: spec.Key, Label: spec.Label, Unit: spec.Unit, Current: current, Baseline: baseline,
		ChangeUnit: spec.Unit, RelativeState: "not_available",
	}
	if spec.Unit == "ratio" {
		m.ChangeUnit = "percentage_points"
	}
	if current.Value == nil || baseline.Value == nil || current.OverLimit || baseline.OverLimit {
		return m
	}
	change := *current.Value - *baseline.Value
	if *baseline.Value != 0 {
		relative := change / *baseline.Value
		m.Relative, m.RelativeState = &relative, "ok"
	} else if change != 0 {
		m.RelativeState = "new"
	}
	if spec.Unit == "ratio" {
		change *= 100
	}
	m.Change = &change
	return m
}

func findMetric(metrics []MetricComparison, key string) MetricComparison {
	for _, m := range metrics {
		if m.Key == key {
			return m
		}
	}
	return MetricComparison{}
}
