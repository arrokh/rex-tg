package miniapp

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The page shells and their scripts are the same for everyone and hold no
// data. A script has its version in its address, so a phone can keep it. The
// phone asks for the shell each time, and gets it again only when it changed.

var (
	appShell       = versioned(appHTML, map[string][]byte{"/app.js": appJS})
	dashboardPage  = versioned(dashboardHTML, map[string][]byte{"/dashboard.js": dashboardJS, "/dashboard-analysis.js": dashboardAnalysisJS, "/dashboard-auth.js": dashboardAuthJS})
	gzipWriters    = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}
	timingViewName = regexp.MustCompile(`^[a-z]{1,16}$`)
)

func version(b []byte) string { return fmt.Sprintf("%.12x", sha256.Sum256(b)) }

// versioned adds the version of each script to its address in a shell.
func versioned(shell []byte, scripts map[string][]byte) []byte {
	for path, js := range scripts {
		shell = bytes.Replace(shell, []byte(`src="`+path+`"`), []byte(`src="`+path+"?v="+version(js)+`"`), 1)
	}
	return shell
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
		writeUnlessKnown(w, r, js, v)
	}
}

// writeUnlessKnown sends b, or only "not modified" when the browser has it.
func writeUnlessKnown(w http.ResponseWriter, r *http.Request, b []byte, v string) {
	etag := `W/"` + v + `"`
	w.Header().Set("Cache-Control", "no-cache") // keep it, but ask each time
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
	Total  int    `json:"total"`  // the same, from the first load of a keyboard button
}

const maxTiming = 10 * 60 * 1000

func (s *Server) timing(w http.ResponseWriter, r *http.Request) {
	if !s.allowed(w, r) {
		return
	}
	var t pageTiming
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&t)
	for _, ms := range []int{t.Shell, t.Script, t.Shown, t.Total} {
		if ms < 0 || ms > maxTiming {
			err = io.ErrUnexpectedEOF
		}
	}
	if err != nil || !timingViewName.MatchString(t.View) {
		http.Error(w, `{"error":"Bad request."}`, http.StatusBadRequest)
		return
	}
	if s.log != nil {
		s.log.Info("mini app: page shown", "view", t.View, "script_cached", t.Cached, "shell_ms", t.Shell, "script_ms", t.Script, "shown_ms", t.Shown, "total_ms", t.Total)
	}
	_, _ = io.WriteString(w, `{"ok":true}`)
}
