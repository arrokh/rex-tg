package claude

import (
	"regexp"
	"strings"

	"rex-tg/internal/agents"
)

// Claude Code saves a typed "/model opus" as the default of every new session.
// Only its pickers can change a setting for one session: open /model or
// /effort, go to the value, and press the key that the footer names ("s", or Enter for
// the effort max).

// SwitchText opens the picker of a command such as "/model claude-opus-5-6".
func (adapter) SwitchText(command string) string {
	text, _, _ := strings.Cut(command, " ")
	return text
}

// NewSwitch drives the picker to value.
func (adapter) NewSwitch(control, value string) agents.Switch {
	p := &picker{control: control, value: value, name: value}
	if m, ok := agents.FindModel(models, value); ok && control == "model" {
		p.name = m.Name
	}
	return p
}

type picker struct {
	control, value, name string
	at                   string // the cursor's place when the last key was pressed: wait until it moves
	up                   bool   // the end of the list was reached; the rest is above
	picked               bool   // the choice was made
	confirmed            bool   // Claude Code's question about the cache was answered
	effort               string // the level that the picker showed for the model
	frame                string // the picker as the last look saw it
	oldText              string // the last answer on the screen before this change
	oldCount             int    // how many answers were there
}

var (
	pickerRow   = regexp.MustCompile(`^\s*(❯)?\s*(\d+)\.\s+(.+?)(?:\s*✔)?(?:\s{2,}(.*))?\s*$`)
	moreRow     = regexp.MustCompile(`^\s*(❯)?\s*([▸▾])\s+More models`)
	sessionKey  = regexp.MustCompile(`(?:^| )([a-z]|enter) to use this session only`)
	rowEffort   = regexp.MustCompile(`(?i)^\s*\S\s+(low|medium|high|xhigh|max) effort\b`) // "xHigh effort"
	switchYes   = regexp.MustCompile(`❯ 1\. Yes, switch to (.+?)(?: 2\. |$)`)
	anyQuestion = regexp.MustCompile(`(?m)^\s*❯ 1\. `)
	modelSet    = regexp.MustCompile("^Set model to `?([^`]+?)`?(?: for this| and |…|\\.(?: |$)|$)")
	effortSet   = regexp.MustCompile(`^Set effort level to (\w+)\b`)
)

// pickerLines returns the lines of the open picker, or nil.
func pickerLines(screen, title string) []string {
	lines := strings.Split(strings.TrimRight(screen, " \n\t"), "\n")
	for i := len(lines) - 1; i > 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "▔▔▔▔") {
			for j := i + 1; j < len(lines); j++ {
				if t := strings.TrimSpace(lines[j]); t == title {
					return lines[j+1:]
				} else if t != "" {
					break
				}
			}
			return nil
		}
	}
	return nil
}

func oneLine(lines []string) string {
	return strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
}

func (p *picker) title() string {
	if p.control == "effort" {
		return "Effort"
	}
	return "Select model"
}

func (p *picker) Before(screen string) { p.oldText, p.oldCount = p.answers(screen) }

// Cancel closes everything that is not Claude Code's input line. In a low pane
// the head of the picker can be off the screen.
func (p *picker) Cancel(screen string) string {
	if pickerLines(screen, p.title()) != nil || question(screen) != "" || !inputLine(screen) {
		return "escape"
	}
	return ""
}

// inputLine tells whether the input is on the screen: "❯" below a rule.
func inputLine(screen string) bool {
	lines := strings.Split(screen, "\n")
	for i := 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "❯") && strings.HasPrefix(strings.TrimSpace(lines[i-1]), "───") {
			return true
		}
	}
	return false
}

// question returns the text of a question that Claude Code asks at the end of
// the screen, or "".
func question(screen string) string {
	lines := strings.Split(strings.TrimRight(screen, " \n\t"), "\n")
	for i := len(lines) - 1; i > 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "▔▔▔▔") {
			if body := strings.Join(lines[i+1:], "\n"); anyQuestion.MatchString(body) {
				return oneLine(lines[i+1:])
			}
			return ""
		}
	}
	return ""
}

