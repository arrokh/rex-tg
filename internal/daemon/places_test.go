package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

// The lists follow Rex: session, tab, then pane, whatever the order of the
// registry.
func TestArrangeFollowsRex(t *testing.T) {
	block := func(id, window string) rex.Block { return rex.Block{ID: id, Label: "shell", WindowID: window} }
	rx := &paneNamesRex{
		sessions: []rex.Session{{ID: "s:work", Label: "work"}, {ID: "s:side", Label: "side"}},
		blocks: map[string][]rex.Block{
			"s:work": {block("b1", "w1"), block("b2", "w1"), block("b3", "w2")},
			"s:side": {block("b4", "w3")},
		},
		windows: map[string][]rex.Window{
			"s:work": {{ID: "w2", Label: "Window 0123456789abcdef", Blocks: []string{"b3"}}, {ID: "w1", Label: "shop-api", Blocks: []string{"b2", "b1"}}},
			"s:side": {{ID: "w3", Label: "blog", Blocks: []string{"b4"}}},
		},
		titles: map[string]string{rexPaneKey("s:work", "b1"): "✳ Review the tests"},
		calls:  map[string]int{},
	}
	d := &daemon{rx: rx, now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	view := func(id int64, session, block, title, state string) registry.AgentView {
		return registry.AgentView{
			Pane:    store.Pane{ID: id, Session: session, Block: block, State: state, ConversationID: id, ProcessName: "cux"},
			Runtime: agents.Claude, Conversation: &store.Conversation{ID: id, Title: title},
		}
	}
	views := d.arrangeNow(context.Background(), []registry.AgentView{
		view(4, "s:side", "b4", "Draft the article", "blocked"),
		view(1, "s:work", "b1", "", "working"),
		view(9, "s:gone", "b9", "Lost", "idle"),
		view(2, "s:work", "b2", "Fix checkout", "done"),
		view(3, "s:work", "b3", "Compare models", "idle"),
	})
	var got []string
	for _, v := range views {
		got = append(got, fmt.Sprintf("%d %s", v.Pane.ID, rexPlaceText(v.Place)))
	}
	want := "3 work › Tab 1 · unnamed tab|2 work › Tab 2 · shop-api|1 work › Tab 2 · shop-api|4 side › Tab 1 · blog|9 unnamed session › unnamed tab"
	if s := strings.Join(got, "|"); s != want {
		t.Fatalf("order:\n got %s\nwant %s", s, want)
	}

	views[1].Thread = &store.Thread{ID: 5, Status: store.ThreadLive, Name: "shop"}
	text, markup := d.renderAgents(views, nil, time.Now())
	wantText := `<b>Active agents (5)</b>

<b>Needs you</b>
1. 🟡 <b>Draft the article</b>
   side › Tab 1 · blog
   cux · waiting for you

<b>work</b>
2. ⚪ <b>Compare models</b>
   Tab 1 · unnamed tab
   cux · idle
3. 🔵 <b>Fix checkout</b>
   Tab 2 · shop-api
   cux · done
4. 🟢 <b>Review the tests</b>
   Tab 2 · shop-api
   cux · working

<b>unnamed session</b>
5. ⚪ <b>Lost</b>
   unnamed tab
   cux · idle
`
	if !strings.HasPrefix(text, wantText) {
		t.Errorf("/agents:\n%s", text)
	}
	var buttons []string
	for _, row := range markup.InlineKeyboard {
		for _, b := range row {
			buttons = append(buttons, b.Text+"="+b.CallbackData)
		}
		buttons = append(buttons, "/")
	}
	if s := strings.Join(buttons, " "); s != "＋ 1=o:4 ＋ 2=o:3 ↗ 3=o:2 ＋ 4=o:1 / ＋ 5=o:9 / ↻ Refresh=ag:r /" {
		t.Errorf("buttons: %s", s)
	}

	text, markup = renderAttachable(attachableViews(views), 0)
	if strings.Contains(text, "Fix checkout") || !strings.Contains(text, "3. 🟢 <b>Review the tests</b>") {
		t.Errorf("/attach:\n%s", text)
	}
	if row := markup.InlineKeyboard[0]; len(row) != 4 || row[0].CallbackData != "at:4:4" || row[1].CallbackData != "pk:attach:4:4:0" || row[2].Text != "＋ 2" {
		t.Errorf("/attach buttons: %+v", row)
	}
}
