package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
	"rex-tg/internal/turn"
)

// The Mac hold (design section 8.4a). While the user works in the pane on
// the Mac, a topic gets one notice ("💻 In use on the Mac") in place of the
// prompts, progress, and answers of those turns. The tracker decides what is
// held (turn.MacNotice, turn.MacBack, turn.HeldAnswer); this file posts and
// edits the notice, and keeps the newest held answer for its
// "📄 Last answer" button.
//
// The notice is posted once, silently, and then only edited, so it never
// buzzes again. A post whose outcome is unknown is not repeated (at most
// once): the hold then goes on without a notice. The notice's chat and
// message number are kept in the store (kv "mac_notice:<thread>"), and the
// held answer too ("mac_answer:<thread>"), so a restart keeps both.

// macAnswerData is the callback data of the "📄 Last answer" button.
const (
	macAnswerData = "ma"
	macShownText  = "Chats typed on the Mac come here too, as mac_notice is off."
	macFollowText = "This session's chats come here until you type on the Mac again. /last off stops that now."
	lastKeyPrefix = "last:" // the outbox key of a repeated answer: last:<update>:<event key>
)

var errMacNoticeObsolete = errors.New("obsolete Mac notice update")

func macNoticeKey(thread int64) string { return fmt.Sprintf("mac_notice:%d", thread) }
func macAnswerKey(thread int64) string { return fmt.Sprintf("mac_answer:%d", thread) }

// macNote is the notice of one hold (core).
type macNote struct {
	chat, msg  int64  // msg is 0 until the post returned
	want       string // the HTML to show
	shown      string // the HTML that Telegram has
	button     bool   // Telegram shows the button
	busy       bool   // a post or an edit is on its way
	failed     bool   // the post failed: no notice for this hold
	closing    bool   // the hold ended: finish what is on its way, then stop
	wantButton bool   // the button state wanted by the next update
	revision   atomic.Uint64
	retry      autoEdit
}

// evMacSent reports the end of a post or an edit of a notice.
type evMacSent struct {
	thread   int64
	note     *macNote
	msg      int64 // the posted message, for a post
	html     string
	button   bool
	revision uint64
	err      error
}

// showMacNotice shows the notice of a topic's hold in the state that html
// renders (core): a post for a new hold, else an edit.
func (d *daemon) showMacNotice(th store.Thread, html string) {
	n := d.storedMacNote(th)
	if n == nil {
		n = &macNote{chat: th.ChatID}
		d.macNotes[th.ID] = n
	}
	n.setWant(html)
	d.pushMacNotice(th, n)
}

func (n *macNote) setWant(html string) {
	if n.want != html {
		n.want = html
		n.revision.Add(1)
	}
}

// storedMacNote returns the notice of a topic's hold: the one in memory, or
// after a restart the one in the store (core). Nil when there is none.
func (d *daemon) storedMacNote(th store.Thread) *macNote {
	if n := d.macNotes[th.ID]; n != nil {
		return n
	}
	v, ok, err := d.st.Get(d.ctx, macNoticeKey(th.ID))
	if err != nil || !ok {
		return nil
	}
	n := &macNote{}
	if _, err := fmt.Sscanf(v, "%d:%d", &n.chat, &n.msg); err != nil || n.msg == 0 {
		return nil
	}
	// The hold began before a restart. Its text is not known, so the next
	// state edits it in full.
	d.macNotes[th.ID] = n
	return n
}

