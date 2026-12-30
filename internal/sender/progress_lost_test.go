package sender_test

import (
	"strings"
	"testing"
	"time"

	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
)

const workingText = "⏳ Working…"

// lostEnv is newEnv with a client that notes the message numbers it sees, as
// the daemon's does.
func lostEnv(t *testing.T) *env {
	e := newEnv(t, sender.Options{})
	e.newSender()
	return e
}

// newSender is a start of rex-tg with the same store.
func (e *env) newSender() {
	client := e.srv.Client(telegram.WithClock(e.clk.Now))
	client.OnMessage(func(chatID, id int64) { _ = e.st.NoteMessage(ctx, chatID, id, e.clk.Now()) })
	e.s = sender.New(e.st, client, sender.Options{Now: e.clk.Now, Sleep: e.clk.Sleep, CheckDelay: time.Minute})
}

func (e *env) progress(th store.Thread, kind sender.ProgressKind, html string) {
	e.s.Progress(th.ID, sender.ProgressOp{Kind: kind, HTML: html})
}

func (e *env) searched(what string) {
	e.t.Helper()
	waitFor(e.t, what, func() bool {
		keys, err := e.st.KeysWithPrefix(ctx, "progress_send:")
		return err == nil && len(keys) == 0
	})
}

// texts are the messages that are still in the chat.
func (e *env) texts() string {
	var out []string
	for _, m := range e.srv.Messages(chat) {
		if !m.Deleted {
			out = append(out, m.Text)
		}
	}
	return strings.Join(out, "|")
}

