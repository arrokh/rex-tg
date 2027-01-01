package miniapp

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func rawGet(t *testing.T, h http.Handler, path string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func unzip(t *testing.T, b []byte) []byte {
	t.Helper()
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Opening a page again costs a few bytes: the script stays on the phone, and
// the shell is only checked.
func TestPageOpensAgainFromTheCache(t *testing.T) {
	s, _, _, _ := newKeyServer(t)
	h := s.Handler()
	zip := map[string]string{"Accept-Encoding": "gzip, br"}
	shell := rawGet(t, h, "/app?p=a1", zip)
	html := unzip(t, shell.Body.Bytes())
	if shell.Header().Get("Cache-Control") != "private, max-age=86400" || shell.Header().Get("Vary") != "Accept-Encoding" || !bytes.Equal(html, appShell) {
		t.Fatalf("shell: %v", shell.Header())
	}
	script := regexp.MustCompile(`/app\.js\?v=[0-9a-f]{24}`).Find(html)
	if script == nil {
		t.Fatal("the shell names no version of app.js")
	}
	js := rawGet(t, h, string(script), zip)
	if js.Header().Get("Cache-Control") != "public, max-age=604800, immutable" || !bytes.Equal(unzip(t, js.Body.Bytes()), appJS) {
		t.Errorf("script: %v", js.Header())
	}
	zip["If-None-Match"] = shell.Header().Get("ETag")
	again := rawGet(t, h, "/app?p=a1", zip)
	if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("again: %d, %d bytes, %v", again.Code, again.Body.Len(), again.Header())
	}
	// An old shell must get the script of today, and not keep it.
	old := rawGet(t, h, "/app.js?v=old", nil)
	if old.Header().Get("Cache-Control") != "no-cache" || !bytes.Equal(old.Body.Bytes(), appJS) {
		t.Errorf("another version: %v", old.Header())
	}
}

func appSource(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSmallScriptIsFromTheSource(t *testing.T) {
	first, _, _ := strings.Cut(string(appJS), "\n")
	if want := fmt.Sprintf("// app.js %x", sha256.Sum256([]byte(appSource(t)))); first != want {
		t.Fatal("app.min.js is not from this app.js: run make miniapp-js")
	}
}

// The sizes that a phone loads, with gzip. A new library or a big page must be
// a decision, not an accident.
func TestPageSizes(t *testing.T) {
	size := func(b []byte) int {
		var out bytes.Buffer
		z := gzip.NewWriter(&out)
		_, _ = z.Write(b)
		_ = z.Close()
		return out.Len()
	}
	for _, x := range []struct {
		name     string
		got, max int
	}{{"app.html", size(appShell), 20 << 10}, {"app.js", size(appJS), 80 << 10}, {"ui-sdk", len(uiSDKJS), 200 << 10}} {
		if x.got > x.max {
			t.Errorf("%s: %d bytes with gzip, more than %d", x.name, x.got, x.max)
		}
	}
}

func TestGzipResponse(t *testing.T) {
	long := strings.Repeat("text ", 1000)
	for _, tc := range []struct {
		name, ctype, body, accept string
		code                      int
		zipped                    bool
	}{
		{"json", "application/json", long, "gzip", 200, true},
		{"an error keeps its code", "application/json", long, "gzip", 403, true},
		{"small", "application/json", `{"ok":true}`, "gzip", 200, false},
		{"not asked for", "application/json", long, "", 200, false},
		{"refused", "application/json", long, "gzip;q=0", 200, false},
		{"a picture", "image/png", long, "gzip", 200, false},
		{"a part of a file", "text/plain", long, "gzip", 206, false},
	} {
		h := (&Server{}).speed(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.ctype)
			w.WriteHeader(tc.code)
			_, _ = io.WriteString(w, tc.body[:len(tc.body)/2])
			_, _ = io.WriteString(w, tc.body[len(tc.body)/2:])
		}))
		w := rawGet(t, h, "/x", map[string]string{"Accept-Encoding": tc.accept})
		got := w.Body.Bytes()
		if zipped := w.Header().Get("Content-Encoding") == "gzip"; zipped != tc.zipped || w.Code != tc.code {
			t.Errorf("%s: code %d, zipped %v", tc.name, w.Code, zipped)
		} else if zipped {
			got = unzip(t, got)
		}
		if string(got) != tc.body {
			t.Errorf("%s: another body", tc.name)
		}
	}
}

func TestPageTiming(t *testing.T) {
	s, _, _, _ := newKeyServer(t)
	var log bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&log, nil))
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	key := map[string]string{"X-Rex-Key": testKey}
	const good = `{"view":"annotate","cached":true,"shell":40,"script":90,"shown":200,"last":true,"fresh":450}`
	if code, _ := c.do("POST", "/api/timing", nil, good); code == http.StatusOK || log.Len() > 0 && strings.Contains(log.String(), "page shown") {
		t.Errorf("without a login: %d, %s", code, log.String())
	}
	if code, _ := c.do("POST", "/api/timing", key, good); code != http.StatusOK ||
		!strings.Contains(log.String(), "view=annotate script_cached=true shell_ms=40 script_ms=90 shown_ms=200 last_known=true fresh_ms=450") {
		t.Errorf("code %d, log %s", code, log.String())
	}
	for _, bad := range []string{`{"view":"a b"}`, `{"view":"annotate","shown":-1}`, `{"view":"annotate","shown":99999999}`, `x`} {
		if code, _ := c.do("POST", "/api/timing", key, bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, code)
		}
	}
}

