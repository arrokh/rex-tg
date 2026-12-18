package miniapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/metrics"
)

func TestDashboardSummaryRequiresOwnerAndReturnsOneSnapshot(t *testing.T) {
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	calls := 0
	gotRange, gotDay := "", ""
	report := metrics.Report{
		Schema: 1, Version: "test", Zone: "UTC", From: 1, To: 2,
		Totals: metrics.Counts{Attempts: 3}, Series: []metrics.Point{{Start: 1, End: 2, CoveredMS: 1, Attempts: 3}},
	}
	s := New(fakeToken, func() int64 { return 42 }, nil, nil).WithTailnetOnly(true).SetDashboard(
		func(_ context.Context, r, day string) (metrics.Report, error) {
			calls++
			gotRange, gotDay = r, day
			switch r {
			case "bad":
				return metrics.Report{}, metrics.ErrRange
			case "error":
				return metrics.Report{}, errors.New("private store path")
			}
			return report, nil
		},
	)
	s.now = func() time.Time { return now }
	c := caller{t: t, url: httptestServerForDashboard(t, s)}
	owner := map[string]string{
		"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, now)),
		"Tailscale-User-Login": "untrusted-forwarded-login@example.test",
	}

	code, body := c.do("GET", "/api/dashboard/summary", owner, "")
	if code != http.StatusOK || body["schema"] != float64(1) || body["version"] != "test" ||
		body["totals"].(map[string]any)["attempts"] != float64(3) || len(body["series"].([]any)) != 1 {
		t.Fatalf("default report: %d %v", code, body)
	}
	if gotRange != "24h" || gotDay != "" {
		t.Fatalf("default callback range = %q, day = %q", gotRange, gotDay)
	}
	if res, _ := c.do("GET", "/api/dashboard/summary?range=7d", owner, ""); res != http.StatusOK || gotRange != "7d" || gotDay != "" {
		t.Fatalf("range selection: status=%d range=%q day=%q", res, gotRange, gotDay)
	}
	if res, _ := c.do("GET", "/api/dashboard/summary?day=2026-11-15", owner, ""); res != http.StatusOK || gotRange != "" || gotDay != "2026-11-15" {
		t.Fatalf("day selection: status=%d range=%q day=%q", res, gotRange, gotDay)
	}
	if res, _ := c.do("GET", "/api/dashboard/summary?range=bad", owner, ""); res != http.StatusBadRequest {
		t.Errorf("invalid range status = %d", res)
	}
	if res, _ := c.do("GET", "/api/dashboard/summary?range=error", owner, ""); res != http.StatusServiceUnavailable {
		t.Errorf("read failure status = %d", res)
	}
	before := calls
	for name, headers := range map[string]map[string]string{
		"no credentials, forged tailnet identity": {"Tailscale-User-Login": "owner@example.test"},
		"foreign signed user":                     {"X-Telegram-Init-Data": sign(t, fakeToken, fields(7, now)), "Tailscale-User-Login": "owner@example.test"},
		"arbitrary keyboard key":                  {"X-Rex-Key": testKey, "Tailscale-User-Login": "owner@example.test"},
		"expired signature":                       {"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, now.Add(-MaxAge-time.Second))), "Tailscale-User-Login": "owner@example.test"},
	} {
		if res, _ := c.do("GET", "/api/dashboard/summary", headers, ""); res != http.StatusForbidden {
			t.Errorf("%s status = %d", name, res)
		}
	}
	if calls != before {
		t.Fatalf("unauthorized request reached dashboard callback: before=%d after=%d", before, calls)
	}
	if res, _ := c.do("GET", "/api/dashboard/summary?range=7d&day=2026-11-15", owner, ""); res != http.StatusBadRequest {
		t.Errorf("ambiguous range and day status = %d", res)
	}
	if res, _ := c.do("GET", "/api/dashboard/summary?range=7d&range=30d", owner, ""); res != http.StatusBadRequest {
		t.Errorf("duplicate range status = %d", res)
	}
	if calls != before {
		t.Fatalf("invalid requests reached dashboard callback: before=%d after=%d", before, calls)
	}
}

func TestDashboardLocalTicketShellAndRequestOrigin(t *testing.T) {
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	reads := 0
	s := New(fakeToken, func() int64 { return 42 }, nil, nil).WithTailnetOnly(true).SetDashboard(
		func(context.Context, string, string) (metrics.Report, error) {
			reads++
			return metrics.Report{Version: "synthetic-dashboard-report"}, nil
		},
	)
	s.now = func() time.Time { return now }
	h := s.Handler()

	beforeRedeem := localTestRequest(h, http.MethodGet, "/dashboard?local=1", "", "127.0.0.1:43210", "", nil)
	if beforeRedeem.Code != http.StatusOK || beforeRedeem.Header().Get("X-Frame-Options") != "DENY" ||
		strings.Contains(beforeRedeem.Header().Get("Content-Security-Policy"), "telegram.org") ||
		strings.Contains(beforeRedeem.Body.String(), "synthetic-dashboard-report") {
		t.Fatalf("bootstrap shell leaked data or lacked local policy: %d %v %s", beforeRedeem.Code, beforeRedeem.Header(), beforeRedeem.Body)
	}
	asset := localTestRequest(h, http.MethodGet, "/dashboard-auth.js", "", "127.0.0.1:43210", "", nil)
	if asset.Code != http.StatusOK || !strings.Contains(asset.Body.String(), "window.dashboardFetch") {
		t.Fatalf("dashboard auth asset was not served locally: %d %s", asset.Code, asset.Body)
	}

	opened := localTestRequest(h, http.MethodPost, "/api/local/dashboard/open", "", "127.0.0.1:43210", "", nil)
	if opened.Code != http.StatusOK || opened.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("local dashboard open: %d %v %s", opened.Code, opened.Header(), opened.Body)
	}
	var launch struct {
		Ticket string `json:"ticket"`
	}
	if err := json.Unmarshal(opened.Body.Bytes(), &launch); err != nil || !isLocalToken(launch.Ticket) {
		t.Fatalf("local dashboard ticket: %+v %v", launch, err)
	}
	origin := "http://" + localTestHost
	redeemed := localTestRequest(h, http.MethodPost, "/api/local/redeem", `{"ticket":"`+launch.Ticket+`"}`, "127.0.0.1:43210", origin, nil)
	cookies := redeemed.Result().Cookies()
	if redeemed.Code != http.StatusOK || len(cookies) != 1 {
		t.Fatalf("redeem dashboard ticket: %d cookies=%+v body=%s", redeemed.Code, cookies, redeemed.Body)
	}
	cookie := cookies[0]
	page := localTestRequest(h, http.MethodGet, "/dashboard", "", "127.0.0.1:43210", "", cookie)
	if page.Code != http.StatusOK || page.Header().Get("X-Frame-Options") != "DENY" || strings.Contains(page.Body.String(), telegramWebAppScript) {
		t.Fatalf("direct dashboard navigation with local session: %d %v %s", page.Code, page.Header(), page.Body)
	}
	response := localTestRequest(h, http.MethodGet, "/api/dashboard/summary?range=today", "", "127.0.0.1:43210", "", cookie)
	if response.Code != http.StatusOK || reads != 1 {
		t.Fatalf("local summary: %d reads=%d body=%s", response.Code, reads, response.Body)
	}
	crossOrigin := localTestRequest(h, http.MethodGet, "/api/dashboard/summary", "", "127.0.0.1:43210", "http://localhost:9000", cookie)
	if crossOrigin.Code != http.StatusForbidden || reads != 1 {
		t.Fatalf("cross-origin local summary: %d reads=%d body=%s", crossOrigin.Code, reads, crossOrigin.Body)
	}
	wrongOriginRedeem := localTestRequest(h, http.MethodPost, "/api/local/redeem", `{"ticket":"`+launch.Ticket+`"}`, "127.0.0.1:43210", "http://localhost:9000", nil)
	if wrongOriginRedeem.Code != http.StatusForbidden {
		t.Errorf("cross-origin ticket redemption status = %d", wrongOriginRedeem.Code)
	}

	now = now.Add(localSessionTTL + time.Second)
	expired := localTestRequest(h, http.MethodGet, "/api/dashboard/summary", "", "127.0.0.1:43210", "", cookie)
	if expired.Code != http.StatusForbidden || reads != 1 {
		t.Errorf("expired local session summary: %d reads=%d body=%s", expired.Code, reads, expired.Body)
	}
	replay := localTestRequest(h, http.MethodPost, "/api/local/redeem", `{"ticket":"`+launch.Ticket+`"}`, "127.0.0.1:43210", origin, nil)
	if replay.Code != http.StatusForbidden {
		t.Errorf("replayed dashboard ticket status = %d", replay.Code)
	}
}

func TestDashboardAuthBootstrapScriptUsesTicketAndTelegramCredentials(t *testing.T) {
	js := string(dashboardAuthJS)
	for _, required := range []string{
		"window.dashboardFetch", "/api/dashboard/summary", "X-Telegram-Init-Data", "credentials: \"same-origin\"",
		"window.history.replaceState", "/api/local/redeem", "error.status = status || 0",
	} {
		if !strings.Contains(js, required) {
			t.Errorf("dashboard auth script missing %q", required)
		}
	}
	if strings.Index(js, "window.history.replaceState") > strings.Index(js, `fetch("/api/local/redeem"`) {
		t.Fatal("the local ticket is redeemed before it is cleared from the fragment")
	}
	html := string(dashboardHTML)
	authScript, uiScript := `src="/dashboard-auth.js"`, `src="/dashboard.js"`
	if !strings.Contains(html, authScript) || !strings.Contains(html, uiScript) || strings.Index(html, authScript) > strings.Index(html, uiScript) {
		t.Fatal("dashboard auth script must load before dashboard UI")
	}
}

func httptestServerForDashboard(t *testing.T, s *Server) string {
	t.Helper()
	server := httptest.NewServer(s.Handler())
	t.Cleanup(server.Close)
	return server.URL
}
