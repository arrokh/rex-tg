//go:build browser

package miniapp

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// Opt-in, like TestDashboardBrowser: it needs agent-browser and Chromium.
func TestTerminalTouchScroll(t *testing.T) {
	ft := &fakeTerminal{events: make(chan TerminalEvent, 8)}
	fl := &fakeLogins{allow: map[string]bool{"me@example.com": true}}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		return Page{Kind: KindScreen, Title: "api", Thread: 7}, id == "sc"
	}, nil).WithLaunch(&fakeLauncher{}, func(k string) bool { return k == testKey }).
		WithTailnetOnly(true).WithLogins(fl).WithTerminal(ft, "mac.example.ts.net:8443")
	handler := s.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Tailscale-User-Login", "me@example.com")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()

	b := newPhone(t)
	ab, eval, wait, check := b.ab, b.eval, b.wait, b.check
	typed := func() []string {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		return slices.DeleteFunc(slices.Clone(ft.did), func(s string) bool { return !strings.HasPrefix(s, "type ") })
	}

	ab("", "open", server.URL+"/app?p=sc&k="+testKey)
	wait("!!window.rexTerminal")
	var text strings.Builder
	for i := range 600 {
		fmt.Fprintf(&text, "line %d\r\n", i)
	}
	ft.events <- TerminalEvent{Seed: []byte(text.String())}
	wait("window.rexTerminal.buffer.active.baseY > 300 && !!document.querySelector('.xterm-rows span')")
	helper, err := os.ReadFile("testdata/terminal-touch.js")
	if err != nil {
		t.Fatal(err)
	}
	eval(string(helper) + "\ntrue")
	if shot := os.Getenv("TERMINAL_SHOT"); shot != "" {
		ab("", "screenshot", shot)
	}
	const y = "window.rexTerminal.buffer.active.viewportY"
	const base = "window.rexTerminal.buffer.active.baseY"

	check("the close button stays at the right edge while the keys scroll", `(()=>{const k=document.querySelector(".terminal-keys"),c=document.querySelector(".terminal-close"),at=()=>c.getBoundingClientRect(),was=at().right;k.scrollLeft=9999;const r=at(),e=document.elementFromPoint(r.left+r.width/2,r.top+r.height/2);const ok=k.scrollLeft>0&&r.right===was&&r.right<=innerWidth&&r.width>=44&&r.height>=44&&c.contains(e)&&k.getBoundingClientRect().right<=r.left;k.scrollLeft=0;return ok})()`)
	check("a touch on the text must not start on a row", `(()=>{const r=document.querySelector(".xterm-rows span").getBoundingClientRect();const e=document.elementFromPoint(r.left+2,r.top+2);return !e.closest(".xterm-rows")})()`)
	check("a tap must stay a click", `__touch(0).then(p => p === false)`)
	check("a drag must not click", `__touch(5, true)`)
	wait(y + " === " + base + " - 5") // goes on after the touched span is gone
	check("a rested finger has no momentum", `__sleep(300).then(() => `+y+` === `+base+` - 5)`)

	eval("__touch(5).then(() => true)")
	wait(y + " < " + base + " - 20")
	check("the touch that stops a flick must not click", `__touch(0)`)
	check("a new touch stops the momentum", `__sleep(50).then(async () => { const at = `+y+`; await __sleep(300); return `+y+` === at })`)

	ab("", "set", "media", "light", "reduced-motion")
	eval("window.rexTerminal.scrollToBottom(); true")
	wait(y + " === " + base)
	eval("__touch(5).then(() => true)")
	check("reduced motion has no momentum", `__sleep(400).then(() => `+y+` === `+base+` - 5)`)
	ab("", "set", "media", "light")
	eval("window.rexTerminal.scrollToBottom(); true")
	wait(y + " === " + base)
	check("a second finger must not scroll", `__second().then(() => `+y+` === `+base+`)`)

	// A flick goes on while the agent prints.
	eval(`window.__from = ` + base + `; window.__feed = setInterval(() => window.rexTerminal.write("more\r\n"), 5); __touch(5).then(() => true)`)
	check("momentum during output", `__sleep(1500).then(() => { clearInterval(window.__feed); return window.__from - `+y+` > 30 ? true : window.__from - `+y+` })`)
	eval("__touch(0).then(() => { window.rexTerminal.scrollToBottom(); return true })")
	wait(y + " === " + base)

	// The keyboard key shows and hides the keyboard. The page gets lower when the
	// phone's keyboard is there.
	const key = `document.querySelector(".terminal-keys button")`
	const focused = `document.activeElement === document.querySelector(".terminal-box textarea")`
	tap := func() {
		eval(key + `.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true })); ` + key + `.click(); true`)
	}
	pressed := func(want string) { t.Helper(); wait(key + `.getAttribute("aria-pressed") === "` + want + `"`) }
	// gap is the room below the keys, where a phone has its home indicator.
	const gap = `Math.round(innerHeight - document.querySelector(".terminal-close").getBoundingClientRect().bottom)`
	fits := `document.querySelector(".terminal-bar").getBoundingClientRect().bottom <= innerHeight + 0.5`
	pressed("false")
	check("without an inset the keys must stand above the home indicator", gap+" === 34 || "+gap)
	eval(`document.documentElement.style.setProperty("--sai-bottom", "40px"); true`)
	check("a larger inset counts", gap+" === 46 || "+gap)
	eval(`document.documentElement.style.setProperty("--sai-bottom", "0px"); true`)
	tap()
	check("the first tap must focus the terminal", focused)
	check("the keys must not move with the focus alone", gap+" === 34 || "+gap)
	ab("", "set", "viewport", "390", "500")
	pressed("true")
	wait(gap + " === 6") // right above the keyboard
	eval(`document.documentElement.style.setProperty("--sai-bottom", "40px"); true`)
	check("no inset above the keyboard", gap+" === 6 || "+gap)
	eval(`document.documentElement.style.setProperty("--sai-bottom", "0px"); true`)
	tap()
	check("the second tap must hide the keyboard", "!("+focused+")")
	pressed("false")
	ab("", "set", "viewport", "390", "844")
	wait(gap + " === 34 && " + fits)
	tap()
	check("the third tap must show it again", focused)
	pressed("false") // the page did not get lower: the phone hid the keyboard but kept the focus
	tap()
	check("a tap must ask for the keyboard again", focused)
	check("a kept focus without the keyboard leaves the keys high", gap+" === 34 || "+gap)
	eval("document.activeElement.blur(); true")
	// The phone is turned while the keyboard is there: the key still hides it.
	tap()
	ab("", "set", "viewport", "390", "500")
	pressed("true")
	ab("", "set", "viewport", "844", "190")
	eval("new Promise(r => setTimeout(() => r(true), 900))")
	pressed("true")
	tap()
	check("a tap after turning the phone must hide the keyboard", "!("+focused+")")
	ab("", "set", "viewport", "390", "844")

	ft.events <- TerminalEvent{Data: []byte("\x1b[?1049h\x1b[Hfull screen")}
	wait("window.rexTerminal.buffer.active.type === 'alternate' && !!document.querySelector('.xterm-rows span')")
	eval("__touch(5).then(() => true)")
	eval("__touch(-5).then(() => __sleep(300)).then(() => true)")
	if got := typed(); len(got) != 0 {
		t.Fatalf("a drag in a full-screen program sent %q", got)
	}

	// X10 mouse mode reports presses only, so a drag must stay silent there too.
	ft.events <- TerminalEvent{Data: []byte("\x1b[?9h\x1b[Hx10 mouse")}
	wait("window.rexTerminal.modes.mouseTrackingMode === 'x10' && !!document.querySelector('.xterm-rows span')")
	eval("__touch(5).then(() => __sleep(300)).then(() => true)")
	if got := typed(); len(got) != 0 {
		t.Fatalf("a drag in X10 mouse mode sent %q", got)
	}

	ft.events <- TerminalEvent{Data: []byte("\x1b[?9l\x1b[?1000h\x1b[?1006h\x1b[Hmouse")}
	wait("window.rexTerminal.modes.mouseTrackingMode !== 'none' && !!document.querySelector('.xterm-rows span')")
	eval("__touch(5).then(() => __sleep(400)).then(() => true)")
	got := typed()
	if len(got) != 5 {
		t.Fatalf("5 line heights in mouse mode sent %d inputs: %q", len(got), got)
	}
	for _, in := range got {
		if !strings.HasPrefix(in, "type \x1b[<64;") {
			t.Fatalf("not a wheel step up: %q", in)
		}
	}

	ft.lock = "The agent has stopped."
	ft.events <- TerminalEvent{Data: []byte("x")}
	wait("document.querySelector('.terminal-keys button').disabled")
	check("a lock must not turn off the close button", `!document.querySelector(".terminal-close").disabled`)
	eval(`setTimeout(() => document.querySelector(".terminal-close").click(), 50); true`)
	wait("!window.rexTerminal") // a browser goes back to the page before
}

