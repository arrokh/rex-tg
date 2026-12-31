package claude_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
)

const bar = "▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔"

// fakePicker behaves like Claude Code's /model picker, with made-up rows.
type fakePicker struct {
	names  []string // the models above "More models"
	more   []string
	open   bool
	cursor int
	height int // rows shown at once; 0 shows all
	end    string
	ask    string // the question after the choice
	stage  string // "", "ask", "end"
	key    string // the key for this session only
}

func (p *fakePicker) rows() []string {
	out := slices.Clone(p.names)
	mark := "▸"
	if p.open {
		mark = "▾"
	}
	out = append(out, mark+" ")
	if p.open {
		out = append(out, p.more...)
	}
	return out
}

func (p *fakePicker) screen() string {
	switch p.stage {
	case "ask":
		return "❯ /model\n\n" + bar + "\n  Switch model?\n  Your cache is warm.\n\n  ❯ 1. Yes, switch to " + p.ask + "\n    2. No, go back\n\n  enter to confirm · esc to cancel\n"
	case "end":
		return "❯ /model\n  ⎿  " + p.end + "\n\n────────\n❯ \n────────\n"
	}
	rows := p.rows()
	from, to := 0, len(rows)
	if p.height > 0 && p.height < len(rows) {
		from = min(max(0, p.cursor-p.height/2), len(rows)-p.height)
		to = from + p.height
	}
	var b strings.Builder
	b.WriteString("❯ /model\n\n" + bar + "\n  Select model\n  Your pick is the default for new sessions.\n\n")
	if from > 0 {
		fmt.Fprintf(&b, "    ↑ %d more\n", from)
	}
	n := 0
	for i, r := range rows {
		more := strings.HasSuffix(r, " ")
		if !more {
			n++
		}
		if i < from || i >= to {
			continue
		}
		mark := " "
		if i == p.cursor {
			mark = "❯"
		}
		if more {
			fmt.Fprintf(&b, "  %s %s  More models\n", mark, strings.TrimSpace(r))
		} else {
			fmt.Fprintf(&b, "  %s %d.  %-22s For some tasks\n", mark, n, r)
		}
	}
	if to < len(rows) {
		fmt.Fprintf(&b, "    ↓ %d more\n", len(rows)-to)
	}
	b.WriteString("\n  ◐ Medium effort (default) ←/→ to adjust\n\n  ↑/↓ to navigate · " + p.key + " to use this session only · enter to save\n  · esc to cancel\n")
	return b.String()
}

func (p *fakePicker) press(key string) {
	rows := p.rows()
	switch {
	case p.stage == "ask" && key == "enter":
		p.stage = "end"
	case key == "escape":
		p.stage, p.end = "end", "Kept model as Sonnet 5.6"
	case p.stage != "":
	case key == "down":
		p.cursor = min(p.cursor+1, len(rows)-1)
	case key == "up":
		p.cursor = max(p.cursor-1, 0)
	case key == "enter" && strings.HasSuffix(rows[p.cursor], " "):
		p.open = !p.open
	case key == "enter":
		p.stage, p.end = "end", "Set model to "+rows[p.cursor]+" and saved as your default"
	case key == p.key:
		p.stage, p.end = "end", "Set model to "+strings.TrimSuffix(rows[p.cursor], " ✔")+" for this session only"
		if p.ask != "" {
			p.stage = "ask"
		}
	}
}

func newPicker() *fakePicker {
	return &fakePicker{key: "s", cursor: 3,
		names: []string{"Default (recommended)", "Opus 5.6", "Fable 5.2", "Sonnet 5.6 ✔", "Haiku 5.5"},
		more:  []string{"Opus 5.5", "Sonnet 5.5", "Opus 5", "Opus 4.6"}}
}

func newSwitch(t *testing.T, control, value string) agents.Switch {
	t.Helper()
	return claude.New().(agents.Switcher).NewSwitch(control, value)
}

