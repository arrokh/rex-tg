//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"rex-tg/internal/config"
	"rex-tg/internal/rex"
)

// termPage is a page's side of the Terminal.
type termPage struct {
	t    *testing.T
	ws   *websocket.Conn
	msgs chan map[string]any // text messages
	out  chan string         // output, the seed included
}

func (p *termPage) say(m map[string]any) {
	p.t.Helper()
	b, _ := json.Marshal(m)
	if err := p.ws.Write(context.Background(), websocket.MessageText, b); err != nil {
		p.t.Fatal(err)
	}
}

func (p *termPage) typeKeys(s string) string {
	p.t.Helper()
	if err := p.ws.Write(context.Background(), websocket.MessageBinary, []byte(s)); err != nil {
		p.t.Fatal(err)
	}
	return fmt.Sprint(p.wait("input", nil)["result"])
}

// wait returns the next message of a type for which ok is true.
func (p *termPage) wait(kind string, ok func(map[string]any) bool) map[string]any {
	p.t.Helper()
	limit := time.After(15 * time.Second)
	for {
		select {
		case m, open := <-p.msgs:
			if !open {
				p.t.Fatalf("the Terminal closed while waiting for %q", kind)
			}
			if m["type"] == kind && (ok == nil || ok(m)) {
				return m
			}
		case <-limit:
			p.t.Fatalf("no %q message", kind)
		}
	}
}

func (p *termPage) waitOutput(what string) {
	p.t.Helper()
	limit, all := time.After(15*time.Second), ""
	for !strings.Contains(all, what) {
		select {
		case s := <-p.out:
			all += s
		case <-limit:
			p.t.Fatalf("no %q in the output: %q", what, all)
		}
	}
}