// phone is Chromium with the size and the touch of a phone.
type phone struct {
	t       *testing.T
	session string
}

func newPhone(t *testing.T) *phone {
	b := &phone{t, "miniapp-" + rand.Text()}
	t.Cleanup(func() {
		if out, err := b.run("", "close"); err != nil {
			t.Errorf("browser cleanup: %v %s", err, out)
		}
	})
	b.ab("", "set", "device", "iPhone 14")
	return b
}

func (b *phone) run(input string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agent-browser", append([]string{"--session", b.session, "--engine", "chrome", "--init-script", "testdata/touch-screen.js"}, args...)...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (b *phone) ab(input string, args ...string) string {
	b.t.Helper()
	out, err := b.run(input, args...)
	if err != nil {
		b.t.Fatalf("agent-browser %s: %v\n%s", args[0], err, out)
	}
	return out
}

func (b *phone) eval(js string) string { b.t.Helper(); return b.ab(js, "eval", "--stdin") }
func (b *phone) wait(js string)        { b.t.Helper(); b.ab("", "wait", "--fn", js) }
func (b *phone) check(what, js string) {
	b.t.Helper()
	if got := b.eval(js); got != "true" {
		b.t.Fatalf("%s: %s", what, got)
	}
}

// Press and hold on Review sends the notes at once; a short press opens the
// sheet and sends nothing.
func TestAnnotateHoldToSend(t *testing.T) {
	fc := &fakeControl{}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		return Page{Kind: KindAnnotate, Title: "api", Thread: 7, Conv: 5}, id == "an1"
	}, nil).WithControl(fc, t.TempDir()).
		WithLaunch(&fakeLauncher{}, func(k string) bool { return k == testKey }).
		WithAnnotate(&fakeAnnotations{}).WithTailnetOnly(true).
		WithLogins(&fakeLogins{allow: map[string]bool{"me@example.com": true}})
	handler := s.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Tailscale-User-Login", "me@example.com")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	b := newPhone(t)
	const review = `document.querySelector(".abar .btn.primary")`
	b.ab("", "open", server.URL+"/app?p=an1&k="+testKey)
	b.wait("!!" + review)
	b.eval(`localStorage.setItem("rex-tg.annotate.an1", JSON.stringify({notes:[{id:"n1",item:1,at:"Jan 2 10:00",ord:0,ts:1,quote:"Synthetic answer",note:"Fix this"}],msg:""})); true`)
	b.ab("", "reload")
	b.wait("!!" + review + ` && document.querySelector(".acount").textContent === "1 note"`)
	b.eval(`window.__press = async (ms, moved) => { const b = ` + review + `, r = b.getBoundingClientRect(), x = r.left + 20, y = r.top + 20;
		const send = (type, x) => b.dispatchEvent(new PointerEvent(type, { pointerId: 1, isPrimary: true, pointerType: "touch", button: 0, clientX: x, clientY: y, bubbles: true, cancelable: true }));
		send("pointerdown", x);
		if (moved) { send("pointermove", x + 40); }
		await new Promise(r => setTimeout(r, ms));
		send("pointerup", x);
		b.click();
		return true; }; true`)
	open := `!!document.querySelector(".drawer-sheet[data-open]")`

	b.eval("__press(100).then(() => new Promise(r => setTimeout(r, 900)))") // longer than a hold
	b.wait(open)
	if len(fc.did) != 0 {
		t.Fatalf("a short press sent %+v", fc.did)
	}
	b.eval(`document.querySelector('.drawer-sheet[data-open] .nhead button[aria-label="Close"]').click(); true`)
	b.wait("!" + open)
	b.eval("__press(900, true)") // the finger slid away: no hold, so the press opens the sheet
	b.wait(open)
	if len(fc.did) != 0 {
		t.Fatalf("a press that moved sent %+v", fc.did)
	}
	b.eval(`document.querySelector('.drawer-sheet[data-open] .nhead button[aria-label="Close"]').click(); true`)
	b.wait("!" + open)

	b.eval("__press(900)")
	b.wait(`document.querySelector(".acount").textContent === "0 notes"`)
	b.wait("!" + open)
	b.eval(review + ".click(); true") // the hold's own click is used up: the next one works
	b.wait(open)
	b.eval(`document.querySelector('.drawer-sheet[data-open] .nhead button[aria-label="Close"]').click(); true`)
	b.wait("!" + open)
	if len(fc.did) != 1 || fc.did[0].Op != OpNotes || !strings.Contains(fc.did[0].Text, "Fix this") {
		t.Fatalf("a hold sent %+v", fc.did)
	}
	b.eval("__press(900)") // nothing to send: the sheet opens
	b.wait(open)
	if len(fc.did) != 1 {
		t.Fatalf("a hold without notes sent %+v", fc.did)
	}
}
