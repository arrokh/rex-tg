package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

const (
	pendingReactionPrefix = "pending_reaction:"
	// PendingReactionRetention bounds recovery of old visual acknowledgments.
	PendingReactionRetention = 7 * 24 * time.Hour
)

// PendingReaction is the newest desired reaction for one Telegram message.
// Reactions are idempotent, so retrying the same emoji after a daemon restart
// is safe.
type PendingReaction struct {
	ChatID    int64     `json:"chat_id"`
	MessageID int64     `json:"message_id"`
	Emoji     string    `json:"emoji"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (r PendingReaction) valid() bool {
	switch r.Emoji {
	case "👀", "👍", "👎":
		return r.ChatID != 0 && r.MessageID > 0 && !r.UpdatedAt.IsZero()
	default:
		return false
	}
}

func pendingReactionKey(chatID, messageID int64) string {
	return fmt.Sprintf("%s%d:%d", pendingReactionPrefix, chatID, messageID)
}

// SavePendingReaction replaces the latest desired reaction for one message.
func (s *Store) SavePendingReaction(ctx context.Context, r PendingReaction) error {
	if !r.valid() {
		return errors.New("store: invalid pending reaction")
	}
	value, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("store: encode pending reaction: %w", err)
	}
	if err := s.Set(ctx, pendingReactionKey(r.ChatID, r.MessageID), string(value)); err != nil {
		return fmt.Errorf("store: save pending reaction: %w", err)
	}
	return nil
}

// PendingReactions returns recent pending reactions and removes expired or
// malformed records. Call before the sender starts.
func (s *Store) PendingReactions(ctx context.Context, since time.Time) ([]PendingReaction, error) {
	keys, err := s.KeysWithPrefix(ctx, pendingReactionPrefix)
	if err != nil {
		return nil, fmt.Errorf("store: list pending reactions: %w", err)
	}
	out := make([]PendingReaction, 0, len(keys))
	for _, key := range keys {
		value, ok, err := s.Get(ctx, key)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var r PendingReaction
		if err := json.Unmarshal([]byte(value), &r); err != nil || !r.valid() || key != pendingReactionKey(r.ChatID, r.MessageID) {
			if err := s.Delete(ctx, key); err != nil {
				return nil, err
			}
			continue
		}
		if r.UpdatedAt.Before(since) {
			if err := s.DeletePendingReaction(ctx, r); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			if out[i].ChatID == out[j].ChatID {
				return out[i].MessageID < out[j].MessageID
			}
			return out[i].ChatID < out[j].ChatID
		}
		return out[i].UpdatedAt.Before(out[j].UpdatedAt)
	})
	return out, nil
}

// DeletePendingReaction deletes only this exact revision. A newer reaction
// saved while the Telegram call was in flight is left for its own job.
func (s *Store) DeletePendingReaction(ctx context.Context, r PendingReaction) error {
	if !r.valid() {
		return errors.New("store: invalid pending reaction")
	}
	value, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("store: encode pending reaction: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM kv WHERE key=? AND value=?", pendingReactionKey(r.ChatID, r.MessageID), string(value)); err != nil {
		return fmt.Errorf("store: delete pending reaction: %w", err)
	}
	return nil
}
