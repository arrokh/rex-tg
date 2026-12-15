package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
	"rex-tg/internal/telegram/tgtest"
)

func TestAutoEditBackoffAndReplacement(t *testing.T) {
	now := time.Unix(100, 0)
	var r autoEdit
	for i := 0; i < maxAutoEdits; i++ {
		if !r.ready("old", now) {
			t.Fatalf("early stop at %d", i)
		}
		r.failed("old", &telegram.APIError{Code: 429, RetryAfter: 9 * time.Second}, now)
		delay := max(9*time.Second, 5*time.Second<<i)
		if r.ready("new", now.Add(delay-1)) || r.ready("old", now.Add(delay-1)) {
			t.Fatal("early retry")
		}
		now = now.Add(delay)
	}
	if r.ready("old", now.Add(time.Hour)) || !r.ready("new", now) {
		t.Fatal("expected only changed content to be eligible")
	}
	r.failed("new", &telegram.APIError{Code: 429, Held: true, Local: true, RetryAfter: time.Hour}, now)
	if r.failures != 0 || r.ready("other", now.Add(time.Minute)) || !r.ready("new", now.Add(time.Hour)) {
		t.Fatal("hold must defer, not exhaust attempts")
	}
}

func TestMacNoticeRetriesCurrentEdit(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	now := time.Unix(500, 0)
	d.now = func() time.Time { return now }
	srv := tgtest.New(t)
	d.snd = sender.New(d.st, srv.Client(), sender.Options{Burst: 20})
	ctx, cancel := context.WithCancel(d.ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = d.snd.Run(ctx) }()
	defer func() { cancel(); <-done }()
	n := &macNote{chat: f.th.ChatID, want: "first"}
	d.macNotes = map[int64]*macNote{f.th.ID: n}
	d.pushMacNotice(f.th, n)
	d.wg.Wait()
	d.handle(<-d.events)
	if n.msg == 0 {
		t.Fatal("missing notice")
	}
	n.setWant("current")
	d.onMacSent(evMacSent{thread: f.th.ID, note: n, revision: n.revision.Load(), err: &telegram.APIError{Code: 429, RetryAfter: 9 * time.Second}})
	d.retryMacNotices(now.Add(8 * time.Second))
	if n.busy {
		t.Fatal("early retry")
	}
	now = now.Add(9 * time.Second)
	d.retryMacNotices(now)
	if !n.busy {
		t.Fatal("missing retry")
	}
	d.wg.Wait()
	d.handle(<-d.events)
	if n.shown != "current" || len(srv.Calls("editMessageText")) != 1 || n.retry.failures != 0 {
		t.Fatal("edit did not recover")
	}
}

func TestNameSyncCoalescesAndReadsLatestAfterLimit(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	now := time.Unix(100, 0)
	d.now = func() time.Time { return now }
	started, release := make(chan struct{}), make(chan struct{})
	d.editTopicFn = func(_ store.Thread, name string) error {
		f.edit = append(f.edit, name)
		if len(f.edit) == 1 {
			close(started)
			select {
			case <-release:
			case <-d.ctx.Done():
				return d.ctx.Err()
			}
			return &telegram.APIError{Code: 429, RetryAfter: time.Minute}
		}
		return nil
	}
	d.syncNames()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("no initial rename")
	}
	for i := 0; i < 100; i++ {
		d.rename(f.th.ID)
	}
	err := d.st.Set(d.ctx, tabUserKey(f.th.ID), "latest")
	close(release)
	d.wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second)
	d.syncNames()
	d.wg.Wait()
	if len(f.edit) != 1 {
		t.Fatalf("replayed while limited: %v", f.edit)
	}
	now = now.Add(30 * time.Second)
	d.syncNames()
	d.wg.Wait()
	want := d.desiredName(f.th, f.conv)
	if len(f.edit) != 2 || f.edit[1] != want || f.edit[0] == want || len(d.nameSyncs) != 0 {
		t.Fatalf("edits %v, want latest %q and no worker", f.edit, want)
	}
}

func TestMenuLimitSkipsSecondScope(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	d.ownerChat = f.th.ChatID
	now := time.Unix(100, 0)
	srv := tgtest.New(t)
	tg := srv.Client(telegram.WithClock(func() time.Time { return now }))
	srv.FailNext("setMyCommands", 1, 429, "wait", 60)
	d.setCommands(d.ctx, tg)
	if n := len(srv.Calls("setMyCommands")); n != 1 {
		t.Fatalf("got %d calls during wait", n)
	}
	now = now.Add(time.Minute)
	d.setCommands(d.ctx, tg)
	if n := len(srv.Calls("setMyCommands")); n != 3 {
		t.Fatalf("both scopes should resume, got %d calls", n)
	}
}

func TestConflictingRateLimitDoesNotRetryOrRemoveButtons(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
		fmt.Fprint(w, `{"ok":true,"result":true}`)
	}))
	defer srv.Close()
	now := time.Unix(100, 0)
	clock := func() time.Time { return now }
	tg := telegram.New("1:"+"T", telegram.WithBaseURL(srv.URL), telegram.WithClock(clock))
	d.snd = sender.New(d.st, tg, sender.Options{Now: clock, Sleep: func(ctx context.Context, delay time.Duration) error { now = now.Add(delay); return ctx.Err() }})
	ctx, cancel := context.WithCancel(d.ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = d.snd.Run(ctx) }()
	defer func() { cancel(); <-done }()
	if err := d.st.Set(d.ctx, alertHeadKey(123), "Question"); err != nil {
		t.Fatal(err)
	}
	d.finishAlert(f.th.ChatID, 12, 123, "Finished")
	d.wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("requests after ambiguous alert edit: %d", calls.Load())
	}
	err := d.snd.Call(sender.PriorityAnswer, func(ctx context.Context, tg *telegram.Client) error {
		_, err := tg.SendMessage(ctx, telegram.SendMessageParams{ChatID: 1, Text: "once"})
		return err
	})
	if telegram.Classify(err) != telegram.ClassUnknownOutcome || !telegram.IsRateLimited(err) || calls.Load() != 2 || now.Before(time.Unix(160, 0)) {
		t.Fatalf("outcome=%v calls=%d time=%v", err, calls.Load(), now)
	}
}

func TestFinishAlertRateLimitSkipsButtonFallback(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	srv := tgtest.New(t)
	now := time.Unix(100, 0)
	clock := func() time.Time { return now }
	d.snd = sender.New(d.st, srv.Client(telegram.WithClock(clock)), sender.Options{Now: clock, Sleep: func(ctx context.Context, delay time.Duration) error { now = now.Add(delay); return ctx.Err() }})
	ctx, cancel := context.WithCancel(d.ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = d.snd.Run(ctx) }()
	defer func() { cancel(); <-done }()
	if err := d.st.Set(d.ctx, alertHeadKey(123), "Question"); err != nil {
		t.Fatal(err)
	}
	srv.FailNext("editMessageText", 6, 429, "wait", 1)
	d.finishAlert(f.th.ChatID, 12, 123, "Finished")
	d.wg.Wait()
	if n := len(srv.Calls("editMessageText")); n != 6 {
		t.Fatalf("edits %d", n)
	}
	if n := len(srv.Calls("editMessageReplyMarkup")); n != 0 {
		t.Fatalf("extra button removal requests: %d", n)
	}
}
