package daemon

import (
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/config"
	"rex-tg/internal/store"
)

// Only the user's own words join a running turn. An agent's setting
// command (/model, /effort), an agent command (//compact), a shell command
// (!ls), and a prompt's note wait until the agent is idle.
func TestSteerable(t *testing.T) {
	for _, c := range []struct {
		kind, body string
		want       bool
	}{
		{"text", "also check the docs", true},
		{"file", "[file] /tmp/x.png\nlook at this", true},
		{"file", "/Users/me/.local/state/rex-tg/uploads/86/11566-photo.jpg", true}, // no caption
		{"file", "/Users/me/.local/state/rex-tg/uploads/86/1-a.jpg\n\nIn reply to:\n> x", true},
		{"file", "/compact\n/Users/me/.local/state/rex-tg/uploads/86/1-a.jpg", false},
		{"file", "/Users/me/Application Support/rex-tg/uploads/86/1-a.pdf", true},
		{"file", "!ls ~/site/uploads/\n/Users/me/.local/state/rex-tg/uploads/86/1-a.jpg", false},
		{"file", "/review /site/uploads/x\n/Users/me/.local/state/rex-tg/uploads/86/1-a.jpg", false},
		{"text", "/Users/me/uploads/x", false},
		{"voice", "do not open a PR yet", true},
		{"text", "/compact", false},
		{"text", "  /model opus", false},
		{"text", "!ls", false},
		{kindControl, "/model opus", false},
		{kindControl, "/effort high", false},
		{kindNote, "use the other folder", false},
	} {
		if got := steerable(store.Inbound{Kind: c.kind, Body: c.body}); got != c.want {
			t.Errorf("steerable(%s %q) = %v, want %v", c.kind, c.body, got, c.want)
		}
	}
}

// Every agent steers by default: pi, Claude Code, and Codex all take Enter
// while they work (spike S2). "wait", or an agent whose Enter is unknown
// while it works, keeps the message until the agent is idle.
func TestSteersEveryAgent(t *testing.T) {
	d := &daemon{cfg: config.Default(t.TempDir())}
	for _, rt := range []agents.Runtime{agents.Pi, agents.Claude, agents.Codex} {
		if !d.steers(rt) {
			t.Errorf("%s does not steer by default", rt)
		}
	}
	if d.steers("") {
		t.Error("an unknown agent steers")
	}
	d.cfg.Agents.Codex.WhileWorking = "unknown"
	if d.steers(agents.Codex) || !d.steers(agents.Claude) {
		t.Error("while_working = unknown must wait, for that agent only")
	}
	d.cfg.InputSettings.WhileBusy = "wait"
	for _, rt := range []agents.Runtime{agents.Pi, agents.Claude, agents.Codex} {
		if d.steers(rt) {
			t.Errorf("%s steers with while_busy = wait", rt)
		}
	}
}

// The screen check before a steered paste sees the prompts of Claude Code
// and Codex, and not an agent's plain working screen.
func TestPromptGuardSeesEachAgentsPrompt(t *testing.T) {
	for name, screen := range map[string]string{
		"claude permission": claudePermScreen,
		"claude question":   singleScreen,
		"claude questions":  multiScreen,
		"codex permission":  codexScreen,
	} {
		if !parsePromptView(lastLines(screen, alertLines), true).ok {
			t.Errorf("%s: the prompt is not seen", name)
		}
	}
	for name, screen := range map[string]string{
		"claude working": "⏺ Reading the files\n  1. first step\n  2. second step\n\n✻ Thinking… (esc to interrupt)\n╭────╮\n│ >  │\n╰────╯\n",
		"codex working":  "• Working (12s • esc to interrupt)\n\n› Ask Codex to do anything\n",
		"pi working":     "Working...\n\n> \n",
	} {
		if parsePromptView(lastLines(screen, alertLines), true).ok {
			t.Errorf("%s: a prompt is seen on a plain screen", name)
		}
	}
}

// A prompt that rex-tg cannot read still counts as a prompt: by its key hints,
// or by being the same screen as an open alert. A plain working screen does
// not.
func TestScreenHasPrompt(t *testing.T) {
	odd := []string{"Pick a plan", "  (a) fast", "  (b) safe", "Enter to select · Esc to cancel"}
	if !screenHasPrompt(odd, nil) {
		t.Error("key hints of an unreadable prompt were missed")
	}
	same := []string{"Allow this?", "  yes / no"}
	if screenHasPrompt(same, nil) || !screenHasPrompt(same, []string{alertHash(same)}) {
		t.Error("the open alert's screen must count, and only that one")
	}
	working := []string{"⏺ Reading files", "✻ Thinking… (esc to interrupt)", "> "}
	if screenHasPrompt(working, []string{"other"}) {
		t.Error("a working screen counts as a prompt")
	}
}

// Key hints count only at the bottom of the screen: the agent's own text
// higher up may quote them.
func TestPromptHintsOnlyAtTheBottom(t *testing.T) {
	quoted := []string{
		"⏺ The tool asks \"Do you want to proceed?\" and shows Esc to cancel.",
		"  more output",
		"  more output",
		"  more output",
		"  more output",
		"✻ Working… (esc to interrupt)",
	}
	if screenHasPrompt(quoted, nil) {
		t.Error("hints quoted in the agent's output count as a prompt")
	}
}

// A prompt is gone only after two reads in a row without one, for the same
// blocked state, close together: one read may come before the prompt is
// drawn, or in the middle of a redraw.
func TestGoneConfirmNeedsTwoReads(t *testing.T) {
	g := goneConfirm{}
	t0 := time.Unix(1000, 0)
	state := t0.Add(-time.Minute)
	read := func(sec float64, gone bool, st time.Time) bool {
		return g.observe(evPromptRead{conv: 1, at: t0.Add(time.Duration(sec * float64(time.Second))), stateAt: st, gone: gone}, goneWithin)
	}
	if read(0, true, state) {
		t.Fatal("one read without a prompt was enough")
	}
	if read(1, false, state) || read(2, true, state) {
		t.Fatal("a read with the prompt between them did not start over")
	}
	if !read(3, true, state) {
		t.Fatal("two reads in a row without a prompt did not count")
	}
	if read(4, true, state) || read(30, true, state) {
		t.Fatal("two reads far apart counted")
	}
	if read(31, true, state.Add(time.Second)) {
		t.Fatal("reads of two blocked states counted together")
	}
}