// drive runs a change to its end. The screen follows a key only two looks
// later, as a slow terminal would.
func drive(t *testing.T, sw agents.Switch, screen func() string, press func(string)) (agents.SwitchStep, []string) {
	t.Helper()
	var keys, shown []string
	for range 400 {
		shown = append(shown, screen())
		step := sw.Step(shown[max(0, len(shown)-3)])
		if step.Key != "" {
			keys = append(keys, step.Key)
			press(step.Key)
		}
		if step.Done || step.Fail != "" {
			return step, keys
		}
	}
	return agents.SwitchStep{}, keys
}

func TestModelSwitch(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		change   func(*fakePicker)
		keys     string // "" is not compared
		fail     string
	}{
		{"above", "claude-opus-5-6", nil, "up up s", ""},
		{"below", "claude-haiku-5-5", nil, "down s", ""},
		{"current", "claude-sonnet-5-6", nil, "s", ""},
		{"folded", "claude-opus-4-6", nil, "down down enter down down down down s", ""},
		{"a name that starts another", "claude-opus-5", nil, "down down enter down down down s", ""},
		{"scrolled", "claude-opus-4-6", func(p *fakePicker) { p.height = 4 }, "", ""},
		{"scrolled above", "claude-opus-5-6", func(p *fakePicker) { p.height, p.open, p.cursor = 3, true, 8 }, "", ""},
		{"another key", "claude-haiku-5-5", func(p *fakePicker) { p.key = "x" }, "down x", ""},
		{"warm cache", "claude-haiku-5-5", func(p *fakePicker) { p.ask = "Haiku 5.5" }, "down s enter", ""},
		{"question about another model", "claude-haiku-5-5", func(p *fakePicker) { p.ask = "Opus 5.6" }, "down s escape", "asked a question"},
		{"not offered", "claude-opus-4-7", nil, "", "does not offer Opus 4.7"},
		{"not offered, scrolled", "claude-opus-4-7", func(p *fakePicker) { p.height = 4 }, "", "does not offer Opus 4.7"},
	} {
		p := newPicker()
		if tc.change != nil {
			tc.change(p)
		}
		step, keys := drive(t, newSwitch(t, "model", tc.id), p.screen, p.press)
		if tc.keys != "" && strings.Join(keys, " ") != tc.keys {
			t.Errorf("%s: keys %q, want %q", tc.name, strings.Join(keys, " "), tc.keys)
		}
		if strings.Contains(p.end, "default") {
			t.Errorf("%s: the default for new sessions changed: %s", tc.name, p.end)
		}
		if tc.fail != "" {
			if !strings.Contains(step.Fail, tc.fail) || step.Done || keys[len(keys)-1] != "escape" {
				t.Errorf("%s: step %+v, keys %v", tc.name, step, keys)
			}
			if step.Missing != strings.Contains(tc.fail, "offer") {
				t.Errorf("%s: Missing = %v", tc.name, step.Missing)
			}
			continue
		}
		if want := map[string]string{"model": tc.id, "effort": "medium"}; !step.Done || !reflect.DeepEqual(step.Values, want) {
			t.Errorf("%s: step %+v, want %v", tc.name, step, want)
		}
	}
}

// Each row has its own effort, and Claude Code writes "xHigh".
func TestModelSwitchTakesTheEffortOfItsRow(t *testing.T) {
	for effort, want := range map[string]string{"xHigh effort": "xhigh", "Max effort": "max", "": ""} {
		p := newPicker()
		screen := func() string {
			if p.stage == "" && p.cursor == 4 { // Haiku 5.5
				return strings.Replace(p.screen(), "Medium effort (default)", effort, 1)
			}
			return p.screen()
		}
		step, _ := drive(t, newSwitch(t, "model", "claude-haiku-5-5"), screen, p.press)
		if !step.Done || step.Values["effort"] != want {
			t.Errorf("%q: step %+v, want the effort %q", effort, step, want)
		}
	}
}