// One request opens a page, also from a keyboard button, and each part keeps
// its own checks.
func TestOpenAnswersInOneTrip(t *testing.T) {
	s, _, _, _ := newKeyServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	key := map[string]string{"X-Rex-Key": testKey}
	for _, path := range []string{"/api/open?id=an1", "/api/open?go=annotate&t=7"} {
		code, got := c.do("GET", path, key, "")
		page, _ := got["page"].(map[string]any)
		data, _ := got["data"].(map[string]any)
		if code != http.StatusOK || got["id"] != "an1" || page["kind"] != "annotate" || got["path"] != "api/annotate?id=an1" || len(data["items"].([]any)) != 2 {
			t.Fatalf("%s: %d %v", path, code, got)
		}
		_, alone := c.do("GET", "/api/annotate?id=an1", key, "")
		if !reflect.DeepEqual(data, alone) {
			t.Errorf("%s: the data differs from its own request", path)
		}
	}
	if code, got := c.do("GET", "/api/open?go=annotate", key, ""); code != http.StatusOK || got["page"] != nil || got["launch"].(map[string]any)["pick"] == nil {
		t.Errorf("a button without a topic: %d %v", code, got)
	}
	for path, want := range map[string]int{"/api/open?id=none": http.StatusNotFound, "/api/open?go=nothing": http.StatusBadRequest} {
		if code, got := c.do("GET", path, key, ""); code != want || got["error"] == nil {
			t.Errorf("%s: %d %v, want %d", path, code, got, want)
		}
	}
	for _, bad := range []map[string]string{nil, {"X-Rex-Key": "wrong"}} {
		if code, got := c.do("GET", "/api/open?id=an1", bad, ""); code == http.StatusOK || got["page"] != nil {
			t.Errorf("refused login: %d %v", code, got)
		}
	}
}

// A page outside Telegram may read only itself, so it must not use /api/open.
func TestExternalPagesDoNotUseOpen(t *testing.T) {
	js := appSource(t)
	if !strings.Contains(js, `if (!externalMode) { return api("api/open?" + query + (window.rexTerminalHint ? window.rexTerminalHint() : ""), undefined, 12000); }`) ||
		!strings.Contains(js, `return api("api/page?" + query, undefined, 12000)`) {
		t.Error("app.js reads /api/open in an external page")
	}
	if !strings.Contains(js, `checkVersion(r.headers.get("`+appVersionHeader+`"))`) {
		t.Error("app.js does not check the version of the answers")
	}
}

// Terminal and Annotate load the components after their content. Every other page
// has them before app.js.
func TestShellsWithLateComponents(t *testing.T) {
	s, _, _, _ := newKeyServer(t)
	h := s.Handler()
	for path, late := range map[string]bool{"/app?go=screen&t=1": true, "/app?go=annotate&t=1": true, "/app?go=panel": false, "/app?p=a1": false} {
		html := rawGet(t, h, path, nil).Body.String()
		if strings.Contains(html, `<script src="/ui-sdk-`) == late || strings.Contains(html, "data-late-ui") != late {
			t.Errorf("%s: late components %v", path, !late)
		}
		early, app := strings.Index(html, `<script src="/early.js?v=`), strings.Index(html, `<script src="/app.js?v=`)
		if early < 0 || early > strings.Index(html, telegramWebAppScript) || app < early {
			t.Errorf("%s: early.js is not the first script", path)
		}
	}
	for _, path := range []string{"/app?p=a1&from=external-answer"} {
		if html := rawGet(t, h, path, nil).Body.String(); strings.Contains(html, "data-late-ui") {
			t.Errorf("%s has late components", path)
		}
	}
}

// With Telegram's script on the Mac, a page needs no other site.
func TestTelegramScriptFromTheMac(t *testing.T) {
	s, _, _, _ := newKeyServer(t)
	var js []byte
	s.WithTelegramScript(func() []byte { return js })
	h := s.Handler()
	if got := rawGet(t, h, "/app?go=screen", nil); !strings.Contains(got.Body.String(), telegramWebAppScript) {
		t.Error("without a script here, the page must load Telegram's")
	}
	if got := rawGet(t, h, "/telegram-web-app.js?v=old", nil); got.Code != http.StatusFound || got.Header().Get("Location") != TelegramScriptURL {
		t.Errorf("without a script: %d %v", got.Code, got.Header())
	}
	js = []byte("window.Telegram = {}")
	page := rawGet(t, h, "/app?go=screen", nil)
	src := regexp.MustCompile(`/telegram-web-app\.js\?v=[0-9a-f]{24}`).FindString(page.Body.String())
	if src == "" || strings.Contains(page.Body.String(), "https://telegram.org") {
		t.Fatal("the page still loads it from telegram.org")
	}
	got := rawGet(t, h, src, nil)
	if got.Body.String() != string(js) || !strings.Contains(got.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("script: %q %v", got.Body, got.Header())
	}
	if again := rawGet(t, h, "/app?go=screen", map[string]string{"If-None-Match": page.Header().Get("ETag")}); again.Code != http.StatusNotModified {
		t.Errorf("the same page again: %d", again.Code)
	}
}
