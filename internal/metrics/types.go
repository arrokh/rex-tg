// Package metrics collects content-free local dashboard statistics.
package metrics

import "errors"

var ErrRange = errors.New("invalid dashboard range")

// Event holds only bounded classifications, never request or message content.
type Event struct {
	Action, Kind, Source, Method, Route, Outcome, Failure, State string
	Runtime                                                      string
	PreviousState                                                string
	SinceMS, UntilMS                                             int64
	Limit, Response                                              bool
	RetryMS, LatencyMS, DurationMS                               int64
	Count, Parts                                                 int64
}

type Gauges struct {
	Queued      int64 `json:"queued"`
	ActiveTurns int64 `json:"active_turns"`
	Typing      int64 `json:"typing"`
	Pending     int64 `json:"pending"`
	Sending     int64 `json:"sending"`
	Unknown     int64 `json:"unknown"`
	Failed      int64 `json:"failed"`
}

type RuntimeActivity struct {
	Started             int64            `json:"started"`
	Outcomes            map[string]int64 `json:"outcomes,omitempty"`
	TurnDurationMS      int64            `json:"turn_duration_ms"`
	TurnDurationSamples int64            `json:"turn_duration_samples"`
	TurnDurations       [8]int64         `json:"turn_durations"`
	VisibleAnswers      int64            `json:"visible_answers"`
	VisibleParts        int64            `json:"visible_parts"`
	Progress            map[string]int64 `json:"progress,omitempty"`
	ToolCalls           map[string]int64 `json:"tool_calls,omitempty"`
	ToolResults         map[string]int64 `json:"tool_results,omitempty"`
	ToolDurationMS      int64            `json:"tool_duration_ms"`
	ToolDurationSamples int64            `json:"tool_duration_samples"`
	ToolDurations       [8]int64         `json:"tool_durations"`
}

type MatchedCounts struct {
	CoveredMS         int64 `json:"covered_ms"`
	NonPollAttempts   int64 `json:"non_poll_attempts"`
	CompletedTurns    int64 `json:"completed_turns"`
	ProgressAttempts  int64 `json:"progress_attempts"`
	Polls             int64 `json:"polls"`
	PollOnlyCoveredMS int64 `json:"poll_only_covered_ms"`
	ActiveCoveredMS   int64 `json:"active_covered_ms"`
	BoardEditAttempts int64 `json:"board_edit_attempts"`
}

type Counts struct {
	Activity          map[string]RuntimeActivity `json:"activity,omitempty"`
	ActivityCoveredMS int64                      `json:"activity_covered_ms"`
	Matched           MatchedCounts              `json:"matched"`
	Board             map[string]int64           `json:"board,omitempty"`
	Attempts          int64                      `json:"attempts"`
	Polls             int64                      `json:"polls"`
	Responses         int64                      `json:"responses"`
	Initial           int64                      `json:"initial"`
	Retries           int64                      `json:"retries"`
	Fallback          int64                      `json:"fallback"`
	Refused           int64                      `json:"refused"`
	Outcomes          map[string]int64           `json:"outcomes"`
	Network           map[string]int64           `json:"network,omitempty"`
	Routes            map[string]int64           `json:"routes"`
	Switches          int64                      `json:"switches"`
	Limits            int64                      `json:"limits"`
	MaxRetryMS        int64                      `json:"max_retry_ms"`
	Sources           map[string]int64           `json:"sources"` // source.method -> attempts
	RetrySources      map[string]int64           `json:"retry_sources,omitempty"`
	FallbackSources   map[string]int64           `json:"fallback_sources,omitempty"`
	LimitSources      map[string]int64           `json:"limit_sources"`
	Delivery          map[string]int64           `json:"delivery"`
	Latency           [8]int64                   `json:"latency"`    // <= 1,2,5,10,30,60,300 seconds and above
	LatencyMS         int64                      `json:"latency_ms"` // sum
	Outages           int64                      `json:"outages"`
	Recoveries        int64                      `json:"recoveries"`
	LastOutage        int64                      `json:"last_outage"`
	LastRecovery      int64                      `json:"last_recovery"`
	CooldownUntil     int64                      `json:"cooldown_until"`
	// Uncovered repeats the counts of buckets without coverage, so that a
	// daily rate can leave them out.
	Uncovered TrafficCounts `json:"uncovered,omitzero"`
	// HistogramSchema is 0 for the current bucket edges. A build that changes
	// the edges must use another positive number.
	HistogramSchema int `json:"histogram_schema,omitempty"`
}

const mixedHistograms = -1

type IncidentEvent struct {
	AtMS, SinceMS, UntilMS  int64
	Category, State, Method string
	Count                   int64
}

