//go:build browser

package miniapp

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

	check("the close button stays at the right edge while the keys scroll", `(()=>{const k=document.querySelector(".terminal-keys"),c=document.querySelector("[aria-label='Close the Terminal']"),at=()=>c.getBoundingClientRect(),was=at().right;k.scrollLeft=9999;const r=at(),e=document.elementFromPoint(r.left+r.width/2,r.top+r.height/2);const ok=k.scrollLeft>0&&r.right===was&&r.right<=innerWidth&&r.width>=44&&r.height>=44&&c.contains(e)&&k.getBoundingClientRect().right<=r.left;k.scrollLeft=0;return ok})()`)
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
	const gap = `Math.round(innerHeight - document.querySelector("[aria-label='Close the Terminal']").getBoundingClientRect().bottom)`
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
	check("a lock must not turn off the close button", `!document.querySelector("[aria-label='Close the Terminal']").disabled`)
	eval(`setTimeout(() => document.querySelector("[aria-label='Close the Terminal']").click(), 50); true`)
	wait("!window.rexTerminal") // a browser goes back to the page before
}

// The phone's keyboard stays when a key of the row is tapped, and does not make
// the pane lower. A note of Claude Code gets the rows that it needs, and its
// choices are buttons.
func TestTerminalKeyboardAndNote(t *testing.T) {
	ft := &fakeTerminal{events: make(chan TerminalEvent, 8)}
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
	size := func() (cols, rows int) {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		return ft.cols, ft.rows
	}
	did := func() string { ft.mu.Lock(); defer ft.mu.Unlock(); return strings.Join(ft.did, "|") }
	rule := strings.Repeat("─", 40)
	// screen draws lines at the end of the pane, as Rex does after a new size.
	screen := func(note ...string) {
		cols, rows := size()
		lines := append(note, "", rule, "❯ ", rule, "  ? for shortcuts")
		ft.events <- TerminalEvent{Cols: cols, Rows: rows}
		ft.events <- TerminalEvent{Data: []byte(fmt.Sprintf("\x1b[2J\x1b[%d;1H", rows-len(lines)+1) + strings.Join(lines, "\r\n") + "\x1b[2A\x1b[3G")}
	}
	b.ab("", "open", server.URL+"/app?p=sc&k="+testKey)
	b.wait("!!window.rexTerminal")
	ft.events <- TerminalEvent{Seed: []byte("ready\r\n")}
	b.wait(`document.body.textContent.includes("Live")`)
	_, high := size()
	screen("\xe2\x8f\xba Fixed it")
	b.wait(`document.querySelector(".xterm-rows").textContent.includes("● Fixed it")`)

	const input = `document.querySelector(".terminal-box textarea")`
	const box = `document.querySelector(".terminal-box")`
	b.eval(`window.__tap = (b, dx) => { const r = b.getBoundingClientRect(), x = r.left + 9, y = r.top + 9;
		const send = (type, x) => { const t = new Touch({ identifier: 1, target: b, clientX: x, clientY: y }); const e = new TouchEvent(type, { touches: type === "touchend" ? [] : [t], changedTouches: [t], bubbles: true, cancelable: true }); b.dispatchEvent(e); return e.defaultPrevented; };
		send("touchstart", x); if (dx) { send("touchmove", x + dx); } return send("touchend", x + (dx || 0)); };
		window.__key = l => document.querySelector('.terminal-keys button[aria-label="' + l + '"]'); true`)
	b.eval(input + `.focus(); true`)
	b.ab("", "set", "viewport", "390", "500") // the keyboard is there
	b.wait(`document.querySelector(".terminal-bar").classList.contains("above-keyboard")`)
	b.check("a tap on a key makes no click, so the keyboard stays", `__tap(__key("Escape")) && document.activeElement === `+input)
	b.check("a finger that scrolls the keys types nothing", `!__tap(__key("Tab"), 40)`)
	b.eval(`new Promise(r => setTimeout(() => r(true), 300))`)
	if got := did(); !strings.HasSuffix(got, "type \x1b") {
		t.Fatalf("keys: %q", got)
	}
	if _, rows := size(); rows != high {
		t.Fatalf("the keyboard made the pane %d rows, want %d", rows, high)
	}
	b.check("the page shows the input above the keyboard", `(() => { const e = `+box+`; return e.scrollTop > 0 && e.scrollTop >= e.scrollHeight - e.clientHeight - 1 })()`)
	helper, err := os.ReadFile("testdata/terminal-touch.js")
	if err != nil {
		t.Fatal(err)
	}
	b.eval(string(helper) + "\ntrue")
	b.eval(`window.__was = ` + box + `.scrollTop; __touch(4, true).then(() => true)`)
	b.check("a finger moves the page over the hidden rows", box+`.scrollTop < window.__was - 20`)
	b.eval(`window.__below = ` + box + `.scrollHeight - ` + box + `.scrollTop; true`)

	// A note that does not fit gets more rows, and then its choices are buttons.
	const buttons = `[...document.querySelectorAll(".terminal-choices:not([hidden]) button")].map(b => b.textContent).join("|")`
	screen("  Heads up · Old records go away.", "", "  - Refunds need them.", "↓ 13 more")
	deadline := time.Now().Add(5 * time.Second)
	for _, rows := size(); rows < high+13; _, rows = size() {
		if time.Now().After(deadline) {
			t.Fatalf("a cut note got %d rows, had %d", rows, high)
		}
		time.Sleep(20 * time.Millisecond)
	}
	b.check("no buttons for a cut note", buttons+` === ""`)
	b.check("the place that the finger chose stays, counted from the end", `(() => { const e = `+box+`; return Math.abs(window.__below - (e.scrollHeight - e.scrollTop)) < 2 })()`)
	b.eval(`__touch(-30, true).then(() => true)`) // back to the end
	screen("  Heads up · Old records go away.", "", "  - Refunds need them.", "", "  1: Understood   2: Chat in main session", "  0: Dismiss")
	b.wait(buttons + ` === "Understood|Chat in main session|Dismiss"`)
	if shot := os.Getenv("TERMINAL_SHOT"); shot != "" {
		b.ab("", "screenshot", shot)
	}
	b.check("the keyboard stays for a choice, too", `__tap(document.querySelectorAll(".terminal-choices button")[2]) && document.activeElement === `+input)
	b.wait(`!document.querySelector(".terminal-choices button").disabled`)
	if got := did(); !strings.Contains(got, "note 0 Dismiss") {
		t.Fatalf("the choice did not arrive: %q", got)
	}
	screen("  Dismissed.   1: That was helpful", "  2: Didn’t understand   0: Dismiss")
	b.wait(buttons + ` === "That was helpful|Didn’t understand|Dismiss"`)
	b.check("the keyboard stays for the question after it", `__tap(document.querySelectorAll(".terminal-choices button")[0]) && document.activeElement === `+input)
	b.wait(`!document.querySelector(".terminal-choices button").disabled`)
	if got := did(); !strings.Contains(got, "note 1 That was helpful") {
		t.Fatalf("the rating did not arrive: %q", got)
	}
	screen("done")
	b.wait(buttons + ` === ""`)
	deadline = time.Now().Add(6 * time.Second)
	for _, rows := size(); rows != high; _, rows = size() {
		if time.Now().After(deadline) {
			t.Fatalf("the pane keeps %d rows after the note, want %d", rows, high)
		}
		time.Sleep(20 * time.Millisecond)
	}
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
func (b *phone) wait(js string) {
	b.t.Helper()
	if out, err := b.run("", "wait", "--fn", js); err != nil {
		state, _ := b.run(`JSON.stringify({text: document.body.innerText.slice(-900)})`, "eval", "--stdin")
		b.t.Fatalf("waiting for %s: %v\n%s\n%s", js, err, out, state)
	}
}
func (b *phone) check(what, js string) {
	b.t.Helper()
	if got := b.eval(js); got != "true" {
		b.t.Fatalf("%s: %s", what, got)
	}
}

// Press and hold on Review sends the notes at once and never opens the sheet; a
// short press opens the sheet and sends nothing.
// One tap records, the next one stops, and the text goes to the cursor in the
// note. Nothing is saved or sent by itself, and the microphone goes off.
func TestAnnotateDictation(t *testing.T) {
	fd := &fakeDictation{ready: true, text: "tombolnya terlalu kecil"}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		return Page{Kind: KindAnnotate, Title: "api", Thread: 7, Conv: 5}, id == "an1"
	}, nil).WithControl(&fakeControl{}, t.TempDir()).
		WithLaunch(&fakeLauncher{}, func(k string) bool { return k == testKey }).
		WithAnnotate(&fakeAnnotations{}).WithTailnetOnly(true).
		WithLogins(&fakeLogins{allow: map[string]bool{"me@example.com": true}}).
		WithDictation(fd)
	handler := s.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Tailscale-User-Login", "me@example.com")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	b := newPhone(t)
	const sheet = `document.querySelector(".drawer-sheet[data-open]")`
	const mic = sheet + `.querySelector(".nrec")`
	const note = sheet + `.querySelector("#note-text")`
	b.ab("", "open", server.URL+"/app?p=an1&k="+testKey)
	b.wait(`!!document.querySelector(".ans [data-bk]")`)
	// A tone stands in for the voice. __live counts the open microphones.
	b.eval(`window.__live = 0;
		Object.defineProperty(navigator, "mediaDevices", { configurable: true, value: { getUserMedia: async () => {
			const c = new AudioContext(), o = c.createOscillator(), d = c.createMediaStreamDestination();
			o.connect(d); o.start(); await c.resume(); window.__live++;
			const t = d.stream.getTracks()[0], stop = t.stop.bind(t); t.stop = () => { window.__live--; stop(); };
			return d.stream; } } });
		window.MediaRecorder = class extends EventTarget {
			static isTypeSupported(t) { return t.startsWith("audio/webm"); }
			constructor() { super(); this.state = "inactive"; this.mimeType = "audio/webm"; }
			start() { this.state = "recording"; }
			stop() { this.state = "inactive"; const e = new Event("dataavailable"); e.data = new Blob([new Uint8Array([0x1a, 0x45, 0xdf, 0xa3, 1])]); this.dispatchEvent(e); this.dispatchEvent(new Event("stop")); }
		}; true`)
	b.eval(`document.querySelector(".ans [data-bk]").click(); true`)
	b.wait("!!" + sheet + " && !!" + mic)
	b.eval("new Promise(r => setTimeout(() => r(true), 900))") // the sheet has come up
	b.eval(note + `.focus(); ` + note + `.value = "Lihat: ini"; ` + note + `.dispatchEvent(new Event("input", { bubbles: true })); ` + note + `.setSelectionRange(6, 6); true`)
	place := func() []string {
		return strings.Split(strings.Trim(b.eval(`(() => { const r = `+mic+`.getBoundingClientRect(); return Math.round(r.x + r.width / 2) + " " + Math.round(r.y + r.height / 2) })()`), `"`), " ")
	}
	// press is a real press that lasts longer than a step of the clock.
	press := func() {
		at := place()
		b.ab("", "mouse", "move", at[0], at[1])
		b.ab("", "mouse", "down")
		b.eval("new Promise(r => setTimeout(() => r(true), 700))")
		b.ab("", "mouse", "up")
	}
	press()
	b.wait(mic + `.classList.contains("on") && ` + sheet + `.textContent.includes("Listening")`)
	b.wait(`document.querySelector(".nrecrow.heard") && Number(` + mic + `.style.getPropertyValue("--level")) > 0.3`)
	if shot := os.Getenv("DICTATION_SHOT"); shot != "" {
		b.eval("new Promise(r => setTimeout(() => r(true), 1500))")
		b.ab("", "screenshot", shot)
	}
	b.check("the field keeps the focus, and so the keyboard", `document.activeElement === `+note)
	b.ab("", "mouse", "move", "190", "60") // outside of the sheet
	b.ab("", "mouse", "down")
	b.ab("", "mouse", "up")
	b.eval("new Promise(r => setTimeout(() => r(true), 500))")
	b.check("a press outside does not drop a recording", "!!"+sheet+` && `+mic+`.classList.contains("on")`)
	press()
	b.wait(note + `.value === "Lihat: tombolnya terlalu kecil ini"`)
	b.eval("new Promise(r => setTimeout(() => r(true), 500))")
	b.check("the sheet stays open, the microphone is off, and the focus is kept", "!!"+sheet+" && window.__live === 0 && !"+mic+`.classList.contains("on") && document.activeElement === `+note)

	// A finger: the end of the touch is the tap, and no click follows.
	b.eval(`window.__tap = b => { const r = b.getBoundingClientRect(), x = r.left + 9, y = r.top + 9;
		const send = type => { const t = new Touch({ identifier: 1, target: b, clientX: x, clientY: y }); const e = new TouchEvent(type, { touches: type === "touchend" ? [] : [t], changedTouches: [t], bubbles: true, cancelable: true }); b.dispatchEvent(e); return e.defaultPrevented; };
		send("touchstart"); return send("touchend"); }; true`)
	b.check("a touch makes no click", `__tap(`+mic+`) && document.activeElement === `+note)
	b.wait(mic + `.classList.contains("on")`)
	b.eval(sheet + `.querySelector(".nsave").click(); true`) // Save stops it, and does not save
	b.wait(note + `.value === "Lihat: tombolnya terlalu kecil tombolnya terlalu kecil ini"`)
	b.check("Save does not close the sheet while it records", "!!"+sheet)

	b.eval(mic + `.click(); true`)
	b.wait(mic + `.classList.contains("on")`)
	b.eval(sheet + `.querySelector(".ncancel").click(); true`)
	b.wait("!" + sheet)
	b.check("a closed sheet drops the recording", "window.__live === 0")
	if len(fd.got) != 2 {
		t.Errorf("%d recordings were sent, want 2", len(fd.got))
	}
}

