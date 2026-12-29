package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/registry"
	"rex-tg/internal/sender"
	"rex-tg/internal/store"
)

func TestSessionSlug(t *testing.T) {
	for in, want := range map[string]string{
		"fix-login-token":                          "fix-login-token",
		"  `Fix-Login-Token`.\n":                   "fix-login-token",
		"Fix login token expiry":                   "fix-login-token-expiry",
		"one-two-three-four-five":                  "one-two-three-four",
		"internationalization-configuration-files": "",
		"add-internationalization-configuration":   "add-internationalization",
		"perbaiki-café-menu":                       "perbaiki-café-menu",
		"auto":                                     "",
		"":                                         "",
		"Sure, here is the name you asked for":     "",
		"Here is it:\nfix-login-token":             "",
	} {
		if got := sessionSlug(in); got != want {
			t.Errorf("sessionSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNamePromptFitsTheRunnersAndKeepsTheNewest(t *testing.T) {
	var messages []registry.ConversationMessage
	for range 10 {
		messages = append(messages, registry.ConversationMessage{Role: "user", Text: strings.Repeat("é ", 3000)})
	}
	messages = append(messages, registry.ConversationMessage{Role: "assistant", Text: "the newest"})
	got := namePrompt(messages)
	if len(got) > maxNamePrompt || !strings.Contains(got, "assistant: the newest") || !strings.HasSuffix(got, "</conversation>") {
		t.Errorf("prompt of %d bytes: %q", len(got), got)
	}
}

func TestComposerDraft(t *testing.T) {
	rule := "\x1b[38;2;136;136;136m" + strings.Repeat("─", 40) + "\x1b[0m\r\n"
	for name, c := range map[string]struct {
		rt   agents.Runtime
		vt   string
		want bool
	}{
		"claude empty":        {agents.Claude, rule + "\x1b[0m❯\u00a0\x1b[0m\r\n" + rule + "  ? for shortcuts", false},
		"claude suggestion":   {agents.Claude, rule + "❯\u00a0\x1b[2mrun the tests\x1b[0m\r\n" + rule, false},
		"claude typed":        {agents.Claude, rule + "\x1b[38;5;2m❯\u00a0\x1b[0mrun the tests\r\n" + rule, true},
		"claude old prompt":   {agents.Claude, "❯ an old prompt\r\n\r\nanswer\r\n", false},
		"codex placeholder":   {agents.Codex, "\x1b[1m›\x1b[22m \x1b[2mAsk Codex to do anything\x1b[0m\r\n\r\n  model", false},
		"codex typed":         {agents.Codex, "\x1b[1m›\x1b[0m half a thought\r\n\r\n  model", true},
		"pi empty":            {agents.Pi, rule + "\x1b[7m \x1b[0m\r\n" + rule + "/work\r\n1%", false},
		"pi typed":            {agents.Pi, rule + "hello\x1b[7m \x1b[0m\r\n" + rule + "/work\r\n1%", true},
		"pi unknown screen":   {agents.Pi, "text\r\n", false},
		"truecolor is no dim": {agents.Codex, "› \x1b[38;2;2;2;2mtyped\x1b[0m", true},
	} {
		if got := composerDraft(c.rt, c.vt); got != c.want {
			t.Errorf("%s: draft = %v, want %v", name, got, c.want)
		}
	}
}

func (r *renameRex) CaptureVT(context.Context, string, string) (string, error) { return r.screen, nil }

// A name that comes back after the topic moved to another session, or that is
// no name, changes nothing.
func TestAutoNameMadeRefusals(t *testing.T) {
	for desc, c := range map[string]struct {
		raw  string
		conv int64
		want string
	}{
		"another session": {"fix-login-token", 99, "session of this topic changed"},
		"no name":         {"I cannot do that, sorry about it", 0, "no usable name"},
	} {
		t.Run(desc, func(t *testing.T) {
			f := newRenameFixture(t, false, false)
			conv := f.conv.ID + c.conv
			var got string
			a := &autoName{thread: f.th.ID, reply: func(s string) { got += s }}
			f.d.autoNames = map[int64]*autoName{conv: a}
			f.d.autoNameMade(conv, a, c.raw)
			f.d.autoNameMade(conv, a, "fix-login-token") // a late second answer
			if !strings.Contains(got, c.want) || len(f.edit) != 0 || len(f.d.autoNames) != 0 {
				t.Errorf("reply %q, topic edits %q, pending %d", got, f.edit, len(f.d.autoNames))
			}
		})
	}
}

// A rename to a given name wins over a name that is still being made, and
// the agent's old title is not taken for the new one.
func TestAutoNameIsDroppedByANewerRename(t *testing.T) {
	f := newRenameFixture(t, false, false)
	var got []string
	a := &autoName{thread: f.th.ID, native: true, upd: 7, old: "old-title", reply: func(s string) { got = append(got, s) }}
	f.d.autoNames = map[int64]*autoName{f.conv.ID: a}
	f.d.autoNameTitle(f.conv.ID, "too-early")
	a.sent = true
	f.d.autoNameTitle(f.conv.ID, "old-title")
	if f.d.autoNames[f.conv.ID] != a || len(got) != 0 {
		t.Fatalf("a title that is not the answer ended the wait: %q", got)
	}
	if _, refusal := f.d.planRename(&f.th, 0, "Billing API"); refusal != "" {
		t.Fatal(refusal)
	}
	f.d.autoNameTitle(f.conv.ID, "made-too-late")
	f.d.autoNameMade(f.conv.ID, a, "made-too-late")
	if v, _, _ := f.d.st.Get(f.d.ctx, tabUserKey(f.th.ID)); v != "Billing API" || len(f.edit) != 0 || len(f.d.autoNames) != 0 {
		t.Errorf("kept name %q, topic edits %q, replies %q", v, f.edit, got)
	}
}

func TestRenameSessionQueuesOnlyWithoutADraft(t *testing.T) {
	f := newRenameFixture(t, false, false)
	if note := f.d.renameSession(f.plan("X y", false), 7); !strings.Contains(note, "as soon as it is idle") {
		t.Errorf("note %q", note)
	}
	ev, ok := (<-f.d.events).(evQueueText)
	if !ok || ev.text != "/name X y" || ev.kind != kindControl || ev.ctl == nil || ev.ctl.conv != f.conv.ID {
		t.Errorf("queued %+v", ev)
	}
	rule := strings.Repeat("─", 40)
	f.rx.screen = rule + "\nunsent\n" + rule + "\n/work\n1%"
	if note := f.d.renameSession(f.plan("X y", false), 8); !strings.Contains(note, "unsent text") {
		t.Errorf("note %q", note)
	}
	if note := f.d.renameSession(f.plan("", true), 9); note != "" {
		t.Errorf("auto: note %q", note)
	}
	if len(f.d.events) != 0 {
		t.Error("a refused rename was queued")
	}
}

// Another session ends the focus of /last for good.
func TestMacFollowEndsWithTheSession(t *testing.T) {
	f := newRenameFixture(t, false, false)
	if err := f.d.st.Set(f.d.ctx, macFollowKey(f.th.ID), fmt.Sprint(f.conv.ID)); err != nil {
		t.Fatal(err)
	}
	if !f.d.followsMac(f.th) {
		t.Fatal("the session is not followed")
	}
	other := f.th
	other.CurrentConversationID++
	if f.d.followsMac(other) || f.d.followsMac(f.th) {
		t.Error("the focus outlived the session")
	}
}

// Only a person who types on the Mac after /last ends its focus.
func TestWhatEndsTheFocusOfLast(t *testing.T) {
	f := newRenameFixture(t, false, false)
	f.d.cfg.Display.MacNotice = true
	last := time.Now()
	ends := func(e agents.Event, echo bool) bool {
		t.Helper()
		if err := f.d.st.Set(f.d.ctx, macFollowKey(f.th.ID), fmt.Sprintf("%d:%d", f.conv.ID, last.UnixMilli())); err != nil {
			t.Fatal(err)
		}
		got := f.d.focusBackOnMac(f.th, e, echo, last)
		if got == f.d.followsMac(f.th) {
			t.Errorf("ended %v, but follows %v", got, !got)
		}
		return got
	}
	after := agents.Event{Kind: agents.UserPrompt, At: last.Add(time.Second)}
	auto := after
	auto.Auto = true
	if ends(after, true) || ends(auto, false) || ends(agents.Event{Kind: agents.UserPrompt, At: last.Add(-time.Second)}, false) {
		t.Error("a prompt from Telegram, from no person, or from before /last ended the focus")
	}
	f.d.terminalEnter.Store(f.th.ID, last)
	if ends(after, false) {
		t.Error("a prompt from the Terminal page ended the focus")
	}
	f.d.terminalEnter.Delete(f.th.ID)
	if !ends(after, false) {
		t.Error("a prompt typed on the Mac did not end the focus")
	}
	f.d.cfg.Display.MacNotice = false
	if ends(after, false) {
		t.Error("the focus ended although nothing is held")
	}
}

// A restart takes back a queued /rename without a name, and says so once.
func TestRestartTakesBackAQueuedAutoName(t *testing.T) {
	f := newRenameFixture(t, false, false)
	d := f.d
	d.ctlPending = map[int64]ctlSet{}
	d.snd = sender.New(d.st, nil, sender.Options{})
	const row = -7
	if _, err := d.st.InsertInbound(d.ctx, store.Inbound{
		UpdateID: row, ChatID: 1, MessageThreadID: 5, FromID: 1, Kind: kindControl, Body: "/rename",
		ThreadID: f.th.ID, State: store.InboundQueued, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if !d.keepPending(row, ctlSet{conv: f.conv.ID}) {
		t.Fatal("keepPending failed")
	}
	d.ctlPending = map[int64]ctlSet{} // the new process
	d.loadPending(d.ctx)
	d.loadPending(d.ctx)
	if in, ok, err := d.st.InboundByID(d.ctx, row); err != nil || !ok || in.State != store.InboundDone {
		t.Errorf("row = %+v, %v, %v, want done", in, ok, err)
	}
	if _, ok, _ := d.st.Get(d.ctx, ctlPendingKey(row)); ok || len(d.ctlPending) != 0 {
		t.Error("the pending command is kept")
	}
	_, created, err := d.st.Enqueue(d.ctx, store.OutboxItem{ThreadID: f.th.ID, Key: "reply:autoname-restart:-7", Kind: "notice",
		Parts: []store.PartContent{{Content: "x", Format: store.FormatHTML}}})
	if err != nil || created {
		t.Errorf("no notice was queued for the user (created %v, err %v)", created, err)
	}
}
