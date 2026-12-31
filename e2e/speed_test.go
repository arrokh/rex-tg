//go:build e2e

package e2e

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"rex-tg/internal/config"
)

// TestMiniAppSpeed measures how long the Mini App takes, from the tap to the
// content on the screen: the real daemon and real panes on an isolated Rex
// server, behind a stand-in for tailscale serve with a phone's network, in
// Chromium with a slow CPU. It only runs with REX_TG_SPEED=1 (make
// speed-miniapp) and fails on nothing but a page that does not open: compare its
// table before and after a change.
//
// REX_TG_SPEED_RUNS sets the tries per row (7), REX_TG_SPEED_RTT the round trip
// (40ms), REX_TG_SPEED_CACHE=off stands for a phone that keeps no files, and
// REX_TG_SPEED_ONLY is a pattern for the rows. REX_TG_SPEED_PARTS=1 also prints
// what the last page of a row loaded, when, and what took the CPU.
func TestMiniAppSpeed(t *testing.T) {
	if os.Getenv("REX_TG_SPEED") == "" {
		t.Skip("set REX_TG_SPEED=1")
	}
	runs, _ := strconv.Atoi(os.Getenv("REX_TG_SPEED_RUNS"))
	if runs <= 0 {
		runs = 7
	}
	rtt, err := time.ParseDuration(os.Getenv("REX_TG_SPEED_RTT"))
	if err != nil {
		rtt = 40 * time.Millisecond
	}
	cached := os.Getenv("REX_TG_SPEED_CACHE") != "off"

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	var home string
	tg, _, project := newEnvWith(t, "speed", func(c *config.Config) {
		c.MiniApp.Listen, c.MiniApp.URL, c.MiniApp.TailnetOnly = addr, "https://mac.example.ts.net", true
		c.Agents.Pi.Launch = append(slices.Clone(c.Agents.Pi.Launch), "-seed", "earlier turn", "-echo-keys", "-busy", "10ms")
		home = c.Agents.Pi.Launch[slices.Index(c.Agents.Pi.Launch, "-home")+1]
	})
	// The first agent rests, and the second one draws all the time.
	busy := filepath.Join(filepath.Dir(project), "busy")
	if err := os.Mkdir(busy, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, dir := range []string{project, busy, project, project, project, project} {
		tg.PushMessage(chatID, 0, ownerID, "/new pi "+dir)
		waitTopics(t, tg, i+1)
	}
	longTranscripts(t, home)
	keyRe := regexp.MustCompile(`app\?k=([0-9a-f]{64})&go=screen&t=(\d+)`)
	var key string
	topics := map[string]string{} // by the message topic
	eventually(t, 20*time.Second, "the keyboards", func() bool {
		for _, c := range tg.Calls("sendMessage") {
			if m := keyRe.FindStringSubmatch(fmt.Sprint(c.Params["reply_markup"])); m != nil {
				key = m[1]
				topics[fmt.Sprint(c.Params["message_thread_id"])] = m[2]
			}
		}
		return len(topics) >= 6
	})
	var ids []int
	for _, v := range topics {
		n, _ := strconv.Atoi(v)
		ids = append(ids, n)
	}
	slices.Sort(ids)

	site, certificate := phoneNetwork(t, addr, rtt)
	b := newChrome(t, site, certificate, cached)
	button := func(view string, thread int) string {
		return fmt.Sprintf("https://mac.example.ts.net/app?k=%s&go=%s&t=%d", key, view, thread)
	}
	fmt.Printf("round trip %v, phone keeps files: %v, median of %d (worst)\n", rtt, cached, runs)
	only := regexp.MustCompile(os.Getenv("REX_TG_SPEED_ONLY"))
	row := func(name string, f func() float64) {
		if !only.MatchString(name) {
			return
		}
		var all []float64
		f() // the first time ever is another thing
		for range runs {
			all = append(all, f())
			time.Sleep(700 * time.Millisecond) // the pane gets its size back
		}
		if os.Getenv("REX_TG_SPEED_PARTS") != "" {
			b.profile(f)
			fmt.Println(b.eval(`performance.getEntriesByType("navigation").concat(performance.getEntriesByType("resource")).map(e => Math.round(e.startTime) + "-" + Math.round(e.responseEnd || e.startTime + e.duration) + " " + e.name.replace(/^https:..[^/]*/, "").replace(/k=[0-9a-f]+/, "k").slice(0, 60)).join("\n") + "\nmarks " + performance.getEntriesByType("mark").map(e => e.name + " " + Math.round(e.startTime)).join(", ") + "\nlong " + (window.__long || []).join(", ")`))
		}
		slices.Sort(all)
		fmt.Printf("%-34s %6.0f ms  (%.0f)\n", name, all[len(all)/2], all[len(all)-1])
	}
	const terminal = `[...document.querySelectorAll(".xterm-rows")].some(e => /dummy.pi.ready/.test(e.textContent))`
	const panel = `!!document.querySelector(".view-agents .arow") && !document.getElementById("page").inert`
	const answers = `!!document.querySelector(".ans") && !document.getElementById("page").inert`
	row("Terminal, agent rests", func() float64 { return b.open(button("screen", ids[0]), terminal) })
	busyDone := makeBusy(t, busy)
	row("Terminal, agent works", func() float64 { return b.open(button("screen", ids[1]), terminal) })
	busyDone()
	// The last known content comes first; it can be used once the Mac answered.
	seen := func(test string) string { return strings.SplitN(test, " && ", 2)[0] }
	row("Annotate, seen", func() float64 { return b.open(button("annotate", ids[0]), seen(answers)) })
	row("Annotate, ready", func() float64 { return b.open(button("annotate", ids[0]), answers) })
	row("Panel, seen", func() float64 { return b.open(button("panel", ids[0]), seen(panel)) })
	row("Panel, ready", func() float64 { return b.open(button("panel", ids[0]), panel) })
	row("Panel to Terminal", func() float64 {
		b.open(button("panel", ids[0]), panel)
		return b.tap("Terminal", terminal)
	})
	b.open(button("screen", ids[0]), terminal)
	time.Sleep(500 * time.Millisecond)
	row("a key until it shows", func() float64 { return b.key() })
}

// longTranscripts gives every session 60 longer turns, as after a day of work.
func longTranscripts(t *testing.T, home string) {
	files, _ := filepath.Glob(filepath.Join(home, ".pi", "agent", "sessions", "*", "*.jsonl"))
	if len(files) == 0 {
		t.Fatal("no transcripts")
	}
	text := strings.Repeat("Some **answer** with `code` and a [link](https://example.com).\n\n- one point\n- another point\n\n```go\nfunc main() {}\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n", 8)
	for _, f := range files {
		w, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-time.Hour)
		for i := range 60 {
			for _, role := range []string{"user", "assistant"} {
				at = at.Add(time.Second)
				msg := map[string]any{"role": role, "content": []any{map[string]any{"type": "text", "text": fmt.Sprintf("Turn %d. %s", i, text)}}}
				if role == "assistant" {
					msg["stopReason"] = "stop"
				}
				b, _ := json.Marshal(map[string]any{"type": "message", "id": fmt.Sprintf("%s%04d", role[:1], i), "timestamp": at.UTC().Format(time.RFC3339Nano), "message": msg})
				_, _ = w.Write(append(b, '\n'))
			}
		}
		_ = w.Close()
	}
}