func (p *picker) Step(screen string) agents.SwitchStep {
	lines := pickerLines(screen, p.title())
	switch {
	case p.picked && lines != nil:
		return agents.SwitchStep{} // it closes
	case p.picked:
		return p.result(screen)
	case lines == nil:
		return agents.SwitchStep{} // it opens
	case !p.whole(lines):
		return agents.SwitchStep{}
	case p.control == "effort":
		return p.effortStep(lines)
	}
	return p.modelStep(lines)
}

// press gives a key, unless the cursor has not moved since the last one: the
// screen can be older than that key.
func (p *picker) press(key, at string) agents.SwitchStep {
	if at == p.at {
		return agents.SwitchStep{}
	}
	p.at = at
	return agents.SwitchStep{Key: key}
}

// pick presses the key that takes the choice for this session only.
func (p *picker) pick(lines []string) agents.SwitchStep {
	m := sessionKey.FindStringSubmatch(oneLine(lines))
	if m == nil {
		return agents.SwitchStep{Key: "escape", Fail: "Claude Code does not offer a change for this session only"}
	}
	p.picked = true
	return agents.SwitchStep{Key: m[1]}
}

// whole tells whether the picker is drawn to its end: the hint below it is
// there, and two looks agree. Claude Code draws it in parts, and a half list
// lacks models that the account has.
func (p *picker) whole(lines []string) bool {
	last := p.frame
	p.frame = strings.Join(lines, "\n")
	return p.frame == last && strings.Contains(oneLine(lines), "esc to cancel")
}

func (p *picker) modelStep(lines []string) agents.SwitchStep {
	p.effort = "" // of the row with the cursor
	var rows []string
	cursor, target, folded := -1, -1, -1
	above, below := false, false
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if m := pickerRow.FindStringSubmatch(l); m != nil {
			if m[1] != "" {
				cursor = len(rows)
			}
			// Some lists name the family, and the model after it: "Opus   Opus 5.6 · …".
			family, _, _ := strings.Cut(m[4], " · ")
			if m[3] == p.name || target < 0 && family == p.name && strings.HasPrefix(p.name, m[3]+" ") {
				target = len(rows)
			}
			rows = append(rows, m[2]+m[3])
		} else if m := moreRow.FindStringSubmatch(l); m != nil {
			if m[1] != "" {
				cursor = len(rows)
			}
			if m[2] == "▸" {
				folded = len(rows)
			}
			rows = append(rows, m[2])
		} else if strings.HasPrefix(t, "↑ ") && strings.HasSuffix(t, " more") {
			above = true
		} else if strings.HasPrefix(t, "↓ ") && strings.HasSuffix(t, " more") {
			below = true
		} else if m := rowEffort.FindStringSubmatch(l); m != nil {
			p.effort = strings.ToLower(m[1])
		}
	}
	if cursor < 0 {
		return agents.SwitchStep{}
	}
	at := rows[cursor]
	goal := target
	if goal < 0 {
		goal = folded
	}
	switch {
	case goal > cursor:
		return p.press("down", at)
	case goal >= 0 && goal < cursor:
		return p.press("up", at)
	case target >= 0:
		return p.pick(lines)
	case folded >= 0:
		return p.press("enter", at)
	case below && !p.up:
		return p.press("down", at)
	case above:
		p.up = true
		return p.press("up", at)
	}
	return agents.SwitchStep{Key: "escape", Fail: "Claude Code does not offer " + p.name + " to this account", Missing: true}
}