func (e *env) waitTexts(want string) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for e.texts() != want {
		if time.Now().After(deadline) {
			e.t.Fatalf("messages %q, want %q", e.texts(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A move of the working message arrives, but its answer is lost. The message is
// found and deleted; the old one gets the summary. Messages of the user, and
// other messages of the bot with an unknown number, stay as they are.
func TestLostMoveOfTheWorkingMessageIsDeleted(t *testing.T) {
	e := lostEnv(t)
	th := e.topic(1)
	first := e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID
	_ = e.st.NoteMessage(ctx, chat, first, e.clk.Now())
	e.progress(th, sender.Show, workingText)
	stop := e.start()
	e.waitShown(th.ID)
	stop()

	e.newSender()
	e.srv.LoseAnswerNext("sendMessage", 1)
	e.progress(th, sender.Repost, workingText)
	stop = e.start()
	waitFor(t, "the move", func() bool { return len(e.srv.Calls("sendMessage")) == 2 })
	e.srv.PushMessage(chat, 1, 7, workingText) // the user's own words, not fetched yet
	other := e.srv.Client(telegram.WithClock(e.clk.Now))
	if _, err := other.SendMessage(ctx, telegram.SendMessageParams{ChatID: chat, MessageThreadID: 1, Text: "an answer"}); err != nil {
		t.Fatal(err)
	}
	e.progress(th, sender.Finish, "✅ Done")
	e.searched("the search to end")
	e.waitTexts("hello|✅ Done|" + workingText + "|an answer")
	stop()
	for _, m := range e.srv.Messages(chat) {
		if m.Deleted && m.Text != workingText && m.Text != "an answer" {
			t.Errorf("deleted %+v", m)
		}
		if m.Text == workingText && !m.Deleted && m.FromBot {
			t.Errorf("a lost message is still there: %+v", m)
		}
	}
}

// The answer to the first send of a turn is lost: the message is deleted, and
// the turn goes on without one.
func TestLostWorkingMessageIsDeleted(t *testing.T) {
	e := lostEnv(t)
	th := e.topic(1)
	_ = e.st.NoteMessage(ctx, chat, e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID, e.clk.Now())
	e.srv.LoseAnswerNext("sendMessage", 1)
	e.progress(th, sender.Show, workingText)
	stop := e.start()
	e.searched("the search to end")
	e.waitTexts("hello")
	stop()
}

// A number that cannot be forwarded, such as a service message, stands before
// the lost message, and no newer number is known.
func TestLostMessageBehindAnUnknownNumber(t *testing.T) {
	e := lostEnv(t)
	th := e.topic(1)
	_ = e.st.NoteMessage(ctx, chat, e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID, e.clk.Now())
	other := e.srv.Client(telegram.WithClock(e.clk.Now))
	gone, err := other.SendMessage(ctx, telegram.SendMessageParams{ChatID: chat, MessageThreadID: 1, Text: "gone"})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.DeleteMessage(ctx, chat, gone.MessageID); err != nil {
		t.Fatal(err)
	}
	e.srv.LoseAnswerNext("sendMessage", 1)
	e.progress(th, sender.Show, workingText)
	stop := e.start()
	e.searched("the search to end")
	e.waitTexts("hello")
	stop()
}

// A forward without an answer is tried again, and its copy goes too.
func TestLostForwardIsTriedAgain(t *testing.T) {
	e := lostEnv(t)
	th := e.topic(1)
	_ = e.st.NoteMessage(ctx, chat, e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID, e.clk.Now())
	e.srv.LoseAnswerNext("sendMessage", 1)
	e.srv.LoseAnswerNext("forwardMessage", 1)
	e.progress(th, sender.Show, workingText)
	stop := e.start()
	e.searched("the search to end")
	e.waitTexts("hello")
	stop()
}

// rex-tg unpair deletes the note while a search runs: the search ends, and does
// not write the note again.
func TestUnpairEndsTheSearch(t *testing.T) {
	e := lostEnv(t)
	th := e.topic(1)
	_ = e.st.NoteMessage(ctx, chat, e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID, e.clk.Now())
	e.srv.LoseAnswerNext("sendMessage", 1)
	e.srv.DelayAnswer("forwardMessage", 300*time.Millisecond)
	e.progress(th, sender.Show, workingText)
	stop := e.start()
	waitFor(t, "the forward", func() bool { return len(e.srv.Calls("forwardMessage")) == 1 })
	keys, err := e.st.KeysWithPrefix(ctx, sender.LostProgressPrefix)
	if err != nil || len(keys) != 1 {
		t.Fatalf("notes %v, err %v", keys, err)
	}
	if err := e.st.Delete(ctx, keys[0]); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the copy to go", func() bool { return len(e.srv.Calls("deleteMessage")) >= 1 })
	time.Sleep(100 * time.Millisecond)
	stop()
	if keys, _ := e.st.KeysWithPrefix(ctx, sender.LostProgressPrefix); len(keys) != 0 {
		t.Errorf("notes after unpair: %v", keys)
	}
	if n := len(e.srv.Calls("forwardMessage")); n != 1 {
		t.Errorf("%d forwards, want no more after unpair", n)
	}
}

// Two topics lose an answer at once, and one of the sends never arrived. A
// message can not be told from the other topic's, so none is used again.
func TestLostMessagesOfTwoTopics(t *testing.T) {
	e := lostEnv(t)
	a, b := e.topic(1), e.topic(2)
	_ = e.st.NoteMessage(ctx, chat, e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID, e.clk.Now())
	e.srv.FailNext("sendMessage", 1, 502, "Bad Gateway", 0) // a's never arrives
	e.progress(a, sender.Show, workingText)
	stop := e.start()
	waitFor(t, "a's send", func() bool { return len(e.srv.Calls("sendMessage")) == 1 })
	e.srv.LoseAnswerNext("sendMessage", 1)
	e.progress(b, sender.Show, workingText)
	waitFor(t, "b's send", func() bool { return len(e.srv.Calls("sendMessage")) == 2 })
	e.searched("both searches to end")
	e.waitTexts("hello")
	e.progress(a, sender.Finish, "✅ Done")
	stop()
	for _, th := range []store.Thread{a, b} {
		if row, has, err := e.st.Progress(ctx, th.ID); err != nil || has && row.TGMessageID != 0 {
			t.Errorf("topic %d has message %d of another send, err %v", th.ID, row.TGMessageID, err)
		}
	}
	if n := len(e.srv.Calls("editMessageText")); n != 0 {
		t.Errorf("%d edits of a message that is not a's", n)
	}
}

// A stop in the middle of a search loses nothing: neither the message nor the
// copy that the search made.
func TestStoppedSearchGoesOnAfterTheStart(t *testing.T) {
	for _, method := range []string{"forwardMessage", "deleteMessage"} {
		t.Run(method, func(t *testing.T) {
			e := lostEnv(t)
			th := e.topic(1)
			_ = e.st.NoteMessage(ctx, chat, e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID, e.clk.Now())
			e.srv.LoseAnswerNext("sendMessage", 1)
			e.srv.DelayAnswer(method, 5*time.Second)
			e.progress(th, sender.Show, workingText)
			stop := e.start()
			waitFor(t, "the "+method, func() bool { return len(e.srv.Calls(method)) == 1 })
			stop()
			e.srv.DelayAnswer(method, 0)
			e.newSender()
			if err := e.s.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			stop = e.start()
			e.searched("the search after the start")
			e.waitTexts("hello")
			stop()
		})
	}
}

// rex-tg dies while Telegram takes the message. The next start finds it.
func TestWorkingMessageOfACrashIsDeleted(t *testing.T) {
	e := lostEnv(t)
	th := e.topic(1)
	_ = e.st.NoteMessage(ctx, chat, e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID, e.clk.Now())
	e.srv.DelayAnswer("sendMessage", 5*time.Second)
	e.progress(th, sender.Show, workingText)
	stop := e.start()
	waitFor(t, "the send", func() bool { return len(e.srv.Messages(chat)) == 2 })
	stop()
	e.srv.DelayAnswer("sendMessage", 0)
	if err := e.st.DeleteProgress(ctx, th.ID); err != nil { // the turn ended meanwhile
		t.Fatal(err)
	}
	e.newSender()
	if err := e.s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	stop = e.start()
	e.searched("the search after the start")
	e.waitTexts("hello")
	stop()
}

// A send with an answer leaves no note, and nothing is searched.
func TestAnsweredWorkingMessageIsNotSearched(t *testing.T) {
	e := lostEnv(t)
	th := e.topic(1)
	_ = e.st.NoteMessage(ctx, chat, e.srv.PushMessage(chat, 1, 7, "hello").Message.MessageID, e.clk.Now())
	e.progress(th, sender.Show, workingText)
	stop := e.start()
	e.waitShown(th.ID)
	e.searched("the note to go")
	stop()
	if n := len(e.srv.Calls("forwardMessage")); n != 0 {
		t.Errorf("%d forwards", n)
	}
}
