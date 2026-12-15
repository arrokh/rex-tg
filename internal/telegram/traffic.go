package telegram

import (
	"context"
	"sync"
)

type sourceKey struct{}
type retryKey struct{}

type requestKind uint8

const (
	requestInitial requestKind = iota
	requestRetry
	requestFallback
)

// WithSource distinguishes operations that use the same Bot API method.
// Only fixed labels may reach logs. Never count by chat, payload or URL.
func WithSource(ctx context.Context, source string) context.Context {
	switch source {
	case "agents_board", "agents_refresh", "alert", "delivery_check", "dialog",
		"immediate", "mac_notice", "outbox", "polling", "progress", "reminder", "schedule",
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

// WithRetry marks a later HTTP attempt made by a caller retry loop. Ordinary
// repeated polling calls are initial attempts unless the poller marks a retry.
// The context carries no identifiers; counts use fixed source and method labels.
func WithRetry(ctx context.Context) context.Context {
	return context.WithValue(ctx, retryKey{}, requestRetry)
}

func withRequestKind(ctx context.Context, kind requestKind) context.Context {
	return context.WithValue(ctx, retryKey{}, kind)
}

func requestKindFor(ctx context.Context) requestKind {
	if kind, ok := ctx.Value(retryKey{}).(requestKind); ok {
		return kind
	}
	return requestInitial
}

type attemptObserverKey struct{}

// ObserveAttempts calls fn synchronously before each HTTP attempt, never on
// a local refusal. This is for diagnostics only, not delivery decisions.
func ObserveAttempts(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, attemptObserverKey{}, fn)
}

type requestCounts struct {
	mu       sync.Mutex
	attempts map[string]uint64
	initial  map[string]uint64
	retries  map[string]uint64
	fallback map[string]uint64
}

// Count once per HTTP attempt, including fallback routes. Locally rejected
// requests never reach this point. Counts do not prove delivery and contain
// only the fixed source and method labels, never request data or identifiers.
func (c *Client) countRequest(ctx context.Context, method string) {
	if fn, ok := ctx.Value(attemptObserverKey{}).(func()); ok {
		fn()
	}
	if c.log == nil {
		return
	}
	key := requestSource(ctx) + "." + method
	c.counts.mu.Lock()
	if c.counts.attempts == nil {
		c.counts.attempts = make(map[string]uint64)
	}
	c.counts.attempts[key]++
	var counts *map[string]uint64
	switch requestKindFor(ctx) {
	case requestRetry:
		counts = &c.counts.retries
	case requestFallback:
		counts = &c.counts.fallback
	default:
		counts = &c.counts.initial
	}
	if *counts == nil {
		*counts = make(map[string]uint64)
	}
	(*counts)[key]++
	c.counts.mu.Unlock()
}

// FlushRequestCounts logs only nonempty intervals, without holding the lock
// during log I/O. attempts preserves the total count; the other maps split it
// into mutually exclusive initial, retry, and fallback HTTP attempts.
func (c *Client) FlushRequestCounts() {
	c.counts.mu.Lock()
	attempts := c.counts.attempts
	initial, retries, fallback := c.counts.initial, c.counts.retries, c.counts.fallback
	c.counts.attempts, c.counts.initial, c.counts.retries, c.counts.fallback = nil, nil, nil, nil
	c.counts.mu.Unlock()
	if len(attempts) > 0 {
		c.log.Info("Telegram requests", "attempts", attempts, "initial", initial, "retries", retries, "fallback", fallback)
	}
}