func TestAnnotateHoldToSend(t *testing.T) {
	fc := &fakeControl{}
	var conv atomic.Int64
	conv.Store(5)
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		return Page{Kind: KindAnnotate, Title: "api", Thread: 7, Conv: conv.Load()}, id == "an1"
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

	b.eval(`window.__sheets = 0; new MutationObserver(ms => ms.forEach(m => m.addedNodes.forEach(n => { if (n.localName === "ui-drawer") { window.__sheets++; } }))).observe(document.body, { childList: true }); true`)
	conv.Store(6) // the server refuses this page now
	b.eval("__press(900)")
	b.wait(`[...document.querySelectorAll(".toast")].some(e => e.textContent.includes("another session now"))`)
	b.check("a refused hold keeps the note", `document.querySelector(".acount").textContent === "1 note"`)
	conv.Store(5)
	b.eval("__press(900)")
	b.wait(`document.querySelector(".acount").textContent === "0 notes"`)
	b.check("a hold must not open the sheet", "window.__sheets === 0")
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

// Notes on the files of the file browser: they stay over several files, they
// name the file and the lines, and Return in Review sends them.
func TestAnnotateFiles(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "guide.md"), "# Guide\n\nFirst paragraph.\n\n- one\n- two\n")
	var code strings.Builder
	code.WriteString("\npackage main\n\nfunc main() {\n}\n")
	for i := range 60 {
		fmt.Fprintf(&code, "// comment %d\n", i)
	}
	write(t, filepath.Join(root, "main.go"), code.String())
	fc := &fakeControl{}
	var conv atomic.Int64
	conv.Store(5)
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		return Page{Kind: KindProject, Title: "📁 repo", Thread: 7, Conv: conv.Load(), Dir: root}, id == "p1"
	}, nil).WithControl(fc, t.TempDir()).WithFiles(func() bool { return true }, nil).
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
	shot := func(name string) {
		if dir := os.Getenv("ANNOTATE_SHOTS"); dir != "" {
			b.eval("new Promise(r => setTimeout(() => r(true), 500))")
			b.ab("", "screenshot", filepath.Join(dir, name+".png"))
		}
	}
	const sheet = `document.querySelector(".drawer-sheet[data-open]")`
	const bar = `document.querySelector(".abar")`
	const chip = `[...document.querySelectorAll(".chip")].find(c => c.textContent.startsWith("Review "))`
	open := func(name string) {
		b.wait(`[...document.querySelectorAll("ui-tree-item")].some(e => e.offsetParent && e.textContent.includes("` + name + `"))`)
		b.eval(`(()=>{const e=[...document.querySelectorAll("ui-tree-item")].find(e=>e.textContent.includes("` + name + `"));(e.querySelector("ui-tree-item-label")||e).click();return true})()`)
		b.wait(`!!document.querySelector(".ans [data-bk]") && !` + bar + `.hidden`)
	}
	note := func(block, text string) {
		b.eval(`(()=>{[...document.querySelectorAll(".ans [data-bk]")].find(e=>e.textContent.trim()==="` + block + `").click();return true})()`)
		b.wait("!!" + sheet)
		b.eval(`(()=>{const t=document.getElementById("note-text");t.value="` + text + `";t.dispatchEvent(new Event("input",{bubbles:true}));t.dispatchEvent(new KeyboardEvent("keydown",{key:"Enter",bubbles:true,cancelable:true}));return true})()`)
		b.wait("!" + sheet)
	}
	back := func() {
		b.eval(`[...document.querySelectorAll(".chip")].find(c => c.textContent === "‹ Files").click(); true`)
		b.wait(bar + ".hidden && !document.body.classList.contains('annot')")
	}

	b.ab("", "open", server.URL+"/app?p=p1&k="+testKey)
	b.wait(`!!document.querySelector("ui-tree-item")`)
	b.check("no bar and no Review in the tree without notes", bar+".hidden && "+chip+".hidden")
	open("guide.md")
	note("First paragraph.", "Say more")
	b.wait(`document.querySelectorAll(".ans .nbadge").length === 1`)
	shot("markdown")

	b.eval(`document.querySelector(".ahelp").click(); true`)
	b.wait("!!" + sheet + ` && document.querySelectorAll(".ahelp-list dt").length > 3`)
	shot("help")
	b.eval(`document.querySelector('.drawer-sheet[data-open] .nhead button[aria-label="Close"]').click(); true`)
	b.wait("!" + sheet)

	back()
	b.check("the tree offers Review", "!"+chip+`.hidden && `+chip+`.textContent === "Review 1 note"`)
	shot("tree")
	open("main.go")
	b.check("the note of another file marks nothing here", `document.querySelectorAll(".ans .nbadge").length === 0`)
	note("package main", "Rename it")
	b.eval(`(()=>{const ls=[...document.querySelectorAll(".ans [data-bk]")];const at=t=>ls.find(e=>e.textContent===t);const click=(e,o)=>e.dispatchEvent(new MouseEvent("click",{bubbles:true,cancelable:true,...o}));click(at("func main() {"),{shiftKey:true});click(at("// comment 0"));return true})()`)
	b.wait(`!document.querySelector(".pickpop").hidden`)
	shot("code")
	b.eval(`[...document.querySelectorAll(".pickpop button")].find(e => e.textContent === "No").click(); true`)
	b.wait(`document.querySelector(".acount").textContent === "3 notes"`)
	back()
	// The file changes: one note moves down two lines, the other loses its text.
	write(t, filepath.Join(root, "main.go"), strings.Replace(strings.Replace(code.String(), "\n", "\n\n\n", 1), "// comment 0", "// changed", 1))
	open("main.go")
	b.check("only the note whose text is there marks its line", `document.querySelectorAll(".ans .nbadge").length === 1`)
	back()
	b.eval(chip + ".click(); true")
	b.wait("!!" + sheet + ` && document.querySelectorAll(".rnote").length === 3`)
	shot("review")
	b.eval(`(()=>{const t=document.querySelector(".drawer-sheet[data-open] textarea");t.value="Please check";t.dispatchEvent(new Event("input",{bubbles:true}));t.dispatchEvent(new KeyboardEvent("keydown",{key:"Enter",bubbles:true,cancelable:true}));return true})()`)
	b.wait("!" + sheet)
	want := "Please check\n\nNotes on the file guide.md:\n\n> First paragraph.\n\nSay more\n\n" +
		"Notes on the file main.go:\n\nLine 4:\n\n> package main\n\nRename it\n\n> func main() {\n> }\n> // comment 0\n\nNo"
	if len(fc.did) != 1 || fc.did[0].Op != OpNotes || fc.did[0].Text != want {
		t.Fatalf("sent %+v, want %q", fc.did, want)
	}
	b.check("the sent notes are gone", chip+`.hidden`)

	// The page is open for session 5, and an earlier send had no answer. The page
	// is opened again for session 6 elsewhere: this one is refused, and still
	// knows that the earlier send may have arrived.
	b.eval(`localStorage.setItem("rex-tg.annotate.p1", JSON.stringify({notes:[],msg:"again",pend:{act:"0123456789abcdef0123456789abcdef",text:"again",at:Date.now()}})); true`)
	b.ab("", "reload")
	open("guide.md")
	conv.Store(6)
	b.eval(bar + `.querySelector(".btn.primary").click(); true`)
	b.wait("!!" + sheet)
	b.eval(`document.querySelector('.drawer-sheet[data-open] button[aria-label="Send to agent"]').click(); true`)
	b.wait(`document.body.textContent.includes("another session now")`)
	b.check("the earlier send is still known", `JSON.parse(localStorage.getItem("rex-tg.annotate.p1")).pend.act === "0123456789abcdef0123456789abcdef"`)
	if len(fc.did) != 1 {
		t.Fatalf("a refused send ran: %+v", fc.did)
	}
}

