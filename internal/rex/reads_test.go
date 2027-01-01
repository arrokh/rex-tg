package rex

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func TestSocketReads(t *testing.T) {
	endpoint, calls := fakeServer(t)
	go func() {
		for range calls {
		}
	}()
	c := New(filepath.Join(t.TempDir(), "no-rex"), WithSocketReads())
	c.reads.endpoint = endpoint
	ctx := context.Background()
	ask := func(args obj) (string, bool) {
		answer, ok := c.ask(ctx, "session:1", "block:1", "format", args)
		var out struct{ Content string }
		_ = json.Unmarshal(answer, &out)
		return out.Content, ok
	}
	current := func() *reader { c.reads.mu.Lock(); defer c.reads.mu.Unlock(); return c.reads.open["session:1"] }
	if got, ok := ask(obj{}); !ok || got != "the screen" {
		t.Fatalf("answer %q, %v", got, ok)
	}
	first := current()
	if _, ok := ask(obj{"data": "refuse"}); ok || current() != first {
		t.Error("a refusal must go to the command and keep the connection")
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, ok := c.ask(stopped, "session:1", "block:1", "format", obj{}); ok || first.l.ctx.Err() != nil {
		t.Error("a caller that stops must not end the connection of the others")
	}
	if _, ok := ask(obj{"data": "drop"}); ok {
		t.Error("a lost connection answered")
	}
	if _, ok := ask(obj{}); !ok || current() == first {
		t.Error("no new connection after a lost one")
	}
	if _, ok := c.ask(ctx, "1", "block:1", "format", obj{}); ok {
		t.Error("a session by its name must go to the command")
	}
	for end := time.Now().Add(5 * readIdle); current() != nil && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	if current() != nil {
		t.Error("an idle connection stays open")
	}

	// One session that is gone does not turn the others off.
	if _, ok := c.ask(ctx, "session:gone", "block:1", "format", obj{}); ok || !c.reads.off.IsZero() {
		t.Error("a session that is gone stops the reads of all")
	}
	if _, ok := ask(obj{}); !ok {
		t.Error("another session got no answer after it")
	}

	// Rex is not there: ask it with the command for a while, without a wait.
	c.reads.close("session:1", current())
	c.reads.endpoint = "unix:///nowhere"
	if _, ok := ask(obj{}); ok || time.Until(c.reads.off) <= 0 {
		t.Error("no pause after a failed connection")
	}
	if _, err := c.Process(ctx, "session:1", "block:1"); err == nil {
		t.Error("the command's error is lost")
	}
}
