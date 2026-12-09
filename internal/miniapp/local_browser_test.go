package miniapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const localTestHost = "127.0.0.1:8770"

type localTestLauncher struct {
	exactCalls int
	thread     int64
	conv       int64
}

func (l *localTestLauncher) Launch(_ context.Context, view string, thread int64) LaunchResult {
	if view == ViewPanel && thread == 0 {
		return LaunchResult{Page: "c1"}
	}
	return LaunchResult{Page: "an1"}
}

func (l *localTestLauncher) LaunchAnnotateExact(_ context.Context, thread, conv int64) (LaunchResult, error) {
	l.exactCalls++
	l.thread, l.conv = thread, conv
	return LaunchResult{Page: "an1"}, nil
}

func localTestRequest(h http.Handler, method, path, body, remote, origin string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://"+localTestHost+path, strings.NewReader(body))
	req.Host = localTestHost
	req.RemoteAddr = remote
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestLocalBoardOneTimeTicketAndExactPromptBinding(t *testing.T) {
	pages := map[string]Page{
		"c1":  {Kind: KindControl, Title: "rex-tg"},
		"an1": {Kind: KindAnnotate, Title: "api", Thread: 7, Conv: 5},
	}
	fc, fl := &fakeControl{}, &localTestLauncher{}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithControl(fc, t.TempDir()).
		WithLaunch(fl, func(string) bool { return false }).
		WithAnnotate(&fakeAnnotations{}).
		WithTailnetOnly(true)
	h := s.Handler()

	opened := localTestRequest(h, http.MethodPost, "/api/local/open", "", "127.0.0.1:43210", "", nil)
	if opened.Code != http.StatusOK || opened.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("local open: %d %v %s", opened.Code, opened.Header(), opened.Body)
	}
	var link struct {
		Page   string
		Ticket string
	}
	if err := json.Unmarshal(opened.Body.Bytes(), &link); err != nil || link.Page != "c1" || !isLocalToken(link.Ticket) {
		t.Fatalf("local launch link: %+v, %v", link, err)
	}

	origin := "http://" + localTestHost
	redeemed := localTestRequest(h, http.MethodPost, "/api/local/redeem", "{\"ticket\":\""+link.Ticket+"\"}", "127.0.0.1:43210", origin, nil)
	cookies := redeemed.Result().Cookies()
	if redeemed.Code != http.StatusOK || len(cookies) != 1 || cookies[0].Name != localCookieName ||
		!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Secure {
		t.Fatalf("local redeem: %d, cookies=%+v, body=%s", redeemed.Code, cookies, redeemed.Body)
	}
	cookie := cookies[0]

	page := localTestRequest(h, http.MethodGet, "/api/page?id=c1", "", "127.0.0.1:43210", "", cookie)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "\"kind\":\"control\"") {
		t.Fatalf("local session did not read its panel: %d %s", page.Code, page.Body)
	}
	state := localTestRequest(h, http.MethodGet, "/api/control?id=c1", "", "127.0.0.1:43210", "", cookie)
	var stateBody map[string]any
	if err := json.Unmarshal(state.Body.Bytes(), &stateBody); err != nil || state.Code != http.StatusOK || stateBody["can_send_prompts"] != true {
		t.Fatalf("local session capabilities: %d %v %s", state.Code, stateBody, state.Body)
	}

	launch := localTestRequest(h, http.MethodGet, "/api/launch?go=annotate&t=7&conv=5", "", "127.0.0.1:43210", "", cookie)
	var pageLink map[string]any
	if err := json.Unmarshal(launch.Body.Bytes(), &pageLink); err != nil || launch.Code != http.StatusOK ||
		pageLink["page"] != "an1" || fl.exactCalls != 1 || fl.thread != 7 || fl.conv != 5 {
		t.Fatalf("exact Annotate launch: %d %v launcher=%+v", launch.Code, pageLink, fl)
	}

	action := "{\"act\":\"0123456789abcdef\",\"text\":\"Run the checked test suite.\"}"
	sent := localTestRequest(h, http.MethodPost, "/api/annotate/send?id=an1", action, "127.0.0.1:43210", origin, cookie)
	if sent.Code != http.StatusOK || len(fc.did) != 1 || fc.did[0].Op != OpNotes ||
		fc.did[0].Thread != 7 || fc.did[0].Conv != 5 || fc.did[0].Text != "Run the checked test suite." {
		t.Fatalf("page-bound prompt: %d %s actions=%+v", sent.Code, sent.Body, fc.did)
	}

	replay := localTestRequest(h, http.MethodPost, "/api/local/redeem", "{\"ticket\":\""+link.Ticket+"\"}", "127.0.0.1:43210", origin, nil)
	if replay.Code != http.StatusForbidden {
		t.Errorf("the local ticket could be redeemed twice: %d %s", replay.Code, replay.Body)
	}
	remote := localTestRequest(h, http.MethodGet, "/api/page?id=c1", "", "192.0.2.44:43210", "", cookie)
	if remote.Code != http.StatusForbidden {
		t.Errorf("a loopback cookie worked remotely: %d %s", remote.Code, remote.Body)
	}
	wrongOrigin := localTestRequest(h, http.MethodPost, "/api/annotate/send?id=an1", action, "127.0.0.1:43210", "http://localhost:9000", cookie)
	if wrongOrigin.Code != http.StatusForbidden || len(fc.did) != 1 {
		t.Errorf("cross-origin local prompt: %d actions=%+v", wrongOrigin.Code, fc.did)
	}
}

