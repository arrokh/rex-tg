package daemon

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"rex-tg/internal/telegram"
)

func TestNetworkRetryOnly(t *testing.T) {
	netErr := &telegram.UnknownOutcomeError{
		Method: "getUpdates",
		Err:    &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection reset")},
	}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"not sent", &telegram.NotSentError{Method: "getUpdates", Err: errors.New("dial failed")}, true},
		{"transport unknown outcome", netErr, true},
		{"request timeout", &telegram.UnknownOutcomeError{Method: "getMe", Err: context.DeadlineExceeded}, true},
		{"malformed response", &telegram.UnknownOutcomeError{Method: "getUpdates", Err: errors.New("malformed result")}, false},
		{"untyped error", errors.New("connection reset"), false},
		{"server error", &telegram.APIError{Method: "getUpdates", Code: 500}, false},
		{"remote rate limit", &telegram.APIError{Method: "getUpdates", Code: 429, RetryAfter: time.Hour}, false},
		{"local hold", &telegram.APIError{Method: "getUpdates", Code: 429, RetryAfter: time.Hour, Held: true, Local: true}, false},
		{"unknown wrapped API answer", &telegram.UnknownOutcomeError{Method: "getUpdates", Err: &telegram.APIError{Method: "getUpdates", Code: 500}}, false},
		{"canceled request", &telegram.UnknownOutcomeError{Method: "getUpdates", Err: context.Canceled}, false},
		{"nil", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := networkRetryOnly(tc.err); got != tc.want {
				t.Fatalf("networkRetryOnly() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWaitRetryNetworkChange(t *testing.T) {
	networkErr := &telegram.NotSentError{Method: "getMe", Err: errors.New("dial failed")}
	changed := make(chan struct{}, 1)
	changed <- struct{}{}
	started := time.Now()
	if !waitRetry(context.Background(), time.Minute, networkErr, changed) {
		t.Fatal("waitRetry() = false, want early retry")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("connectivity change took %v to wake retry", elapsed)
	}
}

func TestWaitRetryDoesNotBypassAPIWait(t *testing.T) {
	changed := make(chan struct{}, 1)
	changed <- struct{}{}
	apiErr := &telegram.APIError{Method: "getUpdates", Code: 429, RetryAfter: time.Second, Held: true}
	started := time.Now()
	if !waitRetry(context.Background(), 10*time.Millisecond, apiErr, changed) {
		t.Fatal("waitRetry() = false, want timer expiry")
	}
	if elapsed := time.Since(started); elapsed < 5*time.Millisecond {
		t.Fatalf("API wait was bypassed after %v", elapsed)
	}
	select {
	case <-changed:
	default:
		t.Fatal("API wait consumed the connectivity signal")
	}
}

func TestWaitRetryCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	changed := make(chan struct{}, 1)
	changed <- struct{}{}
	if waitRetry(ctx, time.Hour, &telegram.NotSentError{Method: "getUpdates"}, changed) {
		t.Fatal("waitRetry() = true after cancellation")
	}
}

func TestNetworkDebouncer(t *testing.T) {
	start := time.Unix(1000, 0)
	const stable = 2 * time.Second
	const cooldown = 10 * time.Second
	var d networkDebouncer
	observe := func(after time.Duration, state string) bool {
		t.Helper()
		return d.observe(start.Add(after), state, stable, cooldown)
	}
	if observe(0, "wifi:up:v4") {
		t.Fatal("initial snapshot signaled a change")
	}
	if observe(time.Second, "wifi:down") {
		t.Fatal("unstable state signaled")
	}
	if observe(2*time.Second, "wifi:up:v4") {
		t.Fatal("flapping state signaled")
	}
	if observe(3*time.Second, "ethernet:up:v4") {
		t.Fatal("change signaled before stable interval")
	}
	if !observe(5*time.Second, "ethernet:up:v4") {
		t.Fatal("stable interface change did not signal")
	}
	if observe(6*time.Second, "offline") {
		t.Fatal("change inside cooldown was signaled")
	}
	if observe(8*time.Second, "offline") {
		t.Fatal("cooldown change signaled too early")
	}
	if observe(14*time.Second, "offline") {
		t.Fatal("cooldown change signaled before interval elapsed")
	}
	if !observe(15*time.Second, "offline") {
		t.Fatal("stable change was not signaled after cooldown")
	}
	if observe(16*time.Second, "offline") {
		t.Fatal("unchanged snapshot signaled")
	}
}