// makeBusy lets the agent in dir draw all the time, until the returned func.
func makeBusy(t *testing.T, dir string) func() {
	flag := filepath.Join(dir, ".busy")
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	return func() { _ = os.Remove(flag) }
}

// phoneNetwork serves the daemon as tailscale serve does, on a slow network:
// every chunk arrives half a round trip later, a new connection costs one more,
// and a connection moves 30 Mbit/s.
func phoneNetwork(t *testing.T, addr string, rtt time.Duration) (site, certificate string) {
	target, _ := url.Parse("http://" + addr)
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(target)
		r.Out.Host = r.In.Host
		r.Out.Header.Set("Tailscale-User-Login", "me@example.com")
	}}
	telegram := telegramScript()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "telegram.org" {
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Cache-Control", "max-age=345600")
			_, _ = w.Write(telegram)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	srv.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
	srv.EnableHTTP2 = true // as tailscale serve
	srv.StartTLS()
	t.Cleanup(srv.Close)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			back, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				c.Close()
				return
			}
			go slowCopy(back, c, rtt/2, rtt) // the handshake of TCP
			go slowCopy(c, back, rtt/2, 0)
		}
	}()
	// Chromium keeps no page of a site with a certificate error, so it gets to
	// know this very certificate.
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	return l.Addr().String(), base64.StdEncoding.EncodeToString(sum[:])
}

func slowCopy(dst, src net.Conn, delay, first time.Duration) {
	type chunk struct {
		at time.Time
		b  []byte
	}
	q := make(chan chunk, 4096)
	go func() {
		defer dst.Close()
		for c := range q {
			time.Sleep(time.Until(c.at))
			if _, err := dst.Write(c.b); err != nil {
				src.Close()
				for range q {
				}
				return
			}
		}
	}()
	defer close(q)
	free := time.Now().Add(first)
	buf := make([]byte, 16<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if now := time.Now(); free.Before(now) {
				free = now
			}
			free = free.Add(time.Duration(n) * 8 * time.Second / 30e6)
			q <- chunk{free.Add(delay), slices.Clone(buf[:n])}
		}
		if err != nil {
			return
		}
	}
}

