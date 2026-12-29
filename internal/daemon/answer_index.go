package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"

	"rex-tg/internal/agents"
	"rex-tg/internal/format"
	"rex-tg/internal/store"
)

// The answer index remembers where the answers of a transcript are, so that
// a page does not parse the file again. It holds offsets and event keys, no
// text. It knows the lines in [lo, hi): it reads older lines when a page
// needs them, and newer lines when the file grew. Each request checks that
// the file is still the one it read; on any doubt it starts again.
const (
	answerIndexFiles   = 8      // transcripts kept
	answerIndexEntries = 50_000 // texts kept, over all transcripts
	answerIndexCheck   = 4 << 10
)

// answerEntry is one text of the assistant in a transcript. Positions are
// line offset * transcriptLineSlots + the event's place in the line.
type answerEntry struct {
	pos    int64
	key    string // its event key
	always bool   // a final or error text
	// Commentary only: the position of the next prompt, when no tool call or
	// text came between; -1 for none.
	sealed int64
	// Commentary that is the last thing done, with no prompt after it: a turn
	// ended after it.
	ended bool
}

type answerIndex struct {
	mu sync.Mutex

	file os.FileInfo // the file as last seen; nil: nothing is indexed
	sum  [32]byte    // of the bytes that end at hi
	lo   int64       // the start of the oldest line read
	hi   int64       // the end of the newest complete line read

	newer []*answerEntry // read forwards, oldest first
	older []*answerEntry // read backwards, newest first
	tail  *answerEntry   // the commentary that no prompt, tool call, or text followed

	// What [lo, hi) holds, for the texts before lo.
	prompt      int64 // the position of its first prompt; -1 for none
	busy, ended bool  // a tool call or text, or a turn end, before that prompt
}

func (ix *answerIndex) reset() {
	ix.file, ix.newer, ix.older, ix.tail = nil, nil, nil, nil
	ix.lo, ix.hi, ix.prompt, ix.busy, ix.ended = 0, 0, -1, false, false
}

func (ix *answerIndex) len() int { return len(ix.newer) + len(ix.older) }

// prepend takes one event of a line that is older than all read before.
func (ix *answerIndex) prepend(e agents.Event, pos int64) *answerEntry {
	switch e.Kind {
	case agents.UserPrompt:
		ix.prompt, ix.busy, ix.ended = pos, false, false
	case agents.TurnEnd:
		ix.ended = true
	case agents.ToolCall:
		ix.busy = true
	case agents.AssistantText:
		x := newAnswerEntry(e, pos)
		if !x.always && !ix.busy {
			if ix.prompt >= 0 {
				x.sealed = ix.prompt
			} else {
				ix.tail, x.ended = x, ix.ended
			}
		}
		ix.busy = true
		ix.older = append(ix.older, x)
		return x
	}
	return nil
}

// append takes one event of a line that is newer than all read before.
func (ix *answerIndex) append(e agents.Event, pos int64) {
	open := ix.prompt < 0
	switch e.Kind {
	case agents.UserPrompt:
		if ix.tail != nil {
			ix.tail.sealed = pos
		}
		ix.tail = nil
		if open {
			ix.prompt = pos
		}
	case agents.TurnEnd:
		if ix.tail != nil {
			ix.tail.ended = true
		}
		ix.ended = ix.ended || open
	case agents.ToolCall:
		ix.tail = nil
		ix.busy = ix.busy || open
	case agents.AssistantText:
		ix.tail = nil
		ix.busy = ix.busy || open
		x := newAnswerEntry(e, pos)
		if !x.always {
			ix.tail = x
		}
		ix.newer = append(ix.newer, x)
	}
}

func newAnswerEntry(e agents.Event, pos int64) *answerEntry {
	return &answerEntry{pos: pos, key: e.Key, always: e.Phase == agents.Final || e.Phase == agents.Error, sealed: -1}
}

// parseTranscriptLine returns the events of a line that have a position, or
// nil for a line that the adapter cannot read.
func parseTranscriptLine(a agents.Adapter, c store.Conversation, line []byte, off int64) []agents.Event {
	evs, err := a.ParseLine(line, agents.LineContext{SessionID: c.NativeID, Offset: off, CWD: c.CWD})
	if err != nil {
		return nil
	}
	return evs[:min(len(evs), transcriptLineSlots)]
}

// sumBefore is the hash of the bytes that end at end.
func sumBefore(r io.ReaderAt, end int64) ([32]byte, error) {
	buf := make([]byte, min(end, answerIndexCheck))
	if _, err := r.ReadAt(buf, end-int64(len(buf))); err != nil && len(buf) > 0 {
		return [32]byte{}, fmt.Errorf("read transcript: %w", err)
	}
	return sha256.Sum256(buf), nil
}