func (p *picker) effortStep(lines []string) agents.SwitchStep {
	mark, levels := -1, map[string]int{}
	for i, l := range lines[:max(0, len(lines)-1)] {
		if at := strings.IndexRune(l, '▲'); at >= 0 && strings.Contains(l, "──") {
			mark = len([]rune(l[:at]))
			next := []rune(lines[i+1])
			for from := 0; from < len(next); {
				if next[from] == ' ' {
					from++
					continue
				}
				to := from
				for to < len(next) && next[to] != ' ' {
					to++
				}
				for _, e := range allEfforts {
					if string(next[from:to]) == e {
						levels[e] = (from + to - 1) // twice the middle
					}
				}
				from = to
			}
			break
		}
	}
	if mark < 0 || len(levels) == 0 {
		return agents.SwitchStep{}
	}
	want, ok := levels[p.value]
	if !ok {
		return agents.SwitchStep{Key: "escape", Fail: "Claude Code does not offer the effort " + p.value + " for this model"}
	}
	now, least := "", 1<<30
	for _, e := range allEfforts {
		if mid, ok := levels[e]; ok {
			if d := max(mid-2*mark, 2*mark-mid); d < least {
				now, least = e, d
			}
		}
	}
	switch {
	case now == p.value:
		return p.pick(lines)
	case levels[now] < want:
		return p.press("right", now)
	}
	return p.press("left", now)
}

// result reads what Claude Code says after the choice.
func (p *picker) result(screen string) agents.SwitchStep {
	if q := question(screen); q != "" {
		if p.confirmed {
			return agents.SwitchStep{}
		}
		// The answer of the user is known: they chose this model.
		if m := switchYes.FindStringSubmatch(q); m != nil && p.control == "model" && (m[1] == p.name || strings.HasPrefix(m[1], p.name+" ")) {
			p.confirmed = true
			return agents.SwitchStep{Key: "enter"}
		}
		return agents.SwitchStep{Key: "escape", Fail: "Claude Code asked a question about the change; make this change on the Mac"}
	}
	text, count := p.answers(screen)
	if text == "" || text == p.oldText && count <= p.oldCount {
		return agents.SwitchStep{} // no answer yet
	}
	if v := settingSet(text); v[p.control] == p.value {
		if p.control == "model" && p.effort != "" {
			v["effort"] = p.effort
		}
		return agents.SwitchStep{Done: true, Values: v}
	}
	if len(text) > 200 {
		text = strings.ToValidUTF8(text[:200], "") + "…"
	}
	return agents.SwitchStep{Fail: "Claude Code says: " + text}
}

// answers returns what Claude Code said to the last command of this kind on
// the screen ("" when nothing yet), and how many such commands have an answer.
func (p *picker) answers(screen string) (last string, count int) {
	lines := strings.Split(strings.TrimRight(screen, " \n\t"), "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != "❯ /"+p.control {
			continue
		}
		var out []string
		for _, l := range lines[i+1:] {
			t := strings.TrimSpace(l)
			if len(out) == 0 {
				if t == "" {
					continue
				}
				if !strings.HasPrefix(t, "⎿") {
					break
				}
				t = strings.TrimSpace(strings.TrimPrefix(t, "⎿"))
			} else if t == "" || strings.HasPrefix(t, "──") {
				break
			}
			out = append(out, t)
		}
		if last = oneLine(out); last != "" {
			count++
		}
	}
	// While a turn runs, the answer is not below the command. It stands for a
	// few seconds in one line above the input.
	if t := noticeLine(lines); settingSet(t)[p.control] != "" {
		return t, count + 1
	}
	return last, count
}

// noticeLine returns the line right above the rule of the input, or "".
func noticeLine(lines []string) string {
	for i := len(lines) - 1; i > 1; i-- {
		if strings.HasPrefix(lines[i], "❯") && strings.HasPrefix(strings.TrimSpace(lines[i-1]), "───") {
			return strings.TrimSpace(lines[i-2])
		}
	}
	return ""
}

// settingSet reads the value from Claude Code's own line about a change.
func settingSet(text string) map[string]string {
	if m := modelSet.FindStringSubmatch(text); m != nil {
		if model, ok := modelByName(m[1]); ok {
			return map[string]string{"model": model.ID}
		}
	} else if m := effortSet.FindStringSubmatch(text); m != nil {
		return map[string]string{"effort": m[1]}
	}
	return nil
}