// Notes on a change: they share the draft with the notes on files, they name
// the lines of the new file, and a switch of the Project tab hides and shows
// them.
func TestAnnotateChanges(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	write(t, filepath.Join(root, "a.go"), "package a\n\nvar one = 1\nvar two = 2\n")
	write(t, filepath.Join(root, "b.go"), "package b\n")
	git("add", ".")
	git("commit", "-qm", "first")
	write(t, filepath.Join(root, "a.go"), "package a\n\nvar one = 11\nvar two = 2\nvar three = 3 // "+strings.Repeat("long ", 40)+"\n")
	write(t, filepath.Join(root, "b.go"), "package b\n\nvar b = 1\n")
	fc := &fakeControl{}
	on := func() bool { return true }
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		return Page{Kind: KindProject, Title: "📁 repo", Thread: 7, Conv: 5, Dir: root}, id == "p1"
	}, nil).WithControl(fc, t.TempDir()).WithFiles(on, nil).WithChanges(on, nil, func(Page) TurnRange { return TurnRange{} }).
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
	shot := func(name string) {
		if dir := os.Getenv("ANNOTATE_SHOTS"); dir != "" {
			b.eval("new Promise(r => setTimeout(() => r(true), 500))")
			b.ab("", "screenshot", filepath.Join(dir, name+".png"))
		}
	}
	const sheet = `document.querySelector(".drawer-sheet[data-open]")`
	const bar = `document.querySelector(".abar")`
	const shown = `(!` + bar + `.hidden && document.body.classList.contains("annot"))`
	tab := func(name string) {
		b.eval(`[...document.querySelectorAll(".project-tabs ui-tabs-tab button")].find(e => e.textContent === "` + name + `").click(); true`)
	}
	tree := func(name string) {
		b.wait(`[...document.querySelectorAll("ui-tree-item")].some(e => e.offsetParent && e.textContent.includes("` + name + `"))`)
		b.eval(`(()=>{const e=[...document.querySelectorAll("ui-tree-item")].find(e=>e.offsetParent&&e.textContent.includes("` + name + `"));(e.querySelector("ui-tree-item-label")||e).click();return true})()`)
	}
	note := func(line, text string) {
		b.eval(`(()=>{[...document.querySelectorAll(".ans .dl[data-bk], .ans .cl[data-bk]")].find(e=>e.offsetParent&&(e.querySelector(".t")||e).textContent.startsWith("` + line + `")).click();return true})()`)
		b.wait("!!" + sheet)
		b.eval(`(()=>{const t=document.getElementById("note-text");t.value="` + text + `";t.dispatchEvent(new Event("input",{bubbles:true}));t.dispatchEvent(new KeyboardEvent("keydown",{key:"Enter",bubbles:true,cancelable:true}));return true})()`)
		b.wait("!" + sheet)
	}
	badges := `[...document.querySelectorAll(".nbadge")].filter(e => e.offsetParent).length`

	b.ab("", "open", server.URL+"/app?p=p1&k="+testKey)
	b.wait(`!!document.querySelector("ui-tree-item")`)
	tab("Changes")
	tree("a.go")
	b.wait(shown + ` && !!document.querySelector(".fdiff .dl[data-bk]")`)
	b.check("a hunk's head takes no note", `!document.querySelector(".fdiff .hunk[data-bk]")`)
	note("var one = 1", "Why was it 1?")
	note("var three", "Remove it")
	b.check("both lines are marked, in sight", badges+` === 2 && [...document.querySelectorAll(".nbadge")].every(e => e.getBoundingClientRect().right <= innerWidth)`)
	shot("diff")

	tab("Files")
	b.wait("!" + shown)
	tree("b.go")
	b.wait(shown + ` && !!document.querySelector(".ans .cl[data-bk]")`)
	b.eval(`document.activeElement.blur(); document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "k", bubbles: true, cancelable: true })); true`)
	b.check("K goes to a line of the tab in sight", `document.activeElement.classList.contains("cl")`)
	b.wait(shown + ` && !!document.querySelector(".ans .cl[data-bk]")`)
	note("package b", "Name it")
	b.check("only the note of this file is marked here", badges+" === 1")
	b.eval(`[...document.querySelectorAll(".chip")].find(c => c.offsetParent && c.textContent === "‹ Files").click(); true`)
	b.wait("!" + shown)
	tab("Changes")
	b.wait(shown + " && " + badges + " === 2")
	tab("Config")
	b.wait("!" + shown)
	tab("Changes")
	b.wait(shown)

	b.eval(`document.querySelector('.chip[aria-label="Next file"]').click(); true`)
	b.wait(`document.querySelector(".ftitle .path").textContent === "b.go" && !!document.querySelector(".fdiff .dl[data-bk]")`)
	b.check("the next file has its own marks", badges+" === 0")
	b.eval(`(()=>{const l=[...document.querySelectorAll(".fdiff .dl[data-bk]")];const click=(e,o)=>e.dispatchEvent(new MouseEvent("click",{bubbles:true,cancelable:true,...o}));click(l[0],{shiftKey:true});click(l[l.length-1]);return true})()`)
	b.wait(`!document.querySelector(".pickpop").hidden`)
	b.eval(`[...document.querySelectorAll(".pickpop button")].find(e => e.textContent === "Yes").click(); true`)
	b.wait(`document.querySelector(".acount").textContent === "4 notes"`)
	b.eval(`[...document.querySelectorAll(".chip")].find(c => c.offsetParent && c.textContent === "‹ Changes").click(); true`)
	b.wait("!" + shown)
	b.eval(`[...document.querySelectorAll(".chip")].find(c => c.offsetParent && c.textContent === "Review 4 notes").click(); true`)
	b.wait("!!" + sheet)
	shot("diff-review")
	b.eval(`document.querySelector('.drawer-sheet[data-open] button[aria-label="Send to agent"]').click(); true`)
	b.wait("!" + sheet)
	want := "Notes on the changes in a.go (uncommitted):\n\nOld line 3:\n\n> -var one = 1\n\nWhy was it 1?\n\nLine 5:\n\n> +var three = 3 // " +
		strings.TrimSpace(strings.Repeat("long ", 40)) + "\n\nRemove it\n\n" +
		"Notes on the file b.go:\n\nLine 1:\n\n> package b\n\nName it\n\n" +
		"Notes on the changes in b.go (uncommitted):\n\nLines 1–3:\n\n>  package b\n> +var b = 1\n\nYes"
	if len(fc.did) != 1 || fc.did[0].Text != want {
		t.Fatalf("sent %+v, want %q", fc.did, want)
	}
}

