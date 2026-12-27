package miniapp

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/metrics"
)

func analysisServer(t *testing.T, now time.Time, read func(context.Context, metrics.AnalysisQuery) (metrics.Analysis, error)) *Server {
	t.Helper()
	s := New(fakeToken, func() int64 { return 42 }, nil, nil).WithTailnetOnly(true).SetDashboard(
		func(context.Context, string, string) (metrics.Report, error) { return metrics.Report{}, nil },
	).SetDashboardAnalysis(read)
	s.now = func() time.Time { return now }
	return s
}

func TestDashboardAnalysisAndExportShareAuthAndFilters(t *testing.T) {
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	var got metrics.AnalysisQuery
	reads := 0
	var fail error
	s := analysisServer(t, now, func(_ context.Context, q metrics.AnalysisQuery) (metrics.Analysis, error) {
		reads++
		got = q
		return metrics.Analysis{Schema: 1, Snapshot: "abc", Zone: "UTC", GeneratedAt: now.UnixMilli(), Filters: q}, fail
	})
	h := s.Handler()
	get := func(path, initData string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://mac.example.ts.net"+path, nil)
		r.Header.Set("Tailscale-User-Login", "owner@example.test")
		if initData != "" {
			r.Header.Set("X-Telegram-Init-Data", initData)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	owner := sign(t, fakeToken, fields(42, now))

	query := "range=custom&from=2026-11-01&to=2026-11-02&base=version&version=v2&base_version=v1&dimension=source&granularity=hour&as_of=1794823200000"
	want := metrics.AnalysisQuery{
		Range: "custom", From: "2026-11-01", To: "2026-11-02", Base: "version", Version: "v2", BaseVersion: "v1",
		Dimension: "source", Granularity: "hour", AsOf: 1794823200000,
	}
	if w := get("/api/dashboard/analysis?"+query, owner); w.Code != http.StatusOK || got != want || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("analysis: %d %+v %v", w.Code, got, w.Header())
	}
	for format, contentType := range map[string]string{"csv": "text/csv; charset=utf-8", "json": "application/json"} {
		got = metrics.AnalysisQuery{}
		w := get("/api/dashboard/export?format="+format+"&"+query, owner)
		head := w.Header()
		if w.Code != http.StatusOK || got != want || head.Get("Content-Type") != contentType || head.Get("Cache-Control") != "no-store" ||
			head.Get("Content-Disposition") != `attachment; filename=rex-tg-dashboard-20261116T100000Z.`+format ||
			head.Get("X-Dashboard-Snapshot") != "abc" || head.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s export: %d %+v %v", format, w.Code, got, head)
		}
		if format == "csv" {
			if rows, err := csv.NewReader(w.Body).ReadAll(); err != nil || rows[0][0] != "record" {
				t.Fatalf("CSV body: %v %v", rows, err)
			}
		}
	}

	before := reads
	for name, initData := range map[string]string{
		"none":    "",
		"foreign": sign(t, fakeToken, fields(7, now)),
		"expired": sign(t, fakeToken, fields(42, now.Add(-MaxAge-time.Second))),
	} {
		for _, path := range []string{"/api/dashboard/analysis", "/api/dashboard/export?format=csv"} {
			w := get(path, initData)
			if w.Code != http.StatusForbidden || w.Header().Get("Content-Disposition") != "" || w.Header().Get("Content-Type") != "application/json" {
				t.Errorf("%s credentials on %s: %d %v", name, path, w.Code, w.Header())
			}
		}
	}
	for _, bad := range []string{
		"range=24h&range=7d", "session=1", "as_of=x", "as_of=-1", "as_of=0", "range=" + strings.Repeat("x", 600), "range=%zz",
	} {
		if w := get("/api/dashboard/analysis?"+bad, owner); w.Code != http.StatusBadRequest {
			t.Errorf("query %.40q: %d", bad, w.Code)
		}
	}
	for _, bad := range []string{"", "?format=xlsx", "?format=csv&format=json"} {
		if w := get("/api/dashboard/export"+bad, owner); w.Code != http.StatusBadRequest {
			t.Errorf("export%s: %d", bad, w.Code)
		}
	}
	if w := get("/api/dashboard/analysis?format=csv", owner); w.Code != http.StatusBadRequest {
		t.Errorf("format on the analysis: %d", w.Code)
	}
	if reads != before {
		t.Fatalf("a refused request read data: %d, want %d", reads, before)
	}

	for err, code := range map[error]int{
		metrics.ErrRange: http.StatusBadRequest, metrics.ErrDetail: http.StatusUnprocessableEntity, metrics.ErrStale: http.StatusConflict,
		metrics.ErrTooLarge: http.StatusRequestEntityTooLarge, errors.New("/private/path"): http.StatusServiceUnavailable,
	} {
		fail = err
		w := get("/api/dashboard/export?format=csv", owner)
		if w.Code != code || w.Header().Get("Content-Disposition") != "" || strings.Contains(w.Body.String(), "private") || !strings.Contains(w.Body.String(), `"error"`) {
			t.Errorf("%v: %d %v %s", err, w.Code, w.Header(), w.Body)
		}
	}
}

