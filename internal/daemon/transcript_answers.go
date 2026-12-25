package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/format"
	"rex-tg/internal/store"
)

// The Annotate page reads a session's answers from the agent's own transcript,
// so an answer shows whether or not it went to Telegram. The file is read from
// its end, one page at a time.
//
// An answer's id is its place in the file: transcriptIDBase + the offset of
// its line * transcriptLineSlots + its position among the line's events. It
// grows with the file, is the cursor of the next page, and fits a JavaScript
// number. Outbox ids are far below the base; they name the answers of a
// session whose transcript is gone.
const (
	transcriptIDBase    = int64(1) << 50
	transcriptLineSlots = 64
	transcriptChunk     = 256 << 10
	transcriptMaxLine   = 8 << 20
	transcriptMaxHeader = 2 << 20
)

// errNoTranscript means that the session's transcript cannot be read.
var errNoTranscript = errors.New("the session's transcript is not available")

// transcriptAnswer is one answer of a transcript, redacted.
type transcriptAnswer struct {
	id   int64
	key  string // its event key
	at   time.Time
	text string
}

// openTranscript opens the transcript of a conversation after it checked that
// the file belongs to that session. O_NONBLOCK keeps a path that became a FIFO
// from blocking the open.
func openTranscript(a agents.Adapter, c store.Conversation) (*os.File, os.FileInfo, error) {
	if a == nil || c.NativeID == "" || c.Transcript == "" {
		return nil, nil, errNoTranscript
	}
	f, err := os.OpenFile(c.Transcript, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, errNoTranscript
	}
	fi, err := f.Stat()
	if err == nil && fi.Mode().IsRegular() {
		var h agents.Header
		h, err = a.ReadHeader(io.LimitReader(f, transcriptMaxHeader))
		if err == nil && h.SessionID == c.NativeID {
			return f, fi, nil
		}
	}
	_ = f.Close()
	return nil, nil, errNoTranscript
}

// linesBackward calls fn for the complete lines of r that end at or before
// end, last line first, with their offsets, until fn returns false. A partial
// last line and lines over maxLine are left out.
func linesBackward(ctx context.Context, r io.ReaderAt, end int64, chunk, maxLine int, fn func(line []byte, off int64) bool) error {
	var tail []byte   // the start of the line that the chunks read so far end in
	complete := false // that line ends with a newline
	skipping := false // that line is over maxLine
	for end > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(int64(chunk), end)
		start := end - n
		buf := make([]byte, n, n+int64(len(tail)))
		if _, err := r.ReadAt(buf, start); err != nil {
			return fmt.Errorf("read transcript: %w", err)
		}
		buf = append(buf, tail...)
		for {
			i := bytes.LastIndexByte(buf[:min(int64(len(buf)), n)], '\n')
			if i < 0 {
				break
			}
			if complete && !skipping && len(buf)-i-1 <= maxLine && !fn(bytes.TrimSuffix(buf[i+1:], []byte("\r")), start+int64(i)+1) {
				return nil
			}
			complete, skipping = true, false
			buf, n = buf[:i], int64(i)
		}
		if skipping || len(buf) > maxLine {
			tail, skipping = nil, true
		} else {
			tail = buf
		}
		end = start
	}
	if complete && !skipping && len(tail) <= maxLine {
		fn(bytes.TrimSuffix(tail, []byte("\r")), 0)
	}
	return nil
}

// answersBackward returns up to n answers of a transcript older than the
// answer before (0: the newest), newest first, and whether older ones exist.
//
// A final or error text is an answer. Commentary is one when it is the last
// thing that a turn without a final text did (the turn tracker posts it as
// the answer too), or when posted says that it went to the topic as an answer.
func answersBackward(ctx context.Context, r io.ReaderAt, size int64, a agents.Adapter, c store.Conversation, before int64, n int, posted func(key string) bool) ([]transcriptAnswer, bool, error) {
	end, slot := size, transcriptLineSlots
	// What the part of the turn after the current line has. A page that starts
	// at an older answer starts inside a turn that has its answer already.
	ended, busy := false, false
	if before > 0 {
		at := before - transcriptIDBase
		off := at / transcriptLineSlots
		if at < 0 || off >= size {
			return nil, false, errNoTranscript
		}
		slot, ended, busy = int(at%transcriptLineSlots), true, true
		if off > 0 {
			var b [1]byte
			if _, err := r.ReadAt(b[:], off-1); err != nil || b[0] != '\n' {
				return nil, false, errNoTranscript // the file was written anew
			}
		}
		// Read the line of the answer again: it can hold older answers.
		if slot > 0 {
			next, err := lineEnd(r, off, size)
			if err != nil {
				return nil, false, err
			}
			end = next
		} else {
			end, slot = off, transcriptLineSlots
		}
	}
	var out []transcriptAnswer
	more := false
	err := linesBackward(ctx, r, end, transcriptChunk, transcriptMaxLine, func(line []byte, off int64) bool {
		limit := slot
		slot = transcriptLineSlots
		evs, err := a.ParseLine(line, agents.LineContext{SessionID: c.NativeID, Offset: off, CWD: c.CWD})
		if err != nil {
			return true
		}
		for i := min(len(evs), limit) - 1; i >= 0; i-- {
			e := evs[i]
			answer := false
			switch e.Kind {
			case agents.UserPrompt:
				ended, busy = true, false
			case agents.TurnEnd:
				ended = true
			case agents.ToolCall:
				busy = true
			case agents.AssistantText:
				answer = e.Phase == agents.Final || e.Phase == agents.Error || (ended && !busy) || posted(e.Key)
				busy = true
			}
			if !answer {
				continue
			}
			text := strings.TrimSpace(format.Redact(e.Text))
			if text == "" {
				continue
			}
			if len(out) == n {
				more = true
				return false
			}
			out = append(out, transcriptAnswer{id: transcriptIDBase + off*transcriptLineSlots + int64(i), key: e.Key, at: e.At, text: text})
		}
		return true
	})
	if err != nil {
		return nil, false, err
	}
	return out, more, nil
}

