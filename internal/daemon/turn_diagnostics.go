package daemon

import (
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/metrics"
)

// turnDiagnostics holds only low-cardinality counters and durations. It is
// process-local and contains no event, message, conversation, or user data.
type turnDiagnostics struct {
	runtime agents.Runtime
	started time.Time
	ended   time.Time
	outcome string
	done    bool

	visibleAnswers int
	visibleParts   int
	progressShow   int
	progressNorm   int
	progressFinish int
	progressRemove int

	toolCalls      int
	toolCallKinds  [8]int
	toolResults    int
	toolOK         int
	toolFailed     int
	toolDuration   time.Duration
	toolTimedCount int
}

type progressDiagnostic int

const (
	progressShow progressDiagnostic = iota
	progressNormalize
	progressFinish
	progressRemove
)

func (m *turnDiagnostics) start(at time.Time, runtime agents.Runtime) {
	*m = turnDiagnostics{runtime: runtime}
	if !at.IsZero() {
		m.started = at
	}
}

func (m *turnDiagnostics) setRuntime(runtime agents.Runtime) {
	if m.runtime == "" {
		m.runtime = runtime
	}
}

func (m *turnDiagnostics) noteVisibleAnswer(parts int) {
	m.visibleAnswers++
	m.visibleParts += parts
}

func (m *turnDiagnostics) noteProgress(kind progressDiagnostic) {
	switch kind {
	case progressShow:
		m.progressShow++
	case progressNormalize:
		m.progressNorm++
	case progressFinish:
		m.progressFinish++
	case progressRemove:
		m.progressRemove++
	}
}

func (m *turnDiagnostics) noteToolCall(tool *agents.Tool) {
	if tool == nil {
		return
	}
	m.toolCalls++
	m.toolCallKinds[toolKindIndex(tool.Kind)]++
}

func (m *turnDiagnostics) noteToolResult(tool *agents.Tool) {
	if tool == nil {
		return
	}
	m.toolResults++
	if tool.OK {
		m.toolOK++
	} else {
		m.toolFailed++
	}
	if tool.Took > 0 {
		m.toolDuration += tool.Took
		m.toolTimedCount++
	}
}

func (m *turnDiagnostics) complete(outcome string, at time.Time) bool {
	if m.done {
		return false
	}
	m.done, m.outcome = true, outcome
	if !at.IsZero() {
		m.ended = at
	}
	return true
}

func diagnosticOutcome(e agents.Event) string {
	switch {
	case e.Kind == agents.AssistantText && e.Phase == agents.Final:
		return "final"
	case e.Kind == agents.AssistantText && e.Phase == agents.Error:
		return "error"
	case e.Kind == agents.TurnEnd:
		return "interrupted"
	default:
		return ""
	}
}

// toolKindIndex maps parser tool kinds into a fixed, bounded set of buckets.
func diagnosticToolKind(kind agents.ToolKind) string {
	switch kind {
	case agents.ToolRead:
		return "read"
	case agents.ToolEdit:
		return "edit"
	case agents.ToolShell:
		return "shell"
	case agents.ToolSearch:
		return "search"
	case agents.ToolWeb:
		return "web"
	case agents.ToolSubagent:
		return "subagent"
	case agents.ToolPlan:
		return "plan"
	default:
		return "other"
	}
}

func toolKindIndex(kind agents.ToolKind) int {
	switch kind {
	case agents.ToolRead:
		return 0
	case agents.ToolEdit:
		return 1
	case agents.ToolShell:
		return 2
	case agents.ToolSearch:
		return 3
	case agents.ToolWeb:
		return 4
	case agents.ToolSubagent:
		return 5
	case agents.ToolPlan:
		return 6
	default:
		return 7
	}
}

func (m *turnDiagnostics) completeMetric(outcome string, at time.Time, events *[]metrics.Event) bool {
	if !m.complete(outcome, at) {
		return false
	}
	stageActivityMetric(events, metrics.Event{Action: "turn_outcome", Runtime: diagnosticRuntime(m.runtime), Outcome: outcome, DurationMS: turnDurationMS(*m)})
	return true
}

func turnDurationMS(m turnDiagnostics) int64 {
	if m.started.IsZero() || m.ended.IsZero() || m.ended.Before(m.started) {
		return -1
	}
	return m.ended.Sub(m.started).Milliseconds()
}

func stageActivityMetric(events *[]metrics.Event, event metrics.Event) {
	if events != nil {
		*events = append(*events, event)
	}
}

func (d *daemon) stageOrObserveActivity(events *[]metrics.Event, event metrics.Event) {
	if events != nil {
		stageActivityMetric(events, event)
		return
	}
	if d.dashboard != nil {
		d.dashboard.Observe(event)
	}
}

func (d *daemon) recordCommittedActivity(events []metrics.Event) {
	if d.dashboard == nil {
		return
	}
	for _, event := range events {
		d.dashboard.Observe(event)
	}
}

func (d *daemon) turnDiagnosticsForThread(threadID, conversationID int64) *turnDiagnostics {
	if tl := d.tailers[conversationID]; tl != nil && tl.thread == threadID {
		return &tl.diagnostics
	}
	return nil
}

// logTurnDiagnostics reports one committed semantic completion. Answer and
// progress counts describe actions/items generated locally, not Telegram
// delivery; the sender may still retry or suppress an item later.
func (d *daemon) logTurnDiagnostics(m turnDiagnostics) {
	if d.log == nil || !m.done {
		return
	}
	attrs := []any{
		"runtime", diagnosticRuntime(m.runtime),
		"completed_turns", 1,
		"outcome", m.outcome,
		"answer_stage", "outbox_queued",
		"visible_answers", m.visibleAnswers,
		"visible_parts", m.visibleParts,
		"progress_stage", "action_requested",
		"progress_show", m.progressShow,
		"progress_normalize", m.progressNorm,
		"progress_finish", m.progressFinish,
		"progress_remove", m.progressRemove,
		"tool_calls", m.toolCalls,
		"tool_calls_read", m.toolCallKinds[0],
		"tool_calls_edit", m.toolCallKinds[1],
		"tool_calls_shell", m.toolCallKinds[2],
		"tool_calls_search", m.toolCallKinds[3],
		"tool_calls_web", m.toolCallKinds[4],
		"tool_calls_subagent", m.toolCallKinds[5],
		"tool_calls_plan", m.toolCallKinds[6],
		"tool_calls_other", m.toolCallKinds[7],
		"tool_results", m.toolResults,
		"tool_results_ok", m.toolOK,
		"tool_results_failed", m.toolFailed,
	}
	if !m.started.IsZero() && !m.ended.IsZero() && !m.ended.Before(m.started) {
		attrs = append(attrs, "turn_duration_ms", m.ended.Sub(m.started).Milliseconds())
	}
	if m.toolTimedCount > 0 {
		attrs = append(attrs,
			"tool_duration_ms", m.toolDuration.Milliseconds(),
			"tool_duration_samples", m.toolTimedCount,
		)
	}
	d.log.Info("turn diagnostics", attrs...)
}

func diagnosticRuntime(runtime agents.Runtime) string {
	switch runtime {
	case agents.Pi, agents.Claude, agents.Codex:
		return string(runtime)
	default:
		return "other"
	}
}