// TestTerminal opens the Mini App's Terminal on a real pane, through a stand-in
// for tailscale serve: the pane takes the page's size, output and typing work,
// the answer comes to the topic, and typing ends when the agent stops.
func TestTerminal(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	var login atomic.Value
	login.Store("me@example.com")
	target, _ := url.Parse("http://" + addr)
	proxy := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = r.In.Host
		r.Out.Header.Set("Tailscale-User-Login", login.Load().(string))
	}})
	t.Cleanup(proxy.Close)

	exit := filepath.Join(t.TempDir(), "exit")
	tg, sock, project := newEnvWith(t, "term", func(c *config.Config) {
		c.MiniApp.Listen, c.MiniApp.URL, c.MiniApp.TailnetOnly = addr, "https://mac.example.ts.net:8443", true
	}, "-seed", "earlier turn", "-exit-file", exit)
	tg.PushMessage(chatID, 0, ownerID, "/new pi "+project)
	thread := waitTopics(t, tg, 1)

	var key, topic string
	keyRe := regexp.MustCompile(`app\?k=([0-9a-f]{64})&go=screen&t=(\d+)`)
	eventually(t, 20*time.Second, "the keyboard's key", func() bool {
		for _, c := range tg.Calls("sendMessage") {
			if m := keyRe.FindStringSubmatch(fmt.Sprint(c.Params["reply_markup"])); m != nil {
				key, topic = m[1], m[2]
			}
		}
		return key != ""
	})
	ask := func(method, path string, out any) int {
		req, _ := http.NewRequest(method, proxy.URL+path, nil)
		req.Header.Set("X-Rex-Key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		_ = json.NewDecoder(resp.Body).Decode(out)
		return resp.StatusCode
	}
	var page struct {
		Page string `json:"page"`
	}
	eventually(t, 20*time.Second, "the Terminal page", func() bool {
		return ask("GET", "/api/launch?go=screen&t="+topic, &page) == http.StatusOK && page.Page != ""
	})

	open := func() *termPage {
		var ticket struct {
			Ticket string `json:"ticket"`
		}
		if code := ask("POST", "/api/terminal?id="+page.Page, &ticket); code != http.StatusOK {
			t.Fatalf("ticket: %d", code)
		}
		ws, _, err := websocket.Dial(context.Background(), strings.Replace(proxy.URL, "http", "ws", 1)+"/api/terminal/ws",
			&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://mac.example.ts.net:8443"}}})
		if err != nil {
			t.Fatal(err)
		}
		ws.SetReadLimit(4 << 20)
		t.Cleanup(func() { _ = ws.CloseNow() })
		p := &termPage{t: t, ws: ws, msgs: make(chan map[string]any, 256), out: make(chan string, 1024)}
		go func() {
			defer close(p.msgs)
			for {
				kind, b, err := ws.Read(context.Background())
				if err != nil {
					return
				}
				if kind == websocket.MessageBinary {
					p.out <- string(b)
					continue
				}
				var m map[string]any
				if json.Unmarshal(b, &m) == nil {
					p.msgs <- m
				}
			}
		}()
		p.say(map[string]any{"ticket": ticket.Ticket, "cols": 47, "rows": 31})
		return p
	}

	rx := rex.New(rexBin, rex.WithServer("unix://"+sock))
	paneSize := func() string {
		ss, err := rx.Sessions(context.Background())
		if err != nil || len(ss) == 0 {
			return ""
		}
		out, _ := rexCmd(sock, "block", "call", "-s", ss[0].ID, "size").Output()
		var z struct{ Columns, Rows int }
		_ = json.Unmarshal(out, &z)
		return fmt.Sprintf("%dx%d", z.Columns, z.Rows)
	}
	before := paneSize()
	p := open()
	p.waitOutput("dummy pi ready")
	eventually(t, 10*time.Second, "the pane at the page's size", func() bool { return paneSize() == "47x31" })
	p.say(map[string]any{"type": "size", "cols": 60, "rows": 20})
	eventually(t, 10*time.Second, "the pane at the new size", func() bool { return paneSize() == "60x20" })

	// Typed keys reach the agent once and in order, and the topic shows the
	// prompt and the answer: nothing is held as "In use on the Mac".
	if got := p.typeKeys("\x1a"); got != "refused" {
		t.Errorf("Ctrl+Z: %s, want refused", got)
	}
	for _, r := range "typed in the terminal" {
		if got := p.typeKeys(string(r)); got != "typed" {
			t.Fatalf("key %q: %s", r, got)
		}
	}
	p.typeKeys("\r")
	eventually(t, 30*time.Second, "the answer in the topic", func() bool {
		return botMessageContaining(tg, chatID, thread, "ECHO: typed in the terminal") != nil
	})
	if botMessageContaining(tg, chatID, thread, "You (in the Terminal): typed in the terminal") == nil {
		t.Error("the topic does not show the prompt")
	}
	if botMessageContaining(tg, chatID, thread, "In use on the Mac") != nil {
		t.Error("the topic counts the Terminal as the Mac")
	}

	// A ticket works once, and not for another login.
	login.Store("other@example.com")
	var refused map[string]any
	if code := ask("POST", "/api/terminal?id="+page.Page, &refused); code != http.StatusForbidden {
		t.Errorf("another login: %d", code)
	}
	login.Store("me@example.com")

	// The agent stops: the screen stays, and typing ends.
	if err := os.WriteFile(exit, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p.wait("lock", func(m map[string]any) bool { return strings.Contains(fmt.Sprint(m["reason"]), "agent stopped") })
	if got := p.typeKeys("ls\r"); got != "refused" {
		t.Errorf("keys after the agent stopped: %s", got)
	}

	// No window shows the pane, so nothing but rex-tg gives it its size back:
	// when the page hides, and when it closes.
	p.say(map[string]any{"type": "release"})
	eventually(t, 10*time.Second, "the pane's own size while the page is hidden", func() bool { return paneSize() == before })
	p.say(map[string]any{"type": "size", "cols": 60, "rows": 20})
	eventually(t, 10*time.Second, "the page's size again", func() bool { return paneSize() == "60x20" })
	p.ws.CloseNow()
	eventually(t, 10*time.Second, "the pane's own size after the page closed", func() bool { return paneSize() == before })
}
