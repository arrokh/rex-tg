package daemon

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/agents/claude"
	"rex-tg/internal/agents/codex"
	"rex-tg/internal/automation"
	"rex-tg/internal/config"
	"rex-tg/internal/inbound"
	"rex-tg/internal/install"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
	"rex-tg/internal/telegram/tgtest"
	"rex-tg/internal/turn"
)

// pairedDaemon is a cleanupDaemon whose cached owner is 1001 in chat 1000,
// seeded in the store the way pairing writes it.
func pairedDaemon(t *testing.T) *daemon {
	t.Helper()
	d, _ := cleanupDaemon(t)
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	return d
}

// unpairStored deletes the stored owner, as the unpair transaction does,
// while the daemon keeps the old owner cached.
func unpairStored(t *testing.T, d *daemon) {
	t.Helper()
	for _, k := range []string{"owner_user_id", "owner_chat_id"} {
		if err := d.st.Delete(context.Background(), k); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOwnerStillPairedAndIntake(t *testing.T) {
	d := pairedDaemon(t)
	ctx := context.Background()
	if ok, err := d.ownerStillPaired(ctx); !ok || err != nil {
		t.Fatalf("paired: %v, %v", ok, err)
	}
	u := telegram.Update{UpdateID: 41}
	if !d.intakeOwner(u) || d.storeErr != nil {
		t.Fatalf("paired intake refused: storeErr=%v", d.storeErr)
	}
	unpairStored(t, d)
	if ok, err := d.ownerStillPaired(ctx); ok || err != nil {
		t.Fatalf("unpaired: %v, %v", ok, err)
	}
	if d.intakeOwner(u) || d.storeErr != nil {
		t.Fatalf("unpaired intake accepted: storeErr=%v", d.storeErr)
	}
	// A different account paired: still changed.
	setOwner(t, d, 2001, 2000)
	if ok, err := d.ownerStillPaired(ctx); ok || err != nil {
		t.Fatalf("different owner: %v, %v", ok, err)
	}
	// The same account pairing again reads as still paired.
	setOwner(t, d, 1001, 1000)
	if ok, err := d.ownerStillPaired(ctx); !ok || err != nil {
		t.Fatalf("same account re-paired: %v, %v", ok, err)
	}
	// A corrupt stored value is not a revocation and not a transient
	// read error: the helper reports it apart, and intake drops the
	// update without storeErr, so refetching cannot wedge intake on it.
	if err := d.st.Set(ctx, "owner_chat_id", "bogus"); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.ownerStillPaired(ctx); ok || !errors.Is(err, errCorruptOwnerChat) {
		t.Fatalf("corrupt: %v, %v", ok, err)
	}
	if d.intakeOwner(u) || d.storeErr != nil {
		t.Fatalf("corrupt intake: storeErr=%v, want dropped with no refetch", d.storeErr)
	}
	// All three intake handlers drop an update after unpair, before
	// recording it.
	unpairStored(t, d)
	msg := &telegram.Message{MessageID: 7, From: &telegram.User{ID: 1001}, Chat: telegram.Chat{ID: 1000}, Text: "hello"}
	d.onMessage(telegram.Update{UpdateID: 42, Message: msg})
	d.onEdited(telegram.Update{UpdateID: 43, EditedMessage: msg})
	d.onCallback(telegram.Update{UpdateID: 44, CallbackQuery: &telegram.CallbackQuery{
		ID: "cb", From: telegram.User{ID: 1001}, Message: msg, Data: "a:1:0",
	}})
	for _, id := range []int64{42, 43, 44} {
		if _, ok, err := d.st.InboundByID(ctx, id); err != nil || ok {
			t.Fatalf("update %d recorded after unpair: ok=%v err=%v", id, ok, err)
		}
	}
	if d.storeErr != nil {
		t.Fatalf("unpaired intake set storeErr: %v", d.storeErr)
	}
}

// Item 1: a live key rechecks the stored owner in deliveryCheck (no row)
// and in safeKey (vim settle keys).
func TestLiveKeyRechecksOwner(t *testing.T) {
	f := newRenameFixture(t, false, false)
	r := &targetRex{pane: f.pane}
	f.d.rx = r
	if err := f.d.deliveryCheck(f.d.ctx, f.th.ID, 0, f.pane); err != nil {
		t.Fatalf("paired live check: %v", err)
	}
	unpairStored(t, f.d)
	if err := f.d.deliveryCheck(f.d.ctx, f.th.ID, 0, f.pane); !errors.Is(err, errOwnerChanged) {
		t.Fatalf("unpaired live check = %v, want errOwnerChanged", err)
	}

	p := piMachine("INSERT")
	d := vimDaemon(t, p)
	unpairStored(t, d)
	pressed, err := d.settlePiVim(t.Context(), memPaneRow, vimNormal)
	if pressed || !errors.Is(err, errOwnerChanged) || p.pressed() != "" {
		t.Fatalf("unpaired vim settle: pressed=%v err=%v keys=%q", pressed, err, p.pressed())
	}
}

// Items 2-3: alert answers and alert notes press no key or paste after
// unpair, including when unpair lands after alertReady's checks.
func TestAlertAnswerRechecksOwner(t *testing.T) {
	setup := func(t *testing.T) (*renameFixture, *targetRex, store.Alert) {
		f := newRenameFixture(t, false, false)
		r := &targetRex{pane: f.pane, screen: multiScreen}
		f.d.rx = r
		f.d.timing = Timing{VimPoll: time.Millisecond}.withDefaults()
		if err := f.d.st.SetPaneState(f.d.ctx, f.pane.ID, "blocked", "question", time.Now()); err != nil {
			t.Fatal(err)
		}
		f.pane, _ = f.d.st.Pane(f.d.ctx, f.pane.ID)
		id, err := f.d.st.CreateAlert(f.d.ctx, store.Alert{
			ThreadID: f.th.ID, Kind: store.AlertQuestion, TGMessageID: 9,
			ScreenHash: alertHash(lastLines(multiScreen, alertLines)),
			Options: []store.AlertOption{
				{Label: "Red", Keys: []string{"1"}},
				{Label: "Next", Keys: []string{nextKey}},
			},
			CreatedAt: time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		al, err := f.d.st.Alert(f.d.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return f, r, al
	}

	// pressRow: paired presses a cursor key; unpaired presses nothing.
	f, r, al := setup(t)
	_ = f.d.pressRow(f.d.ctx, f.th, f.pane, al, "next")
	if r.keys == 0 {
		t.Fatal("paired pressRow pressed no key")
	}
	f, r, al = setup(t)
	unpairStored(t, f.d)
	if err := f.d.pressRow(f.d.ctx, f.th, f.pane, al, "next"); !errors.Is(err, errOwnerChanged) || r.keys != 0 {
		t.Fatalf("unpaired pressRow: err=%v keys=%d", err, r.keys)
	}

	// answerAlert default key: unpair lands during alertReady's screen
	// read, after its deliveryCheck passed.
	f, r, al = setup(t)
	r.capture = func() { unpairStored(t, f.d) }
	var said string
	if f.d.answerAlert(al.ID, 0, 9, func(text string, _ bool) { said = text }) || r.keys != 0 {
		t.Fatalf("answerAlert after unpair: keys=%d said=%q", r.keys, said)
	}
	if !strings.Contains(said, "paired owner changed") {
		t.Fatalf("answerAlert refusal = %q", said)
	}

	// answerWithText field key: same race.
	f, r, al = setup(t)
	r.capture = func() { unpairStored(t, f.d) }
	f.d.answerWithText(f.th, al, "my words", "1:note")
	if r.keys != 0 || r.pastes != 0 {
		t.Fatalf("answerWithText after unpair: keys=%d pastes=%d", r.keys, r.pastes)
	}
}

// Item 4: startup answers press no key after unpair.
func TestStartupAnswerRechecksOwner(t *testing.T) {
	id := func() string { m, _ := parseStartupMenu(claudeTrust(0)); return m.id() }()
	p := trustPane()
	d := startupDaemon(t, p)
	unpairStored(t, d)
	err := d.answerStartup(t.Context(), trustStarted, agents.Pi, memPID, id, 1)
	if !errors.Is(err, errOwnerChanged) || p.pressed() != "" {
		t.Fatalf("unpaired startup answer: err=%v keys=%q", err, p.pressed())
	}
}

// Item 5: /new makes no tab after unpair; paired still starts.
type startRex struct {
	rexClient
	windows, sessions int
}

func (r *startRex) Sessions(context.Context) ([]rex.Session, error) {
	return []rex.Session{{ID: "S1", Label: "rex-tg"}}, nil
}
func (r *startRex) NewWindow(context.Context, string, rex.Tab) (rex.Started, error) {
	r.windows++
	return rex.Started{SessionID: "S1", BlockID: "B9"}, nil
}
func (r *startRex) NewSession(context.Context, string, rex.Tab) (rex.Started, error) {
	r.sessions++
	return rex.Started{SessionID: "S2", BlockID: "B9"}, nil
}

func TestStartTabRechecksOwner(t *testing.T) {
	for _, paired := range []bool{true, false} {
		d := pairedDaemon(t)
		r := &startRex{}
		d.rx = r
		d.cfg.State.Dir = t.TempDir()
		if !paired {
			unpairStored(t, d)
		}
		_, _, err := d.startTab(newAgent{key: "claude", rt: agents.Claude, command: []string{"claude"}}, t.TempDir(), "")
		if paired && (err != nil || r.windows+r.sessions != 1) {
			t.Fatalf("paired startTab: err=%v windows=%d sessions=%d", err, r.windows, r.sessions)
		}
		if !paired && (!errors.Is(err, errOwnerChanged) || r.windows+r.sessions != 0) {
			t.Fatalf("unpaired startTab: err=%v windows=%d sessions=%d", err, r.windows, r.sessions)
		}
	}
}

// Item 7 second check, item 8, item 9: topic link, attach, and destroy.
func TestTopicLinkAttachDestroyRecheckOwner(t *testing.T) {
	// onTopicCreated after unpair: no link, and the new topic is deleted.
	d, srv := cleanupDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx = ctx
	go func() { _ = d.snd.Run(ctx) }()
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	conv, err := d.st.UpsertConversation(ctx, store.Conversation{
		Runtime: agents.Claude, NativeID: "link-race", Transcript: "/tmp/x.jsonl", FirstSeenAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := srv.Client().CreateForumTopic(ctx, 1000, "topic")
	if err != nil {
		t.Fatal(err)
	}
	unpairStored(t, d)
	ready := make(chan bool, 1)
	d.onTopicCreated(evTopicCreated{chatID: 1000, threadID: created.MessageThreadID, name: "topic", convID: conv.ID, ready: ready})
	if <-ready {
		t.Fatal("onTopicCreated reported ready after unpair")
	}
	if _, ok, err := d.st.ThreadByTopic(ctx, 1000, created.MessageThreadID); err != nil || ok {
		t.Fatalf("topic linked after unpair: ok=%v err=%v", ok, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(srv.Calls("deleteForumTopic")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the unlinked topic was not deleted")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// onAttachAgent after unpair: no binding.
	d2 := pairedDaemon(t)
	conv2, err := d2.st.UpsertConversation(ctx, store.Conversation{
		Runtime: agents.Claude, NativeID: "attach-race", Transcript: "/tmp/y.jsonl", FirstSeenAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	pane, err := d2.st.UpsertPane(ctx, "local", "B7", "S1", "pane", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := d2.st.SetPaneOccupant(ctx, pane.ID, conv2.ID, 1, "node", "hook"); err != nil {
		t.Fatal(err)
	}
	unpairStored(t, d2)
	d2.onAttachAgent(evAttachAgent{updateID: 5, chatID: 1000, threadID: 77, paneID: pane.ID, convID: conv2.ID})
	if _, ok, err := d2.st.ThreadByTopic(ctx, 1000, 77); err != nil || ok {
		t.Fatalf("attach bound a topic after unpair: ok=%v err=%v", ok, err)
	}

	// destroyCommand after unpair: no deleteForumTopic call.
	d3, srv3 := cleanupDaemon(t)
	ctx3, cancel3 := context.WithCancel(context.Background())
	t.Cleanup(cancel3)
	d3.ctx = ctx3
	go func() { _ = d3.snd.Run(ctx3) }()
	setOwner(t, d3, 1001, 1000)
	d3.ownerUser, d3.ownerChat = 1001, 1000
	d3.kb.ownerChat.Store(1000)
	d3.busy = map[int64]bool{}
	d3.recreating = map[int64]bool{}
	d3.delivering = map[int64]*delivery{}
	th := cleanupTopic(t, d3, 1000, 88)
	unpairStored(t, d3)
	d3.destroyCommand(th, 6, "confirm")
	d3.wg.Wait()
	if calls := srv3.Calls("deleteForumTopic"); len(calls) != 0 {
		t.Fatalf("destroy deleted a topic after unpair: %v", calls)
	}
}

// Items 10-11: runRename renames nothing after unpair.
func TestRunRenameRechecksOwner(t *testing.T) {
	// Paired positive: the rename sinks still land.
	f := newRenameFixture(t, false, false)
	rep := f.d.runRename(f.plan("new name", false))
	if !rep.topic || len(f.edit) == 0 {
		t.Fatalf("paired runRename: rep=%+v edits=%v", rep, f.edit)
	}

	f = newRenameFixture(t, false, false)
	unpairStored(t, f.d)
	rep = f.d.runRename(f.plan("new name", false))
	if rep.topic || rep.pane || rep.tab || len(f.edit) != 0 || len(f.rx.panes) != 0 {
		t.Fatalf("unpaired runRename: rep=%+v edits=%v panes=%v", rep, f.edit, f.rx.panes)
	}
	if !strings.Contains(strings.Join(rep.skips, ";"), "paired owner changed") {
		t.Fatalf("unpaired runRename skips = %v", rep.skips)
	}
}

// Item 12: automations are not claimed after unpair, and a claimed Pi run
// is skipped, not executed, when unpair lands before the exec.
func TestAutomationRechecksOwner(t *testing.T) {
	setup := func(t *testing.T) (*daemon, automation.Definition, time.Time) {
		d := pairedDaemon(t)
		now := time.Now().UTC()
		th := cleanupTopic(t, d, 1000, 21)
		def := automation.Definition{
			ID: "clock-fixture", Owner: 1001, Thread: th.ID, Origin: th.CurrentConversationID,
			Runtime: string(agents.Pi), Name: "Reminder", Action: automation.Reminder, Text: "hi",
			Trigger: automation.Trigger{Kind: automation.Once, At: now.Add(-time.Minute)},
			Expires: now.Add(24 * time.Hour),
		}
		if saved, err := d.st.SaveAutomationDraft(d.ctx, def); err != nil || !saved {
			t.Fatalf("save: %v %v", saved, err)
		}
		if enabled, err := d.st.EnableAutomation(d.ctx, def.Owner, def.ID, 1, now.Add(-2*time.Minute)); err != nil || !enabled {
			t.Fatalf("enable: %v %v", enabled, err)
		}
		def, err := d.st.Automation(d.ctx, def.Owner, def.ID)
		if err != nil {
			t.Fatal(err)
		}
		d.timing = Timing{AutomationCheck: time.Millisecond}.withDefaults()
		d.automationSlots = make(chan struct{}, 1)
		return d, def, now
	}

	d, def, now := setup(t)
	d.tickAutomations(now)
	runs, err := d.st.AutomationRuns(d.ctx, def.Owner, def.ID, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("paired tickAutomations runs = %v, %v", runs, err)
	}

	d, def, now = setup(t)
	unpairStored(t, d)
	d.tickAutomations(now)
	runs, err = d.st.AutomationRuns(d.ctx, def.Owner, def.ID, 10)
	if err != nil || len(runs) != 0 {
		t.Fatalf("unpaired tickAutomations claimed a run: %v, %v", runs, err)
	}

	// Claimed while paired, unpair before the Pi exec: skipped, not run,
	// and not left unknown.
	d, def, now = setup(t)
	def.Action = automation.Pi
	calls := 0
	d.automationRun = func(context.Context, string) (string, error) {
		calls++
		return "ran", nil
	}
	run, claimed, err := d.st.ClaimClockRun(d.ctx, def.Owner, def.ID, def.Revision, now)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	unpairStored(t, d)
	d.startAutomationRun(def, run)
	d.wg.Wait()
	runs, err = d.st.AutomationRuns(d.ctx, def.Owner, def.ID, 10)
	if err != nil || calls != 0 || len(runs) != 1 || runs[0].State != automation.Skipped {
		t.Fatalf("Pi exec after unpair: calls=%d runs=%+v err=%v", calls, runs, err)
	}
}

// Item 19: tickSchedules sends no Missed note after unpair.
func TestTickSchedulesRechecksOwner(t *testing.T) {
	d, srv := cleanupDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx = ctx
	go func() { _ = d.snd.Run(ctx) }()
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	th := cleanupTopic(t, d, 1000, 31)
	now := time.Now()
	d.sched = map[int64]schedule{1: {Thread: th.ID, At: now.Add(-2 * time.Hour).Unix(), Text: "old note"}}
	d.schedLoaded = true
	if err := d.st.Set(ctx, schedKey(1), `{"thread":`+itoa(th.ID)+`,"at":1,"text":"old note"}`); err != nil {
		t.Fatal(err)
	}
	unpairStored(t, d)
	d.tickSchedules(now)
	d.wg.Wait()
	time.Sleep(100 * time.Millisecond)
	for _, m := range srv.Messages(1000) {
		if m.FromBot {
			t.Fatalf("schedule note sent after unpair: %q", m.Text)
		}
	}
	if _, ok, _ := d.st.Get(ctx, schedKey(1)); !ok {
		t.Fatal("schedule was dropped by the unpaired tick; it should be left alone")
	}
}

// setting: notices queue only while the owner is still paired.
func TestSettingNoticeRechecksOwner(t *testing.T) {
	d := pairedDaemon(t)
	th := cleanupTopic(t, d, 1000, 41)
	d.settingNotice(th.ID, "setting:1", "done")
	if _, ok, err := d.st.OutboxIDByKey(d.ctx, th.ID, "setting:1"); err != nil || !ok {
		t.Fatalf("paired setting notice not queued: ok=%v err=%v", ok, err)
	}
	unpairStored(t, d)
	d.settingNotice(th.ID, "setting:2", "done")
	if _, ok, err := d.st.OutboxIDByKey(d.ctx, th.ID, "setting:2"); err != nil || ok {
		t.Fatalf("setting notice queued after unpair: ok=%v err=%v", ok, err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Item 6: the Pi exit input (Ctrl+D) is not sent after unpair; paired, it is.
func TestRecreateExitRechecksOwner(t *testing.T) {
	rt, ok := recreateRuntimeFor(agents.Pi)
	if !ok {
		t.Fatal("no Pi recreate runtime")
	}
	for _, paired := range []bool{true, false} {
		d := pairedDaemon(t)
		r := &targetRex{pane: store.Pane{Session: "S1", Block: "B1"}}
		d.rx = r
		if !paired {
			unpairStored(t, d)
		}
		err := rt.triggerExit(d, d.ctx, recreateOperation{}, r.pane, func() error { return nil })
		if paired && (err != nil || r.keys != 1) {
			t.Fatalf("paired exit: err=%v keys=%d", err, r.keys)
		}
		if !paired && (!errors.Is(err, errOwnerChanged) || r.keys != 0) {
			t.Fatalf("unpaired exit: err=%v keys=%d", err, r.keys)
		}
	}
}

// J1: the setting: notice insert must serialize against the unpair
// transaction. A second connection holds the write lock with the owner
// deleted but uncommitted: a check-then-enqueue notice reads the old
// owner, blocks on the lock, and queues behind the unpair sweep when it
// commits. The conditional insert must queue nothing.
func TestSettingNoticeInsertSerializesAgainstUnpair(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := tgtest.New(t)
	d := &daemon{st: st, ctx: context.Background(), cfg: config.Default("/h"),
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), kb: &keyboardSource{},
		snd: sender.New(st, srv.Client(), sender.Options{})}
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	th := cleanupTopic(t, d, 1000, 43)

	other, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`DELETE FROM kv WHERE key IN ('owner_user_id','owner_chat_id')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.settingNotice(th.ID, "setting:race", "done")
	}()
	// Let the notice reach the blocked insert before unpair commits.
	time.Sleep(300 * time.Millisecond)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("settingNotice did not return after the unpair commit")
	}
	if _, ok, err := d.st.OutboxIDByKey(d.ctx, th.ID, "setting:race"); err != nil || ok {
		t.Fatalf("setting notice queued behind the unpair sweep: ok=%v err=%v", ok, err)
	}
}

// Item 19, dispatch side: a Missed note queued in the sender while paired
// must not post if unpair lands before the sender runs it.
func TestScheduleNoteRechecksOwnerAtDispatch(t *testing.T) {
	d, srv := cleanupDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx = ctx
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	th := cleanupTopic(t, d, 1000, 33)
	now := time.Now()
	d.sched = map[int64]schedule{1: {Thread: th.ID, At: now.Add(-2 * time.Hour).Unix(), Text: "old note"}}
	d.schedLoaded = true
	if err := d.st.Set(ctx, schedKey(1), `{"thread":`+itoa(th.ID)+`,"at":1,"text":"old note"}`); err != nil {
		t.Fatal(err)
	}
	// The sender is not running yet, so the note waits in its queue.
	d.tickSchedules(now)
	unpairStored(t, d)
	go func() { _ = d.snd.Run(ctx) }()
	d.wg.Wait()
	for _, m := range srv.Messages(1000) {
		if m.FromBot {
			t.Fatalf("schedule note posted after unpair: %q", m.Text)
		}
	}
}

// Item 12, event side: after unpair the event tick must not read the
// watched file or defer the poll (a store mutation) before the guard.
func TestEventAutomationRechecksOwnerBeforePoll(t *testing.T) {
	d := pairedDaemon(t)
	d.home = t.TempDir()
	conv, err := d.st.UpsertConversation(d.ctx, store.Conversation{
		Runtime: agents.Pi, NativeID: "event-origin", Transcript: "/tmp/event.jsonl", FirstSeenAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	th, err := d.st.LinkTopic(d.ctx, 1000, 23, conv.ID, "topic", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	def := automation.Definition{
		ID: "event-fixture", Owner: 1001, Thread: th.ID, Origin: th.CurrentConversationID,
		Runtime: string(agents.Pi), Name: "Backup", Action: automation.Pi, Preset: automation.PiTextPreset,
		Text: "report", WatchPath: filepath.Join(d.home, "missing.json"),
		Trigger: automation.Trigger{Kind: automation.Event, Source: "file-ready", Minutes: 5},
		Expires: now.Add(24 * time.Hour),
	}
	if saved, err := d.st.SaveAutomationDraft(d.ctx, def); err != nil || !saved {
		t.Fatalf("save: %v %v", saved, err)
	}
	if enabled, err := d.st.EnableAutomation(d.ctx, def.Owner, def.ID, 1, now); err != nil || !enabled {
		t.Fatalf("enable: %v %v", enabled, err)
	}
	def, err = d.st.Automation(d.ctx, def.Owner, def.ID)
	if err != nil {
		t.Fatal(err)
	}
	unpairStored(t, d)
	d.tickEventAutomation(def, now.Add(time.Minute))
	got, err := d.st.Automation(d.ctx, def.Owner, def.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Next.Equal(def.Next) {
		t.Fatalf("event poll deferred after unpair: next %v -> %v", def.Next, got.Next)
	}
	runs, err := d.st.AutomationRuns(d.ctx, def.Owner, def.ID, 10)
	if err != nil || len(runs) != 0 {
		t.Fatalf("event run claimed after unpair: %v %v", runs, err)
	}
}

// Wording: a store read error at startTab is errOwnerCheck, and launchWith
// says the owner could not be checked and nothing was started, without
// showing the corrupt stored value in chat.
func TestStartTabOwnerCheckWording(t *testing.T) {
	d, srv := cleanupDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx = ctx
	go func() { _ = d.snd.Run(ctx) }()
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	r := &startRex{}
	d.rx = r
	d.cfg.State.Dir = t.TempDir()
	if err := d.st.Set(ctx, "owner_chat_id", "bogus"); err != nil {
		t.Fatal(err)
	}
	_, _, err := d.startTab(newAgent{key: "claude", rt: agents.Claude, command: []string{"claude"}}, t.TempDir(), "")
	if !errors.Is(err, errOwnerCheck) || r.windows+r.sessions != 0 {
		t.Fatalf("corrupt-owner startTab: err=%v windows=%d sessions=%d, want errOwnerCheck and no tab", err, r.windows, r.sessions)
	}
	var fail string
	d.launchWith("tok", 0, 1000, 0, newAgent{key: "claude", rt: agents.Claude, command: []string{"claude"}}, t.TempDir(), "",
		func(_ rex.Started, f string) { fail = f })
	if !strings.Contains(fail, "could not be checked") || !strings.Contains(fail, "nothing was started") {
		t.Fatalf("launchWith failure = %q", fail)
	}
	for _, m := range srv.Messages(1000) {
		if strings.Contains(m.Text, "bogus") {
			t.Fatalf("corrupt stored value shown in chat: %q", m.Text)
		}
	}
}

// Wording: a Pi run skipped on a store read error records that the owner
// could not be checked, not that the owner changed.
func TestAutomationSkipReasonDistinguishesReadError(t *testing.T) {
	setup := func(t *testing.T) (*daemon, automation.Definition, automation.Run) {
		d := pairedDaemon(t)
		now := time.Now().UTC()
		th := cleanupTopic(t, d, 1000, 25)
		def := automation.Definition{
			ID: "skip-fixture", Owner: 1001, Thread: th.ID, Origin: th.CurrentConversationID,
			Runtime: string(agents.Pi), Name: "Reminder", Action: automation.Reminder, Text: "hi",
			Trigger: automation.Trigger{Kind: automation.Once, At: now.Add(-time.Minute)},
			Expires: now.Add(24 * time.Hour),
		}
		if saved, err := d.st.SaveAutomationDraft(d.ctx, def); err != nil || !saved {
			t.Fatalf("save: %v %v", saved, err)
		}
		if enabled, err := d.st.EnableAutomation(d.ctx, def.Owner, def.ID, 1, now.Add(-2*time.Minute)); err != nil || !enabled {
			t.Fatalf("enable: %v %v", enabled, err)
		}
		def, err := d.st.Automation(d.ctx, def.Owner, def.ID)
		if err != nil {
			t.Fatal(err)
		}
		d.automationSlots = make(chan struct{}, 1)
		d.automationRun = func(context.Context, string) (string, error) { return "ran", nil }
		run, claimed, err := d.st.ClaimClockRun(d.ctx, def.Owner, def.ID, def.Revision, now)
		if err != nil || !claimed {
			t.Fatalf("claim: %v %v", claimed, err)
		}
		def.Action = automation.Pi
		return d, def, run
	}
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, d *daemon)
		want   string
	}{
		{"owner changed", unpairStored, "paired owner changed"},
		{"read error", func(t *testing.T, d *daemon) {
			if err := d.st.Set(d.ctx, "owner_chat_id", "bogus"); err != nil {
				t.Fatal(err)
			}
		}, "could not be checked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, def, run := setup(t)
			tc.mutate(t, d)
			d.startAutomationRun(def, run)
			d.wg.Wait()
			runs, err := d.st.AutomationRuns(d.ctx, def.Owner, def.ID, 10)
			if err != nil || len(runs) != 1 || runs[0].State != automation.Skipped || !strings.Contains(runs[0].Result, tc.want) {
				t.Fatalf("skip = %+v err=%v, want reason containing %q", runs, err, tc.want)
			}
		})
	}
}

// Item 7 first check: the CreateForumTopic closure guard stops the create
// after unpair, and openTopic still answers (so local attach errors).
func TestCreateTopicClosureRechecksOwner(t *testing.T) {
	d, srv := cleanupDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx = ctx
	go func() { _ = d.snd.Run(ctx) }()
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	d.reg = registry.New(d.st, nil, registry.Options{})
	d.opening = map[int64]bool{}
	conv, err := d.st.UpsertConversation(ctx, store.Conversation{
		Runtime: agents.Claude, NativeID: "create-race", Transcript: "/tmp/z.jsonl", FirstSeenAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	pane, err := d.st.UpsertPane(ctx, "local", "B8", "S1", "pane", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.st.SetPaneOccupant(ctx, pane.ID, conv.ID, 1, "node", "hook"); err != nil {
		t.Fatal(err)
	}
	unpairStored(t, d)
	answered := make(chan string, 1)
	d.openTopic(pane.ID, 0, "test", func(text string, _ bool) { answered <- text })
	select {
	case text := <-answered:
		if !strings.Contains(text, "paired owner") || !strings.Contains(text, "no topic was made") {
			t.Fatalf("openTopic answer after unpair = %q", text)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("openTopic did not answer after unpair")
	}
	d.wg.Wait()
	if calls := srv.Calls("createForumTopic"); len(calls) != 0 {
		t.Fatalf("topic created after unpair: %v", calls)
	}
	for _, m := range srv.Messages(1000) {
		if m.FromBot {
			t.Fatalf("message said in the old chat after unpair: %q", m.Text)
		}
	}
}

// Item 3: answerWithText Paste and Enter guards. Unpair landing on the
// onField capture stops the paste; unpair during the paste stops Enter.
func TestAnswerWithTextPasteEnterRecheckOwner(t *testing.T) {
	screen := strings.Replace(singleScreen, "❯ 1. Small", "  1. Small", 1)
	screen = strings.Replace(screen, "  3. Type something.", "❯ 3. Type something.", 1)
	setup := func(t *testing.T) (*renameFixture, *targetRex, store.Alert) {
		f := newRenameFixture(t, false, false)
		f.d.ownerUser, f.d.ownerChat = 1, 1
		f.d.snd = sender.New(f.d.st, tgtest.New(t).Client(), sender.Options{})
		r := &targetRex{pane: f.pane, screen: screen}
		f.d.rx = r
		f.d.timing = Timing{VimPoll: time.Millisecond}.withDefaults()
		if err := f.d.st.SetPaneState(f.d.ctx, f.pane.ID, "blocked", "question", time.Now()); err != nil {
			t.Fatal(err)
		}
		f.pane, _ = f.d.st.Pane(f.d.ctx, f.pane.ID)
		id, err := f.d.st.CreateAlert(f.d.ctx, store.Alert{
			ThreadID: f.th.ID, Kind: store.AlertQuestion, TGMessageID: 0,
			ScreenHash: alertHash(lastLines(screen, alertLines)),
			Options:    []store.AlertOption{{Label: "Type something", Keys: []string{"3"}}},
			CreatedAt:  time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		al, err := f.d.st.Alert(f.d.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return f, r, al
	}

	// Paired: field key, paste, Enter.
	f, r, al := setup(t)
	f.d.answerWithText(f.th, al, "my words", "1:note")
	if r.keys != 2 || r.pastes != 1 {
		t.Fatalf("paired answerWithText: keys=%d pastes=%d, want 2 and 1", r.keys, r.pastes)
	}

	// Unpair on the third capture (onField before the paste): the field
	// key was pressed, the paste must not be.
	f, r, al = setup(t)
	captures := 0
	r.capture = func() {
		captures++
		if captures == 3 {
			unpairStored(t, f.d)
		}
	}
	f.d.answerWithText(f.th, al, "my words", "1:note")
	if r.keys != 1 || r.pastes != 0 {
		t.Fatalf("answerWithText paste after unpair: keys=%d pastes=%d, want 1 and 0", r.keys, r.pastes)
	}

	// Unpair during the paste: Enter must not be pressed.
	f, r, al = setup(t)
	r.paste = func() { unpairStored(t, f.d) }
	f.d.answerWithText(f.th, al, "my words", "1:note")
	if r.keys != 1 || r.pastes != 1 {
		t.Fatalf("answerWithText Enter after unpair: keys=%d pastes=%d, want 1 and 1", r.keys, r.pastes)
	}
}

// Item 6: Claude /exit Paste and Enter guards. Unpair after the neutral
// screen is verified stops the paste; unpair during the paste stops Enter.
func TestClaudeRecreateExitRechecksOwner(t *testing.T) {
	const native = "0b0e0000-1234-4abc-9876-123456789abc"
	rule := strings.Repeat("─", 80)
	neutral := rule + "\n❯ \n" + rule + "\n? for shortcuts"
	exit := "  ❯ /exit  Exit the CLI\n" + rule + "\n❯ /exit\n" + rule
	for _, tc := range []struct {
		name                string
		unpairAtCapture     int
		unpairDuringPaste   bool
		wantPastes, wantKey int
	}{
		{"unpaired before paste", 2, false, 0, 0},
		{"unpaired before enter", 0, true, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRenameFixture(t, false, false)
			d, ctx := f.d, f.d.ctx
			d.timing.VimPoll = time.Millisecond
			d.cfg.Agents.Claude.PasteEnterDelay.Duration = time.Millisecond
			d.rules.ClaudeArgv0 = []string{"claude"}
			var err error
			d.home, err = filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			bin, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			bin, err = filepath.EvalSymlinks(bin)
			if err != nil {
				t.Fatal(err)
			}
			paths := install.DefaultPaths(d.home, bin)
			if _, err := install.InstallClaude(paths); err != nil {
				t.Fatal(err)
			}
			profile := filepath.Dir(paths.ClaudeSettings)
			d.cfg.Agents.Claude.Launch = []string{claude.ManagedDirect, profile, bin}
			launch, err := d.managedClaudeLaunch()
			if err != nil {
				t.Fatal(err)
			}
			project := filepath.Join(profile, "projects", "-synthetic")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			transcript := filepath.Join(project, native+".jsonl")
			if err := os.WriteFile(transcript, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			conv, err := d.st.UpsertConversation(ctx, store.Conversation{Runtime: agents.Claude, NativeID: native,
				Transcript: transcript, CWD: "/synthetic", FirstSeenAt: d.now()})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.st.TakeOver(ctx, f.th.ID, conv.ID); err != nil {
				t.Fatal(err)
			}
			if err := d.st.SetPaneOccupant(ctx, f.pane.ID, conv.ID, 5151, "2.1.302", store.SourceHook); err != nil {
				t.Fatal(err)
			}
			pane, err := d.st.Pane(ctx, f.pane.ID)
			if err != nil {
				t.Fatal(err)
			}
			op := recreateOperation{Version: managedClaudeProvenanceVersion, Phase: recreateExitSent, Runtime: agents.Claude, ThreadID: f.th.ID,
				ChatID: f.th.ChatID, MessageThreadID: f.th.MessageThreadID, ConversationID: conv.ID, PaneID: pane.ID,
				Host: pane.Host, Session: pane.Session, Block: pane.Block, PID: pane.PID, ProcessName: pane.ProcessName,
				NativeID: conv.NativeID, Transcript: conv.Transcript, CWD: conv.CWD, LauncherFingerprint: launch.Fingerprint(), ExpiresAt: d.now().Add(time.Second)}
			if err := d.saveRecreateOperation(op); err != nil {
				t.Fatal(err)
			}
			r := &claudeExitRex{screen: neutral, block: pane.Block, foreground: rex.ProcInfo{PID: pane.PID, Name: pane.ProcessName, Path: launch.Executable, Argv0: "claude", CWD: conv.CWD}}
			d.rx = r
			who, _ := r.Whoami(ctx)
			if err := d.rememberManagedClaude(ctx, rex.Started{SessionID: pane.Session, BlockID: pane.Block, WindowID: "W1"}, launch, who, conv.CWD, 0); err != nil {
				t.Fatal(err)
			}
			r.paste = func() {
				r.screen = exit
				if tc.unpairDuringPaste {
					unpairStored(t, d)
				}
			}
			r.onCapture = func(n int) {
				if n == tc.unpairAtCapture {
					unpairStored(t, d)
				}
			}
			unlock := d.lockPaneInput(op.Session, op.Block)
			defer unlock()
			err = d.triggerClaudeRecreateExit(ctx, op, pane, func() error { return d.checkRecreateTarget(ctx, op) })
			if !errors.Is(err, errOwnerChanged) || r.pastes != tc.wantPastes || r.keys != tc.wantKey {
				t.Fatalf("err=%v pastes=%d keys=%d, want errOwnerChanged, %d, %d", err, r.pastes, r.keys, tc.wantPastes, tc.wantKey)
			}
		})
	}
}

// Item 6: Codex /quit Paste and Enter guards, as for Claude.
func TestCodexRecreateExitRechecksOwner(t *testing.T) {
	const nativeID = "00000000-0000-4000-8000-000000000120"
	for _, tc := range []struct {
		name                string
		unpairAtCapture     int
		unpairDuringPaste   bool
		wantPastes, wantKey int
	}{
		{"unpaired before paste", 2, false, 0, 0},
		{"unpaired before enter", 0, true, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRenameFixture(t, false, false)
			d, ctx := f.d, f.d.ctx
			d.timing.VimPoll = time.Millisecond
			d.cfg.Agents.Codex.PasteEnterDelay.Duration = time.Millisecond
			d.rules.CodexNames = []string{"codex"}
			d.home, _ = filepath.EvalSymlinks(t.TempDir())
			shim, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			shim, err = filepath.EvalSymlinks(shim)
			if err != nil {
				t.Fatal(err)
			}
			profile := filepath.Join(d.home, "isolated-codex")
			if err := os.Mkdir(profile, 0o700); err != nil {
				t.Fatal(err)
			}
			paths := install.DefaultPaths(d.home, install.StablePath(shim, install.FileExists))
			paths.CodexHooks = filepath.Join(profile, "hooks.json")
			if _, err := install.InstallCodex(paths); err != nil {
				t.Fatal(err)
			}
			selector := filepath.Join(d.home, "codex")
			if err := os.Symlink(shim, selector); err != nil {
				t.Fatal(err)
			}
			d.cfg.Agents.Codex.Launch = []string{codex.ManagedDirect, profile, selector}
			launch, err := d.managedCodexLaunch()
			if err != nil {
				t.Fatal(err)
			}
			cwd := "/work/project"
			transcript := filepath.Join(profile, "sessions", "2026", "11", "11", "rollout-test-"+nativeID+".jsonl")
			if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(transcript, []byte(`{"type":"session_meta","payload":{"id":"`+nativeID+`","cwd":"`+cwd+`","originator":"codex-tui","source":"cli"}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			conv, err := d.st.UpsertConversation(ctx, store.Conversation{Runtime: agents.Codex, NativeID: nativeID,
				Transcript: transcript, CWD: cwd, FirstSeenAt: d.now()})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.st.TakeOver(ctx, f.th.ID, conv.ID); err != nil {
				t.Fatal(err)
			}
			if err := d.st.SetPaneOccupant(ctx, f.pane.ID, conv.ID, 5151, "codex", store.SourceHook); err != nil {
				t.Fatal(err)
			}
			pane, err := d.st.Pane(ctx, f.pane.ID)
			if err != nil {
				t.Fatal(err)
			}
			neutral := capturedCodexNeutralScreen(cwd)
			exit := "Worked for <1s • 09:27\n\n› /quit  exit Codex\n\n› /quit\n\n  gpt-5-codex default · /work/\n  project"
			r := &claudeExitRex{screen: neutral, block: pane.Block, foreground: rex.ProcInfo{
				PID: pane.PID, Name: "codex", Path: launch.Executable, Argv0: "codex", CWD: cwd,
			}}
			r.paste = func() {
				r.screen = exit
				if tc.unpairDuringPaste {
					unpairStored(t, d)
				}
			}
			r.onCapture = func(n int) {
				if n == tc.unpairAtCapture {
					unpairStored(t, d)
				}
			}
			d.rx = r
			who, _ := r.Whoami(ctx)
			if err := d.rememberManagedCodex(ctx, rex.Started{SessionID: pane.Session, BlockID: pane.Block, WindowID: "W1"}, launch, who, cwd, 0); err != nil {
				t.Fatal(err)
			}
			op := recreateOperation{Version: managedCodexProvenanceVersion, Phase: recreateExitSent, Runtime: agents.Codex,
				ThreadID: f.th.ID, ChatID: f.th.ChatID, MessageThreadID: f.th.MessageThreadID, ConversationID: conv.ID, PaneID: pane.ID,
				Host: pane.Host, Session: pane.Session, Block: pane.Block, PID: pane.PID, ProcessName: pane.ProcessName,
				NativeID: nativeID, Transcript: transcript, CWD: cwd, LauncherFingerprint: launch.Fingerprint(), ExpiresAt: d.now().Add(time.Second)}
			if err := d.saveRecreateOperation(op); err != nil {
				t.Fatal(err)
			}
			unlock := d.lockPaneInput(op.Session, op.Block)
			defer unlock()
			err = d.triggerCodexRecreateExit(ctx, op, pane, func() error { return d.checkRecreateTarget(ctx, op) })
			if !errors.Is(err, errOwnerChanged) || r.pastes != tc.wantPastes || r.keys != tc.wantKey {
				t.Fatalf("err=%v pastes=%d keys=%d, want errOwnerChanged, %d, %d", err, r.pastes, r.keys, tc.wantPastes, tc.wantKey)
			}
		})
	}
}

// J2: an exit guard failure is neutral, not an unknown exit: it completes
// the operation with an honest not-stopped message. A generic trigger
// error (the input may have reached the agent) stays unknown.
func TestRecreateExitRefusalClassification(t *testing.T) {
	for _, tc := range []struct {
		err     error
		neutral bool
		want    string
	}{
		{errOwnerChanged, true, "paired owner changed"},
		{errOwnerCheck, true, "could not be checked"},
		{errClaudeNeutralBeforeExit, true, "nothing was sent"},
		{errCodexNeutralBeforeExit, true, "nothing was sent"},
		{errors.New("paste reply was lost"), false, ""},
		{errRetryBefore, false, ""},
	} {
		msg, neutral := recreateExitRefusal(tc.err, "Pi")
		if neutral != tc.neutral || (neutral && !strings.Contains(msg, tc.want)) {
			t.Fatalf("recreateExitRefusal(%v) = %q, %v; want neutral=%v containing %q", tc.err, msg, neutral, tc.neutral, tc.want)
		}
		if neutral && strings.Contains(msg, "may have reached") {
			t.Fatalf("refusal message claims unknown outcome: %q", msg)
		}
	}

	// A store read error at the Pi exit guard is errOwnerCheck, so the
	// transient-error case while still paired takes the neutral path.
	d := pairedDaemon(t)
	r := &targetRex{pane: store.Pane{Session: "S1", Block: "B1"}}
	d.rx = r
	if err := d.st.Set(d.ctx, "owner_chat_id", "bogus"); err != nil {
		t.Fatal(err)
	}
	rt, ok := recreateRuntimeFor(agents.Pi)
	if !ok {
		t.Fatal("no Pi recreate runtime")
	}
	err := rt.triggerExit(d, d.ctx, recreateOperation{}, r.pane, func() error { return nil })
	if !errors.Is(err, errOwnerCheck) || r.keys != 0 {
		t.Fatalf("read-error Pi exit: err=%v keys=%d, want errOwnerCheck and no key", err, r.keys)
	}
	if _, neutral := recreateExitRefusal(err, "Pi"); !neutral {
		t.Fatal("read-error Pi exit not classified neutral")
	}
}

// J3: the recreate check folds in the owner, so Pi vim-settle Escape keys
// press nothing after unpair; paired, the settle still presses.
func TestRecreateSettleRechecksOwner(t *testing.T) {
	setup := func(t *testing.T) (*renameFixture, *claudeExitRex, recreateOperation) {
		f := newRenameFixture(t, false, false)
		f.d.rules.PiArgv0 = []string{"pi"}
		f.d.timing = Timing{VimPoll: time.Millisecond}.withDefaults()
		r := &claudeExitRex{screen: piScreen("INSERT"), block: f.pane.Block,
			foreground: rex.ProcInfo{PID: f.pane.PID, Name: f.pane.ProcessName, Argv0: "pi", CWD: f.conv.CWD}}
		r.onCapture = func(n int) {
			if n >= 2 {
				r.screen = piScreen("NORMAL")
			}
		}
		f.d.rx = r
		op := recreateOperation{Version: 1, Phase: recreateExitSent, Runtime: agents.Pi, ThreadID: f.th.ID,
			ChatID: f.th.ChatID, MessageThreadID: f.th.MessageThreadID, ConversationID: f.conv.ID, PaneID: f.pane.ID,
			Host: f.pane.Host, Session: f.pane.Session, Block: f.pane.Block, PID: f.pane.PID, ProcessName: f.pane.ProcessName,
			NativeID: f.conv.NativeID, Transcript: f.conv.Transcript, CWD: f.conv.CWD}
		return f, r, op
	}
	f, r, op := setup(t)
	pressed, err := f.d.settlePiVimChecked(f.d.ctx, f.pane, vimNormal, func() error { return f.d.recreateCheck(f.d.ctx, op) })
	if err != nil || !pressed || r.keys != 1 {
		t.Fatalf("paired recreate settle: pressed=%v err=%v keys=%d", pressed, err, r.keys)
	}
	f, r, op = setup(t)
	unpairStored(t, f.d)
	pressed, err = f.d.settlePiVimChecked(f.d.ctx, f.pane, vimNormal, func() error { return f.d.recreateCheck(f.d.ctx, op) })
	if pressed || !errors.Is(err, errOwnerChanged) || r.keys != 0 {
		t.Fatalf("unpaired recreate settle: pressed=%v err=%v keys=%d", pressed, err, r.keys)
	}
}

// Item 2: the alert toggle guard presses no key after unpair.
func TestAlertToggleRechecksOwner(t *testing.T) {
	f := newRenameFixture(t, false, false)
	r := &targetRex{pane: f.pane, screen: multiScreen}
	f.d.rx = r
	f.d.timing = Timing{VimPoll: time.Millisecond}.withDefaults()
	if err := f.d.st.SetPaneState(f.d.ctx, f.pane.ID, "blocked", "question", time.Now()); err != nil {
		t.Fatal(err)
	}
	f.pane, _ = f.d.st.Pane(f.d.ctx, f.pane.ID)
	id, err := f.d.st.CreateAlert(f.d.ctx, store.Alert{
		ThreadID: f.th.ID, Kind: store.AlertQuestion, TGMessageID: 9,
		ScreenHash: alertHash(lastLines(multiScreen, alertLines)),
		Options:    []store.AlertOption{{Label: "☐ Red", Keys: []string{"1"}}},
		CreatedAt:  time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.capture = func() { unpairStored(t, f.d) }
	var said string
	if f.d.answerAlert(id, 0, 9, func(text string, _ bool) { said = text }) || r.keys != 0 {
		t.Fatalf("toggle after unpair: keys=%d said=%q", r.keys, said)
	}
	if !strings.Contains(said, "paired owner changed") {
		t.Fatalf("toggle refusal = %q", said)
	}
}

// Corrupt-owner intake: a corrupt stored owner drops updates without
// wedging intake. The offset moves past them (onUpdates records no
// storeErr), nothing is recorded or acted on, and a later update is
// dropped the same way instead of starving behind the first.
func TestCorruptOwnerIntakeDoesNotWedge(t *testing.T) {
	d := pairedDaemon(t)
	if err := d.st.Set(d.ctx, "owner_chat_id", "bogus"); err != nil {
		t.Fatal(err)
	}
	msg := &telegram.Message{MessageID: 7, From: &telegram.User{ID: 1001}, Chat: telegram.Chat{ID: 1000}, Text: "hello"}
	next := int64(0)
	done := make(chan struct{})
	d.onUpdates(evUpdates{ups: []telegram.Update{
		{UpdateID: 51, Message: msg},
		{UpdateID: 52, EditedMessage: msg},
		{UpdateID: 53, CallbackQuery: &telegram.CallbackQuery{
			ID: "cb", From: telegram.User{ID: 1001}, Message: msg, Data: "a:1:0",
		}},
	}, next: &next, done: done})
	<-done
	if next != 54 {
		t.Fatalf("offset after corrupt-owner batch = %d, want 54 (no wedge)", next)
	}
	for _, id := range []int64{51, 52, 53} {
		if _, ok, err := d.st.InboundByID(d.ctx, id); err != nil || ok {
			t.Fatalf("update %d recorded with a corrupt owner: ok=%v err=%v", id, ok, err)
		}
	}
	if d.storeErr != nil {
		t.Fatalf("corrupt intake set storeErr: %v", d.storeErr)
	}
}

// conditionalFixture seeds a paired owner (1001 in chat 1000) plus the
// entities the conditional store writes act on.
type conditionalFixture struct {
	d     *daemon
	path  string
	conv  store.Conversation
	pane  store.Pane
	clock automation.Definition
	event automation.Definition
	now   time.Time
	th    store.Thread
}

func newConditionalFixture(t *testing.T) *conditionalFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	d := &daemon{st: st, ctx: context.Background(), cfg: config.Default("/h"),
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), kb: &keyboardSource{}}
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	f := &conditionalFixture{d: d, path: path, now: time.Now().UTC()}
	f.th = cleanupTopic(t, d, 1000, 61)
	f.conv, err = st.UpsertConversation(d.ctx, store.Conversation{
		Runtime: agents.Claude, NativeID: "conditional", Transcript: "/tmp/c.jsonl", FirstSeenAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.pane, err = st.UpsertPane(d.ctx, "local", "B11", "S1", "pane", f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPaneOccupant(d.ctx, f.pane.ID, f.conv.ID, 1, "node", "hook"); err != nil {
		t.Fatal(err)
	}
	mk := func(def automation.Definition) automation.Definition {
		t.Helper()
		if saved, err := st.SaveAutomationDraft(d.ctx, def); err != nil || !saved {
			t.Fatalf("save %s: %v %v", def.ID, saved, err)
		}
		if enabled, err := st.EnableAutomation(d.ctx, def.Owner, def.ID, 1, f.now.Add(-2*time.Minute)); err != nil || !enabled {
			t.Fatalf("enable %s: %v %v", def.ID, enabled, err)
		}
		got, err := st.Automation(d.ctx, def.Owner, def.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	f.clock = mk(automation.Definition{
		ID: "conditional-clock", Owner: 1001, Thread: f.th.ID, Origin: f.th.CurrentConversationID,
		Runtime: string(agents.Pi), Name: "Reminder", Action: automation.Reminder, Text: "hi",
		Trigger: automation.Trigger{Kind: automation.Once, At: f.now.Add(-time.Minute)},
		Expires: f.now.Add(24 * time.Hour),
	})
	f.event = mk(automation.Definition{
		ID: "conditional-event", Owner: 1001, Thread: f.th.ID, Origin: f.th.CurrentConversationID,
		Runtime: string(agents.Pi), Name: "Backup", Action: automation.Pi, Preset: automation.PiTextPreset,
		Text: "report", WatchPath: "/tmp/missing.json",
		Trigger: automation.Trigger{Kind: automation.Event, Source: "file-ready", Minutes: 5},
		Expires: f.now.Add(24 * time.Hour),
	})
	// Baseline observation while paired, so a ready sample would claim.
	if _, claimed, err := st.ObserveAutomation(d.ctx, 1001, f.event.ID, f.event.Revision,
		automation.Observation{Generation: "gen-1", Ready: false}, f.now); err != nil || claimed {
		t.Fatalf("baseline observe: claimed=%v err=%v", claimed, err)
	}
	f.event, err = st.Automation(d.ctx, 1001, f.event.ID)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// Paired positives for the conditional store writes.
func TestConditionalStoreWritesWhilePaired(t *testing.T) {
	f := newConditionalFixture(t)
	ctx := f.d.ctx
	th, err := f.d.st.LinkTopicIfOwnerChat(ctx, 1000, 1000, 62, f.conv.ID, "topic", f.now)
	if err != nil || th.MessageThreadID != 62 {
		t.Fatalf("paired conditional link: %+v %v", th, err)
	}
	// Attach a second conversation to a fresh topic.
	conv2, err := f.d.st.UpsertConversation(ctx, store.Conversation{
		Runtime: agents.Claude, NativeID: "conditional-2", Transcript: "/tmp/c2.jsonl", FirstSeenAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	pane2, err := f.d.st.UpsertPane(ctx, "local", "B12", "S1", "pane", f.now)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.d.st.SetPaneOccupant(ctx, pane2.ID, conv2.ID, 1, "node", "hook"); err != nil {
		t.Fatal(err)
	}
	th, err = f.d.st.AttachToTopicIfOwnerChat(ctx, 1000, pane2.ID, 1000, 63, conv2.ID, "topic", f.now)
	if err != nil || th.MessageThreadID != 63 {
		t.Fatalf("paired conditional attach: %+v %v", th, err)
	}
	if _, claimed, err := f.d.st.ClaimClockRunIfOwnerChat(ctx, 1000, 1001, f.clock.ID, f.clock.Revision, f.now); err != nil || !claimed {
		t.Fatalf("paired conditional clock claim: claimed=%v err=%v", claimed, err)
	}
	if _, claimed, err := f.d.st.ObserveAutomationIfOwnerChat(ctx, 1000, 1001, f.event.ID, f.event.Revision,
		automation.Observation{Generation: "gen-1", Ready: true}, f.now.Add(time.Minute)); err != nil || !claimed {
		t.Fatalf("paired conditional event claim: claimed=%v err=%v", claimed, err)
	}
	before := f.event.Next
	if err := f.d.st.DeferAutomationPollIfOwnerChat(ctx, 1000, 1001, f.event.ID, f.event.Revision, f.now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, err := f.d.st.Automation(ctx, 1001, f.event.ID)
	if err != nil || !got.Next.After(before) {
		t.Fatalf("paired conditional defer: next %v -> %v err=%v", before, got.Next, err)
	}
	// A wrong chat is refused even while someone is paired.
	if _, err := f.d.st.LinkTopicIfOwnerChat(ctx, 2000, 2000, 64, conv2.ID, "topic", f.now); !errors.Is(err, store.ErrOwnerNotPaired) {
		t.Fatalf("wrong-chat conditional link err = %v, want ErrOwnerNotPaired", err)
	}
}

// The conditional store writes serialize against the unpair transaction,
// like the setting: notice insert: a second connection holds the write
// lock with the owner deleted but uncommitted, so a check-then-write
// caller reads the old owner, blocks, and writes behind the unpair. The
// conditional writes must write nothing once unpair commits.
func TestConditionalStoreWritesSerializeAgainstUnpair(t *testing.T) {
	ready := automation.Observation{Generation: "gen-1", Ready: true}
	cases := []struct {
		name  string
		write func(f *conditionalFixture) error
		check func(t *testing.T, f *conditionalFixture)
	}{
		{"link", func(f *conditionalFixture) error {
			_, err := f.d.st.LinkTopicIfOwnerChat(f.d.ctx, 1000, 1000, 71, f.conv.ID, "topic", f.now)
			if errors.Is(err, store.ErrOwnerNotPaired) {
				return nil
			}
			return err
		}, func(t *testing.T, f *conditionalFixture) {
			if _, ok, err := f.d.st.ThreadByTopic(f.d.ctx, 1000, 71); err != nil || ok {
				t.Fatalf("topic linked behind unpair: ok=%v err=%v", ok, err)
			}
		}},
		{"attach", func(f *conditionalFixture) error {
			_, err := f.d.st.AttachToTopicIfOwnerChat(f.d.ctx, 1000, f.pane.ID, 1000, 72, f.conv.ID, "topic", f.now)
			if errors.Is(err, store.ErrOwnerNotPaired) {
				return nil
			}
			return err
		}, func(t *testing.T, f *conditionalFixture) {
			if _, ok, err := f.d.st.ThreadByTopic(f.d.ctx, 1000, 72); err != nil || ok {
				t.Fatalf("topic attached behind unpair: ok=%v err=%v", ok, err)
			}
		}},
		{"clock claim", func(f *conditionalFixture) error {
			_, claimed, err := f.d.st.ClaimClockRunIfOwnerChat(f.d.ctx, 1000, 1001, f.clock.ID, f.clock.Revision, f.now)
			if claimed {
				return errors.New("claimed behind unpair")
			}
			return err
		}, func(t *testing.T, f *conditionalFixture) {
			runs, err := f.d.st.AutomationRuns(f.d.ctx, 1001, f.clock.ID, 10)
			if err != nil || len(runs) != 0 {
				t.Fatalf("clock run claimed behind unpair: %v %v", runs, err)
			}
			got, err := f.d.st.Automation(f.d.ctx, 1001, f.clock.ID)
			if err != nil || !got.Next.Equal(f.clock.Next) {
				t.Fatalf("clock cursor advanced behind unpair: %v -> %v err=%v", f.clock.Next, got.Next, err)
			}
		}},
		{"event claim", func(f *conditionalFixture) error {
			_, claimed, err := f.d.st.ObserveAutomationIfOwnerChat(f.d.ctx, 1000, 1001, f.event.ID, f.event.Revision, ready, f.now.Add(time.Hour))
			if claimed {
				return errors.New("claimed behind unpair")
			}
			return err
		}, func(t *testing.T, f *conditionalFixture) {
			runs, err := f.d.st.AutomationRuns(f.d.ctx, 1001, f.event.ID, 10)
			if err != nil || len(runs) != 0 {
				t.Fatalf("event run claimed behind unpair: %v %v", runs, err)
			}
			got, err := f.d.st.Automation(f.d.ctx, 1001, f.event.ID)
			if err != nil || !got.Next.Equal(f.event.Next) {
				t.Fatalf("event poll moved behind unpair: %v -> %v err=%v", f.event.Next, got.Next, err)
			}
		}},
		{"event defer", func(f *conditionalFixture) error {
			return f.d.st.DeferAutomationPollIfOwnerChat(f.d.ctx, 1000, 1001, f.event.ID, f.event.Revision, f.now.Add(2*time.Hour))
		}, func(t *testing.T, f *conditionalFixture) {
			got, err := f.d.st.Automation(f.d.ctx, 1001, f.event.ID)
			if err != nil || !got.Next.Equal(f.event.Next) {
				t.Fatalf("event poll deferred behind unpair: %v -> %v err=%v", f.event.Next, got.Next, err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newConditionalFixture(t)
			other, err := sql.Open("sqlite", "file:"+f.path+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			tx, err := other.BeginTx(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`DELETE FROM kv WHERE key IN ('owner_user_id','owner_chat_id')`); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- tc.write(f) }()
			// Let the write reach the blocked transaction before unpair commits.
			time.Sleep(300 * time.Millisecond)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("conditional write did not return after the unpair commit")
			}
			tc.check(t, f)
		})
	}
}

// Item 12, reminder side: a due reminder is claimed and its notice queued
// while paired; after unpair nothing is claimed and no notice is queued.
func TestReminderClaimRechecksOwner(t *testing.T) {
	setup := func(t *testing.T) (*daemon, automation.Definition, store.Thread, time.Time) {
		d := pairedDaemon(t)
		now := time.Now().UTC()
		th := cleanupTopic(t, d, 1000, 81)
		def := automation.Definition{
			ID: "reminder-fixture", Owner: 1001, Thread: th.ID, Origin: th.CurrentConversationID,
			Runtime: string(agents.Pi), Name: "Reminder", Action: automation.Reminder, Text: "stretch",
			Trigger: automation.Trigger{Kind: automation.Once, At: now.Add(-time.Minute)},
			Expires: now.Add(24 * time.Hour),
		}
		if saved, err := d.st.SaveAutomationDraft(d.ctx, def); err != nil || !saved {
			t.Fatalf("save: %v %v", saved, err)
		}
		if enabled, err := d.st.EnableAutomation(d.ctx, def.Owner, def.ID, 1, now.Add(-2*time.Minute)); err != nil || !enabled {
			t.Fatalf("enable: %v %v", enabled, err)
		}
		def, err := d.st.Automation(d.ctx, def.Owner, def.ID)
		if err != nil {
			t.Fatal(err)
		}
		d.timing = Timing{AutomationCheck: time.Millisecond}.withDefaults()
		d.automationSlots = make(chan struct{}, 1)
		return d, def, th, now
	}

	d, def, th, now := setup(t)
	d.tickAutomations(now)
	runs, err := d.st.AutomationRuns(d.ctx, def.Owner, def.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].State != automation.Succeeded {
		t.Fatalf("paired reminder runs = %+v, %v", runs, err)
	}
	if _, ok, err := d.st.OutboxIDByKey(d.ctx, th.ID, "automation-result:"+runs[0].ID); err != nil || !ok {
		t.Fatalf("paired reminder notice not queued: ok=%v err=%v", ok, err)
	}

	d, def, th, now = setup(t)
	unpairStored(t, d)
	d.tickAutomations(now)
	runs, err = d.st.AutomationRuns(d.ctx, def.Owner, def.ID, 10)
	if err != nil || len(runs) != 0 {
		t.Fatalf("unpaired reminder claimed a run: %+v, %v", runs, err)
	}
	if _, ok, err := d.st.OutboxIDByKey(d.ctx, th.ID, "automation-result:"+def.ID+":once"); err != nil || ok {
		t.Fatalf("unpaired reminder notice queued: ok=%v err=%v", ok, err)
	}
}

// Item 19, Sending side: a due schedule posts its Sending note while
// paired; a note queued in the sender while paired does not post if
// unpair lands before dispatch.
func TestScheduleSendingNoteRechecksOwner(t *testing.T) {
	setup := func(t *testing.T) (*daemon, *tgtest.Server, store.Thread, time.Time) {
		d, srv := cleanupDaemon(t)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		d.ctx = ctx
		setOwner(t, d, 1001, 1000)
		d.ownerUser, d.ownerChat = 1001, 1000
		d.kb.ownerChat.Store(1000)
		th := cleanupTopic(t, d, 1000, 91)
		now := time.Now()
		d.sched = map[int64]schedule{1: {Thread: th.ID, At: now.Add(-30 * time.Second).Unix(), Text: "hello agent"}}
		d.schedLoaded = true
		d.dirty = map[int64]bool{}
		d.actions = map[int64]inbound.Action{}
		if err := d.st.Set(ctx, schedKey(1), `{"thread":`+itoa(th.ID)+`,"at":1,"text":"hello agent"}`); err != nil {
			t.Fatal(err)
		}
		return d, srv, th, now
	}
	sending := func(srv *tgtest.Server) bool {
		for _, m := range srv.Messages(1000) {
			if m.FromBot && strings.Contains(m.Text, "Sending the scheduled message") {
				return true
			}
		}
		return false
	}

	// Paired: the text queues, the schedule drops, the note posts.
	d, srv, _, now := setup(t)
	go func() { _ = d.snd.Run(d.ctx) }()
	d.tickSchedules(now)
	d.wg.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for !sending(srv) {
		if time.Now().After(deadline) {
			t.Fatal("paired Sending note never posted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok, _ := d.st.Get(d.ctx, schedKey(1)); ok {
		t.Fatal("paired schedule was not dropped after sending")
	}

	// Queued in the sender while paired, unpair before dispatch: no note.
	d, srv, _, now = setup(t)
	d.tickSchedules(now)
	unpairStored(t, d)
	go func() { _ = d.snd.Run(d.ctx) }()
	d.wg.Wait()
	time.Sleep(100 * time.Millisecond)
	if sending(srv) {
		t.Fatal("Sending note posted after unpair")
	}
}

// Paired positives for attach, destroy, and create, matching the
// unpaired cases in TestTopicLinkAttachDestroyRecheckOwner and
// TestCreateTopicClosureRechecksOwner.
func TestTopicAttachDestroyCreateWhilePaired(t *testing.T) {
	initMaps := func(d *daemon) {
		d.busy = map[int64]bool{}
		d.recreating = map[int64]bool{}
		d.delivering = map[int64]*delivery{}
		d.trackers = map[int64]*turn.Tracker{}
		d.snaps = map[int64]string{}
		d.dirty = map[int64]bool{}
		d.drafts = map[int64]*draft{}
		d.tailers = map[int64]*tailer{}
		d.pending = map[int64]pendingTail{}
	}

	// Attach binds the topic while paired.
	d, _ := cleanupDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.ctx = ctx
	go func() { _ = d.snd.Run(ctx) }()
	setOwner(t, d, 1001, 1000)
	d.ownerUser, d.ownerChat = 1001, 1000
	d.kb.ownerChat.Store(1000)
	initMaps(d)
	d.rx = &renameRex{}
	conv, err := d.st.UpsertConversation(d.ctx, store.Conversation{
		Runtime: agents.Claude, NativeID: "attach-paired", Transcript: "/tmp/ap.jsonl", FirstSeenAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	pane, err := d.st.UpsertPane(d.ctx, "local", "B21", "S1", "pane", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := d.st.SetPaneOccupant(d.ctx, pane.ID, conv.ID, 1, "node", "hook"); err != nil {
		t.Fatal(err)
	}
	d.onAttachAgent(evAttachAgent{updateID: 5, chatID: 1000, threadID: 77, paneID: pane.ID, convID: conv.ID})
	d.wg.Wait()
	if th, ok, err := d.st.ThreadByTopic(d.ctx, 1000, 77); err != nil || !ok || th.CurrentConversationID != conv.ID {
		t.Fatalf("paired attach did not bind: %+v ok=%v err=%v", th, ok, err)
	}

	// Destroy deletes the topic while paired.
	d3, srv3 := cleanupDaemon(t)
	ctx3, cancel3 := context.WithCancel(context.Background())
	t.Cleanup(cancel3)
	d3.ctx = ctx3
	go func() { _ = d3.snd.Run(ctx3) }()
	setOwner(t, d3, 1001, 1000)
	d3.ownerUser, d3.ownerChat = 1001, 1000
	d3.kb.ownerChat.Store(1000)
	initMaps(d3)
	d3.rx = &renameRex{}
	th := cleanupTopic(t, d3, 1000, 88)
	d3.destroyCommand(th, 6, "confirm")
	d3.wg.Wait()
	deadline := time.Now().Add(5 * time.Second)
	for len(srv3.Calls("deleteForumTopic")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("paired destroy never deleted the topic")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Create makes and links the topic while paired.
	d4, srv4 := cleanupDaemon(t)
	ctx4, cancel4 := context.WithCancel(context.Background())
	t.Cleanup(cancel4)
	d4.ctx = ctx4
	go func() { _ = d4.snd.Run(ctx4) }()
	setOwner(t, d4, 1001, 1000)
	d4.ownerUser, d4.ownerChat = 1001, 1000
	d4.kb.ownerChat.Store(1000)
	initMaps(d4)
	d4.rx = &renameRex{}
	d4.reg = registry.New(d4.st, nil, registry.Options{})
	d4.opening = map[int64]bool{}
	conv4, err := d4.st.UpsertConversation(ctx4, store.Conversation{
		Runtime: agents.Claude, NativeID: "create-paired", Transcript: "/tmp/cp.jsonl", FirstSeenAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	pane4, err := d4.st.UpsertPane(ctx4, "local", "B22", "S1", "pane", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := d4.st.SetPaneOccupant(ctx4, pane4.ID, conv4.ID, 1, "node", "hook"); err != nil {
		t.Fatal(err)
	}
	// openTopic emits evTopicCreated for the core loop; run it here.
	go func() {
		for e := range d4.events {
			if created, ok := e.(evTopicCreated); ok {
				d4.onTopicCreated(created)
			}
		}
	}()
	answered := make(chan string, 1)
	d4.openTopic(pane4.ID, 0, "test", func(text string, _ bool) { answered <- text })
	select {
	case text := <-answered:
		if text != topicCreatedText {
			t.Fatalf("paired openTopic answer = %q, want %q", text, topicCreatedText)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("paired openTopic did not answer")
	}
	if calls := srv4.Calls("createForumTopic"); len(calls) != 1 {
		t.Fatalf("paired create calls = %v, want 1", calls)
	}
	threads, err := d4.st.Threads(ctx4, store.ThreadLive, store.ThreadOffline)
	if err != nil || len(threads) != 1 || threads[0].CurrentConversationID != conv4.ID {
		t.Fatalf("paired create did not link: %+v err=%v", threads, err)
	}
	d4.wg.Wait()
}
