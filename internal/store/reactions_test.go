package store

import (
	"testing"
	"time"
)

func TestPendingReactionKeepsLatestAndExpires(t *testing.T) {
	s := newStore(t)
	first := PendingReaction{ChatID: 10, MessageID: 20, Emoji: "👀", UpdatedAt: t0}
	if err := s.SavePendingReaction(ctx, first); err != nil {
		t.Fatal(err)
	}
	latest := PendingReaction{ChatID: 10, MessageID: 20, Emoji: "👍", UpdatedAt: t0.Add(time.Second)}
	if err := s.SavePendingReaction(ctx, latest); err != nil {
		t.Fatal(err)
	}
	rows, err := s.PendingReactions(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0] != latest {
		t.Fatalf("pending reactions = %+v, want only latest %+v", rows, latest)
	}

	stale := PendingReaction{ChatID: 10, MessageID: 21, Emoji: "👎", UpdatedAt: t0.Add(-8 * 24 * time.Hour)}
	if err := s.SavePendingReaction(ctx, stale); err != nil {
		t.Fatal(err)
	}
	rows, err = s.PendingReactions(ctx, t0.Add(-PendingReactionRetention))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0] != latest {
		t.Fatalf("recent pending reactions = %+v, want only %+v", rows, latest)
	}
	if _, ok, err := s.Get(ctx, pendingReactionKey(stale.ChatID, stale.MessageID)); err != nil || ok {
		t.Fatalf("expired reaction remains: present=%v err=%v", ok, err)
	}
}

func TestDeletePendingReactionDoesNotRemoveNewerValue(t *testing.T) {
	s := newStore(t)
	old := PendingReaction{ChatID: 10, MessageID: 20, Emoji: "👀", UpdatedAt: t0}
	newer := PendingReaction{ChatID: 10, MessageID: 20, Emoji: "👍", UpdatedAt: t0.Add(time.Second)}
	if err := s.SavePendingReaction(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePendingReaction(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := s.DeletePendingReaction(ctx, old); err != nil {
		t.Fatal(err)
	}
	rows, err := s.PendingReactions(ctx, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0] != newer {
		t.Fatalf("newer reaction was removed: %+v", rows)
	}
}
