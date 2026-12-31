package miniapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type fakeTerminal struct {
	mu     sync.Mutex
	did    []string
	result InputResult
	lock   string
	events chan TerminalEvent

	cols, rows int // the last size
}

func (f *fakeTerminal) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.did = append(f.did, s)
}
func (f *fakeTerminal) Events() <-chan TerminalEvent { return f.events }
func (f *fakeTerminal) Resize(cols, rows int) error {
	f.note("size")
	f.mu.Lock()
	f.cols, f.rows = cols, rows
	f.mu.Unlock()
	return nil
}
func (f *fakeTerminal) Release()     { f.note("release") }
func (f *fakeTerminal) Lock() string { return f.lock }
func (f *fakeTerminal) AnswerNote(key, label string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.did = append(f.did, "note "+key+" "+label)
	return ""
}
func (f *fakeTerminal) Input(data string) InputResult {
	f.note("type " + data)
	return f.result
}
func (f *fakeTerminal) Close() { f.note("close") }
func (f *fakeTerminal) OpenTerminal(_ context.Context, p Page, cols, rows int) (Terminal, error) {
	f.note("open " + p.Title)
	f.mu.Lock()
	f.cols, f.rows = cols, rows
	f.mu.Unlock()
	return f, nil
}

func terminalServer(t *testing.T) (*Server, *fakeTerminal, *atomic.Int64, caller) {
	t.Helper()
	owner := &atomic.Int64{}
	owner.Store(42)
	pages := map[string]Page{"sc": {Kind: KindScreen, Title: "api", Thread: 7}, "a1": {Kind: KindAnswer}}
	ft := &fakeTerminal{events: make(chan TerminalEvent, 8)}
	fl := &fakeLogins{allow: map[string]bool{"me@example.com": true}}
	s := New(fakeToken, owner.Load, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithLaunch(&fakeLauncher{}, func(k string) bool { return k == testKey }).
		WithTailnetOnly(true).WithLogins(fl).WithTerminal(ft, "mac.example.ts.net:8443")
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return s, ft, owner, caller{t, srv.URL}
}

func dialTerminal(t *testing.T, c caller, origin string) (*websocket.Conn, error) {
	t.Helper()
	ws, _, err := websocket.Dial(context.Background(), strings.Replace(c.url, "http", "ws", 1)+"/api/terminal/ws",
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}, "Tailscale-User-Login": {"me@example.com"}}})
	if err == nil {
		t.Cleanup(func() { _ = ws.CloseNow() })
	}
	return ws, err
}

func nextMessage(t *testing.T, ws *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := ws.Read(ctx)
	if err != nil {
		return "closed"
	}
	return string(b)
}

func sendMessage(t *testing.T, ws *websocket.Conn, kind websocket.MessageType, s string) {
	t.Helper()
	if err := ws.Write(context.Background(), kind, []byte(s)); err != nil {
		t.Fatal(err)
	}
}

