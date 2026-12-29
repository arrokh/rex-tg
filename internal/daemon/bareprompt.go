package daemon

import "strings"

// Claude Code draws some confirmations without numbers, such as the one of a
// tool that deletes something (seen live in December 2026). The refusal
// comes first and has the cursor:
//
//	 Do you want to proceed?
//	 ❯ No
//	   Yes
//
//	 tab to amend · esc to cancel
//
// No digit reaches these answers, so a button moves the cursor to the row and
// presses Enter there (pressRow), as in a dialog of pi.

// bareChoices are the answers of such a prompt as they stand on the screen.
type bareChoices struct {
	first  int      // the line of the first answer
	labels []string // top to bottom
	cursor int
	ok     bool
}

// parseBareChoices reads answers without numbers. It is strict, because the
// layout has little to tell it by: the key hints are the last line, each
// answer starts with Yes or No, one of them has the cursor, and the question
// is right above. A wrapped answer does not pass; its prompt gets no buttons.
func parseBareChoices(lines []string) bareChoices {
	i := len(lines) - 1
	for i >= 0 && strings.TrimSpace(unbox(lines[i])) == "" {
		i--
	}
	if i < 0 || !strings.Contains(strings.ToLower(lines[i]), "esc to cancel") {
		return bareChoices{}
	}
	for i--; i >= 0 && strings.TrimSpace(unbox(lines[i])) == ""; i-- {
	}
	end := i + 1
	for i >= 0 {
		l, _ := stripCursor(unbox(lines[i]))
		if answerWord(l) == "" || optionRe.MatchString(l) || strings.HasSuffix(strings.TrimSpace(l), "?") {
			break
		}
		i--
	}
	c := bareChoices{first: i + 1, cursor: -1}
	if i < 0 || end-c.first < 2 || !strings.HasSuffix(strings.TrimSpace(unbox(lines[i])), "?") {
		return bareChoices{}
	}
	seen := map[string]bool{}
	column := -1
	for k, raw := range lines[c.first:end] {
		l, cur := stripCursor(unbox(raw))
		t := strings.TrimSpace(l)
		if cur {
			if c.cursor >= 0 {
				return bareChoices{}
			}
			c.cursor = k
		}
		if column < 0 {
			column = indent(l)
		}
		if indent(l) != column || seen[t] {
			return bareChoices{}
		}
		seen[t] = true
		c.labels = append(c.labels, t)
	}
	c.ok = c.cursor >= 0
	return c
}

// view reads the rest of the prompt as if its answers had numbers.
func (c bareChoices) view(lines []string) promptView {
	numbered := append([]string(nil), lines...)
	for k, label := range c.labels {
		cursor := "  "
		if k == c.cursor {
			cursor = "❯ "
		}
		numbered[c.first+k] = " " + cursor + string(rune('1'+k)) + ". " + label
	}
	v := parseNumberedPrompt(numbered, false)
	for k := range v.options {
		v.options[k].num, v.options[k].key = "", pickPrefix+v.options[k].label
	}
	return v
}

// rows are the ids of the answers (pickPrefix and the text), top to bottom.
func (c bareChoices) rows() []string {
	out := make([]string, len(c.labels))
	for i, l := range c.labels {
		out[i] = pickPrefix + l
	}
	return out
}
