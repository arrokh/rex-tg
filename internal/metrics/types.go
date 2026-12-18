// Package metrics collects content-free local dashboard statistics.
package metrics

import "errors"

var ErrRange = errors.New("invalid dashboard range")

// Event holds only bounded classifications, never request or message content.
type Event struct {
	Action, Kind, Source, Method, Route, Outcome, Failure, State string
	Limit, Response                                              bool
	RetryMS, LatencyMS                                           int64
}

type Gauges struct {
	Queued  int64 `json:"queued"`
	Typing  int64 `json:"typing"`
	Pending int64 `json:"pending"`
	Sending int64 `json:"sending"`
	Unknown int64 `json:"unknown"`
	Failed  int64 `json:"failed"`
}

type Counts struct {
	Attempts        int64            `json:"attempts"`
	Polls           int64            `json:"polls"`
	Responses       int64            `json:"responses"`
	Initial         int64            `json:"initial"`
	Retries         int64            `json:"retries"`
	Fallback        int64            `json:"fallback"`
	Refused         int64            `json:"refused"`
	Outcomes        map[string]int64 `json:"outcomes"`
	Network         map[string]int64 `json:"network,omitempty"`
	Routes          map[string]int64 `json:"routes"`
	Switches        int64            `json:"switches"`
	Limits          int64            `json:"limits"`
	MaxRetryMS      int64            `json:"max_retry_ms"`
	Sources         map[string]int64 `json:"sources"` // source.method -> attempts
	RetrySources    map[string]int64 `json:"retry_sources,omitempty"`
	FallbackSources map[string]int64 `json:"fallback_sources,omitempty"`
	LimitSources    map[string]int64 `json:"limit_sources"`
	Delivery        map[string]int64 `json:"delivery"`
	Latency         [8]int64         `json:"latency"`    // <= 1,2,5,10,30,60,300 seconds and above
	LatencyMS       int64            `json:"latency_ms"` // sum
	Outages         int64            `json:"outages"`
	Recoveries      int64            `json:"recoveries"`
	LastOutage      int64            `json:"last_outage"`
	LastRecovery    int64            `json:"last_recovery"`
	CooldownUntil   int64            `json:"cooldown_until"`
}

type Batch struct {
	Key, Version, Zone            string
	PollMS, Start, End, CoveredMS int64
	Counts                        Counts
}

type Point struct {
	Start     int64 `json:"start"`
	End       int64 `json:"end"`
	CoveredMS int64 `json:"covered_ms"`
	Attempts  int64 `json:"attempts"`
	Polls     int64 `json:"polls"`
	Limits    int64 `json:"limits"`
}

type Report struct {
	Schema       int     `json:"schema"`
	Version      string  `json:"version"`
	Zone         string  `json:"zone"`
	From         int64   `json:"from"`
	To           int64   `json:"to"`
	Now          int64   `json:"now"`
	ResolutionMS int64   `json:"resolution_ms"`
	CoveredMS    int64   `json:"covered_ms"`
	UptimeMS     int64   `json:"uptime_ms"`
	PollMS       int64   `json:"poll_ms"`
	LastFlush    int64   `json:"last_flush"`
	Degraded     bool    `json:"degraded"`
	Dropped      int64   `json:"dropped"`
	ActiveAgents int     `json:"active_agents"` // -1 unavailable
	Gauges       *Gauges `json:"gauges"`
	HoldUntil    int64   `json:"hold_until"`
	OutageSince  int64   `json:"outage_since"`
	Totals       Counts  `json:"totals"`
	Series       []Point `json:"series"`
}
