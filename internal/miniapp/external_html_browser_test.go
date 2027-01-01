//go:build browser

package miniapp

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A file in the browser draws its diagram, and its scripts reach nothing else.
func TestExternalHTMLDrawsAndCannotEscape(t *testing.T) {
	root := t.TempDir()
	const page = `<!doctype html><html><body><pre id="d"></pre>
<script src="../lib/mermaid.min.js"></script>
<script>
(async () => {
  const out = {};
  mermaid.initialize({ startOnLoad: false, securityLevel: "strict" });
  document.getElementById("d").innerHTML = (await mermaid.render("one", "flowchart LR\n A --> B")).svg;
  out.nodes = document.querySelectorAll("svg .node").length;
  out.origin = self.origin;
  const tries = {
    fetch: () => fetch("/leak?fetch"), beacon: () => { if (!navigator.sendBeacon("/leak?beacon")) { throw 1; } },
    storage: () => localStorage.getItem("x"), cookie: () => { document.cookie = "a=b"; }, parent: () => parent.document.body.innerHTML,
    top: () => { top.location = "/leak?top"; }, open: () => { if (!window.open("/leak?open")) { throw 1; } },
    socket: () => new Promise((ok, no) => { const s = new WebSocket("ws://" + new URL(document.baseURI).host + "/leak?ws"); s.onopen = ok; s.onerror = no; }),
  };
  for (const k in tries) { try { await tries[k](); out[k] = "worked"; } catch (e) { out[k] = "stopped"; } }
  new Image().src = "/leak?img";
  const f = document.createElement("form"); f.action = "/leak?form"; document.body.append(f); f.submit();
  const i = document.createElement("iframe"); i.src = "/leak?frame"; document.body.append(i);
  const s = document.createElement("script"); s.src = "/leak?script"; document.body.append(s);
  parent.postMessage(out, "*");
  setTimeout(() => { location = "/leak?self"; }, 100);
})();
</script></body></html>`
	if err := os.WriteFile(filepath.Join(root, "flow.html"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		return Page{Kind: KindFiles, Title: "Files", Dir: root}, id == "files"
	}, nil).WithFiles(func() bool { return true }, nil).WithTailnetOnly(true).
		WithLogins(&fakeLogins{allow: map[string]bool{"me@example.com": true}})
	handler := s.Handler()
	var leaks atomic.Value
	leaks.Store("")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/leak" {
			leaks.Store(leaks.Load().(string) + " " + r.URL.RawQuery)
			return
		}
		r.Header.Set("Tailscale-User-Login", "me@example.com")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()

	b := newPhone(t)
	b.ab("", "open", server.URL+"/app.js") // the listener needs a page before the file's
	b.ab("", "open", server.URL+"/external/file?id=files&path=flow.html")
	b.eval(`window.addEventListener("message", e => { window.__out = e.data; }); true`)
	b.eval(`(() => { const f = document.querySelector("iframe"); f.srcdoc = f.srcdoc; return true; })()`) // run it again, now with the listener
	b.wait(`!!window.__out`)
	b.check("the diagram is drawn", `window.__out.nodes === 2`)
	b.check("it has an origin of its own", `window.__out.origin === "null"`)
	for _, k := range []string{"fetch", "storage", "cookie", "parent", "top", "open", "socket"} {
		b.check("a script of the file must not get "+k, `window.__out["`+k+`"] === "stopped"`)
	}
	time.Sleep(time.Second)
	if got := strings.TrimSpace(leaks.Load().(string)); got != "" {
		t.Errorf("requests left the file: %s", got)
	}
	b.check("the page stays", `location.pathname === "/external/file" && !!document.querySelector("iframe")`)
	if shot := os.Getenv("HTML_SHOT"); shot != "" {
		b.ab("", "screenshot", shot)
	}
}