// lastLineEnd is the offset after the last newline before size, or 0.
func lastLineEnd(ctx context.Context, r io.ReaderAt, size int64) (int64, error) {
	buf := make([]byte, 64<<10)
	for end := size; end > 0; {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		n := min(int64(len(buf)), end)
		if _, err := r.ReadAt(buf[:n], end-n); err != nil {
			return 0, fmt.Errorf("read transcript: %w", err)
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return end - n + int64(i) + 1, nil
		}
		end -= n
	}
	return 0, nil
}

// linesForward calls fn for the complete lines of r between off, the start
// of a line, and end, with their offsets and the offset after each. Lines
// over maxLine are left out.
func linesForward(ctx context.Context, r io.ReaderAt, off, end int64, chunk, maxLine int, fn func(line []byte, off, next int64)) error {
	if off >= end {
		return nil
	}
	buf := make([]byte, min(int64(chunk), end-off))
	var line []byte // the start of the line that the chunks read so far end in
	skipping := false
	start := off
	for off < end {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(int64(len(buf)), end-off)
		if _, err := r.ReadAt(buf[:n], off); err != nil {
			return fmt.Errorf("read transcript: %w", err)
		}
		rest := buf[:n]
		for {
			i := bytes.IndexByte(rest, '\n')
			if i < 0 {
				break
			}
			next := off + n - int64(len(rest)) + int64(i) + 1
			if !skipping && len(line)+i <= maxLine {
				line = append(line, rest[:i]...)
				fn(bytes.TrimSuffix(line, []byte("\r")), start, next)
			}
			line, skipping, start, rest = line[:0], false, next, rest[i+1:]
		}
		if skipping || len(line)+len(rest) > maxLine {
			line, skipping = line[:0], true
		} else {
			line = append(line, rest...)
		}
		off += n
	}
	return nil
}

// refresh brings the index up to the file's end. It drops what it holds when
// the file may not be the one that it read.
func (ix *answerIndex) refresh(ctx context.Context, r io.ReaderAt, fi os.FileInfo, a agents.Adapter, c store.Conversation) error {
	size := fi.Size()
	if ix.file != nil {
		same := os.SameFile(ix.file, fi) && size >= ix.file.Size() &&
			(size > ix.file.Size() || fi.ModTime().Equal(ix.file.ModTime()))
		if same {
			sum, err := sumBefore(r, ix.hi)
			same = err == nil && sum == ix.sum
		}
		if !same {
			ix.reset()
		}
	}
	if ix.file == nil {
		ix.reset()
		end, err := lastLineEnd(ctx, r, size)
		if err != nil {
			return err
		}
		ix.lo, ix.hi = end, end
	} else {
		err := linesForward(ctx, r, ix.hi, size, transcriptChunk, transcriptMaxLine, func(line []byte, off, next int64) {
			for i, e := range parseTranscriptLine(a, c, line, off) {
				ix.append(e, off*transcriptLineSlots+int64(i))
			}
			ix.hi = next
		})
		if err != nil {
			ix.reset() // the hash is of the old end
			return err
		}
	}
	sum, err := sumBefore(r, ix.hi)
	if err != nil {
		ix.reset()
		return err
	}
	ix.file, ix.sum = fi, sum
	return nil
}

// errStaleIndex means that a remembered answer is not where it was.
var errStaleIndex = fmt.Errorf("the transcript changed: %w", errNoTranscript)