// Only the owner's own Tailscale login gets a ticket.
func TestTerminalTicketNeedsTheOwnersLogin(t *testing.T) {
	s, _, _, c := terminalServer(t)
	signed := sign(t, fakeToken, fields(42, time.Now()))
	for _, x := range []struct {
		what, page string
		headers    map[string]string
		want       int
	}{
		{"the owner's key and login", "sc", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com"}, 200},
		{"the owner's signature and login", "sc", map[string]string{"X-Telegram-Init-Data": signed, "Tailscale-User-Login": "me@example.com"}, 200},
		{"the owner's signature, an unknown login", "sc", map[string]string{"X-Telegram-Init-Data": signed, "Tailscale-User-Login": "other@example.com"}, 403},
		{"another login with the key", "sc", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "other@example.com"}, 403},
		{"a login alone", "sc", map[string]string{"Tailscale-User-Login": "me@example.com"}, 403},
		{"through Funnel", "sc", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com", "Tailscale-Funnel-Request": "?1"}, 403},
		{"another kind of page", "a1", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com"}, 404},
	} {
		if code, _ := c.do("POST", "/api/terminal?id="+x.page, x.headers, ""); code != x.want {
			t.Errorf("%s: %d, want %d", x.what, code, x.want)
		}
	}
	s.WithTailnetOnly(false)
	r := httptest.NewRequest("POST", "/api/terminal?id=sc", nil)
	r.Header.Set("X-Rex-Key", testKey)
	r.Header.Set("Tailscale-User-Login", "me@example.com") // anyone could set it now
	if s.terminalOK(r) {
		t.Error("the Terminal opens without tailnet_only")
	}
}

func TestTerminalSocket(t *testing.T) {
	_, ft, owner, c := terminalServer(t)
	ticket := func() string {
		_, body := c.do("POST", "/api/terminal?id=sc", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com"}, "")
		v, _ := body["ticket"].(string)
		return v
	}
	const origin = "https://mac.example.ts.net:8443"
	hello := func(ticket string) string {
		b, _ := json.Marshal(terminalIn{Ticket: ticket, Cols: 47, Rows: 30})
		return string(b)
	}
	if _, err := dialTerminal(t, c, "https://evil.example"); err == nil {
		t.Error("another origin connected")
	}
	first := ticket()
	ws, err := dialTerminal(t, c, origin)
	if err != nil {
		t.Fatal(err)
	}
	sendMessage(t, ws, websocket.MessageText, hello(first))
	if got := nextMessage(t, ws); got != `{"type":"lock"}` {
		t.Fatalf("first message %s", got)
	}
	again, err := dialTerminal(t, c, origin)
	if err != nil {
		t.Fatal(err)
	}
	sendMessage(t, again, websocket.MessageText, hello(first))
	if got := nextMessage(t, again); got != "closed" {
		t.Errorf("a used ticket: %s", got)
	}

	ft.events <- TerminalEvent{Cols: 47, Rows: 30}
	ft.events <- TerminalEvent{Seed: []byte("screen")}
	ft.events <- TerminalEvent{Data: []byte("more")}
	for _, want := range []string{`{"type":"size","cols":47,"rows":30}`, `{"type":"seed"}`, "screen", "more"} {
		if got := nextMessage(t, ws); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	sendMessage(t, ws, websocket.MessageBinary, "l")
	sendMessage(t, ws, websocket.MessageText, `{"type":"size","cols":60,"rows":20}`)
	sendMessage(t, ws, websocket.MessageBinary, "s")
	sendMessage(t, ws, websocket.MessageText, `{"type":"release"}`)
	for range 2 {
		if got := nextMessage(t, ws); got != `{"type":"input","result":"typed"}` {
			t.Errorf("input: %s", got)
		}
	}

	// /rekey or unpair ends an open Terminal.
	owner.Store(0)
	if got := nextMessage(t, ws); got != "closed" {
		t.Errorf("after unpair: %s", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	want := []string{"open api", "type l", "size", "type s", "release", "close"}
	for {
		ft.mu.Lock()
		got := slices.Clone(ft.did)
		ft.mu.Unlock()
		if slices.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("did %q, want %q", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A page that lost its network does not answer pings: the pane is given back.
func TestTerminalEndsWithoutPongs(t *testing.T) {
	s, ft, _, c := terminalServer(t)
	s.terminalPing = 20 * time.Millisecond
	_, body := c.do("POST", "/api/terminal?id=sc", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com"}, "")
	ticket, _ := body["ticket"].(string)
	ws, err := dialTerminal(t, c, "https://mac.example.ts.net:8443")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(terminalIn{Ticket: ticket, Cols: 47, Rows: 30})
	sendMessage(t, ws, websocket.MessageText, string(b)) // and no read, so no pong
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		ft.mu.Lock()
		closed := slices.Contains(ft.did, "close")
		ft.mu.Unlock()
		if closed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the terminal stays open")
		}
	}
}