// pushMacNotice sends the wanted state of a notice when it is not on its way
// already (core). Only one request per notice runs at a time, so edits
// cannot arrive in the wrong order.
func (d *daemon) pushMacNotice(th store.Thread, n *macNote) {
	button := !n.closing && d.hasHeldAnswer(th.ID)
	if button != n.wantButton {
		n.wantButton = button
		n.revision.Add(1)
	}
	key := fmt.Sprint(n.revision.Load())
	if !n.closing && n.retry.key == key && !n.retry.ready(key, d.now()) {
		return
	}
	if n.busy || n.failed || (n.closing && n.msg == 0) || (n.want == n.shown && button == n.button) {
		return // a closing notice is only edited, never posted
	}
	n.busy = true
	html, chat, msg, topic := n.want, n.chat, n.msg, th.MessageThreadID
	markup := macMarkup(button)
	thread, revision := th.ID, n.revision.Load()
	retrying := msg != 0 && n.retry.key == key && n.retry.failures > 0
	d.spawn(func() {
		ev := evMacSent{thread: thread, note: n, msg: msg, html: html, button: button, revision: revision}
		update := func(ctx context.Context, tg *telegram.Client) error {
			if n.revision.Load() != revision {
				return errMacNoticeObsolete
			}
			ctx = telegram.WithSource(ctx, "mac_notice")
			if retrying {
				ctx = telegram.WithRetry(ctx)
			}
			if msg == 0 {
				m, err := tg.SendMessage(ctx, telegram.SendMessageParams{
					ChatID: chat, MessageThreadID: topic, Text: html, ParseMode: "HTML",
					DisableNotification: true, ReplyMarkup: markup,
				})
				ev.msg = m.MessageID
				return err
			}
			_, err := tg.EditMessageText(ctx, telegram.EditMessageTextParams{
				ChatID: chat, MessageID: msg, Text: html, ParseMode: "HTML", ReplyMarkup: markup,
			})
			if telegram.Classify(err) == telegram.ClassNotModified {
				return nil
			}
			return err
		}
		if msg == 0 {
			ev.err = d.snd.Call(sender.PriorityEdit, update) // posts retain at-most-once retry rules
		} else {
			ev.err = d.snd.TryEdit(update) // optional edits are never replayed with stale content
		}
		d.emit(ev)
	})
}

// onMacSent takes the result of a post or an edit (core), and sends a newer
// state that came meanwhile.
func (d *daemon) onMacSent(e evMacSent) {
	n := e.note
	n.busy = false
	live := d.macNotes[e.thread] == n
	if !live && !n.closing {
		return
	}
	if errors.Is(e.err, errMacNoticeObsolete) {
		d.pushCurrentMacNotice(e.thread, n, live)
		return
	}
	switch {
	case e.err == nil:
		if n.msg == 0 {
			n.msg = e.msg
			if live {
				if err := d.st.Set(d.ctx, macNoticeKey(e.thread), fmt.Sprintf("%d:%d", n.chat, n.msg)); err != nil {
					d.log.Warn("mac notice: save", "err", err)
				}
			}
		}
		n.shown, n.button = e.html, e.button
		n.retry = autoEdit{}
	case n.msg == 0:
		// Never post it again on a guess: it may have arrived.
		n.failed = true
		if d.ctx.Err() == nil {
			d.log.Warn("mac notice: post", "thread", e.thread, "err", e.err)
		}
		return
	case telegram.Classify(e.err) == telegram.ClassEditTargetGone:
		// The user deleted the notice. The next state posts a new one.
		n.msg, n.shown, n.button = 0, "", false
		if !live {
			return
		}
		if err := d.st.Delete(d.ctx, macNoticeKey(e.thread)); err != nil {
			d.log.Warn("mac notice: forget", "err", err)
		}
	default:
		if d.ctx.Err() == nil {
			d.log.Debug("mac notice: edit", "thread", e.thread, "err", e.err)
		}
		if n.revision.Load() != e.revision {
			d.pushCurrentMacNotice(e.thread, n, live)
		} else if live && !n.closing {
			n.retry.failed(fmt.Sprint(e.revision), e.err, d.now())
		}
		return
	}
	d.pushCurrentMacNotice(e.thread, n, live)
}

// Retry only edits of live notices. Re-read the current prompt and button
// instead of replaying a snapshot captured before the rate limit.
func (d *daemon) retryMacNotices(now time.Time) {
	for id, n := range d.macNotes {
		if n.busy || n.closing || n.msg == 0 || n.retry.next.IsZero() || now.Before(n.retry.next) {
			continue
		}
		n.retry.next = time.Time{}
		if n.retry.key == fmt.Sprint(n.revision.Load()) && n.retry.failures < maxAutoEdits {
			d.pushCurrentMacNotice(id, n, true)
		}
	}
}

func (d *daemon) pushCurrentMacNotice(thread int64, n *macNote, live bool) {
	if !live && !n.closing {
		return
	}
	th, err := d.st.Thread(d.ctx, thread)
	if err != nil || th.Status == store.ThreadClosed {
		return
	}
	d.pushMacNotice(th, n)
}

