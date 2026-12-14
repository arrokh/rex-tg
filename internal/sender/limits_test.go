package sender

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
	"rex-tg/internal/telegram/tgtest"
)

func TestRateLimitRestartsWithOneToken(t *testing.T) {
	now := time.Unix(100, 0)
	for _, held := range []bool{false, true} {
		clock := func() time.Time { return now }
		tg := tgtest.New(t).Client(telegram.WithClock(clock))
		s := New(nil, tg, Options{Now: clock})
		wait := 10 * time.Second
		if held {
			wait = time.Hour
			tg.SetHold(telegram.Hold{Until: now.Add(wait)})
		}
		s.pauseFor(&telegram.APIError{Code: 429, RetryAfter: wait, Held: held})
		if !held && s.bucket.available(now.Add(wait-1)) {
			t.Fatal("early resume")
		}
		at := now.Add(wait)
		if first, second := s.bucket.reserve(at), s.bucket.reserve(at); first != 0 || second != time.Second {
			t.Fatalf("held=%v, first=%v second=%v", held, first, second)
		}
		if w := s.bucket.reserve(at.Add(time.Second)); w != 0 {
			t.Fatalf("rate did not resume: %v", w)
		}
	}
}

func TestOptionalWorkStopsAfterShortLimits(t *testing.T) {
	for _, tc := range []struct {
		method string
		kind   ProgressKind
	}{
		{"sendMessage", Show}, {"editMessageText", Edit}, {"editMessageText", Finish}, {"deleteMessage", Remove}, {"setMessageReaction", 0},
	} {
		t.Run(tc.method, func(t *testing.T) {
			ctx := t.Context()
			now := time.Unix(100, 0)
			clock := func() time.Time { return now }
			st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			conv, err := st.UpsertConversation(ctx, store.Conversation{Runtime: agents.Pi, NativeID: "test", Transcript: "/tmp/example", FirstSeenAt: now})
			if err != nil {
				t.Fatal(err)
			}
			th, err := st.LinkTopic(ctx, 100, 2, conv.ID, "topic", now)
			if err != nil {
				t.Fatal(err)
			}
			srv := tgtest.New(t)
			s := New(st, srv.Client(telegram.WithClock(clock)), Options{Now: clock, EditsPerMinute: 600, Sleep: func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }})
			if tc.kind == 0 {
				s.React(th.ChatID, 42, "👍")
			} else {
				if tc.kind != Show {
					if err := st.SaveProgress(ctx, store.Progress{ThreadID: th.ID, State: store.ProgressShown, TGMessageID: 42, StartedAt: now}); err != nil {
						t.Fatal(err)
					}
				}
				s.Progress(th.ID, ProgressOp{Kind: tc.kind, HTML: "update"})
			}
			srv.FailNext(tc.method, 20, 429, "wait", 1)
			start := now
			// Drive the production scheduler up to a hard bound, without sleeping.
			for i := 0; i < 25; i++ {
				w := s.pick(ctx)
				if w.kind == wNone {
					if w.until.IsZero() {
						break
					}
					now = w.until
					continue
				}
				s.execute(ctx, w)
			}
			if n := len(srv.Calls(tc.method)); n != maxAttempts || s.pick(ctx).kind != wNone || !s.pick(ctx).until.IsZero() {
				t.Fatalf("got %d attempts; expected %d and no pending work", n, maxAttempts)
			}
			if now.Sub(start) < 31*time.Second {
				t.Fatalf("no exponential delay: %v", now.Sub(start))
			}
			if tc.kind == Finish || tc.kind == Show {
				if _, has, err := st.Progress(ctx, th.ID); err != nil || has {
					t.Fatalf("stale progress after exhaustion: %v %v", has, err)
				}
			}
			if pending, err := st.PendingReactions(ctx, start); err != nil || len(pending) != 0 {
				t.Fatalf("reaction survives exhaustion: %d %v", len(pending), err)
			}
		})
	}
}
