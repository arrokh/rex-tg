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

func TestLateFinalDoesNotReplaceInterruptedOutcome(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	interruptedAt := start.Add(1500 * time.Millisecond)
	var diagnostics turnDiagnostics
	diagnostics.start(start, agents.Pi)
	events := []metrics.Event{{Action: "turn_started", Runtime: "pi"}}
	if !diagnostics.completeMetric("interrupted", interruptedAt, &events) {
		t.Fatal("interrupted outcome was not recorded")
	}
	if diagnostics.completeMetric("final", interruptedAt.Add(time.Minute), &events) {
		t.Fatal("late final replaced the committed interrupted outcome")
	}

	want := []metrics.Event{
		{Action: "turn_started", Runtime: "pi"},
		{Action: "turn_outcome", Runtime: "pi", Outcome: "interrupted", DurationMS: 1500},
	}
	if len(events) != len(want) || events[0] != want[0] || events[1] != want[1] {
		t.Fatalf("late final changed committed turn metrics: got %+v, want %+v", events, want)
	}
}

func TestCompletionWithoutObservedStartHasNoDurationSample(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var diagnostics turnDiagnostics
	diagnostics.setRuntime(agents.Pi)
	var events []metrics.Event
	if !diagnostics.completeMetric("final", at, &events) {
		t.Fatal("completion without an observed start was not recorded")
	}
	want := metrics.Event{Action: "turn_outcome", Runtime: "pi", Outcome: "final", DurationMS: -1}
	if len(events) != 1 || events[0] != want {
		t.Fatalf("completion without start invented duration: %+v", events)
	}
}
