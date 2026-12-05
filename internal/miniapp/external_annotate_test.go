package miniapp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExternalAnnotatePrerendersForOwnerAndAllowsOnlyScopedReads(t *testing.T) {
	s, fc, _, fa := newKeyServer(t)
	h := s.WithTailnetOnly(true).WithLogins(&fakeLogins{allow: map[string]bool{"owner@example.com": true}}).Handler()
	request := func(method, path, login string, headers ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		if login != "" {
			r.Header.Set("Tailscale-User-Login", login)
		}
		for i := 0; i < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const owner = "owner@example.com"
	const open = "/app?p=an1&from=external-annotate"
	w := request("GET", open, owner)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `data-initial-annotate=`) || !strings.Contains(body, `<strong>done</strong>`) ||
		!strings.Contains(body, `&lt;b&gt;tag&lt;/b&gt;`) || strings.Contains(body, telegramWebAppScript) ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" || fa.conv != 5 {
		t.Fatalf("missing protected server-rendered answer: code=%d, conv=%d", w.Code, fa.conv)
	}
	for _, tc := range []struct {
		name, method, path, login string
		headers                   []string
		status                    int
	}{
		{"no tailnet", "GET", open, "", nil, 403},
		{"another login", "GET", open, "other@example.com", nil, 404},
		{"Funnel", "GET", open, owner, []string{"Tailscale-Funnel-Request", "1"}, 403},
		{"wrong kind", "GET", "/app?p=a1&from=external-annotate", owner, nil, 404},
		{"key in URL", "GET", open + "&k=" + testKey, owner, nil, 404},
		{"pagination", "GET", "/api/annotate?id=an1&before=9", owner, []string{externalAnnotateHeader, "1"}, 200},
		{"list for wrong kind", "GET", "/api/annotate?id=a1", owner, []string{externalAnnotateHeader, "1"}, 403},
		{"list for wrong login", "GET", "/api/annotate?id=an1", "other@example.com", []string{externalAnnotateHeader, "1"}, 403},
		{"marker and key", "GET", "/api/annotate?id=an1", owner, []string{externalAnnotateHeader, "1", "X-Rex-Key", testKey}, 403},
		{"two modes", "GET", "/api/annotate?id=an1", owner, []string{externalAnnotateHeader, "1", externalAnswerHeader, "1"}, 403},
		{"send", "POST", "/api/annotate/send?id=an1", owner, []string{externalAnnotateHeader, "1"}, 403},
		{"draft", "POST", "/api/annotate/draft?id=an1", owner, []string{externalAnnotateHeader, "1"}, 403},
		{"bookmark", "POST", "/api/annotate/bookmark?id=an1", owner, []string{externalAnnotateHeader, "1"}, 403},
		{"control", "POST", "/api/control/do?id=c1", owner, []string{externalAnnotateHeader, "1"}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := request(tc.method, tc.path, tc.login, tc.headers...).Code; got != tc.status {
				t.Errorf("status=%d, want %d", got, tc.status)
			}
		})
	}
	if fa.before != 9 || len(fa.drafts) != 0 || len(fa.bookmarkCall) != 0 || len(fc.did) != 0 {
		t.Fatal("pagination did not reach the expected cursor or a mutation reached an adapter")
	}
}
