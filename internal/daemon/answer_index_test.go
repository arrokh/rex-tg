package daemon

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/pi"
	"rex-tg/internal/format"
	"rex-tg/internal/store"
)

// answersBackward reads a page with no remembered index.
func answersBackward(ctx context.Context, r *os.File, _ int64, a agents.Adapter, c store.Conversation, before int64, n int, posted func(key string) bool) ([]transcriptAnswer, bool, error) {
	var ac answerCache
	return ac.page(ctx, r, a, c, before, n, posted)
}

// plainAnswers is the reader without an index, as the tests' reference.
func plainAnswers(t *testing.T, path string, a agents.Adapter, c store.Conversation, before int64, n int, posted func(string) bool) ([]transcriptAnswer, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	end, slot := int64(len(data)), transcriptLineSlots
	ended, busy := false, false
	if before > 0 {
		at := before - transcriptIDBase
		off := at / transcriptLineSlots
		slot, ended, busy = int(at%transcriptLineSlots), true, true
		if slot > 0 {
			end = off + int64(strings.IndexByte(string(data[off:]), '\n')) + 1
		} else {
			end, slot = off, transcriptLineSlots
		}
	}
	var out []transcriptAnswer
	more := false
	err = linesBackward(context.Background(), strings.NewReader(string(data)), end, transcriptChunk, transcriptMaxLine, func(line []byte, off int64) bool {
		limit := slot
		slot = transcriptLineSlots
		evs := parseTranscriptLine(a, c, line, off)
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
		t.Fatal(err)
	}
	return out, more
}

// synthetic builds pi transcript lines.
type synthetic struct{ id int }

func (s *synthetic) msg(role, stop, content string) string {
	s.id++
	return fmt.Sprintf(`{"type":"message","id":"%08x","timestamp":"2026-01-02T03:04:05.000Z","message":{"role":%q,"content":[%s],"stopReason":%q}}`+"\n",
		s.id, role, content, stop)
}

func (s *synthetic) text(t string) string { return fmt.Sprintf(`{"type":"text","text":%q}`, t) }

const (
	synthHeader = `{"type":"session","version":3,"id":"s1","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/tmp"}` + "\n"
	synthTool   = `{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"ls"}}`
)

// lines is n random lines of a turn or between turns.
func (s *synthetic) lines(rng *rand.Rand, n int) string {
	var b strings.Builder
	for range n {
		t := fmt.Sprintf("text %d", s.id)
		switch rng.IntN(10) {
		case 0:
			b.WriteString(s.msg("user", "", s.text(t)))
		case 1:
			b.WriteString(s.msg("assistant", "stop", s.text(t)))
		case 2:
			b.WriteString(s.msg("assistant", "toolUse", s.text(t)))
		case 3:
			b.WriteString(s.msg("assistant", "toolUse", s.text(t)+","+synthTool))
		case 4:
			b.WriteString(s.msg("assistant", "toolUse", synthTool))
		case 5:
			b.WriteString(s.msg("assistant", "stop", s.text(" ")))
		case 6:
			b.WriteString("not json\n")
		case 7:
			b.WriteString(s.msg("assistant", "stop", s.text(t+" a")+","+s.text(t+" b")))
		default:
			b.WriteString(s.msg("toolResult", "", s.text("ok")))
		}
	}
	return b.String()
}

func appendFile(t testing.TB, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := io.WriteString(f, text); err != nil {
		t.Fatal(err)
	}
}

func cachedPage(t testing.TB, ac *answerCache, c store.Conversation, before int64, n int, posted func(string) bool) ([]transcriptAnswer, bool) {
	t.Helper()
	a := pi.New()
	f, _, err := openTranscript(a, c)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	items, more, err := ac.page(context.Background(), f, a, c, before, n, posted)
	if err != nil {
		t.Fatal(err)
	}
	return items, more
}

// samePages compares every page of the cache with the plain reader's.
func samePages(t *testing.T, ac *answerCache, c store.Conversation, n int, posted func(string) bool) {
	t.Helper()
	before := int64(0)
	for {
		got, gotMore := cachedPage(t, ac, c, before, n, posted)
		want, wantMore := plainAnswers(t, c.Transcript, pi.New(), c, before, n, posted)
		if !reflect.DeepEqual(got, want) || gotMore != wantMore {
			t.Fatalf("page of %d before %d:\n got %+v %v\nwant %+v %v", n, before, got, gotMore, want, wantMore)
		}
		if !wantMore {
			return
		}
		before = want[len(want)-1].id
	}
}

func synthConversation(path string) store.Conversation {
	return store.Conversation{Runtime: agents.Pi, NativeID: "s1", Transcript: path}
}

func TestAnswerIndexMatchesThePlainReaderAsTheFileGrows(t *testing.T) {
	for seed := range uint64(40) {
		rng := rand.New(rand.NewPCG(seed, 1))
		path := filepath.Join(t.TempDir(), "s1.jsonl")
		s := &synthetic{}
		appendFile(t, path, synthHeader)
		c := synthConversation(path)
		var ac answerCache
		posted := func(key string) bool { return len(key) > 0 && (key[len(key)-1]+key[len(key)-3])%5 == 0 }
		for step := range 12 {
			add := s.lines(rng, rng.IntN(8))
			// Sometimes the last line is written in two halves.
			half := ""
			if step%3 == 1 && len(add) > 20 {
				add, half = add[:len(add)-10], add[len(add)-10:]
			}
			appendFile(t, path, add)
			n := 1 + rng.IntN(4)
			if rng.IntN(2) == 0 {
				samePages(t, &ac, c, n, posted)
			} else { // only the newest page: the rest stays unread
				got, gotMore := cachedPage(t, &ac, c, 0, n, posted)
				want, wantMore := plainAnswers(t, path, pi.New(), c, 0, n, posted)
				if !reflect.DeepEqual(got, want) || gotMore != wantMore {
					t.Fatalf("seed %d step %d: got %+v %v, want %+v %v", seed, step, got, gotMore, want, wantMore)
				}
			}
			appendFile(t, path, half)
		}
		samePages(t, &ac, c, 3, posted)
	}
}

func TestAnswerIndexStartsAgainWhenTheFileChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	c := synthConversation(path)
	s := &synthetic{}
	turns := func(word string, n int) string {
		text := synthHeader
		for i := range n {
			text += s.msg("user", "", s.text("q")) + s.msg("assistant", "stop", s.text(fmt.Sprintf("%s %02d", word, i)))
		}
		return text
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	posted := func(string) bool { return false }
	var ac answerCache
	write(path, turns("first", 5))
	samePages(t, &ac, c, 2, posted)

	s.id = 0
	write(path, turns("again", 5)) // the same size, other bytes
	samePages(t, &ac, c, 2, posted)

	s.id = 0
	write(path, turns("short", 2)) // shortened
	samePages(t, &ac, c, 2, posted)

	s.id = 0
	write(path, turns("other", 9)) // written anew, and longer
	samePages(t, &ac, c, 2, posted)

	// A new file in its place, with the same size and time.
	old, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	s.id = 0
	write(path+".new", turns("inode", 9))
	if err := os.Chtimes(path+".new", old.ModTime(), old.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	samePages(t, &ac, c, 2, posted)

	// An older line changed in place under an unchanged end, which the
	// checks of the file cannot see: the answer's own line is checked.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	long := turns("tail", 0) + s.msg("user", "", s.text("q")) + s.msg("assistant", "stop", s.text("early")) +
		s.msg("assistant", "stop", s.text(strings.Repeat("x", 2*answerIndexCheck)))
	write(path, long)
	cachedPage(t, &ac, c, 0, 5, posted)
	write(path, strings.Replace(long, fmt.Sprintf(`"id":"%08x"`, s.id-1), `"id":"ffffffff"`, 1))
	appendFile(t, path, string(data[len(synthHeader):]))
	samePages(t, &ac, c, 3, posted)
}

func TestAnswerIndexSeesWhatWasPostedSince(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	s := &synthetic{}
	appendFile(t, path, synthHeader+s.msg("user", "", s.text("q"))+s.msg("assistant", "toolUse", s.text("looking")+","+synthTool))
	c := synthConversation(path)
	var ac answerCache
	if got, _ := cachedPage(t, &ac, c, 0, 5, func(string) bool { return false }); len(got) != 0 {
		t.Fatalf("progress text shows: %+v", got)
	}
	if got, _ := cachedPage(t, &ac, c, 0, 5, func(string) bool { return true }); len(got) != 1 {
		t.Fatalf("posted text is missing: %+v", got)
	}
}

func TestAnswerCacheIsBounded(t *testing.T) {
	var ac answerCache
	s := &synthetic{}
	dir := t.TempDir()
	for i := range answerIndexFiles + 3 {
		path := filepath.Join(dir, fmt.Sprintf("%d.jsonl", i))
		appendFile(t, path, synthHeader+s.msg("assistant", "stop", s.text("a")))
		cachedPage(t, &ac, synthConversation(path), 0, 1, func(string) bool { return false })
	}
	if len(ac.files) != answerIndexFiles {
		t.Fatalf("%d indexes", len(ac.files))
	}
	for _, f := range ac.files {
		f.entries = answerIndexEntries/2 + 1
	}
	ac.trim()
	if len(ac.files) != 1 {
		t.Fatalf("%d indexes over the entry bound", len(ac.files))
	}
	ac.files[0].entries = answerIndexEntries + 1
	ac.trim()
	if len(ac.files) != 0 {
		t.Fatal("an index over the bound is kept")
	}
}

func TestAnswerIndexWithConcurrentRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	rng := rand.New(rand.NewPCG(7, 7))
	s := &synthetic{}
	appendFile(t, path, synthHeader+s.lines(rng, 200))
	c := synthConversation(path)
	more := s.lines(rng, 200)
	var ac answerCache
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 20 {
				cachedPage(t, &ac, c, 0, 10, func(string) bool { return false })
			}
		})
	}
	for _, line := range strings.SplitAfter(more, "\n") {
		appendFile(t, path, line)
	}
	wg.Wait()
	samePages(t, &ac, c, 10, func(string) bool { return false })
}