// endMacNotice ends the hold of a topic (core). Its notice keeps its text:
// a state that is on its way still arrives, and then the "📄 Last answer"
// button goes, with the held answer. The next hold posts a new notice at the
// bottom of the topic, where the user sees it.
func (d *daemon) endMacNotice(th store.Thread) {
	n := d.storedMacNote(th)
	d.forgetMac(th.ID)
	switch {
	case n == nil:
	case n.want == "" && !n.busy:
		// Loaded from the store after a restart: its text is not known, so
		// only its button goes.
		d.removeButtons(n.chat, n.msg)
	default:
		n.closing = true
		n.revision.Add(1)
		d.pushMacNotice(th, n)
	}
}

// forgetMac drops the hold state of a topic: the notice and the held answer
// (core). A closed topic calls it too.
func (d *daemon) forgetMac(thread int64) {
	delete(d.macNotes, thread)
	for _, k := range []string{macNoticeKey(thread), macAnswerKey(thread)} {
		if err := d.st.Delete(d.ctx, k); err != nil {
			d.log.Warn("mac notice: forget", "key", k, "err", err)
		}
	}
}

// sweepMacNotices runs from the tick until it worked once (core). With
// MacNotice off, a hold from before the start is gone (the trackers drop it),
// so its notice loses its "📄 Last answer" button and the stored state goes.
// Else that button would post an old answer, and turning MacNotice on again
// would edit the old notice far up the topic.
func (d *daemon) sweepMacNotices() {
	if d.macSwept {
		return
	}
	if d.cfg.Display.MacNotice {
		d.macSwept = true
		return
	}
	notices, err := d.st.KeysWithPrefix(d.ctx, "mac_notice:")
	if err != nil {
		return // the next tick tries again
	}
	answers, err := d.st.KeysWithPrefix(d.ctx, "mac_answer:")
	if err != nil {
		return
	}
	d.macSwept = true
	for _, k := range notices {
		var chat, msg int64
		if v, ok, err := d.st.Get(d.ctx, k); err == nil && ok {
			if _, err := fmt.Sscanf(v, "%d:%d", &chat, &msg); err == nil {
				d.removeButtons(chat, msg)
			}
		}
	}
	for _, k := range append(notices, answers...) {
		if err := d.st.Delete(d.ctx, k); err != nil {
			d.log.Warn("mac notice: forget", "key", k, "err", err)
		}
	}
}

// heldAnswer is the newest answer of a held turn, as stored.
type heldAnswer struct {
	Key      string `json:"key"`
	Markdown string `json:"markdown"`
}

// holdAnswer keeps the newest answer of a held turn (core).
func (d *daemon) holdAnswer(thread int64, a turn.HeldAnswer) {
	b, err := json.Marshal(heldAnswer{Key: a.Key, Markdown: a.Markdown})
	if err == nil {
		err = d.st.Set(d.ctx, macAnswerKey(thread), string(b))
	}
	if err != nil {
		d.log.Warn("mac notice: keep the answer", "err", err)
	}
}

func (d *daemon) heldAnswer(thread int64) (heldAnswer, bool) {
	v, ok, err := d.st.Get(d.ctx, macAnswerKey(thread))
	if err != nil || !ok {
		return heldAnswer{}, false
	}
	var a heldAnswer
	if json.Unmarshal([]byte(v), &a) != nil || a.Key == "" {
		return heldAnswer{}, false
	}
	return a, true
}

func (d *daemon) hasHeldAnswer(thread int64) bool {
	_, ok := d.heldAnswer(thread)
	return ok
}

func macMarkup(button bool) *telegram.InlineKeyboardMarkup {
	if !button {
		return nil
	}
	return &telegram.InlineKeyboardMarkup{InlineKeyboard: [][]telegram.InlineKeyboardButton{
		{{Text: "📄 Last answer", CallbackData: macAnswerData}},
	}}
}

func macFollowKey(thread int64) string { return fmt.Sprintf("mac_follow:%d", thread) }

// followsMac reports whether /last moved the focus of this topic's session to
// Telegram: its turns are then shown, not held. The next prompt typed on the
// Mac takes the focus back (focusBackOnMac). The stored value names the
// conversation, so the focus ends when the agent starts another session. It is
// then forgotten, so a return to the old session does not bring it back (core).
func (d *daemon) followsMac(th store.Thread) bool {
	v, ok, err := d.st.Get(d.ctx, macFollowKey(th.ID))
	if err != nil || !ok || th.CurrentConversationID <= 0 {
		return false
	}
	if conv, _, _ := strings.Cut(v, ":"); conv == fmt.Sprint(th.CurrentConversationID) {
		return true
	}
	if err := d.forgetMacFollow(th.ID); err != nil {
		d.log.Warn("mac follow: forget", "err", err)
	}
	return false
}

