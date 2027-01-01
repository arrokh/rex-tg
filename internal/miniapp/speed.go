package miniapp

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The page shells and their scripts are the same for everyone and hold no
// data. A script has its version in its address, so a phone can keep it. The
// phone keeps the shell for a day. Every answer names the version of the
// script, and a page with an older one loads itself again.

var (
	appShell       = versioned(appHTML, map[string][]byte{"/app.js": appJS, "/early.js": earlyJS})
	lateUIShell    = lateUI(appShell)
	dashboardPage  = versioned(dashboardHTML, map[string][]byte{"/dashboard.js": dashboardJS, "/dashboard-analysis.js": dashboardAnalysisJS, "/dashboard-auth.js": dashboardAuthJS})
	gzipWriters    = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}
	timingViewName = regexp.MustCompile(`^[a-z]{1,16}$`)
)

const appVersionHeader = "X-Rex-App"

var appVersion = version(appJS)

func version(b []byte) string { return fmt.Sprintf("%.12x", sha256.Sum256(b)) }

// versioned adds the version of each script to its address in a shell.
func versioned(shell []byte, scripts map[string][]byte) []byte {
	for path, js := range scripts {
		shell = bytes.Replace(shell, []byte(`src="`+path+`"`), []byte(`src="`+path+"?v="+version(js)+`"`), 1)
	}
	return shell
}

var uiScript = regexp.MustCompile(`<script src="(/ui-sdk-[^"]+)"></script>\n`)

// lateUI is the shell of a Terminal or Annotate that a button opens. It shows
// the content first and loads the components after it (loadUI in app.js): they
// take longer to start than the page, and only menus and sheets need them.
func lateUI(shell []byte) []byte {
	return uiScript.ReplaceAll(shell, []byte(`<link rel="prefetch" href="$1" data-late-ui>`+"\n"))
}

// script serves a script of a page.
func (s *Server) script(js []byte) http.HandlerFunc {
	v := version(js)
	return func(w http.ResponseWriter, r *http.Request) {
		s.headers(w, "text/javascript; charset=utf-8")
		if r.URL.Query().Get("v") == v {
			w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
			_, _ = w.Write(js)
			return
		}
		writeUnlessKnown(w, r, js, v, "no-cache")
	}
}

// TelegramScriptURL is where Telegram has the script for Mini App pages.
const TelegramScriptURL = "https://telegram.org/js/telegram-web-app.js"

// WithTelegramScript serves Telegram's script from here (telegram_script.go in
// the daemon tells why).
func (s *Server) WithTelegramScript(get func() []byte) *Server {
	s.telegram = get
	return s
}

func (s *Server) telegramJS() []byte {
	if s.telegram == nil {
		return nil
	}
	return s.telegram()
}

func (s *Server) withOwnTelegram(shell []byte) []byte {
	js := s.telegramJS()
	if len(js) == 0 {
		return shell
	}
	return bytes.Replace(shell, []byte(telegramWebAppScript), []byte(`<script src="/telegram-web-app.js?v=`+version(js)+`"></script>`), 1)
}

func (s *Server) telegramFile(w http.ResponseWriter, r *http.Request) {
	js := s.telegramJS()
	if len(js) == 0 { // a page that the phone kept
		s.headers(w, "text/plain; charset=utf-8")
		http.Redirect(w, r, TelegramScriptURL, http.StatusFound)
		return
	}
	s.script(js)(w, r)
}

// writeUnlessKnown sends b, or only "not modified" when the browser has it.
func writeUnlessKnown(w http.ResponseWriter, r *http.Request, b []byte, v, keep string) {
	etag := `W/"` + v + `"`
	w.Header().Set("Cache-Control", keep)
	w.Header().Set("ETag", etag)
	for _, known := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		if strings.TrimSpace(known) == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	_, _ = w.Write(b)
}

const (
	minGzip     = 1024
	slowRequest = 500 * time.Millisecond
)

