package daemon_test

import (
	"testing"
	"time"
)

// barePrompt is a Claude Code confirmation without numbers, with made-up text.
func barePrompt(what, answers string) string {
	return "────────────────────────────────────────\n Tool use\n Delete " + what + "\n\n Do you want to proceed?\n" +
		answers + "\n\n tab to amend · esc to cancel"
}

const onNo, onYes = " ❯ No\n   Yes", "   No\n ❯ Yes"

// A tap walks the cursor to the answer and presses Enter once, also when the
// button is tapped twice.
func TestClaudeConfirmationWithoutNumbers(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.SetScreenMachine("no", map[string]string{
		"no": barePrompt("note one", onNo), "yes": barePrompt("note one", onYes), "done": "⏺ Deleted.",
	}, map[string]map[string]string{"no": {"down": "yes"}, "yes": {"enter": "done"}})
	e.setStatus("blocked", "permission")
	q := e.waitText(thread, "Delete note one")
	e.waitAlertSaved(thread)
	e.pressButton(q, buttonData(q, "Yes"))
	e.pressButton(q, buttonData(q, "Yes"))
	e.waitFor("the alert shrunk to the answer", func() bool { return e.hasText(thread, "✅ Yes") })
	e.never("a second answer", 200*time.Millisecond, func() bool { return len(e.keys()) > 2 })
	if k := e.keys(); len(k) != 2 || k[0] != "down" || k[1] != "enter" {
		t.Fatalf("keys %v, want down, enter", k)
	}
}

// When the prompt changes on the way to the answer, no Enter follows.
func TestClaudeConfirmationChangesOnTheWay(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.SetScreenMachine("no", map[string]string{
		"no": barePrompt("note one", onNo), "other": barePrompt("note three", onYes),
	}, map[string]map[string]string{"no": {"down": "other"}})
	e.setStatus("blocked", "permission")
	q := e.waitText(thread, "Delete note one")
	e.waitAlertSaved(thread)
	e.pressButton(q, buttonData(q, "Yes"))
	e.waitFor("the down key", func() bool { return len(e.keys()) == 1 })
	e.waitFor("the refusal", func() bool {
		for _, s := range e.callbackTexts() {
			if s == "Not sent: the question changed." {
				return true
			}
		}
		return e.hasText(thread, "Not sent: the question changed.")
	})
	if k := e.keys(); len(k) != 1 || k[0] != "down" {
		t.Fatalf("keys %v, want no Enter on the changed prompt", k)
	}
}