// A 50 MB transcript with 1000 tool calls per answer.
func BenchmarkAnnotatePage(b *testing.B) {
	path := filepath.Join(b.TempDir(), "s1.jsonl")
	s := &synthetic{}
	var t strings.Builder
	t.WriteString(synthHeader)
	out := s.text(strings.Repeat("output ", 100))
	for t.Len() < 50<<20 {
		t.WriteString(s.msg("user", "", s.text("q")))
		for range 1000 {
			t.WriteString(s.msg("assistant", "toolUse", s.text("I look")+","+synthTool))
			t.WriteString(s.msg("toolResult", "", out))
		}
		t.WriteString(s.msg("assistant", "stop", s.text("done")))
	}
	appendFile(b, path, t.String())
	c := synthConversation(path)
	posted := func(string) bool { return false }
	for _, n := range []int{1, 10} {
		b.Run(fmt.Sprintf("cold%d", n), func(b *testing.B) {
			for b.Loop() {
				cachedPage(b, &answerCache{}, c, 0, n, posted)
			}
		})
		b.Run(fmt.Sprintf("warm%d", n), func(b *testing.B) {
			var ac answerCache
			cachedPage(b, &ac, c, 0, n, posted)
			for b.Loop() {
				cachedPage(b, &ac, c, 0, n, posted)
			}
		})
	}
}
