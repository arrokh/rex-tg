package daemon_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/metrics"
)

func TestCommittedTurnActivityIsCountedOnceWithoutContent(t *testing.T) {
	e := newEnv(t)
	e.seedOwner()
	p := e.newPi("pi-dashboard-activity")
	e.start()
	e.hookPi(p, "startup")
	thread := e.openTopic()

	p.User("SYNTHETIC_PRIVATE_PROMPT")
	p.ToolCall("SYNTHETIC_PRIVATE_CALL", "SYNTHETIC_PRIVATE_COMMAND")
	e.waitFor("progress shown for activity fixture", func() bool { return e.hasText(thread, "⏳ Working…") })
	p.ToolResult("SYNTHETIC_PRIVATE_CALL")
	p.Final("SYNTHETIC_PRIVATE_FINAL")
	e.waitText(thread, "SYNTHETIC_PRIVATE_FINAL")
	e.stop()
	e.start()
	e.waitFor("restart from the saved transcript cursor", func() bool { return len(e.tg.Calls("getMe")) >= 2 })
	e.stop()

	st, err := metrics.OpenStorage(e.cfg.MetricsPath(), e.cfg.Dashboard.Timezone)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	batches, err := st.Read(context.Background(), time.Now().Add(-time.Hour), time.Now().Add(time.Second), false)
	if err != nil {
		t.Fatal(err)
	}
	var counts metrics.Counts
	for _, batch := range batches {
		counts.Add(batch.Counts)
	}
	pi := counts.Activity["pi"]
	if pi.Started != 1 || pi.Outcomes["final"] != 1 || pi.ToolCalls["shell"] != 1 || pi.ToolResults["ok"] != 1 {
		t.Fatalf("unexpected committed activity: %+v", pi)
	}
	if pi.VisibleAnswers != 1 || pi.VisibleParts != 1 || pi.Progress["show"] == 0 || pi.Progress["finish"] == 0 {
		t.Fatalf("unexpected answer/progress activity: %+v", pi)
	}
	encoded, err := json.Marshal(counts)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"SYNTHETIC_PRIVATE_PROMPT", "SYNTHETIC_PRIVATE_CALL", "SYNTHETIC_PRIVATE_COMMAND", "SYNTHETIC_PRIVATE_FINAL"} {
		if strings.Contains(string(encoded), private) {
			t.Errorf("metrics contain private fixture value %q", private)
		}
	}
}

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
