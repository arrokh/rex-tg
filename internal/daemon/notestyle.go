package daemon

import (
	"strings"
	"unicode"

	"rex-tg/internal/format"
)

// The bold text and the inline code of a note. They only change how the message
// looks: the plain text of the note decides everything else.

// noteMark is a styled part of sideNote.text(), from rune At up to End.
type noteMark struct {
	At   int  `json:"at"`
	End  int  `json:"end"`
	Code bool `json:"code,omitempty"` // else bold
}

const (
	notePlain = iota
	noteBold
	noteCode
)

// styledText returns the text of a screen without its control sequences, and
// the style of each rune. Claude Code draws inline code in a color.
func styledText(vt string) (text []rune, styles []byte) {
	var s sgrStyle
	add := func(part string) {
		style := byte(notePlain)
		if s.color {
			style = noteCode
		} else if s.bold {
			style = noteBold
		}
		for _, r := range part {
			if r != '\r' {
				text, styles = append(text, r), append(styles, style)
			}
		}
	}
	at := 0
	for _, m := range vtSequence.FindAllStringSubmatchIndex(vt, -1) {
		add(vt[at:m[0]])
		at = m[1]
		if m[4] >= 0 && vt[m[4]:m[5]] == "m" {
			s.read(vt[m[2]:m[3]])
		}
	}
	add(vt[at:])
	return text, styles
}

// readNote is parseSideNote for a screen with its styles.
func readNote(vt string) (sideNote, bool) {
	text, styles := styledText(vt)
	n, line, ok := parseNoteAt(string(text))
	if ok {
		at := 0
		for ; line > 0; at++ {
			if text[at] == '\n' {
				line--
			}
		}
		n.Marks = noteMarks([]rune(n.text()), text[at:], styles[at:])
	}
	return n, ok
}

// noteMarks finds the styles of a note's text on the screen. The text has the
// same characters in the same order; only its spaces, line breaks, and bullets
// differ. When that is not so, the text gets no styles.
func noteMarks(note, screen []rune, styles []byte) []noteMark {
	var marks []noteMark
	last, at := byte(notePlain), 0 // the style before, and the place on the screen
	for i, r := range note {
		if unicode.IsSpace(r) {
			continue
		}
		joined := true // the spaces before have the style too, or the line ends there
		for ; at < len(screen) && unicode.IsSpace(screen[at]); at++ {
			joined = joined && styles[at] == last
			if screen[at] == '\n' {
				for at+1 < len(screen) && unicode.IsSpace(screen[at+1]) {
					at++
				}
				joined = true
			}
		}
		if at >= len(screen) || screen[at] != r && (r != '•' || screen[at] != '-') {
			return nil
		}
		style := styles[at]
		if r == '•' {
			style = notePlain
		}
		switch k := len(marks) - 1; {
		case style == notePlain:
		case style == last && joined && !hasNewline(note[marks[k].End:i]):
			marks[k].End = i + 1
		default:
			marks = append(marks, noteMark{At: i, End: i + 1, Code: style == noteCode})
		}
		last = style
		at++
	}
	return marks
}

func hasNewline(rs []rune) bool {
	for _, r := range rs {
		if r == '\n' {
			return true
		}
	}
	return false
}

// noteHTML renders a part of a note's text that starts at rune at of the whole
// text, with at most limit runes (0: all). A part with a secret loses its
// styles, because the places of the marks no longer fit.
func noteHTML(part string, at, limit int, marks []noteMark) string {
	clean := format.Redact(part)
	if clean != part {
		marks = nil
	}
	rs, more := []rune(clean), ""
	if limit > 0 && len(rs) > limit {
		rs, more = []rune(strings.TrimRight(string(rs[:limit-1]), " \n")), "…"
	}
	var b strings.Builder
	done := 0
	for _, m := range marks {
		from, to := max(m.At-at, done), min(m.End-at, len(rs))
		if from >= to {
			continue
		}
		tag := "b"
		if m.Code {
			tag = "code"
		}
		b.WriteString(format.Escape(string(rs[done:from])))
		b.WriteString("<" + tag + ">" + format.Escape(string(rs[from:to])) + "</" + tag + ">")
		done = to
	}
	b.WriteString(format.Escape(string(rs[done:])) + more)
	return b.String()
}