func TestDashboardExportWithLocalSession(t *testing.T) {
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	reads := 0
	s := analysisServer(t, now, func(context.Context, metrics.AnalysisQuery) (metrics.Analysis, error) {
		reads++
		return metrics.Analysis{Schema: 1}, nil
	})
	s.now = func() time.Time { return now } // now moves below
	h := s.Handler()
	path := "/api/dashboard/export?format=json"
	if w := localTestRequest(h, http.MethodGet, path, "", "127.0.0.1:43210", "", nil); w.Code != http.StatusForbidden || reads != 0 {
		t.Fatalf("no cookie: %d", w.Code)
	}
	cookie := openLocalDashboard(t, h)
	if w := localTestRequest(h, http.MethodGet, path, "", "127.0.0.1:43210", "", cookie); w.Code != http.StatusOK || reads != 1 {
		t.Fatalf("local session: %d %s", w.Code, w.Body)
	}
	if w := localTestRequest(h, http.MethodGet, path, "", "127.0.0.1:43210", "http://localhost:9000", cookie); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin: %d", w.Code)
	}
	now = now.Add(localSessionTTL + time.Second)
	if w := localTestRequest(h, http.MethodGet, path, "", "127.0.0.1:43210", "", cookie); w.Code != http.StatusForbidden || reads != 1 {
		t.Fatalf("expired session: %d reads=%d", w.Code, reads)
	}
}

func TestDashboardAnalysisStopsWhenTheClientLeaves(t *testing.T) {
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	started, stopped := make(chan struct{}), make(chan error, 1)
	s := analysisServer(t, now, func(ctx context.Context, _ metrics.AnalysisQuery) (metrics.Analysis, error) {
		close(started)
		<-ctx.Done()
		stopped <- ctx.Err()
		return metrics.Analysis{}, ctx.Err()
	})
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/dashboard/export?format=csv", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("X-Telegram-Init-Data", sign(t, fakeToken, fields(42, now)))
	r.Header.Set("Tailscale-User-Login", "owner@example.test")
	go func() { <-started; cancel() }()
	if response, err := http.DefaultClient.Do(r); err == nil {
		response.Body.Close()
		t.Fatal("the cancelled request got a response")
	}
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read went on after the client left")
	}
}

func openLocalDashboard(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	opened := localTestRequest(h, http.MethodPost, "/api/local/dashboard/open", "", "127.0.0.1:43210", "", nil)
	var launch struct{ Ticket string }
	if err := json.Unmarshal(opened.Body.Bytes(), &launch); err != nil {
		t.Fatal(err)
	}
	redeemed := localTestRequest(h, http.MethodPost, "/api/local/redeem", `{"ticket":"`+launch.Ticket+`"}`, "127.0.0.1:43210", "http://"+localTestHost, nil)
	cookies := redeemed.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("local session: %d %s", redeemed.Code, redeemed.Body)
	}
	return cookies[0]
}
