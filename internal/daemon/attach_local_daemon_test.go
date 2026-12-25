package daemon_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/miniapp"
)

// attachCall is one `rex-tg attach` request.
func attachCall(t *testing.T, addr, block string) (int, miniapp.AttachResult, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/api/local/attach", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(miniapp.AttachBlockHeader, block)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		miniapp.AttachResult
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body.AttachResult, body.Error
}

func TestLocalAttachCreatesTheTopicOnceThenReportsIt(t *testing.T) {
	e := newEnv(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	e.cfg.MiniApp.Listen = addr
	e.seedOwner()
	p := e.newPi("pi-attach")
	p.User("start")
	p.Final("ready")
	e.start()
	e.hookPi(p, "startup")
	e.waitFor("the session", func() bool {
		pane, ok, err := e.peek().PaneByBlock(t.Context(), "local", rexBlock)
		return err == nil && ok && pane.ConversationID != 0
	})
	e.waitFor("the server", func() bool {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})

	if code, _, msg := attachCall(t, addr, "no-such-block"); code != http.StatusConflict || !strings.Contains(msg, "no coding agent") {
		t.Errorf("unknown block: %d %q", code, msg)
	}
	code, made, msg := attachCall(t, addr, rexBlock)
	if code != http.StatusOK || made.Status != miniapp.AttachCreated || made.Name == "" || !strings.HasPrefix(made.Link, "https://t.me/") {
		t.Fatalf("first attach: %d %+v %q", code, made, msg)
	}
	e.waitText(0, "Opened") // posted just after the answer
	posts := len(e.botMessages(0))
	code, again, msg := attachCall(t, addr, rexBlock)
	if code != http.StatusOK || again.Status != miniapp.AttachExists || again.Link != made.Link {
		t.Fatalf("second attach: %d %+v %q", code, again, msg)
	}
	if n := len(e.tg.Topics(chatID)); n != 1 {
		t.Errorf("%d topics, want 1", n)
	}
	if n := len(e.botMessages(0)); n != posts {
		t.Errorf("the second attach posted %d messages", n-posts)
	}
}

func TestRenameWithoutANameUsesClaudesOwnName(t *testing.T) {
	e, thread := claudeTopic(t)
	e.fake.On([]string{"block", "rename"}, "", 0)
	e.fake.On([]string{"window", "rename"}, "", 0)
	e.say(thread, "/rename")
	e.waitFor("the agent's own command", func() bool { return len(e.pastes()) == 1 })
	if got := e.pastes()[0]; got != "/rename" {
		t.Fatalf("pasted %q", got)
	}
	e.waitFor("Enter", func() bool { return len(e.keys()) == 1 })
	path := filepath.Join(e.home, ".claude", "projects", "-work-proj", "sess-vim.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := fmt.Fprintln(f, `{"type":"custom-title","customTitle":"greet-claude-session","sessionId":"sess-vim"}`); err != nil {
		t.Fatal(err)
	}
	e.waitText(thread, "greet-claude-session")
	e.waitFor("the topic's name", func() bool { return e.tg.Topics(chatID)[0].Name == "greet-claude-session" })
	if n := len(e.pastes()); n != 1 {
		t.Errorf("%d pastes, want 1", n)
	}
}

func TestRenameWithANameAlsoNamesTheSession(t *testing.T) {
	e, _, thread := controlsTopic(t, "pi-rename-session")
	e.fake.On([]string{"block", "rename"}, "", 0)
	e.fake.On([]string{"window", "rename"}, "", 0)
	e.say(thread, "/rename Billing API")
	e.waitFor("the session's rename", func() bool { return len(e.pastes()) == 1 })
	if got := e.pastes()[0]; got != "/name Billing API" {
		t.Errorf("pasted %q", got)
	}
	e.waitText(thread, "as soon as it is idle")
}

// Unsent text in the agent's input stops the rename: Enter would send both.
func TestSessionRenameIsNotTypedAfterADraft(t *testing.T) {
	e, p, thread := controlsTopic(t, "pi-rename-draft")
	e.fake.On([]string{"block", "rename"}, "", 0)
	e.fake.On([]string{"window", "rename"}, "", 0)
	p.User("a long task") // the rename waits for its end
	e.waitText(thread, "Working")
	e.say(thread, "/rename Billing API")
	e.waitText(thread, "as soon as it is idle")
	rule := strings.Repeat("─", 40)
	e.fake.On([]string{"capture"}, rule+"\nhalf a thought\n"+rule+"\n/work\n1%\n", 0)
	p.Final("done")
	e.waitText(thread, "unsent text")
	e.never("a paste", 300*time.Millisecond, func() bool { return len(e.pastes()) > 0 })
}

// The linked topic is gone and Telegram refuses a new one: attach must not
// report the dead link as a new topic.
func TestLocalAttachDoesNotReportAGoneTopic(t *testing.T) {
	addr := freeAddr(t)
	e, _, _ := piTopicCfg(t, "pi-attach-gone", func(e *env) { e.cfg.MiniApp.Listen = addr })
	const gone = "Bad Request: TOPIC_ID_INVALID"
	e.tg.FailNext("editForumTopic", 2, 400, gone, 0)
	e.tg.FailNext("createForumTopic", 1, 500, "Internal Server Error", 0)
	code, res, msg := attachCall(t, addr, rexBlock)
	if code == http.StatusOK || !strings.Contains(msg, "did not confirm") {
		t.Fatalf("attach = %d %+v %q, want that it is not confirmed", code, res, msg)
	}
}
