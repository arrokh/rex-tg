package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/pi"
	"rex-tg/internal/store"
)

func TestLinesBackwardMatchesTheFile(t *testing.T) {
	text := "first\n\nthird line\r\n" + strings.Repeat("x", 40) + "\nlast\npartial"
	for chunk := 1; chunk <= len(text)+1; chunk++ {
		var got []string
		err := linesBackward(context.Background(), strings.NewReader(text), int64(len(text)), chunk, 20, func(line []byte, off int64) bool {
			if !strings.HasPrefix(text[off:], string(line)) {
				t.Errorf("chunk %d: line %q is not at offset %d", chunk, line, off)
			}
			got = append(got, string(line))
			return true
		})
		if want := []string{"last", "third line", "", "first"}; err != nil || !slices.Equal(got, want) {
			t.Fatalf("chunk %d: %q, %v; want %q", chunk, got, err, want)
		}
	}
}

func TestAnswersBackwardPagesThroughTheTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	id := 0
	msg := func(role, stop string, blocks ...string) string {
		id++
		return fmt.Sprintf(`{"type":"message","id":"%08x","timestamp":"2026-01-02T03:04:05.000Z","message":{"role":%q,"content":[%s],"stopReason":%q}}`,
			id, role, strings.Join(blocks, ","), stop)
	}
	text := func(s string) string { return fmt.Sprintf(`{"type":"text","text":%q}`, s) }
	tool := `{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"ls"}}`
	lines := []string{
		`{"type":"session","version":3,"id":"s1","timestamp":"2026-01-02T03:04:05.000Z","cwd":"/tmp"}`,
		msg("user", "", text("one")),
		msg("assistant", "stop", text("answer 1")),
		msg("user", "", text("two")),
		msg("assistant", "toolUse", text("I look first"), tool),
		msg("assistant", "stop", text("answer 2a"), text("answer 2b")),
		msg("user", "", text("three")),
		msg("assistant", "toolUse", text("steered reply"), tool),
		msg("assistant", "toolUse", text("stopped here")), // the user interrupted: no final text
		msg("user", "", text("four")),
		msg("assistant", "toolUse", text("still working")),
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := pi.New()
	c := store.Conversation{Runtime: agents.Pi, NativeID: "s1", Transcript: path}
	f, fi, err := openTranscript(a, c)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	steered := agents.Key(agents.Pi, "s1", fmt.Sprintf("%08x", 7))
	var got []string
	before := int64(0)
	for {
		items, more, err := answersBackward(context.Background(), f, fi.Size(), a, c, before, 1, func(key string) bool { return strings.HasPrefix(key, steered) })
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if before != 0 && it.id >= before {
				t.Fatalf("id %d is not older than %d", it.id, before)
			}
			before = it.id
			got = append(got, it.text)
			if one, err := answerAt(f, fi.Size(), a, c, it.id); err != nil || one.text != it.text || one.key != it.key {
				t.Fatalf("answer %d read again = %+v, %v", it.id, one, err)
			}
		}
		if !more {
			break
		}
	}
	t.Logf("answers: %q", got)
	joined := strings.Join(got, "|")
	if want := "stopped here|steered reply|"; !strings.HasPrefix(joined, want) || !strings.HasSuffix(joined, "|answer 1") || !strings.Contains(joined, "answer 2b") {
		t.Fatalf("answers = %q", got)
	}
	if strings.Contains(joined, "I look first") || strings.Contains(joined, "still working") {
		t.Fatalf("progress text shows as an answer: %q", got)
	}

	if _, _, err := answersBackward(context.Background(), f, fi.Size(), a, c, transcriptIDBase+3*transcriptLineSlots, 1, func(string) bool { return false }); err == nil {
		t.Error("a cursor inside a line was accepted")
	}
	c.NativeID = "other"
	if _, _, err := openTranscript(a, c); err == nil {
		t.Error("another session's transcript was opened")
	}
}

func TestUnsentBookmarkID(t *testing.T) {
	a, b := unsentBookmarkID("pi:s1:a"), unsentBookmarkID("pi:s1:b")
	if a >= 0 || b >= 0 || a == b || a != unsentBookmarkID("pi:s1:a") {
		t.Fatalf("ids = %d, %d", a, b)
	}
}