// speed compresses the answers and notes slow ones. The log has the path and
// the time, never the address's page ID.
func (s *Server) speed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" { // the Terminal's WebSocket
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		g := &gzipResponse{ResponseWriter: w, start: start, accepts: r.Method != http.MethodHead && acceptsGzip(r)}
		next.ServeHTTP(g, r)
		g.finish()
		if took := time.Since(start); took >= slowRequest && s.log != nil {
			s.log.Info("mini app: slow request", "path", r.URL.Path, "ms", took.Milliseconds())
		}
	})
}

func acceptsGzip(r *http.Request) bool {
	for _, e := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(e), ";")
		if name == "gzip" {
			q = strings.ReplaceAll(q, " ", "")
			return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
		}
	}
	return false
}

// gzipResponse decides at the first write: the handler has set its headers
// then. Handlers write their whole answer at once, so its length is known.
type gzipResponse struct {
	http.ResponseWriter
	start   time.Time
	accepts bool
	code    int
	started bool
	gz      *gzip.Writer
}

func (g *gzipResponse) WriteHeader(code int) {
	if g.code == 0 {
		g.code = code
	}
}

func (g *gzipResponse) begin(b []byte) {
	g.started = true
	h := g.Header()
	if g.code == 0 {
		g.code = http.StatusOK
	}
	if h.Get("Content-Type") == "" && len(b) > 0 {
		h.Set("Content-Type", http.DetectContentType(b))
	}
	h.Set(appVersionHeader, appVersion)
	h.Set("Server-Timing", fmt.Sprintf("app;dur=%.1f", float64(time.Since(g.start).Microseconds())/1000))
	if compressible(h.Get("Content-Type")) && h.Get("Content-Encoding") == "" && h.Get("Content-Range") == "" && g.code != http.StatusPartialContent {
		h.Add("Vary", "Accept-Encoding")
		if g.accepts && len(b) >= minGzip {
			h.Set("Content-Encoding", "gzip")
			h.Del("Content-Length")
			h.Del("Accept-Ranges")
			g.gz = gzipWriters.Get().(*gzip.Writer)
			g.gz.Reset(g.ResponseWriter)
		}
	}
	g.ResponseWriter.WriteHeader(g.code)
}