// Pages of a keyboard button: the Terminal shows the screen of the first answer
// and goes on with the same pane. Annotate shows its answers before the
// components are there, and a press that comes too early is not lost.
func TestTerminalAndAnnotateShowTheFirstAnswer(t *testing.T) {
	turns := &terminalsInTurn{}
	ft := turns.add()
	fl := &fakeLogins{allow: map[string]bool{"me@example.com": true}}
	fa := &fakeAnnotations{}
	pages := map[string]Page{"sc": {Kind: KindScreen, Title: "api", Thread: 7}, "an1": {Kind: KindAnnotate, Title: "api", Thread: 7, Conv: 9}}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithLaunch(launchTo{ViewScreen: "sc", ViewAnnotate: "an1"}, func(k string) bool { return k == testKey }).
		WithAnnotate(fa).WithTailnetOnly(true).WithLogins(fl).WithTerminal(turns, "")
	handler := s.Handler()
	components := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/ui-sdk-") && strings.HasSuffix(r.URL.Path, ".js") {
			select {
			case <-components:
			case <-r.Context().Done():
				return
			}
		}
		r.Header.Set("Tailscale-User-Login", "me@example.com")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	b := newPhone(t)

	b.ab("", "open", server.URL+"/app?go=annotate&t=7&k="+testKey)
	b.wait(`!!document.querySelector(".ans [data-bk]")`)
	b.check("the components are not there yet", `!customElements.get("ui-drawer")`)
	b.eval(`document.querySelector(".ans [data-bk]").click(); true`)
	b.check("nothing opens without them", `!document.getElementById("note-text")`)
	close(components)
	b.wait(`!!document.getElementById("note-text")`)
	b.check("the theme control works", `document.querySelector("ui-segmented-control").value === "auto" && !Object.prototype.hasOwnProperty.call(document.querySelector("ui-segmented-control"), "value")`)

	// The first time, the phone knows no size: the pane opens with the WebSocket.
	b.ab("", "open", server.URL+"/app?go=screen&t=7&k="+testKey)
	b.wait("!!window.rexTerminal")
	ft.events <- TerminalEvent{Seed: []byte("one")}
	b.wait(`document.querySelector(".xterm-rows").textContent.includes("one")`)
	b.wait(`!!localStorage.getItem("rex-tg.term")`)
	ft.mu.Lock()
	cols, rows := ft.cols, ft.rows
	ft.mu.Unlock()

	// Then the answer has the screen, at that size.
	ft = turns.add()
	ft.events <- TerminalEvent{Seed: []byte("two")}
	b.ab("", "open", server.URL+"/app?go=screen&t=7&from=panel&k="+testKey)
	b.wait(`document.querySelector(".xterm-rows").textContent.includes("two")`)
	b.wait(`document.body.textContent.includes("Live")`)
	b.check("one terminal, in sight", `document.querySelectorAll(".xterm").length === 1 && !document.querySelector(".warm") && document.querySelector(".xterm-screen").getBoundingClientRect().height > 100`)
	b.check("the address keeps the way back to the Panel", `/[?&]from=panel/.test(location.search) && /[?&]p=sc/.test(location.search)`)
	ft.events <- TerminalEvent{Data: []byte(" more")}
	b.wait(`/two.more/.test(document.querySelector(".xterm-rows").textContent)`)
	ft.events <- TerminalEvent{Seed: []byte("three")}
	b.wait(`document.querySelector(".xterm-rows").textContent.includes("three") && !document.querySelector(".xterm-rows").textContent.includes("two")`)
	// An agent that draws all the time does not hide the buttons of a note.
	rule := strings.Repeat("─", 40)
	ft.events <- TerminalEvent{Seed: []byte("  Heads up · Old records go away.\r\n  1: Learn more   0: Dismiss\r\n\r\n" + rule + "\r\n❯ \r\n" + rule + "\r\n")}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case ft.events <- TerminalEvent{Data: []byte("\x1b7\x1b[8;1H* \x1b8")}:
				time.Sleep(40 * time.Millisecond)
			}
		}
	}()
	b.wait(`[...document.querySelectorAll(".terminal-choices:not([hidden]) button")].map(b => b.textContent).join("|") === "Learn more|Dismiss"`)
	close(stop)
	<-stopped
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if n := turns.opened(); n != 2 || ft.cols != cols || ft.rows != rows {
		t.Errorf("%d openings, the last at %dx%d; want one for each page, at %dx%d", n, ft.cols, ft.rows, cols, rows)
	}
}

