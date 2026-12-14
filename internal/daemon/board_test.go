package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/registry"
	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
	"rex-tg/internal/telegram/tgtest"
)

func TestBoardEditsOnlyForChangesOrExplicitRefresh(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	d.reg = registry.New(d.st, nil, registry.Options{})
	srv := tgtest.New(t)
	var logs bytes.Buffer
	tg := srv.Client(telegram.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	d.snd = sender.New(d.st, tg, sender.Options{Burst: 20})
	ctx, cancel := context.WithCancel(d.ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = d.snd.Run(ctx) }()
	defer func() { cancel(); <-done }()

	drain := func() {
		d.wg.Wait()
		for len(d.events) > 0 {
			d.handle(<-d.events)
		}
	}
	setState := func(state string) {
		t.Helper()
		if err := d.st.SetPaneState(d.ctx, f.pane.ID, state, "", now); err != nil {
			t.Fatal(err)
		}
		d.boardDirty()
	}
	check := func(edits int, want string) {
		t.Helper()
		drain()
		msgs := srv.Messages(f.th.ChatID)
		if len(msgs) != 1 || len(srv.Calls("editMessageText")) != edits || !strings.Contains(msgs[0].Text, want) {
			t.Fatalf("want one list with %q after %d edits, got %+v", want, edits, msgs)
		}
	}
	if err := d.st.SetThreadName(d.ctx, f.th.ID, f.conv.Title); err != nil {
		t.Fatal(err)
	}
	setState("idle")
	d.sendAgents(f.th.ChatID, 0, nil)
	check(0, "idle · now")
	now = now.Add(5 * time.Minute)
	d.tickBoard(now)
	check(0, "idle · now")
	d.boardDirty() // a scan with no visible changes
	now = now.Add(d.timing.BoardEdit)
	d.tickBoard(now)
	check(0, "idle · now")
	d.refreshAgents(f.th.ChatID, d.board.msg, nil)
	check(1, "idle · 5m")
	now = now.Add(time.Minute)
	setState("working")
	d.tickBoard(now)
	check(2, "working · now")

	// On restart the stored board still has the same agents and buttons.
	d.board, d.boardLoaded = nil, false
	now = now.Add(time.Hour)
	d.tickBoard(now)
	check(2, "working · now")

	// The same agent, once detached, can keep its name but the Peek button
	// must no longer refer to its old thread.
	if err := d.st.SetThreadStatus(d.ctx, f.th.ID, store.ThreadClosed); err != nil {
		t.Fatal(err)
	}
	now = now.Add(d.timing.BoardRefresh)
	d.tickBoard(now)
	check(3, "working · 1h")
	tg.FlushRequestCounts()
	for _, want := range []string{`"agents_board.editMessageText":2`, `"agents_refresh.editMessageText":1`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("missing %s in request counts: %s", want, logs.String())
		}
	}

	// The legacy format has only the address. Reconcile it once, including
	// when Telegram says the list is already up to date.
	if err := d.st.Set(d.ctx, boardKey, fmt.Sprintf("%d:%d", d.board.chat, d.board.msg)); err != nil {
		t.Fatal(err)
	}
	d.board, d.boardLoaded = nil, false
	d.tickBoard(now)
	check(4, "working · 1h")
	d.board, d.boardLoaded = nil, false
	now = now.Add(time.Hour)
	d.tickBoard(now)
	check(4, "working · 1h")

	// A single permanent rejection used to cause 120 calls in six
	// minutes without another change, even with the age-free digest.
	srv.FailNext("editMessageText", 1, 400, "Bad Request: can't parse entities", 0)
	setState("idle")
	for range 120 {
		now = now.Add(d.timing.BoardEdit)
		d.boardDirty()
		d.tickBoard(now)
		drain()
	}
	check(5, "working · 1h")
	setState("working")
	now = now.Add(d.timing.BoardEdit)
	if err := d.st.SetThreadStatus(d.ctx, f.th.ID, store.ThreadLive); err != nil {
		t.Fatal(err)
	}
	d.tickBoard(now)
	check(6, "working · now")
}