type Incident struct {
	Category       string  `json:"category"`
	Status         string  `json:"status"`
	Method         string  `json:"method,omitempty"`
	Evidence       string  `json:"evidence,omitempty"`
	Start          int64   `json:"start"`
	End            int64   `json:"end"`
	DurationMS     int64   `json:"duration_ms"`
	Count          int64   `json:"count"`
	StartedInRange bool    `json:"started_in_range"`
	Actual         int64   `json:"actual,omitempty"`
	Baseline       float64 `json:"baseline,omitempty"`
	Threshold      float64 `json:"threshold,omitempty"`
	SampleSize     int     `json:"sample_size,omitempty"`
	PollMS         int64   `json:"poll_ms,omitempty"`
}

type AnomalyStatus struct {
	State           string `json:"state"`
	PollMS          int64  `json:"poll_ms"`
	ValidSamples    int    `json:"valid_samples"`
	RequiredSamples int    `json:"required_samples"`
}

type Batch struct {
	Key, Version, Zone            string
	PollMS, Start, End, CoveredMS int64
	Counts                        Counts
	IncidentEvents                []IncidentEvent
}

type Point struct {
	Start             int64                      `json:"start"`
	End               int64                      `json:"end"`
	CoveredMS         int64                      `json:"covered_ms"`
	ActivityCoveredMS int64                      `json:"activity_covered_ms"`
	MatchedCoveredMS  int64                      `json:"matched_covered_ms"`
	Attempts          int64                      `json:"attempts"`
	Polls             int64                      `json:"polls"`
	Limits            int64                      `json:"limits"`
	NonPollAttempts   int64                      `json:"non_poll_attempts"`
	CompletedTurns    int64                      `json:"completed_turns"`
	ProgressAttempts  int64                      `json:"progress_attempts"`
	BoardEditAttempts int64                      `json:"board_edit_attempts"`
	PollOnlyCoveredMS int64                      `json:"poll_only_covered_ms"`
	ActiveCoveredMS   int64                      `json:"active_covered_ms"`
	Activity          map[string]RuntimeActivity `json:"activity,omitempty"`
	Board             map[string]int64           `json:"board,omitempty"`
}

type DurationSummary struct {
	Samples   int64  `json:"samples"`
	P50MS     *int64 `json:"p50_ms"`
	P95MS     *int64 `json:"p95_ms"`
	P50Over5m bool   `json:"p50_over_5m"`
	P95Over5m bool   `json:"p95_over_5m"`
}

type ActivitySummary struct {
	Started        int64            `json:"started"`
	Completed      int64            `json:"completed"`
	Outcomes       map[string]int64 `json:"outcomes,omitempty"`
	TurnDuration   DurationSummary  `json:"turn_duration"`
	VisibleAnswers int64            `json:"visible_answers"`
	VisibleParts   int64            `json:"visible_parts"`
	Progress       map[string]int64 `json:"progress,omitempty"`
	ToolCalls      map[string]int64 `json:"tool_calls,omitempty"`
	ToolResults    map[string]int64 `json:"tool_results,omitempty"`
	ToolDuration   DurationSummary  `json:"tool_duration"`
}

type Efficiency struct {
	MatchedCoveredMS    int64    `json:"matched_covered_ms"`
	NonPollAttempts     int64    `json:"non_poll_attempts"`
	CompletedTurns      int64    `json:"completed_turns"`
	RequestsPerTurn     *float64 `json:"requests_per_turn"`
	ProgressAttempts    int64    `json:"progress_attempts"`
	ProgressOverhead    *float64 `json:"progress_overhead"`
	Polls               int64    `json:"polls"`
	PollsPerCoveredHour *float64 `json:"polls_per_covered_hour"`
	PollOnlyCoveredMS   int64    `json:"poll_only_covered_ms"`
	ActiveCoveredMS     int64    `json:"active_covered_ms"`
	BoardEditAttempts   int64    `json:"board_edit_attempts"`
}

type Report struct {
	Schema       int                        `json:"schema"`
	Version      string                     `json:"version"`
	Zone         string                     `json:"zone"`
	From         int64                      `json:"from"`
	To           int64                      `json:"to"`
	Now          int64                      `json:"now"`
	ResolutionMS int64                      `json:"resolution_ms"`
	CoveredMS    int64                      `json:"covered_ms"`
	UptimeMS     int64                      `json:"uptime_ms"`
	PollMS       int64                      `json:"poll_ms"`
	LastFlush    int64                      `json:"last_flush"`
	Degraded     bool                       `json:"degraded"`
	Dropped      int64                      `json:"dropped"`
	ActiveAgents int                        `json:"active_agents"` // -1 unavailable
	Gauges       *Gauges                    `json:"gauges"`
	HoldUntil    int64                      `json:"hold_until"`
	OutageSince  int64                      `json:"outage_since"`
	Totals       Counts                     `json:"totals"`
	Efficiency   Efficiency                 `json:"efficiency"`
	Activity     map[string]ActivitySummary `json:"activity,omitempty"`
	Incidents    []Incident                 `json:"incidents"`
	Anomaly      AnomalyStatus              `json:"anomaly"`
	Series       []Point                    `json:"series"`
}