// lineEnd is the offset after the newline of the line at off.
func lineEnd(r io.ReaderAt, off, size int64) (int64, error) {
	buf := make([]byte, 64<<10)
	for off < size {
		n, err := r.ReadAt(buf[:min(int64(len(buf)), size-off)], off)
		if i := bytes.IndexByte(buf[:n], '\n'); i >= 0 {
			return off + int64(i) + 1, nil
		}
		off += int64(n)
		if err != nil && err != io.EOF || n == 0 {
			return 0, errNoTranscript
		}
	}
	return 0, errNoTranscript
}

// transcriptAnswers reads one page of a conversation's answers.
func (d *daemon) transcriptAnswers(ctx context.Context, c store.Conversation, before int64, n int) ([]transcriptAnswer, bool, error) {
	a := d.adapters[c.Runtime]
	f, fi, err := openTranscript(a, c)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	items, more, err := answersBackward(ctx, f, fi.Size(), a, c, before, n, func(key string) bool {
		row, ok, err := d.answerRow(ctx, c.ThreadID, key)
		return err == nil && ok && row.Kind != "block"
	})
	for i := range items {
		if items[i].at.IsZero() {
			items[i].at = fi.ModTime()
		}
	}
	return items, more, err
}

// transcriptAnswer reads the one answer with an id that a page listed.
func (d *daemon) transcriptAnswer(c store.Conversation, id int64) (transcriptAnswer, error) {
	a := d.adapters[c.Runtime]
	f, fi, err := openTranscript(a, c)
	if err != nil {
		return transcriptAnswer{}, err
	}
	defer f.Close()
	got, err := answerAt(f, fi.Size(), a, c, id)
	if err == nil && got.at.IsZero() {
		got.at = fi.ModTime()
	}
	return got, err
}

func answerAt(r io.ReaderAt, size int64, a agents.Adapter, c store.Conversation, id int64) (transcriptAnswer, error) {
	at := id - transcriptIDBase
	off, slot := at/transcriptLineSlots, int(at%transcriptLineSlots)
	if at < 0 || off >= size {
		return transcriptAnswer{}, errNoTranscript
	}
	end, err := lineEnd(r, off, size)
	if err != nil || end-off > transcriptMaxLine {
		return transcriptAnswer{}, errNoTranscript
	}
	line := make([]byte, end-off-1)
	if _, err := r.ReadAt(line, off); err != nil {
		return transcriptAnswer{}, errNoTranscript
	}
	evs, err := a.ParseLine(bytes.TrimSuffix(line, []byte("\r")), agents.LineContext{SessionID: c.NativeID, Offset: off, CWD: c.CWD})
	if err != nil || slot >= len(evs) || evs[slot].Kind != agents.AssistantText {
		return transcriptAnswer{}, errNoTranscript
	}
	e := evs[slot]
	text := strings.TrimSpace(format.Redact(e.Text))
	if text == "" {
		return transcriptAnswer{}, errNoTranscript
	}
	return transcriptAnswer{id: id, key: e.Key, at: e.At, text: text}, nil
}

// answerRow finds the outbox row of a transcript answer: posted as it came,
// from "📄 Last answer" or /last, or as backfill. ok is false when the answer
// never went to the topic.
func (d *daemon) answerRow(ctx context.Context, thread int64, key string) (store.OutboxRow, bool, error) {
	if key == "" {
		return store.OutboxRow{}, false, nil
	}
	for _, k := range []string{key, "held:" + key, "backfill:" + key} {
		id, ok, err := d.st.OutboxIDByKey(ctx, thread, k)
		if err != nil {
			return store.OutboxRow{}, false, err
		}
		if !ok {
			continue
		}
		row, err := d.st.OutboxRow(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		return row, err == nil, err
	}
	return store.OutboxRow{}, false, nil
}

// unsentBookmarkID stands in for the Telegram message number in the bookmark
// of an answer that has no message. It comes from the answer's event key, so
// saving twice finds the same bookmark. It is negative; Telegram's numbers
// are positive.
func unsentBookmarkID(key string) int64 {
	sum := sha256.Sum256([]byte(key))
	return -int64(binary.BigEndian.Uint64(sum[:8])>>2) - 1
}
