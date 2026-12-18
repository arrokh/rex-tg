package telegram

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rex-tg/internal/metrics"
)

func TestMetricsHTTPErrorConfirmsConnectivityWithoutConfirmingSend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	c := New("123"+":"+"abc", WithBaseURL(srv.URL))
	var events []metrics.Event
	c.SetMetrics(func(e metrics.Event) { events = append(events, e) })
	_, err := c.SendMessage(t.Context(), SendMessageParams{ChatID: 42, Text: "synthetic"})
	if Classify(err) != ClassUnknownOutcome || len(events) != 2 || events[1].Outcome != "unknown" || !events[1].Response {
		t.Fatal(err, events)
	}
}

func TestMetricsRecordAttemptsOutcomesAndLocalRefusalsWithoutLogger(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":3600}}`)
	}))
	defer srv.Close()

	token := "123" + ":" + "abc"
	c := New(token, WithBaseURL(srv.URL), WithClock(func() time.Time { return time.Unix(1000, 0) }))
	var events []metrics.Event
	c.SetMetrics(func(event metrics.Event) { events = append(events, event) })
	ctx := WithSource(context.Background(), "outbox")
	p := SendMessageParams{ChatID: 42, Text: "synthetic fixture"}

	if _, err := c.SendMessage(ctx, p); !IsRateLimited(err) {
		t.Fatalf("first send error = %v, want remote rate limit", err)
	}
	if _, err := c.SendMessage(ctx, p); !IsRateLimited(err) {
		t.Fatalf("second send error = %v, want local hold", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("HTTP requests = %d, want 1", got)
	}
	if len(events) != 3 {
		t.Fatalf("events = %+v, want attempt, outcome, refused", events)
	}
	wantBase := metrics.Event{Kind: "initial", Source: "outbox", Method: "sendMessage", Route: "direct"}
	if got := events[0]; got.Action != "attempt" || got.Kind != wantBase.Kind || got.Source != wantBase.Source || got.Method != wantBase.Method || got.Route != wantBase.Route {
		t.Errorf("attempt event = %+v", got)
	}
	if got := events[1]; got.Action != "outcome" || got.Outcome != "api_error" || !got.Limit || got.RetryMS != 3_600_000 || got.Kind != wantBase.Kind || got.Source != wantBase.Source || got.Method != wantBase.Method || got.Route != wantBase.Route {
		t.Errorf("outcome event = %+v", got)
	}
	if got := events[2]; got.Action != "refused" || got.Outcome != "" || got.Limit || got.RetryMS != 0 || got.Kind != wantBase.Kind || got.Source != wantBase.Source || got.Method != wantBase.Method || got.Route != wantBase.Route {
		t.Errorf("refused event = %+v", got)
	}
}

func TestMetricsRecordFallbackRouteAndSwitch(t *testing.T) {
	c, proxy, _, _ := failoverClient(t)
	proxy.set("notsent")
	var events []metrics.Event
	c.SetMetrics(func(event metrics.Event) { events = append(events, event) })

	ctx := WithSource(context.Background(), "agents_board")
	if _, err := c.GetMe(ctx); err != nil {
		t.Fatal(err)
	}
	if len(events) != 5 {
		t.Fatalf("events = %+v, want two attempt/outcome pairs and a switch", events)
	}
	want := []struct {
		action, kind, route, outcome string
	}{
		{"attempt", "initial", "proxy", ""},
		{"outcome", "initial", "proxy", "unknown"},
		{"attempt", "fallback", "direct", ""},
		{"outcome", "fallback", "direct", "success"},
		{"switch", "fallback", "direct", ""},
	}
	for i, expected := range want {
		got := events[i]
		if got.Action != expected.action || got.Kind != expected.kind || got.Route != expected.route || got.Outcome != expected.outcome || got.Source != "agents_board" || got.Method != "getMe" {
			t.Errorf("event %d = %+v, want action=%s kind=%s route=%s outcome=%s", i, got, expected.action, expected.kind, expected.route, expected.outcome)
		}
	}
}

func TestMetricsRecordDownloadAttemptAndOutcome(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "synthetic file")
	}))
	defer srv.Close()

	c := New("", WithBaseURL(srv.URL))
	var events []metrics.Event
	c.SetMetrics(func(event metrics.Event) { events = append(events, event) })
	var dst strings.Builder
	ctx := WithRetry(WithSource(context.Background(), "outbox"))
	if err := c.DownloadFile(ctx, "synthetic/path", &dst, 0); err != nil {
		t.Fatal(err)
	}
	if dst.String() != "synthetic file" {
		t.Fatalf("download = %q", dst.String())
	}
	if len(events) != 2 || events[0].Action != "attempt" || events[1].Action != "outcome" {
		t.Fatalf("download events = %+v", events)
	}
	for _, got := range events {
		if got.Method != "download" || got.Source != "outbox" || got.Route != "direct" || got.Kind != "retry" {
			t.Errorf("download event dimensions = %+v", got)
		}
	}
	if events[1].Outcome != "success" {
		t.Errorf("download outcome = %+v, want success", events[1])
	}
}

func TestMetricLabelsBoundUnknownSourceAndMethod(t *testing.T) {
	event := metricEvent(WithSource(context.Background(), "synthetic-user-input"), "attempt", "untrusted/method", "invalid-route")
	if event.Source != "direct" || event.Method != "other" || event.Route != "direct" {
		t.Fatalf("unbounded event labels = %+v", event)
	}
}

func TestMetricOutcomePreservesAmbiguousRateLimit(t *testing.T) {
	err := &UnknownOutcomeError{Err: &APIError{Code: http.StatusTooManyRequests, RetryAfter: 45 * time.Second}}
	if got := metricOutcome(err); got != "unknown" {
		t.Fatalf("metricOutcome(ambiguous 429) = %q, want unknown", got)
	}
	limited, retryMS := metricLimit(err)
	if !limited || retryMS != 45_000 {
		t.Fatalf("metricLimit(ambiguous 429) = (%v, %d), want (true, 45000)", limited, retryMS)
	}
}

func TestMetricOutcomeUsesBoundedTransportAndAPIClassifications(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "success", want: "success"},
		{name: "API refusal", err: &APIError{Code: http.StatusBadRequest}, want: "api_error"},
		{name: "DNS", err: &net.DNSError{Err: "not found", Name: "synthetic.invalid"}, want: "dns"},
		{name: "timeout", err: context.DeadlineExceeded, want: "timeout"},
		{name: "connection", err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused")}, want: "connection"},
		{name: "network", err: &url.Error{Op: "Get", URL: "synthetic", Err: errors.New("transport")}, want: "network"},
		{name: "cancelled", err: context.Canceled, want: "cancelled"},
		{name: "unresolved 429", err: &UnknownOutcomeError{Err: &APIError{Code: http.StatusTooManyRequests}}, want: "unknown"},
		{name: "unknown", err: errors.New("synthetic response failure"), want: "unknown"},
		{name: "written timeout", err: &UnknownOutcomeError{Err: context.DeadlineExceeded}, want: "unknown"},
		{name: "written cancellation", err: &UnknownOutcomeError{Err: context.Canceled}, want: "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "written timeout" && metricFailure(tt.err) != "timeout" {
				t.Fatal("lost timeout evidence")
			}
			if tt.name == "written cancellation" && metricFailure(tt.err) != "cancelled" {
				t.Fatal("lost cancellation evidence")
			}
			if got := metricOutcome(tt.err); got != tt.want {
				t.Errorf("metricOutcome(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}
