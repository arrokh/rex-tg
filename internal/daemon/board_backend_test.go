package daemon_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestControlBoardAnnotateLaunchStaysOnExactConversation(t *testing.T) {
	addr := freeAddr(t)
	e := newEnv(t)
	e.cfg.MiniApp.URL = "https://mac.example.ts.net:8443"
	e.cfg.MiniApp.Listen = addr
	e.seedOwner()

	first := e.newPi("pi-board-first")
	first.User("first prompt")
	first.Final("first session history")
	e.start()
	e.hookPi(first, "startup")
	telegramThread := e.openTopic()
	e.waitText(telegramThread, "first session history")

	key, ok, err := e.peek().Get(context.Background(), "kb_key")
	if err != nil || !ok {
		t.Fatalf("keyboard key: %q %v", key, err)
	}
	code, panel := miniKeyCall(t, addr, http.MethodGet, "/api/launch?go=panel", key, "")
	if code != http.StatusOK || panel["page"] == nil {
		t.Fatalf("launch Panel: %d %v", code, panel)
	}
	panelID := fmt.Sprint(panel["page"])
	controlPath := "/api/control?id=" + panelID
	controlState := func() map[string]any {
		t.Helper()
		code, state := miniKeyCall(t, addr, http.MethodGet, controlPath, key, "")
		if code != http.StatusOK {
			t.Fatalf("Control state: %d %v", code, state)
		}
		return state
	}
	agent := func(state map[string]any) map[string]any {
		t.Helper()
		agents, ok := state["agents"].([]any)
		if !ok || len(agents) != 1 {
			t.Fatalf("Control agents: %v", state["agents"])
		}
		return agents[0].(map[string]any)
	}

	card := agent(controlState())
	if card["rexState"] != "idle" {
		t.Fatalf("raw Rex idle state: %v", card["rexState"])
	}
	topic, ok := card["topic"].(map[string]any)
	if !ok || topic["conv"] == nil || topic["thread"] == nil {
		t.Fatalf("linked Control topic binding: %v", card["topic"])
	}
	threadID, oldConv := int64(topic["thread"].(float64)), int64(topic["conv"].(float64))
	if threadID <= 0 || oldConv <= 0 {
		t.Fatalf("non-positive binding: thread=%d conv=%d", threadID, oldConv)
	}
	oldFolder := card["folder"]

	launchPath := func(conv int64) string {
		return fmt.Sprintf("/api/launch?go=annotate&t=%d&conv=%d", threadID, conv)
	}
	code, oldLaunch := miniKeyCall(t, addr, http.MethodGet, launchPath(oldConv), key, "")
	if code != http.StatusOK || oldLaunch["page"] == nil {
		t.Fatalf("launch first exact pair: %d %v", code, oldLaunch)
	}
	oldPage := fmt.Sprint(oldLaunch["page"])
	code, oldHistory := miniKeyCall(t, addr, http.MethodGet, "/api/annotate?id="+oldPage, key, "")
	if code != http.StatusOK || !annotateItemsContain(oldHistory, "first session history") || annotateItemsContain(oldHistory, "second session history") {
		t.Fatalf("first session Annotate history: %d %v", code, oldHistory)
	}

	// Rex distinguishes idle from done even though the Panel's existing label
	// deliberately renders both as "idle".
	e.setStatus("done", "")
	e.waitPaneState("done")
	card = agent(controlState())
	if card["rexState"] != "done" || card["state"] != "idle" {
		t.Fatalf("raw/display state split: rexState=%v state=%v", card["rexState"], card["state"])
	}
	doneAt, ok := card["doneAt"].(string)
	if !ok || doneAt == "" || card["doneSeen"] == true {
		t.Fatalf("unopened Done state identity: doneAt=%v doneSeen=%v", card["doneAt"], card["doneSeen"])
	}
	markBody := fmt.Sprintf(`{"op":"board_seen","act":"%s","thread":%d,"conv":%d,"done_at":%q}`, strings.Repeat("a", 32), threadID, oldConv, doneAt)
	code, marked := miniKeyCall(t, addr, http.MethodPost, "/api/control/do?id="+panelID, key, markBody)
	if code != http.StatusOK || marked["ok"] != true {
		t.Fatalf("mark exact Done session as opened: %d %v", code, marked)
	}
	card = agent(controlState()) // a separate read sees the durable marker
	if card["doneSeen"] != true || card["doneAt"] != doneAt {
		t.Fatalf("Done marker did not persist for the exact pair: %v", card)
	}
	seenKey := fmt.Sprintf("board_seen:%d:%d", threadID, oldConv)
	if stored, exists, err := e.peek().Get(context.Background(), seenKey); err != nil || !exists || stored != doneAt {
		t.Fatalf("durable Done marker: %q exists=%v err=%v", stored, exists, err)
	}
	e.setStatus("working", "")
	e.waitPaneState("working")
	staleBody := fmt.Sprintf(`{"op":"board_seen","act":"%s","thread":%d,"conv":%d,"done_at":%q}`, strings.Repeat("b", 32), threadID, oldConv, doneAt)
	code, staleMark := miniKeyCall(t, addr, http.MethodPost, "/api/control/do?id="+panelID, key, staleBody)
	if code != http.StatusOK || staleMark["ok"] != false {
		t.Fatalf("stale Done marker after the agent resumed: %d %v", code, staleMark)
	}

	second := e.newPi("pi-board-second")
	second.User("second prompt")
	second.Final("second session history")
	e.hookPi(second, "clear")
	e.waitFor("session takeover", func() bool {
		th, err := e.peek().Thread(context.Background(), threadID)
		return err == nil && th.CurrentConversationID != oldConv
	})
	e.waitText(telegramThread, "second session history")

	card = agent(controlState())
	newTopic, ok := card["topic"].(map[string]any)
	if !ok {
		t.Fatalf("topic after takeover: %v", card["topic"])
	}
	newConv := int64(newTopic["conv"].(float64))
	if newConv <= 0 || newConv == oldConv || card["folder"] != oldFolder {
		t.Fatalf("second same-folder binding: old=%d new=%d folders=%v/%v", oldConv, newConv, oldFolder, card["folder"])
	}
	newSeenKey := fmt.Sprintf("board_seen:%d:%d", threadID, newConv)
	if _, exists, err := e.peek().Get(context.Background(), newSeenKey); err != nil || exists {
		t.Fatalf("old Done marker leaked to the replacement conversation: exists=%v err=%v", exists, err)
	}

	// A stale card must fail before it can create/retrieve an Annotate page or
	// fall back to a picker/current session.
	newPageKey := fmt.Sprintf("page_for:%d:annotate:conv:%d", threadID, newConv)
	if _, exists, err := e.peek().Get(context.Background(), newPageKey); err != nil || exists {
		t.Fatalf("new conversation already has an Annotate page: exists=%v err=%v", exists, err)
	}
	oldPageKey := fmt.Sprintf("page_for:%d:annotate:conv:%d", threadID, oldConv)
	oldPageBefore, exists, err := e.peek().Get(context.Background(), oldPageKey)
	if err != nil || !exists || oldPageBefore != oldPage {
		t.Fatalf("first page index before stale request: %q %v %v", oldPageBefore, exists, err)
	}
	oldPageDataBefore, pageExists, err := e.peek().Get(context.Background(), "page:"+oldPage)
	if err != nil || !pageExists {
		t.Fatalf("first page data before stale request: %q %v %v", oldPageDataBefore, pageExists, err)
	}
	oldPageAtBefore, pageAtExists, err := e.peek().Get(context.Background(), "page_at:"+oldPage)
	if err != nil || !pageAtExists {
		t.Fatalf("first page timestamp before stale request: %q %v %v", oldPageAtBefore, pageAtExists, err)
	}
	threadCountBefore, err := e.peek().Threads(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	createCallsBefore := len(e.tg.Calls("createForumTopic"))
	code, stale := miniKeyCall(t, addr, http.MethodGet, launchPath(oldConv), key, "")
	if code != http.StatusConflict || stale["error"] != "This session changed. Refresh the Board." || stale["page"] != nil || stale["pick"] != nil {
		t.Fatalf("stale card response: %d %v", code, stale)
	}
	if _, exists, err := e.peek().Get(context.Background(), newPageKey); err != nil || exists {
		t.Fatalf("stale launch created a replacement page: exists=%v err=%v", exists, err)
	}
	if got, exists, err := e.peek().Get(context.Background(), oldPageKey); err != nil || !exists || got != oldPageBefore {
		t.Fatalf("stale launch changed old page index: %q %v %v", got, exists, err)
	}
	if got, exists, err := e.peek().Get(context.Background(), "page:"+oldPage); err != nil || !exists || got != oldPageDataBefore {
		t.Fatalf("stale launch changed old page data: %q %v %v", got, exists, err)
	}
	if got, exists, err := e.peek().Get(context.Background(), "page_at:"+oldPage); err != nil || !exists || got != oldPageAtBefore {
		t.Fatalf("stale launch refreshed old page: %q %v %v", got, exists, err)
	}
	threadCountAfter, err := e.peek().Threads(context.Background())
	if err != nil || len(threadCountAfter) != len(threadCountBefore) || len(e.tg.Calls("createForumTopic")) != createCallsBefore {
		t.Fatalf("stale launch changed topics: store %d->%d, Telegram create calls %d->%d, err=%v", len(threadCountBefore), len(threadCountAfter), createCallsBefore, len(e.tg.Calls("createForumTopic")), err)
	}

	// The current pair opens only the second session's history. The first
	// page remains pinned to its original conversation after takeover.
	code, newLaunch := miniKeyCall(t, addr, http.MethodGet, launchPath(newConv), key, "")
	if code != http.StatusOK || newLaunch["page"] == nil {
		t.Fatalf("launch current exact pair: %d %v", code, newLaunch)
	}
	newPage := fmt.Sprint(newLaunch["page"])
	code, newHistory := miniKeyCall(t, addr, http.MethodGet, "/api/annotate?id="+newPage, key, "")
	if code != http.StatusOK || !annotateItemsContain(newHistory, "second session history") || annotateItemsContain(newHistory, "first session history") {
		t.Fatalf("second session Annotate history: %d %v", code, newHistory)
	}
	code, oldHistory = miniKeyCall(t, addr, http.MethodGet, "/api/annotate?id="+oldPage, key, "")
	if code != http.StatusOK || !annotateItemsContain(oldHistory, "first session history") || annotateItemsContain(oldHistory, "second session history") {
		t.Fatalf("pinned first session Annotate history: %d %v", code, oldHistory)
	}

	// Omitting conv keeps the original launch behavior and opens the current
	// conversation selected by the topic.
	code, legacy := miniKeyCall(t, addr, http.MethodGet, fmt.Sprintf("/api/launch?go=annotate&t=%d", threadID), key, "")
	if code != http.StatusOK || legacy["page"] != newLaunch["page"] {
		t.Fatalf("no-conv Annotate launch: %d %v", code, legacy)
	}
}

func annotateItemsContain(body map[string]any, text string) bool {
	items, ok := body["items"].([]any)
	if !ok {
		return false
	}
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if ok && strings.Contains(fmt.Sprint(item["html"]), text) {
			return true
		}
	}
	return false
}
