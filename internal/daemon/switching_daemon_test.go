package daemon_test

import (
	"strings"
	"testing"
	"time"
)

const (
	pickerTop  = "❯ /model\n\n▔▔▔▔▔▔▔▔\n  Select model\n\n"
	pickerFoot = "\n  ◐ High effort ←/→ to adjust\n\n  ↑/↓ to navigate · s to use this session only · enter to save · esc to cancel\n"
	onSonnet   = pickerTop + "    1.  Opus 5.6      For work\n  ❯ 2.  Sonnet 5.6 ✔  For tasks\n" + pickerFoot
	onOpus     = pickerTop + "  ❯ 1.  Opus 5.6      For work\n    2.  Sonnet 5.6 ✔  For tasks\n" + pickerFoot
	askOpus    = "❯ /model\n\n▔▔▔▔▔▔▔▔\n  Switch model?\n\n  ❯ 1. Yes, switch to Opus 5.6\n    2. No, go back\n\n  enter to confirm · esc to cancel\n"
	setOpus    = "❯ /model\n  ⎿  Set model to Opus 5.6 for this session only\n\n"
	keptModel  = "❯ /model\n  ⎿  Kept model as Sonnet 5.6\n\n"
)

// A change goes through Claude Code's picker, for this session only. Its
// question about the cache is answered, and the result is told.
func TestClaudeModelChangesInThePicker(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.SetScreenMachine("idle", map[string]string{
		"idle": claudeBoxScreen, "sonnet": onSonnet, "opus": onOpus, "ask": askOpus, "set": setOpus + claudeBoxScreen,
	}, map[string]map[string]string{"idle": {"enter": "sonnet"}, "sonnet": {"up": "opus"}, "opus": {"s": "ask"}, "ask": {"enter": "set"}})
	cmd := e.say(thread, "/model opus")
	e.waitText(thread, "✅ Model: <b>Opus 5.6</b>, for this session.")
	if p := e.pastes(); len(p) != 1 || p[0] != "/model" {
		t.Errorf("pastes %q, want only /model", p)
	}
	if k := strings.Join(e.keys(), " "); k != "enter up s enter" {
		t.Errorf("keys %q", k)
	}
	e.waitFor("the 👍", func() bool { m, _ := e.message(cmd); return m.Reaction == "👍" })
	e.say(thread, "/info")
	e.waitText(thread, "Model: <code>Opus 5.6</code>")
	e.waitText(thread, "Thinking effort: <code>high</code>")
}

// A model that the picker does not have is not chosen, and nothing is typed
// again.
func TestClaudeModelThatTheAccountLacks(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.SetScreenMachine("idle", map[string]string{
		"idle": claudeBoxScreen, "sonnet": onSonnet, "kept": keptModel + claudeBoxScreen,
	}, map[string]map[string]string{"idle": {"enter": "sonnet"}, "sonnet": {"escape": "kept"}})
	cmd := e.say(thread, "/model claude-fable-5-2")
	e.waitText(thread, "Not changed to Model: <b>Fable 5.2</b>: Claude Code does not offer Fable 5.2 to this account")
	e.waitFor("the 👎", func() bool { m, _ := e.message(cmd); return m.Reaction == "👎" })
	e.never("another try", 400*time.Millisecond, func() bool { return len(e.pastes()) > 1 || len(e.keys()) > 2 })
	// The buttons leave it out now.
	e.say(thread, "/model")
	card := e.waitText(thread, "Tap a value")
	if buttonData(card, "Fable 5.2") != "" || buttonData(card, "Opus 5.6") == "" {
		t.Errorf("buttons after a missing model: %+v", card.Markup)
	}
}

// Text that the user has begun to type on the Mac stays.
func TestSettingWaitsForNoDraft(t *testing.T) {
	e, thread := claudeTopic(t)
	rule := strings.Repeat("─", 60)
	e.setScreen(rule + "\n❯ half a thought\n" + rule + "\n  ? for shortcuts\n")
	e.say(thread, "/effort high")
	e.waitText(thread, "holds unsent text")
	if len(e.pastes()) != 0 {
		t.Errorf("typed over a draft: %q", e.pastes())
	}
}