func (g *gzipResponse) Write(b []byte) (int, error) {
	if !g.started {
		g.begin(b)
	}
	if g.gz != nil {
		return g.gz.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipResponse) finish() {
	if !g.started && g.code != 0 {
		g.begin(nil)
	}
	if g.gz != nil {
		_ = g.gz.Close()
		gzipWriters.Put(g.gz)
		g.gz = nil
	}
}

func compressible(ctype string) bool {
	kind, _, _ := strings.Cut(ctype, ";")
	switch strings.TrimSpace(kind) {
	case "text/html", "text/css", "text/javascript", "text/csv", "text/plain", "application/json":
		return true
	}
	return false
}

// pageTiming is how long one page took to open, in milliseconds. It has no
// content and no IDs.
type pageTiming struct {
	View   string `json:"view"`
	Cached bool   `json:"cached"` // the phone still had the page's script
	Shell  int    `json:"shell"`  // the shell arrived
	Script int    `json:"script"` // the scripts ran
	Shown  int    `json:"shown"`  // the content is on the screen
	Last   bool   `json:"last"`   // that content was the last known one
	Fresh  int    `json:"fresh"`  // the Mac's answer arrived; 0: not yet
}

const maxTiming = 10 * 60 * 1000

func (s *Server) timing(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	var t pageTiming
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&t)
	for _, ms := range []int{t.Shell, t.Script, t.Shown, t.Fresh} {
		if ms < 0 || ms > maxTiming {
			err = io.ErrUnexpectedEOF
		}
	}
	if err != nil || !timingViewName.MatchString(t.View) {
		http.Error(w, `{"error":"Bad request."}`, http.StatusBadRequest)
		return
	}
	if s.log != nil {
		s.log.Info("mini app: page shown", "view", t.View, "script_cached", t.Cached, "shell_ms", t.Shell, "script_ms", t.Script, "shown_ms", t.Shown, "last_known", t.Last, "fresh_ms", t.Fresh)
	}
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// opened is one answer with everything that a page needs to show itself, so
// a page opens with one trip to the Mac.
type opened struct {
	Launch json.RawMessage `json:"launch,omitempty"` // a keyboard button that opens no page: a picker or an error
	ID     string          `json:"id,omitempty"`
	Page   json.RawMessage `json:"page,omitempty"` // the answer of /api/page
	Path   string          `json:"path,omitempty"` // the page's first request,
	Data   json.RawMessage `json:"data,omitempty"` // and its answer
}

// firstRequest is what a page of this kind asks for first. Slow answers are
// left out, as they would hold back the page.
var firstRequest = map[string]string{
	KindControl: "api/control?id=%s", KindAnnotate: "api/annotate?id=%s", KindConfig: "api/config?id=%s",
	KindTemplates: "api/templates?id=%s", KindBookmarks: "api/bookmarks?id=%s",
	KindFiles: "api/files?id=%s&path=", KindProject: "api/files?id=%s&path=",
}

// open answers /api/open?id=… and /api/open?go=…[&t=…][&conv=…]. Each part comes from
// its own handler, with this request's identity, so each makes its own checks.
func (s *Server) open(handler http.Handler) http.HandlerFunc {
	ask := func(r *http.Request, path string) *partAnswer {
		part := r.Clone(r.Context())
		u, err := url.Parse("/" + path)
		if err != nil {
			return &partAnswer{header: http.Header{}, code: http.StatusBadRequest}
		}
		part.URL, part.RequestURI = u, u.RequestURI()
		a := &partAnswer{header: http.Header{}, code: http.StatusOK}
		handler.ServeHTTP(a, part)
		return a
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.allowed(w, r) {
			return
		}
		q := r.URL.Query()
		out := opened{ID: q.Get("id")}
		if out.ID == "" {
			a := ask(r, "api/launch?"+r.URL.RawQuery)
			var l LaunchResult
			if a.code != http.StatusOK || json.Unmarshal(a.body.Bytes(), &l) != nil {
				a.copyTo(w)
				return
			}
			if l.Page == "" {
				_ = json.NewEncoder(w).Encode(opened{Launch: a.body.Bytes()})
				return
			}
			out.ID = l.Page
		}
		id := url.QueryEscape(out.ID)
		page := ask(r, "api/page?id="+id)
		var p struct {
			Kind string `json:"kind"`
		}
		if page.code != http.StatusOK || json.Unmarshal(page.body.Bytes(), &p) != nil {
			page.copyTo(w)
			return
		}
		out.Page = page.body.Bytes()
		if first := firstRequest[p.Kind]; first != "" {
			// Without this part the page asks by itself, and shows the problem.
			first = fmt.Sprintf(first, id)
			if a := ask(r, first); a.code == http.StatusOK && json.Valid(a.body.Bytes()) {
				out.Path, out.Data = first, a.body.Bytes()
			}
		}
		if p.Kind == KindScreen {
			if data := s.openTerminalWith(r, out.ID, q); data != nil {
				out.Path, out.Data = "api/terminal?id="+id, data
			}
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

// partAnswer keeps the answer of one handler in memory.
type partAnswer struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (a *partAnswer) Header() http.Header         { return a.header }
func (a *partAnswer) WriteHeader(code int)        { a.code = code }
func (a *partAnswer) Write(b []byte) (int, error) { return a.body.Write(b) }

func (a *partAnswer) copyTo(w http.ResponseWriter) {
	w.WriteHeader(a.code)
	_, _ = w.Write(a.body.Bytes())
}
