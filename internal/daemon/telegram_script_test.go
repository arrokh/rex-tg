package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTelegramScript(t *testing.T) {
	const script = "window.Telegram = {};"
	var asked atomic.Int32
	var answer atomic.Value
	answer.Store("<html>window.Telegram is blocked here</html>")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		_, _ = w.Write([]byte(answer.Load().(string)))
	}))
	defer srv.Close()
	d := storeDaemon(t)
	d.ctx, d.now = t.Context(), time.Now
	d.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	run := func(ready func() bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); d.keepTelegramScript(ctx, srv.URL, nil) }()
		for end := time.Now().Add(5 * time.Second); !ready() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		}
		cancel()
		<-done
	}
	run(func() bool { return asked.Load() == 1 })
	if d.telegramScript() != nil {
		t.Fatal("a page of a provider counts as the script")
	}
	answer.Store(script)
	run(func() bool { return d.telegramScript() != nil })
	if got := string(d.telegramScript()); got != script || asked.Load() != 2 {
		t.Fatalf("script %q after %d requests", got, asked.Load())
	}
	// The next start has it at once and asks nobody. A day later it asks again,
	// and keeps the old one when that fails.
	d.telegramJS.Store([]byte(nil))
	run(func() bool { return d.telegramScript() != nil })
	if string(d.telegramScript()) != script || asked.Load() != 2 {
		t.Fatalf("after a restart: %q after %d requests", d.telegramScript(), asked.Load())
	}
	now := d.now
	d.now = func() time.Time { return now().Add(25 * time.Hour) }
	answer.Store(strings.Repeat("window.Telegram ", maxTelegramScript/8))
	run(func() bool { return asked.Load() == 3 })
	if string(d.telegramScript()) != script {
		t.Error("a bad answer replaced the script")
	}
}