// telegramScript is Telegram's own script, which every page loads first.
func telegramScript() []byte {
	c := http.Client{Timeout: 10 * time.Second}
	if r, err := c.Get("https://telegram.org/js/telegram-web-app.js"); err == nil {
		defer r.Body.Close()
		if b, err := io.ReadAll(r.Body); err == nil && r.StatusCode == http.StatusOK {
			return b
		}
	}
	return []byte("/* not reachable */" + strings.Repeat(" ", 100<<10))
}

// chrome is one Chromium page, driven over its debugging protocol.
type chrome struct {
	t    *testing.T
	ws   *websocket.Conn
	mu   sync.Mutex
	n    int
	wait map[int]chan json.RawMessage
}

func newChrome(t *testing.T, site, certificate string, cached bool) *chrome {
	bin := os.Getenv("REX_TG_SPEED_CHROME")
	if bin == "" {
		home, _ := os.UserHomeDir()
		found, _ := filepath.Glob(filepath.Join(home, "Library/Caches/ms-playwright/chromium_headless_shell-*/*/*headless*shell"))
		if len(found) == 0 {
			t.Skip("no Chromium: set REX_TG_SPEED_CHROME")
		}
		bin = found[len(found)-1]
	}
	dir := t.TempDir()
	cmd := exec.Command(bin, "--remote-debugging-port=0", "--user-data-dir="+dir, "--no-first-run", "--ignore-certificate-errors-spki-list="+certificate,
		"--host-resolver-rules=MAP * "+site, "about:blank")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var port string
	eventually(t, 15*time.Second, "Chromium", func() bool {
		b, _ := os.ReadFile(filepath.Join(dir, "DevToolsActivePort"))
		port, _, _ = strings.Cut(string(b), "\n")
		return port != ""
	})
	var pages []struct {
		Type string `json:"type"`
		URL  string `json:"webSocketDebuggerUrl"`
	}
	r, err := http.Get("http://127.0.0.1:" + port + "/json")
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(r.Body).Decode(&pages)
	r.Body.Close()
	c := &chrome{t: t, wait: map[int]chan json.RawMessage{}}
	for _, p := range pages {
		if p.Type == "page" {
			if c.ws, _, err = websocket.Dial(context.Background(), p.URL, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	c.ws.SetReadLimit(64 << 20)
	t.Cleanup(func() { _ = c.ws.CloseNow() })
	go func() {
		for {
			_, b, err := c.ws.Read(context.Background())
			if err != nil {
				return
			}
			var m struct {
				ID     int             `json:"id"`
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal(b, &m) != nil || m.ID == 0 {
				continue
			}
			c.mu.Lock()
			ch := c.wait[m.ID]
			delete(c.wait, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m.Result
			}
		}
	}()
	c.call("Page.enable", nil)
	c.call("Network.enable", nil)
	c.call("Network.setCacheDisabled", map[string]any{"cacheDisabled": !cached})
	c.call("Emulation.setCPUThrottlingRate", map[string]any{"rate": 4})
	c.call("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true})
	c.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 760, "deviceScaleFactor": 3, "mobile": true})
	// The page looks after every frame, so the time is the first frame with it.
	c.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `
		window.__long = [];
		try { new PerformanceObserver(l => l.getEntries().forEach(e => __long.push(Math.round(e.startTime) + "+" + Math.round(e.duration)))).observe({ type: "longtask", buffered: true }); } catch (e) {}
		window.__watch = (test, from) => new Promise(ok => {
			const look = () => { let is = false; try { is = document.body && test(); } catch (e) {} if (is) { setTimeout(() => ok(performance.now() - from), 0); } else { requestAnimationFrame(look); } };
			look();
		});`})
	return c
}

func (c *chrome) call(method string, params map[string]any) json.RawMessage {
	c.t.Helper()
	ch := make(chan json.RawMessage, 1)
	c.mu.Lock()
	c.n++
	id := c.n
	c.wait[id] = ch
	c.mu.Unlock()
	b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err := c.ws.Write(context.Background(), websocket.MessageText, b); err != nil {
		c.t.Fatal(err)
	}
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		c.t.Fatalf("Chromium did not answer %s", method)
		return nil
	}
}