// page returns up to n answers older than the answer before (0: the newest),
// newest first, and whether older ones exist. The caller holds ix.mu.
//
// A final or error text is an answer. Commentary is one when it is the last
// thing that a turn without a final text did (the turn tracker posts it as
// the answer too), or when posted says that it went to the topic as an answer.
func (ix *answerIndex) page(ctx context.Context, r io.ReaderAt, fi os.FileInfo, a agents.Adapter, c store.Conversation, before int64, n int, posted func(key string) bool) ([]transcriptAnswer, bool, error) {
	cursor, size := int64(math.MaxInt64), fi.Size()
	if before > 0 {
		cursor = before - transcriptIDBase
		off, slot := cursor/transcriptLineSlots, cursor%transcriptLineSlots
		if cursor < 0 || off >= size {
			return nil, false, errNoTranscript
		}
		if off > 0 {
			var b [1]byte
			if _, err := r.ReadAt(b[:], off-1); err != nil || b[0] != '\n' {
				return nil, false, errNoTranscript // the file was written anew
			}
		}
		if slot > 0 {
			if _, err := lineEnd(r, off, size); err != nil {
				return nil, false, err
			}
		}
	}
	if err := ix.refresh(ctx, r, fi, a, c); err != nil {
		return nil, false, err
	}

	var out []transcriptAnswer
	more := false
	var line []agents.Event // of the line at lineOff
	lineOff := int64(-1)
	// take adds x to the page if it is an answer. ev is its event, or nil
	// when its line has to be read.
	take := func(x *answerEntry, ev *agents.Event) error {
		if more || x.pos >= cursor {
			return nil
		}
		isAnswer := x.always || (x.sealed >= 0 && x.sealed < cursor) ||
			(before <= 0 && x == ix.tail && x.ended) || posted(x.key)
		if !isAnswer {
			return nil
		}
		if ev == nil {
			off, slot := x.pos/transcriptLineSlots, int(x.pos%transcriptLineSlots)
			if off != lineOff {
				end, err := lineEnd(r, off, size)
				if err != nil || end-off-1 > transcriptMaxLine {
					return errStaleIndex
				}
				raw := make([]byte, end-off-1)
				if _, err := r.ReadAt(raw, off); err != nil {
					return errStaleIndex
				}
				line, lineOff = parseTranscriptLine(a, c, bytes.TrimSuffix(raw, []byte("\r")), off), off
			}
			if slot >= len(line) || line[slot].Kind != agents.AssistantText || line[slot].Key != x.key {
				return errStaleIndex
			}
			ev = &line[slot]
		}
		text := strings.TrimSpace(format.Redact(ev.Text))
		switch {
		case text == "":
		case len(out) == n:
			more = true
		default:
			out = append(out, transcriptAnswer{id: transcriptIDBase + x.pos, key: ev.Key, at: ev.At, text: text})
		}
		return nil
	}

	for _, list := range []struct {
		entries []*answerEntry
		reverse bool
	}{{ix.newer, true}, {ix.older, false}} {
		for i := range list.entries {
			if more {
				break
			}
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			x := list.entries[i]
			if list.reverse {
				x = list.entries[len(list.entries)-1-i]
			}
			if err := take(x, nil); err != nil {
				return nil, false, err
			}
		}
	}
	if !more && ix.lo > 0 {
		var takeErr error
		err := linesBackward(ctx, r, ix.lo, transcriptChunk, transcriptMaxLine, func(raw []byte, off int64) bool {
			evs := parseTranscriptLine(a, c, raw, off)
			// The whole line goes into the index, also past a full page.
			for i := len(evs) - 1; i >= 0; i-- {
				if x := ix.prepend(evs[i], off*transcriptLineSlots+int64(i)); x != nil && takeErr == nil {
					takeErr = take(x, &evs[i])
				}
			}
			ix.lo = off
			return !more && takeErr == nil
		})
		if err == nil {
			err = takeErr
		}
		if err != nil {
			return nil, false, err
		}
		if !more {
			ix.lo = 0 // only lines that are left out remain
		}
	}
	return out, more, ctx.Err()
}

// answerFile is what an index depends on besides the file's content.
type answerFile struct {
	path, session, cwd string
	runtime            agents.Runtime
}

// answerCache keeps the indexes of the transcripts read last. The zero value
// is ready to use.
type answerCache struct {
	mu    sync.Mutex
	files []*answerSlot // the one used last is at the end
}

type answerSlot struct {
	of      answerFile
	ix      answerIndex
	entries int // ix.len() after its last use; guarded by answerCache.mu
}

func (ac *answerCache) slot(of answerFile) *answerSlot {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	for i, s := range ac.files {
		if s.of == of {
			ac.files = append(append(ac.files[:i], ac.files[i+1:]...), s)
			return s
		}
	}
	s := &answerSlot{of: of}
	ac.files = append(ac.files, s)
	ac.trim()
	return s
}

// trim drops the indexes used longest ago until the bounds hold. The caller
// holds ac.mu.
func (ac *answerCache) trim() {
	total := 0
	for _, s := range ac.files {
		total += s.entries
	}
	for len(ac.files) > 0 && (len(ac.files) > answerIndexFiles || total > answerIndexEntries) {
		total -= ac.files[0].entries
		ac.files[0] = nil
		ac.files = ac.files[1:]
	}
}

// page is answerIndex.page for the open file f, with a remembered index.
func (ac *answerCache) page(ctx context.Context, f *os.File, a agents.Adapter, c store.Conversation, before int64, n int, posted func(key string) bool) ([]transcriptAnswer, bool, error) {
	s := ac.slot(answerFile{path: c.Transcript, session: c.NativeID, cwd: c.CWD, runtime: c.Runtime})
	s.ix.mu.Lock()
	defer s.ix.mu.Unlock()
	var out []transcriptAnswer
	var more bool
	var err error
	for range 2 {
		var fi os.FileInfo
		// Under the lock: the index must not be ahead of this size.
		if fi, err = f.Stat(); err != nil {
			err = errNoTranscript
			break
		}
		out, more, err = s.ix.page(ctx, f, fi, a, c, before, n, posted)
		if err != errStaleIndex {
			break
		}
		s.ix.reset()
	}
	ac.mu.Lock()
	s.entries = s.ix.len()
	ac.trim()
	ac.mu.Unlock()
	return out, more, err
}
