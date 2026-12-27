package miniapp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalAttachTakesOnlyDirectLoopbackRequests(t *testing.T) {
	calls := 0
	h := New(fakeToken, func() int64 { return 42 }, nil, nil).WithTailnetOnly(true).
		WithAttach(func(_ context.Context, block string) (AttachResult, error) {
			calls++
			return AttachResult{Status: AttachExists, Name: block, Link: "l"}, nil
		}).Handler()
	for _, c := range []struct {
		desc, remote, block string
		header              [2]string
		want                int
	}{
		{"direct", "127.0.0.1:4000", "B1", [2]string{}, http.StatusOK},
		{"no block", "127.0.0.1:4000", "", [2]string{}, http.StatusBadRequest},
		{"remote", "192.0.2.44:4000", "B1", [2]string{}, http.StatusForbidden},
		{"a web page", "127.0.0.1:4000", "B1", [2]string{"Origin", "http://localhost:9000"}, http.StatusForbidden},
		{"through Tailscale", "127.0.0.1:4000", "B1", [2]string{"Tailscale-User-Login", "someone@example.com"}, http.StatusForbidden},
	} {
		before := calls
		req := httptest.NewRequest(http.MethodPost, "http://"+localTestHost+"/api/local/attach", nil)
		req.RemoteAddr = c.remote
		req.Header.Set(AttachBlockHeader, c.block)
		if c.header[0] != "" {
			req.Header.Set(c.header[0], c.header[1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != c.want || (calls > before) != (c.want == http.StatusOK) {
			t.Errorf("%s: %d after %d calls", c.desc, w.Code, calls-before)
		}
	}
}
