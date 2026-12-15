package telegram

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// route is a fake route to Telegram. It counts the requests it gets and
// fails them the way mode says.
type route struct {
	mu    sync.Mutex
	mode  string // "ok", "api", "notsent", or "unknown"
	calls int
}

func (r *route) set(mode string) {
	r.mu.Lock()
	r.mode = mode
	r.mu.Unlock()
}

func (r *route) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *route) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.calls++
	mode := r.mode
	r.mu.Unlock()
	switch mode {
	case "notsent":
		return nil, errors.New("net/http: TLS handshake timeout")
	case "unknown":
		if tr := httptrace.ContextClientTrace(req.Context()); tr != nil && tr.WroteRequest != nil {
			tr.WroteRequest(httptrace.WroteRequestInfo{})
		}
		return nil, errors.New("connection reset by peer")
	}
	body := `{"ok":true,"result":{"id":1}}`
	if mode == "api" {
		body = `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":30}}`
	}
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func failoverClient(t *testing.T) (c *Client, proxy, direct *route, logs *bytes.Buffer) {
	t.Helper()
	logs = &bytes.Buffer{}
	pu, _ := url.Parse("socks5h://127.0.0.1:1")
	c = New("123:secret", WithProxy(pu), WithFallback(true), WithLogger(slog.New(slog.NewTextHandler(logs, nil))))
	if c.fo == nil {
		t.Fatal("failover is off")
	}
	proxy, direct = &route{mode: "ok"}, &route{mode: "ok"}
	c.fo.clients[routeProxy] = &http.Client{Transport: proxy}
	c.fo.clients[routeDirect] = &http.Client{Transport: direct}
	return
}

func TestFailoverPrefersRouteThatResponds(t *testing.T) {
	c, proxy, direct, logs := failoverClient(t)
	ctx := context.Background()

	if _, err := c.GetMe(ctx); err != nil {
		t.Fatal(err)
	}
	if proxy.count() != 1 || direct.count() != 0 {
		t.Fatalf("default route: proxy %d, direct %d", proxy.count(), direct.count())
	}

	// A not-sent proxy failure can be retried immediately on direct. Once
	// direct responds, prefer it rather than paying for the failed proxy again.
	proxy.set("notsent")
	if _, err := c.GetMe(ctx); err != nil {
		t.Fatal(err)
	}
	if r, _ := c.fo.current(); r != routeDirect {
		t.Fatalf("route = %d, want direct", r)
	}
	before := proxy.count()
	if _, err := c.GetMe(ctx); err != nil {
		t.Fatal(err)
	}
	if proxy.count() != before {
		t.Error("the failed proxy was retried after direct responded")
	}

	// When proxy recovers and direct fails, a response from the fallback
	// route switches preference back immediately.
	proxy.set("ok")
	direct.set("notsent")
	if _, err := c.GetMe(ctx); err != nil {
		t.Fatal(err)
	}
	if r, _ := c.fo.current(); r != routeProxy {
		t.Fatalf("route = %d, want proxy", r)
	}
	if n := strings.Count(logs.String(), "Telegram route:"); n != 2 {
		t.Errorf("%d route lines, want 2: %q", n, logs.String())
	}
	if !strings.Contains(logs.String(), "Telegram route: direct") || !strings.Contains(logs.String(), "Telegram route: proxy") {
		t.Errorf("route logs: %q", logs.String())
	}
	if strings.Contains(logs.String(), "secret") {
		t.Error("the token is in the log")
	}
}

func TestFailoverResponseIncludesAPIRefusal(t *testing.T) {
	c, proxy, direct, _ := failoverClient(t)
	proxy.set("notsent")
	direct.set("api")

	_, err := c.GetMe(context.Background())
	var api *APIError
	if !errors.As(err, &api) || api.RetryAfter != 30*time.Second {
		t.Fatalf("err = %v, want API rate limit with 30s retry_after", err)
	}
	if r, _ := c.fo.current(); r != routeDirect {
		t.Fatalf("route = %d, want direct after Telegram's response", r)
	}
}

func TestRequestCountsIncludeFallbackAttempt(t *testing.T) {
	c, proxy, _, logs := failoverClient(t)
	proxy.set("notsent")
	if _, err := c.GetMe(t.Context()); err != nil {
		t.Fatal(err)
	}
	c.FlushRequestCounts()
	for _, want := range []string{
		`attempts=map[direct.getMe:2]`,
		`initial=map[direct.getMe:1]`,
		`fallback=map[direct.getMe:1]`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("missing %q in fallback telemetry: %s", want, logs.String())
		}
	}
}

func TestFailoverBothRoutesDownKeepsCurrentRoute(t *testing.T) {
	c, proxy, direct, logs := failoverClient(t)
	proxy.set("notsent")
	direct.set("notsent")
	for i := 0; i < 10; i++ {
		_, err := c.GetUpdates(context.Background(), 0, 0, nil)
		if Classify(err) != ClassNotSent {
			t.Fatalf("call %d err = %v", i, err)
		}
		if r, _ := c.fo.current(); r != routeProxy {
			t.Fatalf("route changed to %d while both routes were down", r)
		}
	}
	if proxy.count() != 10 || direct.count() != 10 {
		t.Errorf("proxy %d, direct %d, want 10 attempts each", proxy.count(), direct.count())
	}
	if strings.Contains(logs.String(), "Telegram route:") {
		t.Errorf("route changed without a successful response: %q", logs.String())
	}
}

func TestFailoverUnknownOutcomeIsNotSentAgain(t *testing.T) {
	c, proxy, direct, logs := failoverClient(t)
	proxy.set("unknown")
	for i := 0; i < 6; i++ {
		_, err := c.SendMessage(context.Background(), SendMessageParams{ChatID: 1, Text: "x"})
		if Classify(err) != ClassUnknownOutcome {
			t.Fatalf("err = %v", err)
		}
	}
	if direct.count() != 0 {
		t.Errorf("an unknown outcome was sent again on the direct route %d times", direct.count())
	}
	if proxy.count() != 6 {
		t.Errorf("proxy calls = %d", proxy.count())
	}
	if r, _ := c.fo.current(); r != routeProxy || strings.Contains(logs.String(), "Telegram route") {
		t.Errorf("route changed on unknown outcomes: %d %q", r, logs.String())
	}
}

func TestFailoverOffWithoutProxyOrSwitch(t *testing.T) {
	pu, _ := url.Parse("socks5h://127.0.0.1:1")
	if c := New("t", WithProxy(pu)); c.fo != nil {
		t.Error("failover is on without WithFallback")
	}
	if c := New("t", WithFallback(true)); c.fo != nil {
		t.Error("failover is on without a proxy")
	}
	if c := New("t", WithProxy(pu), WithFallback(true), WithHTTPClient(&http.Client{})); c.fo != nil {
		t.Error("failover is on with a custom HTTP client")
	}
}

func TestDirectRouteIgnoresTheEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	pu, _ := url.Parse("socks5h://127.0.0.1:1")
	c := New("t", WithProxy(pu), WithFallback(true))
	req, _ := http.NewRequest("GET", "https://api.telegram.org/x", nil)
	if tr := c.fo.clients[routeDirect].Transport.(*http.Transport); tr.Proxy != nil {
		got, _ := tr.Proxy(req)
		t.Errorf("direct route uses proxy %v", got)
	}
}
