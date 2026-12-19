package daemon

import (
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/metrics"
)

func TestTurnCompletionMetricIsIdempotentForDuplicateTerminal(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	end := start.Add(1500 * time.Millisecond)
	var diagnostics turnDiagnostics
	diagnostics.start(start, agents.Pi)
	var events []metrics.Event

	if !diagnostics.completeMetric("final", end, &events) {
		t.Fatal("first terminal outcome was not recorded")
	}
	if diagnostics.completeMetric("final", end, &events) {
		t.Fatal("duplicate terminal outcome was recorded")
	}
	if len(events) != 1 || events[0] != (metrics.Event{Action: "turn_outcome", Runtime: "pi", Outcome: "final", DurationMS: 1500}) {
		t.Fatalf("completion metrics = %+v", events)
	}
}
