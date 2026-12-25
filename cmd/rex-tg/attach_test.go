package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"rex-tg/internal/miniapp"
)

func TestAttach(t *testing.T) {
	cases := []struct {
		desc, block, body string
		status, exit      int
		want              string // in stdout for exit 0, else in stderr
		calls             int
	}{
		{"made", "B1", `{"status":"created","name":"app","link":"https://t.me/b/5"}`, 200, 0, "Created the Telegram topic \"app\"", 1},
		{"exists", "B1", `{"status":"exists","name":"app","link":"https://t.me/b/5"}`, 200, 0, "Already attached to the Telegram topic \"app\"", 1},
		{"refused", "B1", `{"error":"That topic was deleted."}`, 409, 1, "That topic was deleted.", 1},
		{"an older daemon", "B1", "404 page not found", 404, 1, "older than this command", 1},
		{"a broken answer", "B1", "{", 200, 1, "Look in Telegram before you try again", 1},
		{"outside Rex", "", "", 200, 1, "not a Rex pane", 0},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/api/local/attach" || r.Header.Get(miniapp.AttachBlockHeader) != c.block {
					t.Errorf("request %s %s, block %q", r.Method, r.URL.Path, r.Header.Get(miniapp.AttachBlockHeader))
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			te := newTestEnv(t)
			configureLocalOpen(te, strings.TrimPrefix(srv.URL, "http://"))
			te.Env.Getenv = func(k string) string {
				if k == "REX_BLOCK" {
					return c.block
				}
				return ""
			}
			code := te.run("attach")
			out := te.stdout.String()
			if c.exit != 0 {
				out = te.stderr.String()
			}
			if code != c.exit || !strings.Contains(out, c.want) || calls != c.calls {
				t.Errorf("exit %d, %d calls, output %q", code, calls, out)
			}
		})
	}
}
