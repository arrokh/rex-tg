package daemon_test

import (
	"context"
	"strings"
	"testing"
)

func TestAttachButtonRejectsReusedPane(t *testing.T) {
	e := newEnv(t)
	existing, err := e.tg.Client().CreateForumTopic(context.Background(), chatID, "existing")
	if err != nil {
		t.Fatal(err)
	}
	thread := existing.MessageThreadID
	e.seedOwner()
	first := e.newPi("pi-first-session")
	first.User("first prompt")
	e.start()
	e.hookPi(first, "startup")
	var firstConv int64
	e.waitFor("first session to resolve", func() bool {
		pane, ok, err := e.peek().PaneByBlock(context.Background(), "local", rexBlock)
		if ok && err == nil {
			firstConv = pane.ConversationID
		}
		return ok && firstConv != 0
	})
	e.say(thread, "/attach")
	list := e.waitText(thread, "Attach an agent")
	oldAttach := buttonData(list, "Attach proj")
	if !strings.HasPrefix(oldAttach, "at:") {
		t.Fatalf("attach button = %q", oldAttach)
	}
	beforeAnswers := len(e.callbackTexts())
	legacyPane := strings.Split(oldAttach, ":")[1]
	e.pressButton(list, "at:"+legacyPane)
	e.waitFor("legacy attach button to be rejected", func() bool {
		answers := e.callbackTexts()
		return len(answers) > beforeAnswers && strings.Contains(answers[len(answers)-1], "outdated")
	})
	if _, linked, err := e.peek().ThreadByTopic(context.Background(), chatID, thread); err != nil || linked {
		t.Fatalf("legacy attach button linked a session: linked=%v err=%v", linked, err)
	}

	second := e.newPi("pi-replacement-session")
	second.User("replacement prompt")
	e.hookPi(second, "startup")
	e.waitFor("pane to be reused", func() bool {
		pane, ok, _ := e.peek().PaneByBlock(context.Background(), "local", rexBlock)
		return ok && pane.ConversationID != 0 && pane.ConversationID != firstConv
	})
	e.pressButton(list, oldAttach)
	e.waitText(thread, "session changed")
	if _, linked, err := e.peek().ThreadByTopic(context.Background(), chatID, thread); err != nil || linked {
		t.Fatalf("stale attach selected a replacement session: linked=%v err=%v", linked, err)
	}
}
