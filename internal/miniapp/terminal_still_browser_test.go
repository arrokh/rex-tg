//go:build browser

package miniapp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// With the phone's keyboard open, the page shows only the end of the pane. A
// program that draws moves the cursor all the time. The page went up and down with
// it, which looked like flashes.
func TestTerminalIsStillWhileTheAgentDraws(t *testing.T) {
	ft := &fakeTerminal{events: make(chan TerminalEvent, 64)}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		return Page{Kind: KindScreen, Title: "api", Thread: 7}, id == "sc"
	}, nil).WithLaunch(&fakeLauncher{}, func(k string) bool { return k == testKey }).
		WithTailnetOnly(true).WithLogins(&fakeLogins{allow: map[string]bool{"me@example.com": true}}).WithTerminal(ft, "mac.example.ts.net:8443")
	handler := s.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Tailscale-User-Login", "me@example.com")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	b := newPhone(t)
	b.ab("", "open", server.URL+"/app?p=sc&k="+testKey)
	b.wait("!!window.rexTerminal")
	ft.events <- TerminalEvent{Seed: []byte("ready\r\n")}
	b.wait(`document.body.textContent.includes("Live")`)
	ft.mu.Lock()
	cols, rows := ft.cols, ft.rows
	ft.mu.Unlock()
	ft.events <- TerminalEvent{Cols: cols, Rows: rows}
	ft.events <- TerminalEvent{Data: []byte("\x1b[2J\x1b[H" + strings.Repeat("line\r\n", rows-3) + "one\r\n> \r\nstatus\x1b[1A\x1b[3G")}
	b.eval(`document.querySelector(".terminal-box textarea").focus(); true`)
	up := rows - 4
	ft.events <- TerminalEvent{Data: []byte(fmt.Sprintf("\x1b[%dA\rup", up))}
	b.wait(`window.rexTerminal.buffer.active.cursorY < 5`)
	b.ab("", "set", "viewport", "390", "500") // the keyboard comes while the program draws above
	b.wait(`document.querySelector(".terminal-bar").classList.contains("above-keyboard")`)
	ft.events <- TerminalEvent{Data: []byte(fmt.Sprintf("\x1b[%dB\x1b[3G", up))}
	b.wait(`(() => { const e = document.querySelector(".terminal-box"); return e.scrollTop > 0 && e.scrollTop >= e.scrollHeight - e.clientHeight - 1 })()`)
	const atCursor = `(() => { const a = document.querySelector(".terminal-box textarea").getBoundingClientRect(), r = document.querySelector(".xterm-rows").getBoundingClientRect(), t = window.rexTerminal, c = t.buffer.active; return Math.abs(a.top - r.top - c.cursorY * r.height / t.rows) < 2 && Math.abs(a.left - r.left - c.cursorX * r.width / t.cols) < 2 })()`
	b.wait(atCursor) // iOS shows its own cursor there
	b.eval(`window.__moves = 0; window.__field = 0; (() => { const e = document.querySelector(".terminal-box"), a = e.querySelector("textarea"); let was = e.scrollTop, at = a.getBoundingClientRect().top;
		const look = () => { const now = e.scrollTop, y = a.getBoundingClientRect().top; if (now !== was) { __moves++; was = now; } if (y !== at) { __field++; at = y; } requestAnimationFrame(look); }; look(); })(); true`)
	for i := range 20 { // the program goes up, draws, and comes back, over two messages
		ft.events <- TerminalEvent{Data: []byte(fmt.Sprintf("\x1b[%dA\rframe %d ", up, i))}
		time.Sleep(30 * time.Millisecond)
		ft.events <- TerminalEvent{Data: []byte(fmt.Sprintf("\x1b[%dB\x1b[3G", up))}
		time.Sleep(30 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	b.check("the page and its text field stand still", `__moves === 0 && __field === 0`)
	ft.events <- TerminalEvent{Data: []byte(fmt.Sprintf("\x1b[%dA", up))}
	b.wait(`document.querySelector(".terminal-box").scrollTop < 40`) // a cursor that stays away is shown
	b.wait(atCursor)
}