// focusBackOnMac ends the focus of /last when a person typed this prompt on
// the Mac after it (core). It reports whether it did.
func (d *daemon) focusBackOnMac(th store.Thread, prompt agents.Event, echo bool, now time.Time) bool {
	if echo || prompt.Auto || !d.cfg.Display.MacNotice || d.typedInTerminal(th.ID, now) || !d.followsMac(th) {
		return false
	}
	v, _, err := d.st.Get(d.ctx, macFollowKey(th.ID))
	if err != nil {
		return false
	}
	_, since, _ := strings.Cut(v, ":")
	if at, err := strconv.ParseInt(since, 10, 64); err == nil && !prompt.At.IsZero() && prompt.At.UnixMilli() <= at {
		return false // typed before /last, and only read now
	}
	if err := d.forgetMacFollow(th.ID); err != nil {
		d.log.Warn("mac follow: forget", "err", err)
		return false
	}
	d.boardDirty()
	return true
}

func (d *daemon) forgetMacFollow(thread int64) error {
	return d.st.Delete(d.ctx, macFollowKey(thread))
}

// evLastAnswer is the session's last finished answer, read for /last or for
// the "📄 Last answer" button.
type evLastAnswer struct {
	thread int64
	conv   int64
	update int64  // /last: its update
	button string // the button: its callback id
	answer heldAnswer
	err    error
}

var errNoAnswerYet = errors.New("the session has no finished answer")

// readLastAnswer reads the last finished answer of a topic's session from the
// agent's own transcript, in a worker: the file can be long (core).
func (d *daemon) readLastAnswer(th store.Thread, ev evLastAnswer) {
	ev.thread, ev.conv = th.ID, th.CurrentConversationID
	held, hasHeld := d.heldAnswer(th.ID)
	d.spawn(func() {
		c, err := d.st.Conversation(d.ctx, ev.conv)
		if err == nil {
			var found []transcriptAnswer
			found, _, err = d.transcriptAnswers(d.ctx, c, 0, 1)
			switch {
			case err != nil:
			case len(found) == 0:
				err = errNoAnswerYet
			default:
				ev.answer = heldAnswer{Key: found[0].key, Markdown: found[0].text}
			}
		}
		if err != nil && !errors.Is(err, errNoAnswerYet) && hasHeld {
			ev.answer, err = held, nil // the copy kept for this hold
		}
		if ev.err = err; err != nil {
			d.log.Debug("last answer", "thread", ev.thread, "err", err)
		}
		d.emit(ev)
	})
}

func lastAnswerProblem(err error) string {
	if errors.Is(err, errNoAnswerYet) {
		return "This session has no finished answer yet."
	}
	return "Could not read this session's transcript, so there is no answer to post."
}

// lastCommand posts the last finished answer of the topic's session, also
// when the topic has it already, and moves the session's focus to Telegram
// until /last off or another session (core).
func (d *daemon) lastCommand(th store.Thread, updateID int64, args string) {
	reply := func(text string) { d.replyTopic(th, fmt.Sprintf("%d:last", updateID), text) }
	switch args {
	case "":
	case "off":
		if !d.followsMac(th) {
			reply("Nothing to stop: /last is not on for this session.")
			return
		}
		if err := d.forgetMacFollow(th.ID); err != nil {
			d.log.Warn("mac follow: forget", "err", err)
			reply("Could not save the setting. Try again.")
			return
		}
		d.applySettings(th)
		reply("Chats typed on the Mac no longer move here.")
		return
	default:
		reply("Usage: /last or /last off")
		return
	}
	if th.CurrentConversationID <= 0 {
		reply("This topic has no agent session yet.")
		return
	}
	d.readLastAnswer(th, evLastAnswer{update: updateID})
}

