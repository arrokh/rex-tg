package miniapp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeLauncher struct {
	view       string
	thread     int64
	conv       int64
	calls      int
	exactCalls int
}

func (f *fakeLauncher) Launch(_ context.Context, view string, thread int64) LaunchResult {
	f.calls++
	f.view, f.thread = view, thread
	if thread == 0 && view != ViewPanel {
		return LaunchResult{Pick: []TopicPick{{Thread: 7, Name: "api", Live: true}}}
	}
	return LaunchResult{Page: "an1"}
}

func (f *fakeLauncher) LaunchAnnotateExact(_ context.Context, thread, conv int64) (LaunchResult, error) {
	f.exactCalls++
	f.thread, f.conv = thread, conv
	return LaunchResult{Page: "an1"}, nil
}

type fakeAnnotations struct {
	before, conv int64
	drafts       map[int64]string
	bookmarks    map[int64]bool
	bookmarkCall [][3]int64
}

func (f *fakeAnnotations) Answers(_ context.Context, thread, conv, before int64, n int) ([]AnswerItem, bool, error) {
	f.before, f.conv = before, conv
	at := time.Date(2026, 11, 16, 10, 20, 0, 0, time.Local)
	return []AnswerItem{
		{ID: 12, At: at, Markdown: "All **done**.", Bookmarkable: true},
		{ID: 9, At: at.Add(-time.Hour), Markdown: "a <b>tag</b>\nnext line\n\nnew paragraph", Plain: true, Bookmarkable: true, Bookmarked: true},
	}, true, nil
}

func (f *fakeAnnotations) BookmarkAnswer(_ context.Context, thread, conv, answer int64) (AnswerBookmarkResult, error) {
	f.bookmarkCall = append(f.bookmarkCall, [3]int64{thread, conv, answer})
	if f.bookmarks == nil {
		f.bookmarks = map[int64]bool{}
	}
	if f.bookmarks[answer] {
		return AnswerBookmarkResult{Saved: true}, nil
	}
	f.bookmarks[answer] = true
	return AnswerBookmarkResult{Saved: true, Created: true}, nil
}

func (f *fakeAnnotations) SaveDraft(_ context.Context, thread, conv int64, text string) (string, error) {
	f.conv = conv
	if f.drafts == nil {
		f.drafts = map[int64]string{}
	}
	f.drafts[thread] = text
	return "d1", nil
}

const testKey = "k3y-0123456789abcdef"

// newKeyServer serves an answer page, the control panel, and an Annotate
// page, with the keyboard's key on.
func newKeyServer(t *testing.T) (*Server, *fakeControl, *fakeLauncher, *fakeAnnotations) {
	pages := map[string]Page{
		"a1":  {Kind: KindAnswer, Title: "Answer", Text: "hello"},
		"c1":  {Kind: KindControl, Title: "rex-tg"},
		"an1": {Kind: KindAnnotate, Title: "✍️ api", Thread: 7, Conv: 5},
	}
	fc, fl, fa := &fakeControl{}, &fakeLauncher{}, &fakeAnnotations{}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithControl(fc, t.TempDir()).
		WithLaunch(fl, func(k string) bool { return k == testKey }).
		WithAnnotate(fa)
	return s, fc, fl, fa
}

type caller struct {
	t   *testing.T
	url string
}

func (c caller) doText(method, path string, hdr map[string]string) (int, string) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.url+path, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

