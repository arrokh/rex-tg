package turn

import (
	"strings"
	"unicode/utf8"
)

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func escape(s string) string { return htmlEscaper.Replace(s) }

// truncate cuts s to at most max runes, ending with "…" when cut.
func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimRight(string(r[:max-1]), " ") + "…"
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// italic wraps each non-empty line in underscores.
func italic(s string) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, "_"+l+"_")
		}
	}
	return strings.Join(lines, "\n")
}

func toolText(redact func(string) string, name, label string) string {
	s := redact(name)
	if l := oneLine(redact(label)); l != "" {
		s += " · " + l
	}
	return s
}

func (t *Tracker) progressHTML() string { return "⏳ Working…" }

func (t *Tracker) summaryHTML() string {
	switch {
	case t.endKind == "error":
		return "❌ Error"
	case t.endKind == string(StateStopped):
		return "🔴 Stopped"
	case t.endKind == string(StateIdle) && !t.answered && !t.commentarySeen:
		return "⏹ Interrupted"
	default:
		return "✅ Done"
	}
}

// The notice of the Mac hold (Settings.MacNotice).
const maxMacPrompt = 300 // runes of the Mac prompt that the notice shows

// macNoticeHTML says that the session is in use on the Mac, the latest prompt
// typed there, and how to go on in Telegram. It stays unchanged across agent
// Working/Done changes.
func macNoticeHTML(prompt string) string {
	var b strings.Builder
	b.WriteString("💻 <b>In use on the Mac</b>")
	if prompt != "" {
		b.WriteString("\n<blockquote>" + escape(prompt) + "</blockquote>")
	}
	b.WriteString("\nReplies stay on the Mac. Write here to go on in Telegram.")
	return b.String()
}
