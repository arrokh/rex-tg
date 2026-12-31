package miniapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeDictation struct {
	ready bool
	text  string
	err   error
	got   []string // the format of each recording
}

func (f *fakeDictation) DictationReady(context.Context) bool { return f.ready }
func (f *fakeDictation) Dictate(_ context.Context, _ []byte, ext string) (string, error) {
	f.got = append(f.got, ext)
	return f.text, f.err
}

const webm = "\x1a\x45\xdf\xa3 synthetic recording"

// A recording needs what sending notes needs, and only audio that a page
// records reaches the Mac's programs.
func TestDictate(t *testing.T) {
	pages := map[string]Page{
		"an1": {Kind: KindAnnotate, Thread: 7, Conv: 5},
		"s1":  {Kind: KindScreen, Thread: 7, Conv: 5},
	}
	fd := &fakeDictation{ready: true, text: "perbaiki ini"}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) { p, ok := pages[id]; return p, ok }, nil).
		WithControl(&fakeControl{}, t.TempDir()).
		WithLaunch(&fakeLauncher{}, func(k string) bool { return k == testKey }).
		WithAnnotate(&fakeAnnotations{}).
		WithDictation(fd)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := caller{t, srv.URL}
	head := func(age time.Duration, kind string) map[string]string {
		return map[string]string{"X-Telegram-Init-Data": sign(t, fakeToken, fields(42, time.Now().Add(-age))), "Content-Type": kind}
	}
	page := func(id string) any {
		_, p := c.do("GET", "/api/page?id="+id, head(0, ""), "")
		return p["can_dictate"]
	}
	if page("an1") != true || page("s1") != nil {
		t.Errorf("can_dictate: annotate %v, screen %v", page("an1"), page("s1"))
	}
	if code, r := c.do("POST", "/api/dictate?id=an1", head(0, "audio/webm;codecs=opus"), webm); code != 200 || r["text"] != "perbaiki ini" {
		t.Fatalf("dictate: %d %v", code, r)
	}
	for _, tc := range []struct {
		name, id, body string
		head           map[string]string
		want           int
	}{
		{"a screen page", "s1", webm, head(0, "audio/webm"), http.StatusNotFound},
		{"an old signature", "an1", webm, head(2*time.Hour, "audio/webm"), http.StatusForbidden},
		{"the key alone", "an1", webm, map[string]string{"X-Rex-Key": testKey, "Content-Type": "audio/webm"}, http.StatusForbidden},
		{"nobody", "an1", webm, map[string]string{"Content-Type": "audio/webm"}, http.StatusForbidden},
		{"no audio type", "an1", webm, head(0, "text/plain"), http.StatusUnsupportedMediaType},
		{"a playlist", "an1", "#EXTM3U\nfile:///etc/passwd", head(0, "audio/webm"), http.StatusUnsupportedMediaType},
		{"too long", "an1", webm + strings.Repeat("x", maxRecording), head(0, "audio/webm"), http.StatusRequestEntityTooLarge},
	} {
		if code, _ := c.do("POST", "/api/dictate?id="+tc.id, tc.head, tc.body); code != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, code, tc.want)
		}
	}
	if len(fd.got) != 1 || fd.got[0] != ".webm" {
		t.Errorf("recordings %q reached the Mac, want one", fd.got)
	}
	fd.err = ErrDictationBusy
	if code, _ := c.do("POST", "/api/dictate?id=an1", head(0, "audio/webm"), webm); code != http.StatusConflict {
		t.Errorf("busy: %d", code)
	}
	fd.err = errors.New("hex transcribe: private words")
	if _, r := c.do("POST", "/api/dictate?id=an1", head(0, "audio/webm"), webm); strings.Contains(r["error"].(string), "private") {
		t.Errorf("the page got the program's output: %v", r)
	}
	fd.ready = false
	if page("an1") != nil {
		t.Error("a page offers the microphone without Hex")
	}
}

func TestRecordingExt(t *testing.T) {
	for in, want := range map[string]string{webm: ".webm", "\x00\x00\x00\x1cftypmp42 more": ".mp4", "OggS more": ".ogg", "RIFF1234WAVE": "", "": ""} {
		if got := recordingExt([]byte(in)); got != want {
			t.Errorf("recordingExt(%q) = %q, want %q", in, got, want)
		}
	}
}