// A list that is drawn only in part says nothing about its models.
func TestModelSwitchWaitsForTheWholeList(t *testing.T) {
	whole := newPicker().screen()
	at := strings.Index(whole, "    5.")
	half := whole[:at] + "    /model   Switch model\n────────\n❯ /model\n────────\n"
	sw := newSwitch(t, "model", "claude-haiku-5-5")
	for i, screen := range []string{half, half, half, whole} {
		if step := sw.Step(screen); !reflect.DeepEqual(step, agents.SwitchStep{}) {
			t.Fatalf("look %d: %+v", i+1, step)
		}
	}
	if step := sw.Step(whole); step.Key != "down" {
		t.Errorf("the whole list: %+v", step)
	}
}

// Some lists show the family as the name of a row.
func TestModelSwitchWithFamilyNames(t *testing.T) {
	list := func(cursor int) string {
		rows := []string{"Default (recommended)  Opus 5.6 · For complex work", "Opus ✔                 Opus 5.6 · For complex work", "Sonnet                 Sonnet 5.6 · For simpler tasks"}
		out := "❯ /model\n\n" + bar + "\n  Select model\n\n"
		for i, r := range rows {
			mark := " "
			if i == cursor {
				mark = "❯"
			}
			out += fmt.Sprintf("  %s %d. %s\n", mark, i+1, r)
		}
		return out + "\n  ↑/↓ to navigate · s to use this session only · enter to save · esc to cancel\n"
	}
	for id, want := range map[string]string{"claude-opus-5-6": "s", "claude-sonnet-5-6": "down"} {
		sw := newSwitch(t, "model", id)
		sw.Step(list(1))
		if step := sw.Step(list(1)); step.Key != want {
			t.Errorf("%s: %+v, want the key %s", id, step, want)
		}
	}
}

// Without the key for one session, nothing is saved as a default.
func TestModelSwitchNeedsTheSessionKey(t *testing.T) {
	p := newPicker()
	step, keys := drive(t, newSwitch(t, "model", "claude-sonnet-5-6"),
		func() string { return strings.Replace(p.screen(), "to use this session only", "to do something", 1) }, p.press)
	if step.Fail == "" || strings.Join(keys, " ") != "escape" {
		t.Errorf("step %+v, keys %v", step, keys)
	}
}

func TestEffortSwitch(t *testing.T) {
	levels := []string{"low", "medium", "high", "xhigh", "max"}
	run := func(value string, levels []string) (agents.SwitchStep, []string) {
		at, end := 1, ""
		screen := func() string {
			if end != "" {
				return "❯ /effort\n  ⎿  " + end + "\n\n────────\n❯ \n"
			}
			line, mark := "     ", 0
			for i, l := range levels {
				if i == at {
					mark = len(line) + len(l)/2
				}
				line += l + "     "
			}
			slider := []rune(strings.Repeat("─", len(line)))
			slider[mark] = '▲'
			key := "s to use this session only · enter to save"
			if levels[at] == "max" {
				key = "enter to use this session only"
			}
			return "❯ /effort\n\n" + bar + "\n  Effort\n\n  " + string(slider) + "\n  " + line + "\n\n  ←/→ to adjust · " + key + "\n  · esc to cancel\n"
		}
		return drive(t, newSwitch(t, "effort", value), screen, func(key string) {
			switch key {
			case "left":
				at--
			case "right":
				at++
			case "s", "enter":
				end = "Set effort level to " + levels[at] + " (this session only): some words"
			case "escape":
				end = "Cancelled"
			}
		})
	}
	for value, want := range map[string]string{"low": "left s", "medium": "s", "high": "right s", "xhigh": "right right s", "max": "right right right enter"} {
		step, keys := run(value, levels)
		if !step.Done || step.Values["effort"] != value || strings.Join(keys, " ") != want {
			t.Errorf("%s: step %+v, keys %v, want %s", value, step, keys, want)
		}
	}
	if step, keys := run("xhigh", []string{"low", "medium", "high", "max"}); step.Fail == "" || strings.Join(keys, " ") != "escape" {
		t.Errorf("a level that the model lacks: step %+v, keys %v", step, keys)
	}
}