func (c *chrome) eval(js string) any {
	c.t.Helper()
	var r struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
		Exception any `json:"exceptionDetails"`
	}
	_ = json.Unmarshal(c.call("Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true, "userGesture": true}), &r)
	if r.Exception != nil {
		c.t.Fatalf("%s: %v", js, r.Exception)
	}
	return r.Result.Value
}

// until waits for a test in the page; from is a JavaScript time.
func (c *chrome) until(test, from string) float64 {
	c.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if c.eval(`!!window.__watch && !window.__asked`) == true {
			c.eval(fmt.Sprintf(`window.__asked = true; window.__done = 0; __watch(() => %s, %s).then(t => { window.__done = t }); true`, test, from))
		}
		if v, ok := c.eval(`window.__done || 0`).(float64); ok && v > 0 {
			c.eval(`window.__asked = false; true`)
			return v
		}
	}
	c.t.Fatalf("the page does not show it: %s\n%v", test, c.eval(`location.href.replace(/k=[0-9a-f]+/, "k=…") + " " + !!window.Telegram + "\n" + document.body.innerText.slice(0, 600) + "\n" + performance.getEntriesByType("resource").map(r => r.name.slice(0, 90) + " " + Math.round(r.duration)).join("\n")`))
	return 0
}

// open loads an address as a tap on a keyboard button does: a new page.
func (c *chrome) open(address, test string) float64 {
	c.t.Helper()
	c.call("Page.navigate", map[string]any{"url": "about:blank"})
	time.Sleep(150 * time.Millisecond)
	c.call("Page.navigate", map[string]any{"url": address})
	return c.until(test, "0")
}

// tap presses a button of the first agent in the Panel, and waits for the test
// in the page that opens. The time goes over the change of pages.
func (c *chrome) tap(label, test string) float64 {
	c.t.Helper()
	find := fmt.Sprintf(`[...document.querySelectorAll(".view-agents button, .view-agents ui-button")].find(b => b.textContent.trim() === %q && b.offsetParent)`, label)
	if c.eval(`!!(`+find+`)`) != true {
		c.eval(`document.querySelector(".view-agents .arow .rowmain").click(); true`)
	}
	eventually(c.t, 5*time.Second, "the button "+label, func() bool { return c.eval(`!!(`+find+`)`) == true })
	c.eval(`window.name = String(Date.now()); ` + find + `.click(); true`)
	return c.until(test, `Number(window.name) - performance.timeOrigin`)
}

// key types a character in the open Terminal and waits until it shows.
func (c *chrome) key() float64 {
	c.t.Helper()
	const shown = `(document.querySelector(".xterm-rows").textContent.match(/~/g) || []).length`
	return c.eval(`new Promise(ok => { const n = ` + shown + `, from = performance.now(); window.rexTerminal.input("~", true);
		__watch(() => ` + shown + ` > n, from).then(ok); })`).(float64)
}

// profile prints the functions of the page that take the most time, with what
// they call.
func (c *chrome) profile(f func() float64) {
	c.call("Profiler.enable", nil)
	c.call("Profiler.setSamplingInterval", map[string]any{"interval": 200})
	c.call("Profiler.start", nil)
	f()
	var r struct {
		Profile struct {
			Nodes []struct {
				ID        int   `json:"id"`
				Children  []int `json:"children"`
				CallFrame struct {
					Name string `json:"functionName"`
					URL  string `json:"url"`
					Line int    `json:"lineNumber"`
				} `json:"callFrame"`
			} `json:"nodes"`
			Samples []int     `json:"samples"`
			Deltas  []float64 `json:"timeDeltas"`
		} `json:"profile"`
	}
	_ = json.Unmarshal(c.call("Profiler.stop", nil), &r)
	c.call("Profiler.disable", nil)
	self, name, children := map[int]float64{}, map[int]string{}, map[int][]int{}
	for i, id := range r.Profile.Samples {
		self[id] += r.Profile.Deltas[i] / 1000
	}
	for _, n := range r.Profile.Nodes {
		name[n.ID] = fmt.Sprintf("%s %s:%d", n.CallFrame.Name, filepath.Base(strings.SplitN(n.CallFrame.URL, "?", 2)[0]), n.CallFrame.Line+1)
		children[n.ID] = n.Children
	}
	all := map[string]float64{}
	var walk func(id int, above []string) float64
	walk = func(id int, above []string) float64 {
		sum := self[id]
		for _, ch := range children[id] {
			sum += walk(ch, append(above, name[id]))
		}
		if !slices.Contains(above, name[id]) {
			all[name[id]] += sum
		}
		return sum
	}
	if len(r.Profile.Nodes) > 0 {
		walk(r.Profile.Nodes[0].ID, nil)
	}
	names := slices.SortedFunc(maps.Keys(all), func(a, b string) int { return cmp.Compare(all[b], all[a]) })
	for _, n := range names[:min(28, len(names))] {
		fmt.Printf("   %6.1f  %s\n", all[n], n)
	}
}