func (c caller) do(method, path string, hdr map[string]string, body string) (int, map[string]any) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.url+path, bytes.NewBufferString(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

// The keyboard's key opens pages and can run validated panel actions; a wrong
// key opens nothing, and the key does not waive action validation.
func TestKeyCanAct(t *testing.T) {
	s, fc, _, _ := newKeyServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	key := map[string]string{"X-Rex-Key": testKey}

	if code, body := c.do("GET", "/api/page?id=a1", key, ""); code != http.StatusOK || !strings.Contains(body["html"].(string), "hello") {
		t.Fatalf("a page with the key: %d %v", code, body)
	}
	if code, body := c.do("GET", "/api/control?id=c1", key, ""); code != http.StatusOK || body["readonly"] != nil {
		t.Fatalf("the panel with the key: %d %v", code, body)
	}
	action := `{"op":"open","act":"0123456789abcdef","pane":3}`
	jsonKey := map[string]string{"X-Rex-Key": testKey, "Content-Type": "application/json"}
	if code, body := c.do("POST", "/api/control/do?id=c1", jsonKey, action); code != http.StatusOK || body["ok"] != true || len(fc.did) != 1 {
		t.Fatalf("an action with the key: %d %v, ran %d", code, body, len(fc.did))
	}
	for _, body := range []string{`{"op":"wipe","act":"0123456789abcdef"}`, `{"op":"open","act":"short","pane":3}`, `{"op":"open","act":"0123456789abcdef","pane":3,"extra":1}`, `{"op":"notes","act":"0123456789abcdef","thread":7,"conv":5,"text":"x"}`} {
		if code, _ := c.do("POST", "/api/control/do?id=c1", jsonKey, body); code != http.StatusBadRequest {
			t.Errorf("invalid keyed action %s: %d", body, code)
		}
	}
	if len(fc.did) != 1 {
		t.Fatalf("an invalid keyed action ran: %+v", fc.did)
	}
	if code, body := c.do("POST", "/api/control/do?id=c1", map[string]string{"X-Rex-Key": "wrong", "Content-Type": "application/json"}, action); code != http.StatusForbidden || len(fc.did) != 1 {
		t.Fatalf("an action with a wrong key: %d %v, ran %d", code, body, len(fc.did))
	}
	code, body := c.do("GET", "/api/page?id=a1", map[string]string{"X-Rex-Key": "wrong"}, "")
	if msg, _ := body["error"].(string); code != http.StatusForbidden || !strings.Contains(msg, "/help") {
		t.Fatalf("a wrong key: %d %v", code, body)
	}
	// Signed init data still opens the panel and can act.
	owner := map[string]string{"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, time.Now()))}
	if code, body := c.do("GET", "/api/control?id=c1", owner, ""); code != http.StatusOK || body["readonly"] != nil {
		t.Fatalf("the panel signed: %d %v", code, body)
	}
	// Without a pairing, the key opens nothing.
	s.owner = func() int64 { return 0 }
	if code, _ := c.do("GET", "/api/page?id=a1", key, ""); code != http.StatusForbidden {
		t.Fatalf("a key before pairing: %d", code)
	}
}

// With tailnet_only, only requests that came through tailscale serve from a
// tailnet user's device are answered, the page shell too.
func TestTailnetOnly(t *testing.T) {
	s, _, _, _ := newKeyServer(t)
	s.WithTailnetOnly(true)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	for _, h := range []map[string]string{
		{},
		{"X-Rex-Key": testKey},
		{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com", "Tailscale-Funnel-Request": "?1"},
	} {
		if code, _ := c.do("GET", "/api/page?id=a1", h, ""); code != http.StatusForbidden {
			t.Errorf("%v: %d", h, code)
		}
	}
	if code, _ := c.do("GET", "/app", nil, ""); code != http.StatusForbidden {
		t.Errorf("the shell from outside: %d", code)
	}
	if code, _ := c.do("GET", "/api/page?id=a1", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com"}, ""); code != http.StatusOK {
		t.Errorf("from the tailnet: %d", code)
	}
}

// A keyboard button asks for its page; a button without a topic gets the
// topics to pick from.
func TestLaunch(t *testing.T) {
	s, _, fl, _ := newKeyServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	key := map[string]string{"X-Rex-Key": testKey}
	if code, body := c.do("GET", "/api/launch?go=screen&t=7", key, ""); code != http.StatusOK || body["page"] != "an1" || fl.view != ViewScreen || fl.thread != 7 {
		t.Fatalf("screen of 7: %d %v %+v", code, body, fl)
	}
	if code, _ := c.do("GET", "/api/launch?go=project&t=7", key, ""); code != http.StatusOK || fl.view != ViewProject || fl.thread != 7 {
		t.Errorf("project of 7: %d %+v", code, fl)
	}
	if code, body := c.do("GET", "/api/launch?go=annotate", key, ""); code != http.StatusOK || len(body["pick"].([]any)) != 1 {
		t.Fatalf("no topic: %d %v", code, body)
	}
	exactCalls := fl.exactCalls
	if code, body := c.do("GET", "/api/launch?go=annotate&t=7&conv=5", key, ""); code != http.StatusOK || body["page"] != "an1" || fl.exactCalls != exactCalls+1 || fl.thread != 7 || fl.conv != 5 {
		t.Fatalf("exact Annotate pair: %d %v %+v", code, body, fl)
	}
	genericCalls, exactCalls := fl.calls, fl.exactCalls
	for _, q := range []string{
		"go=annotate&conv=5", "go=annotate&t=0&conv=5", "go=annotate&t=7&conv=0",
		"go=annotate&t=7&conv=no", "go=annotate&t=7&conv=",
		"go=annotate&t=7&conv=+5", "go=annotate&t=7&conv=5&conv=6",
		"go=annotate&t=7&t=8&conv=5", "go=screen&t=7&conv=5",
	} {
		if code, body := c.do("GET", "/api/launch?"+q, key, ""); code != http.StatusBadRequest {
			t.Errorf("invalid exact launch %s: %d %v", q, code, body)
		}
	}
	if fl.calls != genericCalls || fl.exactCalls != exactCalls {
		t.Errorf("invalid exact launches fell back: generic %d->%d exact %d->%d", genericCalls, fl.calls, exactCalls, fl.exactCalls)
	}
	for _, q := range []string{"go=wipe", "go=screen&t=x", "go=screen&t=-1"} {
		if code, _ := c.do("GET", "/api/launch?"+q, key, ""); code != http.StatusBadRequest {
			t.Errorf("%s: %d", q, code)
		}
	}
	if code, _ := c.do("GET", "/api/launch?go=panel", nil, ""); code != http.StatusForbidden {
		t.Errorf("without key or init data: %d", code)
	}
}

// The Annotate page reads answers ten at a time, rendered, and keeps notes
// as a draft that sends nothing by itself.
func TestAnnotate(t *testing.T) {
	s, _, _, fa := newKeyServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	key := map[string]string{"X-Rex-Key": testKey}
	code, body := c.do("GET", "/api/annotate?id=an1&before=20", key, "")
	if code != http.StatusOK || body["more"] != true || fa.before != 20 || fa.conv != 5 {
		t.Fatalf("list: %d %v before=%d conv=%d", code, body, fa.before, fa.conv)
	}
	items := body["items"].([]any)
	first, second := items[0].(map[string]any), items[1].(map[string]any)
	if first["id"] != float64(12) || first["at"] != "Nov 16 10:20" || !strings.Contains(first["html"].(string), "<strong>done</strong>") || first["bookmarkable"] != true || first["bookmarked"] != false {
		t.Errorf("markdown item: %v", first)
	}
	if second["bookmarked"] != true {
		t.Errorf("saved state missing from item: %v", second)
	}
	if h := second["html"].(string); !strings.Contains(h, "a &lt;b&gt;tag&lt;/b&gt;<br>next line</p>") || !strings.Contains(h, "<p>new paragraph</p>") {
		t.Errorf("plain item: %q", h)
	}
	if code, _ := c.do("GET", "/api/annotate?id=a1", key, ""); code != http.StatusNotFound {
		t.Errorf("another kind of page: %d", code)
	}

	jsonKey := map[string]string{"X-Rex-Key": testKey, "Content-Type": "application/json"}
	if code, body := c.do("POST", "/api/annotate/draft?id=an1", jsonKey, `{"text":"> quote\n\nnote"}`); code != http.StatusOK || body["draft"] != "d1" || fa.drafts[7] != "> quote\n\nnote" {
		t.Fatalf("draft: %d %v %v", code, body, fa.drafts)
	}
	for _, b := range []string{`{"text":"  "}`, `{"text":"x","more":1}`, `{"text":"` + strings.Repeat("x", maxDraftBytes+1) + `"}`} {
		if code, _ := c.do("POST", "/api/annotate/draft?id=an1", jsonKey, b); code != http.StatusBadRequest {
			t.Errorf("%.40s: %d", b, code)
		}
	}
	if code, _ := c.do("POST", "/api/annotate/draft?id=an1", key, `{"text":"x"}`); code != http.StatusUnsupportedMediaType {
		t.Errorf("not JSON: %d", code)
	}
}

func TestAnnotateKeyboardNavigationAndReviewShortcut(t *testing.T) {
	js, html := string(appJS), string(appHTML)
	for _, want := range []string{
		`var targets = page.querySelectorAll(".ans [data-bk]");`,
		`var initialFocusPending = true, initialFocusAfterSheet = null;`,
		`function focusInitialBlock(afterSheet) {`,
		`var target = page.querySelector(".ans [data-bk]");`,
		`if (hasOpenSheet()) { return; }`,
		`if (afterSheet && !target) { initialFocusAfterSheet = active; return; }`,
		`var returnedFromSheet = initialFocusAfterSheet && active === initialFocusAfterSheet;`,
		`if (initialFocusAfterSheet && !returnedFromSheet) { initialFocusAfterSheet = null; }`,
		`if (!afterSheet && !returnedFromSheet && active && active !== document.body && active !== page) { return; }`,
		`initialFocusAfterSheet = null;`,
		`target.focus({ preventScroll: true });`,
		`if (!again) { restorePagePosition(); focusInitialBlock(true); }`,
		`}, function () { voice.cancel(); reviewUI = null; focusInitialBlock(true); });`,
		`more = !!r.more && !!(r.items && r.items.length);
          refreshBadges();
          focusInitialBlock();`,
		`markBlocks(page, one);
        wire(page, one);
        refreshBadges();
        focusInitialBlock();`,
		`function answerBlockShortcutEnabled() {`,
		`shortcutAPI.registerShortcut("j", function () { moveAnswerBlock(1); }, { repeat: true, allowInInput: false, description: "Next answer block", when: answerBlockShortcutEnabled })`,
		`shortcutAPI.registerShortcut("k", function () { moveAnswerBlock(-1); }, { repeat: true, allowInInput: false, description: "Previous answer block", when: answerBlockShortcutEnabled })`,
		`var key = ev.key.toLowerCase(), direction = key === "j" ? 1 : key === "k" ? -1 : 0;`,
		`var index = current ? Array.prototype.indexOf.call(targets, current) : -1;`,
		`if (index < 0) { index = direction > 0 ? -1 : targets.length; }`,
		`if (!direction || hasOpenSheet()) { return; }`,
		`next.focus();`,
		`bar.setAttribute("role", "region");`,
		`bar.setAttribute("aria-label", "Annotate controls");`,
		`var navHint = el("span", "anavhint", "J / K move · Enter/Space note");`,
		`bar.appendChild(navHint);`,
		`e.setAttribute("aria-keyshortcuts", "j k Enter Space");`,
		`review.setAttribute("aria-keyshortcuts", shortcutAPI.ariaKeyshortcuts("mod+shift+enter"));`,
		`review.setAttribute("aria-keyshortcuts", "Meta+Shift+Enter Control+Shift+Enter");`,
		`shortcutAPI.formatShortcut("mod+shift+enter")`,
		`shortcutAPI.registerShortcut("mod+shift+enter", openReviewShortcut, {`,
		`var reviewKeys = el("kbd", "review-keys", "⇧⌘↵");`,
		`reviewKeys.setAttribute("aria-hidden", "true");`,
		`review.click();`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks Annotate keyboard behavior %q", want)
		}
	}
	for _, want := range []string{
		`.anavhint { flex: 1 1 auto; min-width: 0; color: var(--hint); text-align: center;`,
		`@media (max-width: 360px) { .abar { gap: 8px; } .anavhint { font-size: 0.625rem; } }`,
		`.abar .review-keys { display: none; margin-left: 8px; padding-left: 8px; border-left: 1px solid color-mix(in srgb, var(--btn-fg) 45%, transparent); font: 500 0.75rem/1 -apple-system, system-ui, sans-serif; opacity: 1; }`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("app.html lacks Annotate keyboard hint %q", want)
		}
	}
}

func TestAnnotateBookmarkButtonUsesSavedStateAndBoundAction(t *testing.T) {
	js, html := string(appJS), string(appHTML)
	for _, want := range []string{
		`pg.kind === "annotate" && it.bookmarkable`,
		`button("", "ibtn ans-bookmark")`,
		`api("api/annotate/bookmark?id=" + encodeURIComponent(id), { answer: item.id })`,
		`control.setAttribute("aria-label", label);`,
		`item.bookmarked = true;`,
		`setBookmarkButton(it, saveAnswer, false);`,
		`!externalAnswerMode`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks Annotate bookmark-card behavior %q", want)
		}
	}
	for _, want := range []string{
		`.ans-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; min-height: 44px; padding: 0;`,
		`.ans-bookmark { flex: none; width: 44px; height: 44px; border-radius: 50%; background: transparent; color: var(--link); box-shadow: none; }`,
		`.ans-bookmark:not(:disabled):hover { background: color-mix(in srgb, var(--link) 12%, transparent); }`,
		`@media (hover: hover) and (pointer: fine) { .abar .review-keys { display: inline; } }`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("app.html lacks integrated bookmark-card layout %q", want)
		}
	}
}

