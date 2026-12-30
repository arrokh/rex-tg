package inbound

import "strings"

// MaxQuoteRunes is the longest quote that WithReply types with a reply. A note
// of Claude Code goes whole: it is in no transcript, so the agent does not know
// its text.
const (
	MaxQuoteRunes     = 600
	maxNoteQuoteRunes = 4000
)

func quoteLimit(q string) int {
	if strings.HasPrefix(q, "Heads up · ") || strings.HasPrefix(q, "You should know · ") {
		return maxNoteQuoteRunes
	}
	return MaxQuoteRunes
}

// TakesQuote tells whether a message whose text is lead may carry a reply's
// quote. An agent command (/compact) would take the quote as its argument,
// and a shell command (!ls, in Claude Code and pi) would run the quote's
// lines as shell, with each "> …" a redirect.
func TakesQuote(lead string) bool {
	l := strings.TrimSpace(lead)
	return !strings.HasPrefix(l, "/") && !strings.HasPrefix(l, "!")
}

// WithReply adds the message that a Telegram reply answers to the text for
// the agent: a blank line, "In reply to:", and the quoted lines as a Markdown
// quote. The text comes first, so the start of the prompt stays what the user
// wrote (the echo check compares it). A quote longer than MaxQuoteRunes is
// cut with "…". An empty quote changes nothing.
func WithReply(text, quoted string) string {
	q := Normalize(quoted)
	if q == "" {
		return text
	}
	if r, limit := []rune(q), quoteLimit(q); len(r) > limit {
		q = strings.TrimRight(string(r[:limit-1]), " \n") + "…"
	}
	lines := strings.Split(q, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = ">"
		} else {
			lines[i] = "> " + l
		}
	}
	return text + replyMark + strings.Join(lines, "\n")
}

const replyMark = "\n\nIn reply to:\n"

// HasReply tells whether WithReply added a quote to text.
func HasReply(text string) bool { return strings.Contains(text, replyMark+">") }
