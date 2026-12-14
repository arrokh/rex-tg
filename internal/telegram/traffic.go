package telegram

import (
	"context"
	"sync"
)

type sourceKey struct{}

// WithSource distinguishes operations that use the same Bot API method.
// Only fixed labels may reach logs. Never count by chat, payload or URL.
func WithSource(ctx context.Context, source string) context.Context {
	switch source {
	case "agents_board", "agents_refresh", "alert", "delivery_check", "dialog",
		"immediate", "mac_notice", "outbox", "progress", "reminder", "schedule",
		"topic_name_sync", "topic_open_existing_check", "topic_presence_check",
		"topic_rename", "topic_send_failure", "wait_notice":
		return context.WithValue(ctx, sourceKey{}, source)
	default:
		return ctx
	}
}

func requestSource(ctx context.Context) string {
	if source, ok := ctx.Value(sourceKey{}).(string); ok {
		return source
	}
	return "direct"
}

type requestCounts struct {
	mu       sync.Mutex
	attempts map[string]uint64
}

// Count once per HTTP attempt, including a fallback route. Holds rejected
// locally never reach this point. A count does not prove delivery.
func (c *Client) countRequest(ctx context.Context, method string) {
	if c.log == nil {
		return
	}
	key := requestSource(ctx) + "." + method
	c.counts.mu.Lock()
	if c.counts.attempts == nil {
		c.counts.attempts = make(map[string]uint64)
	}
	c.counts.attempts[key]++
	c.counts.mu.Unlock()
}

// FlushRequestCounts logs only nonempty intervals, without holding the lock
// during log I/O. The daemon flushes periodically and on shutdown.
func (c *Client) FlushRequestCounts() {
	c.counts.mu.Lock()
	attempts := c.counts.attempts
	c.counts.attempts = nil
	c.counts.mu.Unlock()
	if len(attempts) > 0 {
		c.log.Info("Telegram requests", "attempts", attempts)
	}
}
