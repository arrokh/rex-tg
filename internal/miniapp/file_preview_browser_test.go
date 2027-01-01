//go:build browser

package miniapp

import (
	"bytes"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The preview of a file has the whole page: no row above it, no empty space
// below it, and nothing cut off. Its folder is one press away.
func TestFilePreviewLayout(t *testing.T) {
	root := t.TempDir()
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewGray(image.Rect(0, 0, 2000, 300))); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"docs/deep/page.html": "<!doctype html><p id=x>start</p>" + strings.Repeat("<p>text</p>", 80) + "<script>x.textContent='ran'</script>",
		"docs/main.go":        "package main\n\n// " + strings.Repeat("long ", 60) + "\n",
		"docs/wide.png":       picture.String(),
		"docs/a.pdf":          "%PDF-1.4",
	} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := New(fakeToken, func() int64 { return 42 }, func(id string) (Page, bool) {
		if id == "pr" {
			return Page{Kind: KindProject, Title: "📁 shop", Dir: root, Thread: 7, Conv: 9}, true
		}
		if id == "sub" { // the agent works in a folder of the repository
			return Page{Kind: KindAnswer, Title: "api", Text: "See [the code](main.go).", Dir: filepath.Join(root, "docs"), Thread: 7, Conv: 9}, true
		}
		return Page{Kind: KindFiles, Title: "📂 shop", Dir: root, Thread: 7, Conv: 9, InitialFile: id}, true
	}, nil).WithFiles(func() bool { return true }, nil).WithTailnetOnly(true).
		WithLaunch(launchTo{ViewProject: "pr"}, func(k string) bool { return k == testKey }).
		WithLogins(&fakeLogins{allow: map[string]bool{"me@example.com": true}})
	handler := s.Handler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Tailscale-User-Login", "me@example.com")
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	b := newPhone(t)
	open := func(file string) {
		b.ab("", "open", server.URL+"/app?k="+testKey+"&p="+url.QueryEscape(file)+"#tgWebAppVersion=8.0&tgWebAppPlatform=ios")
	}
	const item = `[...document.querySelectorAll(".opt-item")]`

	open("docs/main.go")
	b.wait(`!!document.querySelector("pre.code")`)
	b.check("a finger that scrolls up does not minimize the Mini App", `window.Telegram.WebApp.isVerticalSwipesEnabled === false`)
	b.check("no row above the file", `!document.querySelector(".itembar") && !document.querySelector("#page code.path")`)
	b.check("the bar has the name and the folder", `document.getElementById("title").textContent === "main.go" && document.getElementById("subtitle").textContent === "shop › docs"`)
	b.check("long lines wrap", `(() => { const p = document.querySelector("pre.code"); return p.scrollWidth <= p.clientWidth + 1 })()`)
	b.eval(item + `.find(e => e.textContent === "Do not wrap long lines").click(); true`)
	b.check("and can stay on one line", `(() => { const p = document.querySelector("pre.code"); return p.scrollWidth > p.clientWidth + 100 })()`)

	open("docs/wide.png")
	b.wait(`!!document.querySelector(".picture img") && document.querySelector(".picture img").naturalWidth === 2000`)
	b.check("a picture fits", `document.querySelector(".picture img").getBoundingClientRect().width <= innerWidth`)
	b.eval(`document.querySelector(".picture img").click(); true`)
	b.check("a press shows it in its own size, and only it moves", `document.querySelector(".picture img").getBoundingClientRect().width === 2000 && document.documentElement.scrollWidth <= innerWidth`)

	open("docs/a.pdf")
	b.wait(`[...document.querySelectorAll("#page button")].some(b => b.textContent === "Open in browser")`)

	open("docs/deep/page.html")
	b.wait(`!!document.querySelector(".html-viewer[src]")`)
	b.check("it fills the page to its end", `(() => { const r = document.querySelector(".html-viewer").getBoundingClientRect(); return r.left === 0 && r.width === innerWidth && Math.abs(r.bottom - innerHeight) < 2 && document.documentElement.scrollHeight <= innerHeight + 1 })()`)
	b.eval(item + `.find(e => e.textContent === "Show in Project" && !e.hidden).click(); true`)
	b.wait(`!!document.querySelector(".revealed")`)
	b.check("the Project shows the file in its folder", `document.querySelector(".revealed").getAttribute("value") === "docs/deep/page.html" && /[?&]p=pr/.test(location.search)`)

	// A file that an answer names opens in a sheet. Its notes are made on the
	// Project page, which names the path from the top of the repository.
	sheet := func(name string) {
		open("sub")
		b.wait(`[...document.querySelectorAll("#page a, #page button")].some(a => a.textContent.includes("the code"))`)
		b.eval(`[...document.querySelectorAll("#page a, #page button")].find(a => a.textContent.includes("the code")).click(); true`)
		const find = `[...document.querySelectorAll(".file-preview-nav button")].find(b => b.textContent === "NAME" && !b.hidden && b.offsetParent)`
		b.wait(`!!document.querySelector(".file-preview pre.code") && !!` + strings.ReplaceAll(find, "NAME", name))
		b.eval(strings.ReplaceAll(find, "NAME", name) + `.click(); true`)
	}
	sheet("Annotate")
	b.wait(`!!document.querySelector("#page pre.code") && document.getElementById("subtitle").textContent === "shop › docs" && document.getElementById("title").textContent === "main.go"`)
	sheet("Show in Project")
	b.wait(`!!document.querySelector(".revealed") && document.querySelector(".revealed").getAttribute("value") === "docs/main.go"`)
}