// Text above the picker, such as an answer that shows one, is not a picker.
func TestSwitchIgnoresOldText(t *testing.T) {
	old := "❯ /model\n  ⎿  Set model to Haiku 5.5 for this session only\n\n❯ hello\n\n⏺ Hi.\n\n────\n❯ \n────\n"
	sw := newSwitch(t, "model", "claude-haiku-5-5")
	if step := sw.Step(old); !reflect.DeepEqual(step, agents.SwitchStep{}) {
		t.Errorf("step %+v", step)
	}
	if key := sw.Cancel(old); key != "" {
		t.Errorf("Cancel = %q without a picker", key)
	}
	if key := sw.Cancel(newPicker().screen()); key != "escape" {
		t.Errorf("Cancel = %q with a picker", key)
	}
	low := strings.Split(newPicker().screen(), "\n")
	if key := sw.Cancel(strings.Join(low[len(low)-4:], "\n")); key != "escape" {
		t.Errorf("Cancel = %q with a picker whose head is off the screen", key)
	}
}

// The picker closed, but its answer is not drawn yet: an older answer above
// belongs to an older change.
func TestSwitchWaitsForItsOwnAnswer(t *testing.T) {
	old := "❯ /model\n  ⎿  Set model to Opus 5.6 for this session only\n\n────\n❯ \n────\n"
	sw := newSwitch(t, "model", "claude-haiku-5-5")
	sw.Before(old)
	p := newPicker()
	for range 20 {
		if step := sw.Step(p.screen()); step.Key != "" {
			p.press(step.Key)
		}
	}
	if step := sw.Step(old); !reflect.DeepEqual(step, agents.SwitchStep{}) {
		t.Errorf("an old answer: %+v", step)
	}
	if step := sw.Step("❯ /model\n  ⎿  Set model to Haiku 5.5 for this session only\n\n" + "────\n❯ \n"); !step.Done {
		t.Errorf("the new answer: %+v", step)
	}
}

// While a turn runs, Claude Code answers in one line above the input, and
// takes the line away after a few seconds.
func TestSwitchAnswerDuringATurn(t *testing.T) {
	const rule = "────────────────────"
	busy := func(line string) string {
		return "❯ do it\n\n⏺ Running sleep 25 · 10s\n\n✻ Whisking… (12s)\n" + line + "\n" + rule + "\n❯ \n" + rule + "\n  -- INSERT --\n"
	}
	for _, tc := range []struct {
		control, value, before, after string
		want                          map[string]string
	}{
		{"effort", "low", "", "  Set effort level to low (this session only): Quick, straightforward…", map[string]string{"effort": "low"}},
		{"effort", "high", "  Set effort level to low (this session only): Quick…", "  Set effort level to high (this session only): Compre…", map[string]string{"effort": "high"}},
		{"model", "claude-haiku-5-5", "", "              Set model to Haiku 5.5 for this session only", map[string]string{"model": "claude-haiku-5-5"}},
		{"model", "claude-haiku-5-5", "", "    Set model to Haiku 5.5 for thi…", map[string]string{"model": "claude-haiku-5-5"}},
	} {
		sw := newSwitch(t, tc.control, tc.value)
		sw.Before(busy(tc.before))
		p := newPicker()
		var picker string
		if tc.control == "effort" {
			picker = "❯ /effort\n\n" + bar + "\n  Effort\n\n  ──▲──────\n  " + tc.value + "\n\n  ←/→ to adjust · s to use this session only · enter to save · esc to cancel\n"
		} else {
			p.press("down")
			picker = p.screen()
		}
		sw.Step(picker)
		if step := sw.Step(picker); step.Key != "s" {
			t.Fatalf("%s: %+v, want s", tc.value, step)
		}
		if step := sw.Step(busy(tc.before)); step.Done || step.Fail != "" {
			t.Errorf("%s: the old line counts: %+v", tc.value, step)
		}
		step := sw.Step(busy(tc.after))
		for k, v := range tc.want {
			if !step.Done || step.Values[k] != v {
				t.Errorf("%s: %+v, want %v", tc.after, step, tc.want)
			}
		}
	}
}