// Saving a bookmark is page-bound and idempotent. It needs fresh signed
// Telegram data or a keyboard key from the verified owner Tailscale login.
func TestAnnotateBookmark(t *testing.T) {
	s, _, _, fa := newKeyServer(t)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	body := `{"answer":12}`
	signed := map[string]string{"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, time.Now())), "Content-Type": "application/json"}
	if code, result := c.do("POST", "/api/annotate/bookmark?id=an1", signed, body); code != http.StatusOK || result["bookmarked"] != true || result["created"] != true {
		t.Fatalf("save bookmark: %d %v", code, result)
	}
	if code, result := c.do("POST", "/api/annotate/bookmark?id=an1", signed, body); code != http.StatusOK || result["bookmarked"] != true || result["created"] != false {
		t.Fatalf("repeat bookmark: %d %v", code, result)
	}
	if len(fa.bookmarkCall) != 2 || fa.bookmarkCall[0] != [3]int64{7, 5, 12} {
		t.Fatalf("bookmark calls = %v", fa.bookmarkCall)
	}
	for _, tc := range []struct {
		path string
		hdr  map[string]string
		body string
		want int
	}{
		{"/api/annotate/bookmark?id=a1", signed, body, http.StatusNotFound},
		{"/api/annotate/bookmark?id=an1", signed, `{"answer":0}`, http.StatusBadRequest},
		{"/api/annotate/bookmark?id=an1", signed, `{"answer":12,"other":1}`, http.StatusBadRequest},
		{"/api/annotate/bookmark?id=an1", signed, `{"answer":12} {}`, http.StatusBadRequest},
		{"/api/annotate/bookmark?id=an1", map[string]string{"X-Rex-Key": testKey, "Content-Type": "application/json"}, body, http.StatusForbidden},
		{"/api/annotate/bookmark?id=an1", map[string]string{"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, time.Now().Add(-2*time.Hour))), "Content-Type": "application/json"}, body, http.StatusForbidden},
		{"/api/annotate/bookmark?id=an1", signed, body[:0], http.StatusBadRequest},
	} {
		if code, _ := c.do("POST", tc.path, tc.hdr, tc.body); code != tc.want {
			t.Errorf("%s %.40q: status %d, want %d", tc.path, tc.body, code, tc.want)
		}
	}
	if code, _ := c.do("POST", "/api/annotate/bookmark?id=an1", map[string]string{"X-Telegram-Init-Data": signed["X-Telegram-Init-Data"]}, body); code != http.StatusUnsupportedMediaType {
		t.Errorf("not JSON: %d", code)
	}
}

// A signed answer or Annotate page sends through the page-bound OpNotes
// action. A keyboard key needs the separate owner-Tailscale check below; the
// control panel's general endpoint cannot submit notes.
func TestAnnotateSend(t *testing.T) {
	pages := map[string]Page{
		"w1": {Kind: KindAnswer, Title: "Report", Text: "THE END", Thread: 7, Conv: 5, At: time.Date(2026, 11, 16, 10, 20, 0, 0, time.Local)},
		"w7": {Kind: KindAnswer, Title: "v0.4.0", Text: "x", Thread: 7}, // made before pages knew their session
		"w0": {Kind: KindAnswer, Title: "Old", Text: "x"},
		"c1": {Kind: KindControl, Title: "rex-tg"},
		"f1": {Kind: KindFiles, Title: "📂 repo", Thread: 7, Conv: 5, Dir: "/repo"},
		"p1": {Kind: KindProject, Title: "📁 repo", Thread: 7, Conv: 5, Dir: "/repo"},
		"f7": {Kind: KindFiles, Title: "📂 repo", Thread: 7, Dir: "/repo"}, // made before pages knew their session
		"g1": {Kind: KindChanges, Title: "📝 repo", Thread: 7, Conv: 5, Dir: "/repo"},
		"s1": {Kind: KindScreen, Title: "api", Thread: 7, Conv: 5},
	}
	fc := &fakeControl{}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithControl(fc, t.TempDir()).
		WithLaunch(&fakeLauncher{}, func(k string) bool { return k == testKey }).
		WithAnnotate(&fakeAnnotations{})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	signed := map[string]string{"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, time.Now())), "Content-Type": "application/json"}
	body := `{"act":"0123456789abcdef0123456789abcdef","text":"> THE END\n\nmore"}`

	if code, p := c.do("GET", "/api/page?id=w1", signed, ""); code != http.StatusOK || p["thread"] != float64(7) || p["at"] != "Nov 16 10:20" || p["can_send_notes"] != true {
		t.Fatalf("page: %d %v", code, p)
	}
	if code, res := c.do("POST", "/api/annotate/send?id=w1", signed, body); code != http.StatusOK || res["ok"] != true || len(fc.did) != 1 {
		t.Fatalf("send: %d %v", code, res)
	}
	if a := fc.did[0]; a.Op != OpNotes || a.Thread != 7 || a.Conv != 5 || a.Text != "> THE END\n\nmore" {
		t.Errorf("action: %+v", a)
	}
	old := map[string]string{"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, time.Now().Add(-2*time.Hour))), "Content-Type": "application/json"}
	if code, p := c.do("GET", "/api/page?id=w1", old, ""); code != http.StatusOK || p["can_send_notes"] != false {
		t.Errorf("stale signed page: %d %v", code, p)
	}
	for _, r := range []struct {
		path string
		hdr  map[string]string
		body string
		want int
	}{
		{"/api/annotate/send?id=w0", signed, body, http.StatusBadRequest},                                                                     // no topic
		{"/api/annotate/send?id=w7", signed, body, http.StatusBadRequest},                                                                     // no session
		{"/api/annotate/send?id=c1", signed, body, http.StatusBadRequest},                                                                     // not an answer
		{"/api/annotate/send?id=f7", signed, body, http.StatusBadRequest},                                                                     // files without a session
		{"/api/annotate/send?id=s1", signed, body, http.StatusBadRequest},                                                                     // a screen takes no notes
		{"/api/annotate/send?id=w1", old, body, http.StatusForbidden},                                                                         // signed too long ago
		{"/api/annotate/send?id=w1", map[string]string{"X-Rex-Key": testKey, "Content-Type": "application/json"}, body, http.StatusForbidden}, // the key
		{"/api/annotate/send?id=w1", signed, `{"act":"0123456789abcdef0123456789abcdef","text":"  "}`, http.StatusBadRequest},
		{"/api/annotate/send?id=w1", signed, `{"act":"nope","text":"x"}`, http.StatusBadRequest},
		{"/api/annotate/send?id=w1", signed, `{"act":"0123456789abcdef0123456789abcdef","text":"x","thread":9}`, http.StatusBadRequest},
		{"/api/control/do?id=c1", signed, `{"op":"notes","act":"0123456789abcdef0123456789abcdef","thread":7,"text":"x"}`, http.StatusBadRequest},
	} {
		if code, res := c.do("POST", r.path, r.hdr, r.body); code != r.want {
			t.Errorf("%s %.50s: %d %v, want %d", r.path, r.body, code, res, r.want)
		}
	}
	if len(fc.did) != 1 {
		t.Errorf("actions ran: %+v", fc.did)
	}
	// Notes on files and changes go to the session of the page, too.
	for i, id := range []string{"f1", "p1", "g1"} {
		if code, p := c.do("GET", "/api/page?id="+id, signed, ""); code != http.StatusOK || p["can_send_notes"] != true {
			t.Errorf("%s: %d %v", id, code, p)
		}
		if code, res := c.do("POST", "/api/annotate/send?id="+id, signed, body); code != http.StatusOK || res["ok"] != true || len(fc.did) != i+2 {
			t.Fatalf("send from %s: %d %v", id, code, res)
		}
		if a := fc.did[i+1]; a.Op != OpNotes || a.Thread != 7 || a.Conv != 5 {
			t.Errorf("action of %s: %+v", id, a)
		}
	}
	// An older open page shows another session than the page has now.
	for conv, want := range map[string]int{"4": http.StatusConflict, "5": http.StatusOK} {
		b := `{"act":"0123456789abcdef0123456789abcdef","text":"x","conv":` + conv + `}`
		if code, res := c.do("POST", "/api/annotate/send?id=f1", signed, b); code != want {
			t.Errorf("send for session %s: %d %v", conv, code, res)
		}
	}
	if len(fc.did) != 5 {
		t.Errorf("actions ran: %+v", fc.did)
	}
	if _, p := c.do("GET", "/api/page?id=f7", signed, ""); p["can_send_notes"] != nil {
		t.Errorf("a files page without a session: %v", p)
	}
}

// Notes on files and changes follow the topic: a page from an earlier session,
// or from before pages knew their session, sends to the session of now. The
// page shows the topic, and a session that it did not show gets nothing. An
// answer stays with the session that wrote it.
func TestFileNotesFollowTheTopic(t *testing.T) {
	pages := map[string]Page{
		"old":    {Kind: KindFiles, Thread: 7, Dir: "/repo"},
		"moved":  {Kind: KindChanges, Thread: 7, Conv: 5, Dir: "/repo"},
		"closed": {Kind: KindFiles, Thread: 8, Conv: 5, Dir: "/repo"},
		"answer": {Kind: KindAnswer, Text: "x", Thread: 7, Conv: 5},
	}
	now := int64(6)
	fc := &fakeControl{}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithControl(fc, t.TempDir()).
		WithAnnotate(&fakeAnnotations{}).
		WithSessionNow(func(thread int64) (int64, string, bool) { return now, "lgo", thread == 7 })
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	signed := map[string]string{"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, time.Now())), "Content-Type": "application/json"}
	send := func(id, conv string) int {
		code, _ := c.do("POST", "/api/annotate/send?id="+id, signed, `{"act":"0123456789abcdef0123456789abcdef","text":"x"`+conv+`}`)
		return code
	}
	for _, id := range []string{"old", "moved"} {
		if _, p := c.do("GET", "/api/page?id="+id, signed, ""); p["conv"] != float64(6) || p["notes_to"] != "lgo" || p["can_send_notes"] != true {
			t.Errorf("%s: %v", id, p)
		}
		if code := send(id, `,"conv":6`); code != http.StatusOK || fc.did[len(fc.did)-1].Conv != 6 {
			t.Errorf("send from %s: %d %+v", id, code, fc.did)
		}
	}
	now = 9 // the session changed while the page was open
	for _, conv := range []string{`,"conv":6`, ""} {
		if code := send("moved", conv); code != http.StatusConflict {
			t.Errorf("send%s after a change: %d", conv, code)
		}
	}
	if _, p := c.do("GET", "/api/page?id=closed", signed, ""); p["can_send_notes"] != nil {
		t.Errorf("a closed topic: %v", p)
	}
	if code := send("closed", `,"conv":5`); code != http.StatusBadRequest {
		t.Errorf("send to a closed topic: %d", code)
	}
	if _, p := c.do("GET", "/api/page?id=answer", signed, ""); p["conv"] != float64(5) || p["notes_to"] != nil {
		t.Errorf("an answer: %v", p)
	}
	if len(fc.did) != 2 {
		t.Errorf("actions ran: %+v", fc.did)
	}
}

func TestKeyboardKeyCanSendNotesFromOwnerTailscaleLogin(t *testing.T) {
	pages := map[string]Page{
		"an1": {Kind: KindAnnotate, Title: "✍️ api", Thread: 7, Conv: 5},
	}
	fc := &fakeControl{}
	fa := &fakeAnnotations{}
	fl := &fakeLogins{allow: map[string]bool{"me@example.com": true}}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithControl(fc, t.TempDir()).
		WithLaunch(&fakeLauncher{}, func(k string) bool { return k == testKey }).
		WithAnnotate(fa).
		WithTailnetOnly(true).
		WithLogins(fl)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	key := map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com"}

	if code, page := c.do("GET", "/api/page?id=an1", key, ""); code != http.StatusOK || page["can_send_notes"] != true {
		t.Fatalf("key page: %d %v", code, page)
	}
	body := `{"act":"0123456789abcdef0123456789abcdef","text":"> answer\n\nfix this"}`
	post := map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com", "Content-Type": "application/json"}
	if code, result := c.do("POST", "/api/annotate/send?id=an1", post, body); code != http.StatusOK || result["ok"] != true {
		t.Fatalf("key send: %d %v", code, result)
	}
	if len(fc.did) != 1 || fc.did[0].Op != OpNotes || fc.did[0].Thread != 7 || fc.did[0].Conv != 5 || fc.did[0].Text != "> answer\n\nfix this" {
		t.Fatalf("actions: %+v", fc.did)
	}
	bookmarkBody := `{"answer":12}`
	if code, result := c.do("POST", "/api/annotate/bookmark?id=an1", post, bookmarkBody); code != http.StatusOK || result["bookmarked"] != true || result["created"] != true {
		t.Fatalf("key bookmark: %d %v", code, result)
	}

	stranger := map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "other@example.com", "Content-Type": "application/json"}
	if code, _ := c.do("POST", "/api/annotate/send?id=an1", stranger, body); code != http.StatusForbidden || len(fc.did) != 1 {
		t.Errorf("send from another login: %d, actions %+v", code, fc.did)
	}
	if code, _ := c.do("POST", "/api/annotate/bookmark?id=an1", stranger, bookmarkBody); code != http.StatusForbidden || len(fa.bookmarkCall) != 1 {
		t.Errorf("bookmark from another login: %d, calls %v", code, fa.bookmarkCall)
	}
}

type fakeLogins struct {
	owners []string
	allow  map[string]bool
}

func (f *fakeLogins) Owner(login string)                { f.owners = append(f.owners, login) }
func (f *fakeLogins) KeyLoginOK(key, login string) bool { return key == testKey && f.allow[login] }
func (f *fakeLogins) OwnerLoginOK(login string) bool    { return f.allow[login] }

// With tailnet_only, the key works only from the owner's Tailscale logins; a
// signed request teaches the owner's login; a device outside the tailnet
// gets a page that says what to do, not raw JSON.
func TestKeyOnlyFromTheOwnersLogin(t *testing.T) {
	s, fc, _, _ := newKeyServer(t)
	fl := &fakeLogins{allow: map[string]bool{"me@example.com": true}}
	s.WithTailnetOnly(true).WithLogins(fl)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	if code, _ := c.do("GET", "/api/page?id=a1", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "me@example.com"}, ""); code != http.StatusOK {
		t.Errorf("the owner's login: %d", code)
	}
	code, body := c.do("GET", "/api/page?id=a1", map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": "coworker@example.com"}, "")
	if msg, _ := body["error"].(string); code != http.StatusForbidden || !strings.Contains(msg, "your own Tailscale account") {
		t.Errorf("another login: %d %v", code, body)
	}
	action := `{"op":"open","act":"0123456789abcdef","pane":3}`
	jsonHeaders := func(login string) map[string]string {
		return map[string]string{"X-Rex-Key": testKey, "Tailscale-User-Login": login, "Content-Type": "application/json"}
	}
	if code, _ := c.do("POST", "/api/control/do?id=c1", jsonHeaders("coworker@example.com"), action); code != http.StatusForbidden || len(fc.did) != 0 {
		t.Errorf("action from another login: %d, ran %d", code, len(fc.did))
	}
	if code, body := c.do("POST", "/api/control/do?id=c1", jsonHeaders("me@example.com"), action); code != http.StatusOK || body["ok"] != true || len(fc.did) != 1 {
		t.Errorf("action from the owner's login: %d %v, ran %d", code, body, len(fc.did))
	}
	signed := map[string]string{"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, time.Now())), "Tailscale-User-Login": "phone@example.com"}
	if code, _ := c.do("GET", "/api/page?id=a1", signed, ""); code != http.StatusOK || len(fl.owners) != 1 || fl.owners[0] != "phone@example.com" {
		t.Errorf("a signed request: %d, owners %v", code, fl.owners)
	}

	req, _ := http.NewRequest("GET", srv.URL+"/app?p=a1", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusForbidden || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") || !strings.Contains(string(b), "Turn on Tailscale") {
		t.Errorf("the page outside the tailnet: %d %q %.80q", res.StatusCode, res.Header.Get("Content-Type"), b)
	}
}
