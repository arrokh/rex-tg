package daemon_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Left in an empty input moves a Claude Code session to the background, under a
// new ID. Its transcript starts with a copy of the old lines. The topic goes on
// with it: the new answer comes, and the old ones do not come again.
func TestTopicFollowsASessionToTheBackground(t *testing.T) {
	e, thread := claudeTopic(t)
	config := filepath.Join(e.home, ".claude")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	moved := time.Now()
	line := func(kind, id, text string, at time.Time) string {
		stop := ""
		if kind == "assistant" {
			stop = `"stop_reason":"end_turn",`
		}
		return fmt.Sprintf(`{"type":%q,"uuid":%q,"sessionId":"sess-bg","cwd":%q,"timestamp":%q,"message":{"id":"m-%s","role":%q,%s"content":[{"type":"text","text":%q}]}}`,
			kind, id, paneCWD, at.UTC().Format(time.RFC3339Nano), id, kind, stop, text) + "\n"
	}
	path := filepath.Join(config, "projects", "-work-proj", "sess-bg.jsonl")
	write(path, line("user", "u-0", "an old question", moved.Add(-time.Hour))+line("assistant", "a-0", "an old answer", moved.Add(-time.Hour))+
		line("user", "u-9", "and now?", moved.Add(time.Second))+line("assistant", "a-9", "the answer from the background", moved.Add(2*time.Second)))
	write(filepath.Join(config, "sessions", "5151.json"), `{"pid":5151,"sessionId":"sess-vim","kind":"interactive","parkedJobId":"j1"}`)
	write(filepath.Join(config, "sessions", "6161.json"), fmt.Sprintf(`{"pid":6161,"sessionId":"sess-bg","kind":"bg","jobId":"j1","startedAt":%d}`, moved.UnixMilli()))

	e.spoolFrom("", "block:of-another-project", "claude", "Stop", map[string]any{
		"hook_event_name": "Stop", "session_id": "sess-bg", "transcript_path": path, "cwd": paneCWD,
	})
	e.waitText(thread, "the answer from the background")
	for _, m := range e.botMessages(thread) {
		if strings.Contains(m.Text, "an old answer") || strings.Contains(m.Text, "new session") {
			t.Errorf("the topic got %q", m.Text)
		}
	}
	e.say(thread, "still there?")
	e.waitFor("the message in the same pane", func() bool { return len(e.pastes()) == 1 })
}