// launchTo opens a page for each view.
type launchTo map[string]string

func (l launchTo) Launch(_ context.Context, view string, _ int64) LaunchResult {
	return LaunchResult{Page: l[view]}
}

// terminalsInTurn gives every page a terminal of its own.
type terminalsInTurn struct {
	mu   sync.Mutex
	next []*fakeTerminal
	n    int
}

func (x *terminalsInTurn) add() *fakeTerminal {
	x.mu.Lock()
	defer x.mu.Unlock()
	ft := &fakeTerminal{events: make(chan TerminalEvent, 8)}
	x.next = append(x.next, ft)
	return ft
}

func (x *terminalsInTurn) opened() int { x.mu.Lock(); defer x.mu.Unlock(); return x.n }

func (x *terminalsInTurn) OpenTerminal(ctx context.Context, p Page, cols, rows int) (Terminal, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.n >= len(x.next) {
		return nil, errors.New("one page too many")
	}
	x.n++
	return x.next[x.n-1].OpenTerminal(ctx, p, cols, rows)
}

// The button next to Close opens the list of the keys. A drag changes the order
// of the row, and the phone keeps it.
func TestTerminalArrangesTheKeys(t *testing.T) {
	ft := &fakeTerminal{events: make(chan TerminalEvent, 8)}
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
	load := func() {
		b.ab("", "open", "about:blank") // the same address alone loads nothing
		b.ab("", "open", server.URL+"/app?p=sc&k="+testKey+"#tgWebAppVersion=8.0&tgWebAppPlatform=ios")
		b.wait("!!window.rexTerminal")
	}
	const order = `[...document.querySelectorAll(".terminal-keys button")].map(b => b.getAttribute("aria-label")).join()`
	const usual = "Keyboard,Escape,Enter,Up,Down,Left,Right,Tab,Shift Tab,Control, for the next key,Control C"
	const moved = "Keyboard,Enter,Up,Down,Escape,Left,Right,Tab,Shift Tab,Control, for the next key,Control C"
	is := func(want string) string { return fmt.Sprintf("%s === %q", order, want) }
	load()
	b.check("the usual order", is(usual))
	b.check("the button is the last one before Close", `(() => { const a = document.querySelector(".terminal-bar").children; return a[a.length - 2].getAttribute("aria-label") === "Arrange the keys" && a[a.length - 1].getAttribute("aria-label") === "Close the Terminal" })()`)
	b.eval(`document.querySelector('[aria-label="Arrange the keys"]').click(); true`)
	b.wait(`document.querySelectorAll(".key-row").length === 11`)
	b.eval(`new Promise(r => setTimeout(() => r(true), 700))`) // the sheet slides in
	at := func(row int) (x, y string) {
		v := strings.Trim(b.eval(fmt.Sprintf(`(() => { const r = document.querySelectorAll(".key-grip")[%d].getBoundingClientRect(); return Math.round(r.left + 24) + " " + Math.round(r.top + 24) })()`, row)), "\" \n")
		x, y, _ = strings.Cut(v, " ")
		return x, y
	}
	x, from := at(1)
	_, to := at(4)
	b.ab("", "mouse", "move", x, from)
	b.ab("", "mouse", "down")
	b.ab("", "mouse", "move", x, to)
	b.wait(`[...document.querySelectorAll(".key-row")].findIndex(r => r.classList.contains("held")) === 4`)
	b.ab("", "mouse", "up")
	b.wait(is(moved))
	b.check("the sheet stays open", `document.querySelectorAll(".key-row").length === 11 && !document.querySelector(".key-row.held")`)
	load()
	b.check("the phone keeps the order", is(moved))
	b.eval(`document.querySelector('[aria-label="Arrange the keys"]').click(); true`)
	b.wait(`document.querySelectorAll(".key-row").length === 11`)
	b.eval(`document.querySelectorAll(".key-grip")[4].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true, cancelable: true })); true`)
	b.check("the arrow keys move a key too", is("Keyboard,Enter,Up,Escape,Down,Left,Right,Tab,Shift Tab,Control, for the next key,Control C"))
	b.eval(`[...document.querySelectorAll(".key-foot button")].find(b => b.textContent === "Use the usual order").click(); true`)
	b.check("and the usual order comes back", is(usual))
	if got := strings.Join(ft.did, "|"); strings.Contains(got, "type ") {
		t.Fatalf("arranging the keys typed to the agent: %q", got)
	}
}
