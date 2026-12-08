package daemon_test

import (
	"testing"

	"rex-tg/internal/store"
)

func TestDestroyDeletesOnlyTelegramTopic(t *testing.T) {
	e, _, topic := piTopic(t, "destroy-topic")
	e.say(topic, "/destroy")
	e.waitText(topic, "type /destroy confirm")
	if calls := e.tg.Calls("deleteForumTopic"); len(calls) != 0 {
		t.Fatalf("deleted without confirmation: %d calls", len(calls))
	}

	// Telegram deletes the topic, but the response is lost. The daemon must
	// verify deletion without repeating the destructive request.
	e.tg.LoseAnswerNext("deleteForumTopic", 1)
	e.say(topic, "/destroy confirm")
	e.waitFor("destroy detached the topic", func() bool {
		th, ok, err := e.peek().ThreadByTopic(t.Context(), chatID, topic)
		return err == nil && ok && th.Status == store.ThreadClosed
	})
	if calls := e.tg.Calls("deleteForumTopic"); len(calls) != 1 {
		t.Fatalf("expected one deletion, got %d", len(calls))
	}
	topics := e.tg.Topics(chatID)
	if len(topics) != 1 || topics[0].ThreadID != topic || !topics[0].Deleted || len(e.keys()) != 0 || len(e.pastes()) != 0 ||
		e.countRex("block", "close") != 0 || e.countRex("window", "new") != 0 {
		t.Fatal("destroy did not delete only the Telegram topic")
	}
}
