package registry

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"rex-tg/internal/agents"
	"rex-tg/internal/format"
)

const (
	maxPeekMessages     = 10
	maxPeekHeaderBytes  = 2 << 20
	maxPeekScanBytes    = 2 << 20
	maxPeekLineBytes    = 1 << 20
	maxPeekMessageRunes = 2000
)

var errPeekUnavailable = errors.New("registry: conversation history unavailable")

// ConversationMessage is user-visible text from one verified agent transcript.
type ConversationMessage struct {
	Role string     `json:"role"`
	Text string     `json:"text"`
	At   *time.Time `json:"at,omitempty"`
}

// RecentMessages reads only the latest user prompts and assistant text for a
// known conversation. It probes at most one byte beyond 2 MiB while validating
// the header, then scans at most 2 MiB at the tail. It omits reasoning and
// tool events, and redacts secrets.
func (r *Registry) RecentMessages(ctx context.Context, conversationID int64) ([]ConversationMessage, error) {
	conv, err := r.st.Conversation(ctx, conversationID)
	if err != nil || !conv.Runtime.Valid() || conv.NativeID == "" || conv.Transcript == "" {
		return nil, errPeekUnavailable
	}
	a, ok := r.adapter(conv.Runtime)
	if !ok {
		return nil, errPeekUnavailable
	}
	pathInfo, err := os.Stat(conv.Transcript)
	if err != nil || !pathInfo.Mode().IsRegular() {
		return nil, errPeekUnavailable
	}
	f, info, err := openPeekTranscript(conv.Transcript, pathInfo)
	if err != nil {
		return nil, errPeekUnavailable
	}
	defer f.Close()
	headerReader := &io.LimitedReader{R: f, N: maxPeekHeaderBytes + 1}
	header, err := a.ReadHeader(headerReader)
	if err != nil || headerReader.N <= 0 || header.SessionID != conv.NativeID {
		return nil, errPeekUnavailable
	}
	start := info.Size() - maxPeekScanBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, errPeekUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPeekScanBytes))
	if err != nil {
		return nil, errPeekUnavailable
	}
	if start > 0 {
		newline := bytes.IndexByte(data, '\n')
		if newline < 0 {
			return []ConversationMessage{}, nil
		}
		data = data[newline+1:]
	}

	var recent []ConversationMessage
	for len(data) > 0 {
		line := data
		if newline := bytes.IndexByte(data, '\n'); newline >= 0 {
			line, data = data[:newline], data[newline+1:]
		} else {
			data = nil
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 || len(line) > maxPeekLineBytes || !utf8.Valid(line) || line[0] != '{' {
			continue
		}
		events, err := a.ParseLine(line, agents.LineContext{SessionID: conv.NativeID, CWD: conv.CWD})
		if err != nil {
			continue
		}
		for _, event := range events {
			role := ""
			switch event.Kind {
			case agents.UserPrompt:
				if event.Auto {
					continue
				}
				role = "user"
			case agents.AssistantText:
				role = "assistant"
			default:
				continue
			}
			text := strings.TrimSpace(format.Redact(event.Text))
			if text == "" {
				continue
			}
			text = truncatePeekText(text)
			var at *time.Time
			if !event.At.IsZero() {
				timestamp := event.At
				at = &timestamp
			}
			recent = append(recent, ConversationMessage{Role: role, Text: text, At: at})
			if len(recent) > maxPeekMessages {
				recent = recent[1:]
			}
		}
	}
	return recent, nil
}

// openPeekTranscript opens with O_NONBLOCK so a path swapped for a FIFO
// after the preceding Stat cannot leave the peek worker blocked in Open.
func openPeekTranscript(path string, pathInfo os.FileInfo) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, errPeekUnavailable
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(pathInfo, info) {
		_ = f.Close()
		return nil, nil, errPeekUnavailable
	}
	return f, info, nil
}

func truncatePeekText(s string) string {
	r := []rune(s)
	if len(r) <= maxPeekMessageRunes {
		return s
	}
	return string(r[:maxPeekMessageRunes-1]) + "…"
}
