package daemon_test

import (
	"strings"
	"testing"
)

func TestTurnDiagnosticsLogAggregateCountersWithoutContent(t *testing.T) {
	e := newEnv(t)
	e.seedOwner()
	p := e.newPi("pi-turn-diagnostics")
	p.User("PRIVATE_PROMPT_CONTENT")
	p.Final("PRIVATE_STARTUP_ANSWER")
	logs := &transcriptLogCapture{}
	opt := e.options()
	opt.Logger = logs.logger()
	e.startWith(opt)
	e.hookPi(p, "startup")
	thread := e.openTopic()
	e.waitText(thread, "PRIVATE_STARTUP_ANSWER")

	p.User("PRIVATE_TURN_PROMPT")
	p.ToolCall("PRIVATE_CALL_ID", "PRIVATE_TOOL_COMMAND")
	e.waitFor("progress shown", func() bool { return e.hasText(thread, "⏳ Working…") })
	p.ToolResult("PRIVATE_CALL_ID")
	p.Final("PRIVATE_FINAL_ANSWER")
	e.waitText(thread, "PRIVATE_FINAL_ANSWER")
	e.waitFor("aggregate turn diagnostic", func() bool {
		return strings.Contains(logsSnapshot(logs), "tool_calls_shell=1")
	})

	var record string
	for _, line := range strings.Split(logsSnapshot(logs), "\n") {
		if strings.Contains(line, "turn diagnostics") && strings.Contains(line, "tool_calls_shell=1") {
			record = line
		}
	}
	if record == "" {
		t.Fatalf("no turn diagnostic with tool counts: %s", logsSnapshot(logs))
	}
	for _, want := range []string{
		"runtime=pi", "completed_turns=1", "outcome=final", "answer_stage=outbox_queued",
		"visible_answers=1", "visible_parts=1", "progress_stage=action_requested", "progress_show=1", "progress_finish=1",
		"tool_calls=1", "tool_calls_shell=1", "tool_results=1", "tool_results_ok=1",
		"tool_duration_ms=120", "turn_duration_ms=",
	} {
		if !strings.Contains(record, want) {
			t.Errorf("turn diagnostic missing %q: %s", want, record)
		}
	}
	for _, private := range []string{
		"PRIVATE_PROMPT_CONTENT", "PRIVATE_STARTUP_ANSWER", "PRIVATE_TURN_PROMPT",
		"PRIVATE_CALL_ID", "PRIVATE_TOOL_COMMAND", "PRIVATE_FINAL_ANSWER", p.Path,
	} {
		if strings.Contains(record, private) {
			t.Errorf("turn diagnostic leaked %q: %s", private, record)
		}
	}
}