// onLastAnswer goes on with /last or the button once the answer is read (core).
func (d *daemon) onLastAnswer(ev evLastAnswer) {
	th, err := d.st.Thread(d.ctx, ev.thread)
	open := err == nil && th.Status != store.ThreadClosed
	if ev.button != "" {
		d.answerCallback(ev.button, d.lastAnswerTapped(th, open, ev), false)
		return
	}
	if !open {
		return
	}
	reply := func(text string) { d.replyTopic(th, fmt.Sprintf("%d:last", ev.update), text) }
	if th.CurrentConversationID != ev.conv {
		reply("The agent started another session. Send /last again.")
		return
	}
	text := ""
	if ev.err != nil {
		text = lastAnswerProblem(ev.err) + " "
	} else {
		if err := d.postLastAnswer(th, ev); err != nil {
			reply("Could not post the answer now. Send /last again.")
			return
		}
		if p, ok, err := d.st.PaneByConversation(d.ctx, ev.conv); err == nil && ok && p.State == "working" {
			text = "The agent is still working; this is its last finished answer. "
		}
	}
	follow := macFollowText
	if !d.cfg.Display.MacNotice {
		follow = macShownText
	}
	was := d.followsMac(th)
	if err := d.st.Set(d.ctx, macFollowKey(th.ID), fmt.Sprintf("%d:%d", th.CurrentConversationID, d.now().UnixMilli())); err != nil {
		d.log.Warn("mac follow: save", "err", err)
		follow = "Could not save the new focus, so chats typed on the Mac stay there. Send /last again."
	} else if !was {
		// The tracker drops its hold, so a held turn that still runs shows
		// its answer. The notice then has nothing more to say.
		d.applySettings(th)
		d.endMacNotice(th)
		d.boardDirty()
	}
	reply(text + follow)
}

// applySettings gives a topic's tracker its display settings now, and keeps
// the result for a restart (core).
func (d *daemon) applySettings(th store.Thread) {
	t := d.tracker(th)
	t.SetSettings(d.settings(th))
	d.saveSnapshot(th.ID, t)
}

// postLastAnswer puts the answer of a /last in the outbox (core). The first
// post has the answer's own key, so the turn tracker cannot post it once more
// when it comes to that line. A repeat has a key of its own command: each
// /last sends once.
func (d *daemon) postLastAnswer(th store.Thread, ev evLastAnswer) error {
	_, posted, err := d.answerRow(d.ctx, th.ID, ev.answer.Key)
	if err != nil {
		return err
	}
	key := ev.answer.Key
	if posted {
		key = fmt.Sprintf("%s%d:%s", lastKeyPrefix, ev.update, key)
	}
	_, err = d.queueAnswer(th, key, ev.answer.Markdown)
	return err
}

// queueAnswer puts an answer in the outbox. queued is false when the key was
// posted before. The error is about the answer itself: a picture or a file
// button that fails does not hold it back.
func (d *daemon) queueAnswer(th store.Thread, key, markdown string) (bool, error) {
	queued := false
	var failed error
	for _, it := range d.work(th, []turn.Action{turn.Post{Key: key, Kind: "answer", Markdown: markdown}}) {
		if _, created, err := d.st.Enqueue(d.ctx, it); err != nil {
			d.log.Warn("enqueue", "thread", th.ID, "kind", it.Kind, "err", err)
			if it.Key == key {
				failed = err
			}
		} else if created {
			queued = true
		}
	}
	if queued {
		d.snd.Wake()
	}
	return queued, failed
}

// macAnswerButton is "📄 Last answer": it posts the last finished answer from
// the same source as /last, but only when the topic does not have it, so a
// second tap posts nothing.
func (d *daemon) macAnswerButton(cb *telegram.CallbackQuery) {
	th, ok := d.threadOfMessage(cb.Message)
	switch {
	case !ok:
		d.answerCallback(cb.ID, "This topic is closed.", false)
	case !d.hasHeldAnswer(th.ID):
		d.answerCallback(cb.ID, "This button is no longer in use. Send /last.", false)
	default:
		d.readLastAnswer(th, evLastAnswer{button: cb.ID})
	}
}

// lastAnswerTapped posts the answer for the button and returns what the tap
// says (core).
func (d *daemon) lastAnswerTapped(th store.Thread, open bool, ev evLastAnswer) string {
	switch {
	case !open:
		return "This topic is closed."
	case th.CurrentConversationID != ev.conv:
		return "The agent started another session."
	case ev.err != nil:
		return lastAnswerProblem(ev.err)
	}
	_, posted, err := d.answerRow(d.ctx, th.ID, ev.answer.Key)
	if err == nil && !posted {
		_, err = d.queueAnswer(th, ev.answer.Key, ev.answer.Markdown)
	}
	switch {
	case err != nil:
		return "Could not post the answer now. Try again."
	case posted:
		return "That answer is posted already. /last sends it again."
	}
	return ""
}
