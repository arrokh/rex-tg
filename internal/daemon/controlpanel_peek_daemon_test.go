package daemon_test

import (
	"fmt"
	"net"
	"net/http"
	"testing"

	"rex-tg/internal/miniapp"
)

func TestControlPeekRequiresExactSessionBindingAndDoesNotCreateTopics(t *testing.T) {
	addr := freeAddr(t)
	e := newEnvSerial(t)
	e.cfg.MiniApp.URL = "https://mac.example.ts.net:8443"
	e.cfg.MiniApp.Listen = addr
	e.seedOwner()
	p := e.newPi("pi-panel-peek")
	p.User("peek this prompt")
	p.Final("peek this answer")
	e.fake.On([]string{"block", "ls"}, fmt.Sprintf(`{"blocks":[{"block_id":%q,"label":"backend-auth","window_id":"W1"}]}`, rexBlock), 0)
	e.setTab("backend-auth")
	e.start()
	e.hookPi(p, "startup")
	e.waitFor("the Mini App server", func() bool {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})
	e.say(0, "/rt")
	var u string
	e.waitFor("the control button", func() bool { u = webAppURL(e, 0, "🎛 Open control panel"); return u != "" })
	id := pageID(u)
	base := "/api/control?id=" + id
	var state miniapp.ControlState
	if code := miniControl(t, e, addr, base, nil, &state); code != http.StatusOK || len(state.Agents) != 1 {
		t.Fatalf("state: %d %+v", code, state)
	}
	agent := state.Agents[0]
	if agent.Conv <= 0 || (agent.Label == "" && agent.Block == "") {
		t.Fatalf("pane identity or conversation ID missing: %+v", agent)
	}
	beforeTopics := len(e.tg.Topics(chatID))
	var preview miniapp.PeekResult
	panePath := fmt.Sprintf("/api/control/peek?id=%s&pane=%d&conv=%d", id, agent.Pane, agent.Conv)
	if code := miniControl(t, e, addr, panePath, nil, &preview); code != http.StatusOK ||
		len(preview.Messages) != 2 || preview.Messages[0].Text != "peek this prompt" || preview.Messages[1].Text != "peek this answer" {
		t.Fatalf("pane preview: %d %+v", code, preview)
	}
	var rejected miniapp.PeekResult
	stalePath := fmt.Sprintf("/api/control/peek?id=%s&pane=%d&conv=%d", id, agent.Pane, agent.Conv+99)
	if code := miniControl(t, e, addr, stalePath, nil, &rejected); code != http.StatusNotFound {
		t.Fatalf("stale pane/session preview: %d %+v", code, rejected)
	}
	if len(e.tg.Topics(chatID)) != beforeTopics {
		t.Fatal("peeking created a Telegram topic")
	}

	var opened miniapp.ControlResult
	action := miniapp.ControlAction{Op: miniapp.OpOpen, Act: "1234567890abcdef", Pane: agent.Pane}
	if code := miniControl(t, e, addr, "/api/control/do?id="+id, &action, &opened); code != http.StatusOK || !opened.OK {
		t.Fatalf("open existing session: %d %+v", code, opened)
	}
	state = miniapp.ControlState{}
	if code := miniControl(t, e, addr, base, nil, &state); code != http.StatusOK || state.Agents[0].Topic == nil {
		t.Fatalf("linked state: %d %+v", code, state)
	}
	topic := state.Agents[0].Topic
	topicPath := fmt.Sprintf("/api/control/peek?id=%s&thread=%d&conv=%d", id, topic.Thread, topic.Conv)
	preview = miniapp.PeekResult{}
	if code := miniControl(t, e, addr, topicPath, nil, &preview); code != http.StatusOK || len(preview.Messages) != 2 {
		t.Fatalf("topic preview: %d %+v", code, preview)
	}
	staleTopic := fmt.Sprintf("/api/control/peek?id=%s&thread=%d&conv=%d", id, topic.Thread, topic.Conv+99)
	if code := miniControl(t, e, addr, staleTopic, nil, &rejected); code != http.StatusNotFound {
		t.Fatalf("stale topic/session preview: %d %+v", code, rejected)
	}
	if len(e.tg.Topics(chatID)) != beforeTopics+1 {
		t.Fatal("preview changed the number of Telegram topics")
	}
}