func TestLocalBoardBootstrapRequiresDirectLoopbackAndFramesAreBlocked(t *testing.T) {
	s := New(fakeToken, func() int64 { return 42 }, nil, nil).WithTailnetOnly(true)
	h := s.Handler()

	open := localTestRequest(h, http.MethodPost, "/api/local/open", "", "192.0.2.44:43210", "", nil)
	if open.Code != http.StatusForbidden {
		t.Errorf("remote local-open request: %d", open.Code)
	}
	crossSite := localTestRequest(h, http.MethodPost, "/api/local/open", "", "127.0.0.1:43210", "http://localhost:9000", nil)
	if crossSite.Code != http.StatusForbidden {
		t.Errorf("cross-site local-open request: %d", crossSite.Code)
	}
	shell := localTestRequest(h, http.MethodGet, "/app?p=c1&tab=board&local=1", "", "127.0.0.1:43210", "", nil)
	if shell.Code != http.StatusOK || shell.Header().Get("X-Frame-Options") != "DENY" ||
		!strings.Contains(shell.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
		strings.Contains(shell.Header().Get("Content-Security-Policy"), "telegram.org") ||
		strings.Contains(shell.Body.String(), telegramWebAppScript) {
		t.Fatalf("local shell policy or scripts: %d %v", shell.Code, shell.Header())
	}
	unmarked := localTestRequest(h, http.MethodGet, "/app?p=c1", "", "127.0.0.1:43210", "", nil)
	if unmarked.Code != http.StatusForbidden {
		t.Errorf("a local browser bypassed tailnet-only without the local marker: %d", unmarked.Code)
	}

	crossSiteShellReq := httptest.NewRequest(http.MethodGet, "http://"+localTestHost+"/app?p=c1&local=1", nil)
	crossSiteShellReq.Host = localTestHost
	crossSiteShellReq.RemoteAddr = "127.0.0.1:43210"
	crossSiteShellReq.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, crossSiteShellReq)
	if w.Code != http.StatusForbidden {
		t.Errorf("cross-site navigation opened the local shell: %d", w.Code)
	}
}

func TestLocalBoardTicketsAndSessionsExpire(t *testing.T) {
	pages := map[string]Page{"c1": {Kind: KindControl, Title: "rex-tg"}}
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	fl := &localTestLauncher{}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithControl(&fakeControl{}, t.TempDir()).
		WithLaunch(fl, nil).
		WithTailnetOnly(true)
	s.now = func() time.Time { return now }
	h := s.Handler()

	opened := localTestRequest(h, http.MethodPost, "/api/local/open", "", "127.0.0.1:43210", "", nil)
	var link struct{ Ticket string }
	if err := json.Unmarshal(opened.Body.Bytes(), &link); err != nil || opened.Code != http.StatusOK {
		t.Fatalf("open: %d %s", opened.Code, opened.Body)
	}
	now = now.Add(localTicketTTL + time.Second)
	expiredTicket := localTestRequest(h, http.MethodPost, "/api/local/redeem", "{\"ticket\":\""+link.Ticket+"\"}", "127.0.0.1:43210", "http://"+localTestHost, nil)
	if expiredTicket.Code != http.StatusForbidden {
		t.Errorf("expired ticket: %d %s", expiredTicket.Code, expiredTicket.Body)
	}

	now = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	opened = localTestRequest(h, http.MethodPost, "/api/local/open", "", "127.0.0.1:43210", "", nil)
	if err := json.Unmarshal(opened.Body.Bytes(), &link); err != nil || opened.Code != http.StatusOK {
		t.Fatalf("second open: %d %s", opened.Code, opened.Body)
	}
	redeemed := localTestRequest(h, http.MethodPost, "/api/local/redeem", "{\"ticket\":\""+link.Ticket+"\"}", "127.0.0.1:43210", "http://"+localTestHost, nil)
	cookies := redeemed.Result().Cookies()
	if redeemed.Code != http.StatusOK || len(cookies) != 1 {
		t.Fatalf("second redeem: %d cookies=%+v body=%s", redeemed.Code, cookies, redeemed.Body)
	}
	now = now.Add(localSessionTTL + time.Second)
	expiredSession := localTestRequest(h, http.MethodGet, "/api/page?id=c1", "", "127.0.0.1:43210", "", cookies[0])
	if expiredSession.Code != http.StatusForbidden {
		t.Errorf("expired local session: %d %s", expiredSession.Code, expiredSession.Body)
	}
}
