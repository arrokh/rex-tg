package daemon_test

import (
	"strings"
	"testing"

	"rex-tg/internal/store"
)

func TestPeekTelegramFailuresDoNotLogRawErrors(t *testing.T) {
	e := newEnv(t)
	e.seedOwner()
	p := e.newPi("pi-peek-error-logs")
	p.User("check sanitized preview failures")
	p.Final("preview transcript is ready")

	logs := &transcriptLogCapture{}
	opt := e.options()
	opt.Logger = logs.logger()
	e.startWith(opt)
	e.hookPi(p, "startup")
	e.waitFor("the session to be resolved", func() bool {
		pane, ok, _ := e.peek().PaneByBlock(t.Context(), "local", rexBlock)
		return ok && pane.ConversationID != 0 && pane.Source == store.SourceHook
	})
	topic, err := e.tg.Client().CreateForumTopic(t.Context(), chatID, "peek here")
	if err != nil {
		t.Fatal(err)
	}
	thread := topic.MessageThreadID
	e.say(thread, "/attach")
	list := e.waitText(thread, "Attach an agent")
	peekButton := buttonData(list, "👁 1")

	const rawCallbackError = "PRIVATE callback error description"
	const rawSendError = "PRIVATE preview send error description"
	e.tg.FailNext("answerCallbackQuery", 1, 400, rawCallbackError, 0)
	e.tg.FailNext("sendMessage", 1, 400, rawSendError, 0)
	e.pressButton(list, peekButton)
	e.waitFor("sanitized preview send and callback logs", func() bool {
		return logs.contains("send message") && logs.contains("answer callback")
	})

	// Retry the same read-only Peek button after the injected failures.
	e.pressButton(list, peekButton)
	preview := e.waitText(thread, "Conversation peek")
	refreshButton := buttonData(preview, "↻ Refresh")
	const rawEditError = "PRIVATE preview edit error description"
	e.tg.FailNext("editMessageText", 1, 400, rawEditError, 0)
	e.pressButton(preview, refreshButton)
	e.waitFor("sanitized preview edit log", func() bool { return logs.contains("edit message") })
	snapshot := logsSnapshot(logs)
	for _, raw := range []string{rawCallbackError, rawSendError, rawEditError} {
		if strings.Contains(snapshot, raw) {
			t.Fatalf("raw Telegram error leaked into logs: %s", raw)
		}
	}
	for _, operation := range []string{"send message", "answer callback", "edit message"} {
		var found bool
		for _, line := range strings.Split(snapshot, "\n") {
			if !strings.Contains(line, operation) {
				continue
			}
			found = true
			if !strings.Contains(line, "result=") {
				t.Errorf("%s log has no result classification: %s", operation, line)
			}
			for _, field := range []string{"chat=", "thread=", "message=", "err="} {
				if strings.Contains(line, field) {
					t.Errorf("%s log contains sensitive field %q: %s", operation, field, line)
				}
			}
		}
		if !found {
			t.Errorf("no %s error log found: %s", operation, snapshot)
		}
	}
}

func logsSnapshot(logs *transcriptLogCapture) string {
	logs.mu.Lock()
	defer logs.mu.Unlock()
	return logs.b.String()
}
