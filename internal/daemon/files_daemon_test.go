package daemon_test

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/miniapp"
	"rex-tg/internal/telegram/tgtest"
)

// A final answer that names a PDF and a CSV gets one silent offer after it,
// with a button per file. Nothing is uploaded until a tap; a tap sends that
// file once, as a document, and a second tap sends nothing.
func TestFileOfferSendsAFileOnlyOnTap(t *testing.T) {
	e, p, thread := piTopic(t, "pi-files")
	dir := t.TempDir()
	pdf, csv := filepath.Join(dir, "report.pdf"), filepath.Join(dir, "data.csv")
	for _, f := range []string{pdf, csv} {
		if err := os.WriteFile(f, []byte("fake content"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p.User("make the report")
	p.Final("Wrote `" + pdf + "` and " + csv + ".")
	answer := e.waitText(thread, "Wrote")
	offer := e.waitText(thread, "Files in this answer")
	if offer.ID < answer.ID || !offer.Silent || offer.Markup == nil || len(offer.Markup.InlineKeyboard) != 2 {
		t.Fatalf("offer %+v, answer %d: want a silent offer with 2 buttons after the answer", offer, answer.ID)
	}
	if got := offer.Markup.InlineKeyboard[0][0].Text; got != "📎 1" {
		t.Errorf("file action label = %q, want the numbered attachment button", got)
	}
	documents := func(name string) []tgtest.Message {
		var out []tgtest.Message
		for _, m := range e.botMessages(thread) {
			if m.Filename == name {
				out = append(out, m)
			}
		}
		return out
	}
	e.never("an upload before a tap", 300*time.Millisecond, func() bool { return len(documents("report.pdf"))+len(documents("data.csv")) > 0 })

	e.pressButton(offer, buttonData(offer, "📎 1"))
	e.waitFor("the PDF", func() bool { return len(documents("report.pdf")) == 1 })
	e.pressButton(offer, buttonData(offer, "📎 1"))
	e.waitFor("the second tap's answer", func() bool {
		for _, s := range e.callbackTexts() {
			if strings.Contains(s, "sent already") {
				return true
			}
		}
		return false
	})
	if n := len(documents("report.pdf")); n != 1 || len(documents("data.csv")) != 0 {
		t.Fatalf("report.pdf sent %d times, data.csv %d times; want 1 and 0", n, len(documents("data.csv")))
	}

	// The tap checks the place again: data.csv became a link to a hidden
	// folder after the offer, so it is not sent.
	hidden := filepath.Join(dir, ".secret", "keys.csv")
	if err := os.MkdirAll(filepath.Dir(hidden), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hidden, []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(csv); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hidden, csv); err != nil {
		t.Fatal(err)
	}
	e.pressButton(offer, buttonData(offer, "📎 2"))
	e.waitFor("the refusal", func() bool {
		for _, s := range e.callbackTexts() {
			if strings.Contains(s, "not in a place rex-tg sends files from") {
				return true
			}
		}
		return false
	})
	e.never("an upload of the linked file", 300*time.Millisecond, func() bool {
		return len(documents("data.csv"))+len(documents("keys.csv")) > 0
	})
}

func TestFileOfferGroupsDirectoriesAndNumbersFiles(t *testing.T) {
	e, p, thread := piTopicCfg(t, "pi-file-groups", func(e *env) {
		e.cfg.Display.SendFiles = []string{"pdf", "md", "html"}
	})
	root := t.TempDir()
	remote := filepath.Join(root, "applications", "remote-people")
	pdf := filepath.Join(remote, "[Resume] Noor Octavian Anwar-Full Stack Engineer Remote People.pdf")
	project := filepath.Join(root, "PROJECTS.md")
	html := filepath.Join(remote, "0-hr-interview.html")
	for _, file := range []struct {
		path string
		data string
	}{{pdf, "pdf"}, {project, "docs!"}, {html, "html!!!"}} {
		if err := os.MkdirAll(filepath.Dir(file.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file.path, []byte(file.data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p.User("show these files")
	p.Final("Files: `" + pdf + "`, " + project + ", " + html)
	offer := e.waitText(thread, "Files in this answer")
	want := "<code>" + remote + "</code>\n\n1. <code>" + filepath.Base(pdf) + "</code>\n   3 B\n\n2. <code>" + filepath.Base(html) + "</code>\n   7 B\n\n<code>" + root + "</code>\n\n3. <code>PROJECTS.md</code>\n   5 B"
	if !strings.Contains(offer.Text, want) {
		t.Fatalf("grouped file offer = %q, want grouped names, blank lines, and sizes on the next line containing %q", offer.Text, want)
	}
	if offer.Markup == nil || len(offer.Markup.InlineKeyboard) != 3 {
		t.Fatalf("file buttons = %+v, want one numbered row per file", offer.Markup)
	}
	wantPaths := []string{pdf, html, project} // the remote folder stays grouped
	for i, row := range offer.Markup.InlineKeyboard {
		number := strconv.Itoa(i + 1)
		if len(row) != 2 || row[0].Text != "📎 "+number || row[1].Text != "📋 "+number {
			t.Errorf("file button row %d = %+v, want attachment and copy-path actions", i+1, row)
			continue
		}
		if row[1].CopyText == nil || row[1].CopyText.Text != wantPaths[i] {
			t.Errorf("copy-path button %d = %+v, want full path %q", i+1, row[1], wantPaths[i])
		}
	}
}

func TestFileOfferOmitsCopyButtonForPathOverTelegramLimit(t *testing.T) {
	e, p, thread := piTopic(t, "pi-file-long-path")
	dir := t.TempDir()
	for len(filepath.Join(dir, "report.pdf")) <= 256 {
		dir = filepath.Join(dir, strings.Repeat("d", 40))
	}
	path := filepath.Join(dir, "report.pdf")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("pdf"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.User("show this file")
	p.Final("Here is `" + path + "`.")
	offer := e.waitText(thread, "Files in this answer")
	if offer.Markup == nil || len(offer.Markup.InlineKeyboard) != 1 || len(offer.Markup.InlineKeyboard[0]) != 1 ||
		offer.Markup.InlineKeyboard[0][0].Text != "📎 1" {
		t.Fatalf("long-path buttons = %+v, want only the attachment action", offer.Markup)
	}
}

// A file offer with the Mini App enabled has an authenticated, scoped preview
// action and keeps document delivery as an explicit fallback.
func TestFileOfferIncludesMiniAppPreviewAndAttachmentFallback(t *testing.T) {
	addr := freeAddr(t)
	e, p, thread, repo := repoTopic(t, "pi-file-preview", func(e *env) {
		e.cfg.MiniApp.URL = "https://mac.example.ts.net:8443"
		e.cfg.MiniApp.Listen = addr
		e.cfg.MiniApp.Files = true
		e.cfg.Display.SendFiles = []string{"md"}
	})
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("results/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join("results", "copilot-pi-native-engine", "2026-11-24", "cpu-cap", "summary.md")
	path := filepath.Join(repo, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("preview content"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.User("show the Markdown file")
	p.Final("Here is " + path)
	offer := e.waitText(thread, "Files in this answer")
	if offer.Markup == nil {
		t.Fatal("missing file offer buttons")
	}
	var pageID string
	var attach bool
	var copyPath string
	for _, row := range offer.Markup.InlineKeyboard {
		for _, button := range row {
			if button.WebApp != nil {
				u, err := url.Parse(button.WebApp.URL)
				if err != nil {
					t.Fatal(err)
				}
				pageID = u.Query().Get("p")
			}
			if button.CallbackData != "" && button.Text == "📎 1" {
				attach = true
			}
			if button.CopyText != nil {
				copyPath = button.CopyText.Text
			}
		}
	}
	if pageID == "" || !attach || copyPath != path {
		t.Fatalf("offer buttons = %+v; want scoped preview, attachment fallback, and copy path %q", offer.Markup.InlineKeyboard, path)
	}
	raw, ok, err := e.peek().Get(context.Background(), "page:"+pageID)
	var pg miniapp.Page
	if err != nil || !ok || json.Unmarshal([]byte(raw), &pg) != nil || pg.Dir != repo || pg.InitialFile != filepath.ToSlash(rel) || pg.Conv <= 0 {
		t.Fatalf("preview is not bound to the project and file: %+v (found %v, err %v)", pg, ok, err)
	}
}

// Video and audio are offered like the types in send_files. Media over
// Telegram's upload limit has a preview, and no button that cannot work.
func TestFileOfferIncludesMedia(t *testing.T) {
	addr := freeAddr(t)
	e, p, thread, repo := repoTopic(t, "pi-file-media", func(e *env) {
		e.cfg.MiniApp.URL = "https://mac.example.ts.net:8443"
		e.cfg.MiniApp.Listen = addr
		e.cfg.MiniApp.Files = true
		e.cfg.Display.SendFiles = []string{"pdf"}
	})
	for name, size := range map[string]int64{"clip.mp4": 10, "call.mp3": 10, "long.mov": 50<<20 + 1, "big.pdf": 50<<20 + 1} {
		f, err := os.Create(filepath.Join(repo, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	outside := filepath.Join(t.TempDir(), "outside.wav")
	if err := os.WriteFile(outside, []byte("fake audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.User("show the media")
	p.Final("Video: `" + filepath.Join(repo, "clip.mp4") + "`, audio call.mp3, long.mov, big.pdf, and " + outside)
	offer := e.waitText(thread, "Files in this answer")
	if offer.Markup == nil {
		t.Fatal("missing file offer buttons")
	}
	var got []string
	for _, row := range offer.Markup.InlineKeyboard {
		var labels []string
		for _, b := range row {
			labels = append(labels, b.Text)
		}
		got = append(got, strings.Join(labels, " "))
	}
	if want := "👁 1 📎 1 📋 1|👁 2 📎 2 📋 2|👁 3 📋 3|👁 4 📎 4 📋 4"; strings.Join(got, "|") != want {
		t.Errorf("buttons = %q, want %q", got, want)
	}
	if !strings.Contains(offer.Text, "too large to send") || strings.Contains(offer.Text, "big.pdf") {
		t.Errorf("offer = %q, want the long video as preview only, and no large PDF", offer.Text)
	}
}
