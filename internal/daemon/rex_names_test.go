package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

type paneNamesRex struct {
	rexClient
	mu        sync.Mutex
	sessions  []rex.Session
	blocks    map[string][]rex.Block
	windows   map[string][]rex.Window
	titles    map[string]string
	calls     map[string]int
	active    int
	maxActive int
	delay     time.Duration
}

func (r *paneNamesRex) Sessions(context.Context) ([]rex.Session, error) {
	return append([]rex.Session(nil), r.sessions...), nil
}

func (r *paneNamesRex) Blocks(_ context.Context, session string) ([]rex.Block, error) {
	return append([]rex.Block(nil), r.blocks[session]...), nil
}

func (r *paneNamesRex) Windows(_ context.Context, session string) ([]rex.Window, error) {
	return append([]rex.Window(nil), r.windows[session]...), nil
}

func (r *paneNamesRex) Title(_ context.Context, session, block string) (string, error) {
	r.mu.Lock()
	key := rexPaneKey(session, block)
	r.calls[key]++
	r.active++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	title, delay := r.titles[key], r.delay
	r.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	r.mu.Lock()
	r.active--
	r.mu.Unlock()
	return title, nil
}

func TestRexPaneNamesPreferTabThenTerminalTitleThenPaneLabel(t *testing.T) {
	const session = "session:a"
	const explicitBlock = "block:11111111111111111111111111111111"
	const terminalBlock = "block:22222222222222222222222222222222"
	const paneBlock = "block:33333333333333333333333333333333"
	rx := &paneNamesRex{
		sessions: []rex.Session{{ID: session, Label: "Work"}},
		blocks: map[string][]rex.Block{session: {
			{ID: explicitBlock, Label: "shell", WindowID: "window:1"},
			{ID: terminalBlock, Label: "shell", WindowID: "window:2"},
			{ID: paneBlock, Label: "backend-auth", WindowID: "window:3"},
		}},
		windows: map[string][]rex.Window{session: {
			{ID: "window:1", Label: "Rex tab label"},
			{ID: "window:2", Label: "Window 0123456789abcdef"},
			{ID: "window:3", Label: "shell"},
		}},
		titles: map[string]string{
			rexPaneKey(session, terminalBlock): "\x1b[31mFix the login flow\x1b[0m ⑂ Claude Code: prompt details",
			rexPaneKey(session, paneBlock):     "",
		},
		calls: map[string]int{},
	}
	d := &daemon{rx: rx, now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	views := []registry.AgentView{
		{Pane: store.Pane{ID: 1, Session: session, Block: explicitBlock, Label: "shell"}, Runtime: agents.Pi},
		{Pane: store.Pane{ID: 2, Session: session, Block: terminalBlock, Label: "shell"}, Runtime: agents.Claude,
			Conversation: &store.Conversation{CWD: "/work/app", Title: "Main task"}},
		{Pane: store.Pane{ID: 3, Session: session, Block: paneBlock, Label: "shell"}, Runtime: agents.Codex},
	}

	d.labelRexPaneViews(context.Background(), views)
	if got, want := views[0].Subtitle, "Rex tab label"; got != want {
		t.Errorf("explicit tab label = %q, want %q", got, want)
	}
	if got, want := views[1].Subtitle, "Fix the login flow"; got != want {
		t.Errorf("terminal title = %q, want %q", got, want)
	}
	if got, want := views[2].Subtitle, "backend-auth"; got != want {
		t.Errorf("pane label fallback = %q, want %q", got, want)
	}
	if rx.calls[rexPaneKey(session, explicitBlock)] != 0 || rx.calls[rexPaneKey(session, terminalBlock)] != 1 || rx.calls[rexPaneKey(session, paneBlock)] != 1 {
		t.Errorf("title calls = %+v", rx.calls)
	}

	// Repeated Mini App and /agents reads reuse the exact pane-title results.
	d.labelRexPaneViews(context.Background(), views)
	if rx.calls[rexPaneKey(session, terminalBlock)] != 1 || rx.calls[rexPaneKey(session, paneBlock)] != 1 {
		t.Errorf("cached title calls = %+v", rx.calls)
	}
	text, _ := d.renderAgents(views, nil, time.Now())
	if !strings.Contains(text, "<b>Main task</b>") || !strings.Contains(text, "Rex: Fix the login flow · pane #2") {
		t.Errorf("/agents did not preserve the primary name and pane number: %s", text)
	}
	if strings.Contains(text, terminalBlock) || strings.Contains(text, "⑂") {
		t.Errorf("/agents exposed an ID or Claude suffix: %s", text)
	}
}

func TestRexPaneTitleLookupsAreBoundedAndCached(t *testing.T) {
	const session = "session:a"
	rx := &paneNamesRex{
		sessions: []rex.Session{{ID: session}},
		blocks:   map[string][]rex.Block{},
		windows:  map[string][]rex.Window{},
		titles:   map[string]string{},
		calls:    map[string]int{},
		delay:    10 * time.Millisecond,
	}
	var views []registry.AgentView
	for i := range 9 {
		block := "block:" + strings.Repeat("a", i+8)
		window := "window:" + string(rune('a'+i))
		rx.blocks[session] = append(rx.blocks[session], rex.Block{ID: block, Label: "shell", WindowID: window})
		rx.windows[session] = append(rx.windows[session], rex.Window{ID: window, Label: "Window 0123456789abcdef"})
		rx.titles[rexPaneKey(session, block)] = "Task " + string(rune('A'+i))
		views = append(views, registry.AgentView{Pane: store.Pane{ID: int64(i + 1), Session: session, Block: block}})
	}
	d := &daemon{rx: rx, now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	d.labelRexPaneViews(context.Background(), views)
	if rx.maxActive > rexPaneTitleWorkers || rx.maxActive < 2 {
		t.Fatalf("concurrent title calls = %d, want 2..%d", rx.maxActive, rexPaneTitleWorkers)
	}
	if len(rx.calls) != len(views) {
		t.Fatalf("title calls = %d, want %d", len(rx.calls), len(views))
	}
	d.labelRexPaneViews(context.Background(), views)
	if len(rx.calls) != len(views) {
		t.Fatalf("cached title calls = %d, want %d", len(rx.calls), len(views))
	}
}

func TestRexPaneNamesDoNotReuseTitleForMissingBlock(t *testing.T) {
	const session = "session:a"
	const block = "block:0123456789abcdef0123456789abcdef"
	rx := &paneNamesRex{
		sessions: []rex.Session{{ID: session}},
		blocks:   map[string][]rex.Block{session: {{ID: block, Label: "shell", WindowID: "window:1"}}},
		windows:  map[string][]rex.Window{session: {{ID: "window:1", Label: "Window 0123456789abcdef"}}},
		titles:   map[string]string{rexPaneKey(session, block): "Old task title"},
		calls:    map[string]int{},
	}
	now := time.Now()
	d := &daemon{rx: rx, now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	view := []registry.AgentView{{Pane: store.Pane{ID: 7, Session: session, Block: block, Label: "shell"}}}
	d.labelRexPaneViews(context.Background(), view)
	if view[0].Subtitle != "Old task title" {
		t.Fatalf("initial subtitle = %q", view[0].Subtitle)
	}

	// The Rex list no longer contains the pane. Even with a cached title, the
	// old label is not attached to a stale registry row or shown as its UUID.
	rx.blocks[session] = nil
	now = now.Add(rexPaneNamesTTL + time.Second)
	d.labelRexPaneViews(context.Background(), view)
	if got, want := view[0].Subtitle, "unnamed pane"; got != want {
		t.Fatalf("stale pane subtitle = %q, want %q", got, want)
	}
	if strings.Contains(view[0].Subtitle, block) {
		t.Fatalf("raw block ID leaked in subtitle %q", view[0].Subtitle)
	}
}

func TestRexPaneTitleSanitizesAndRedacts(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a", 20)
	got := sanitizeRexTerminalTitle("Fix\x1b[31m login\x1b[0m API_KEY=" + secret + " ⑂ Claude prompt")
	if got != "Fix login API_KEY=[redacted]" {
		t.Fatalf("sanitized title = %q", got)
	}
	if got := usefulRexPaneLabel("Window 0123456789abcdef"); got != "" {
		t.Fatalf("generated window title is useful label %q", got)
	}
	if got := usefulRexPaneLabel("block:0123456789abcdef"); got != "" {
		t.Fatalf("block ID is useful label %q", got)
	}
}

func TestRexPaneTitleFailureFallsBackWithoutBlockID(t *testing.T) {
	const session = "session:a"
	const block = "block:0123456789abcdef0123456789abcdef"
	rx := &failingPaneTitleRex{paneNamesRex: paneNamesRex{
		sessions: []rex.Session{{ID: session}},
		blocks:   map[string][]rex.Block{session: {{ID: block, Label: "shell", WindowID: "window:1"}}},
		windows:  map[string][]rex.Window{session: {{ID: "window:1", Label: "Window 0123456789abcdef"}}},
		calls:    map[string]int{},
	}}
	d := &daemon{rx: rx, now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	views := []registry.AgentView{{Pane: store.Pane{ID: 1, Session: session, Block: block, Label: "review work"}}}
	d.labelRexPaneViews(context.Background(), views)
	if got, want := views[0].Subtitle, "review work"; got != want {
		t.Fatalf("fallback subtitle = %q, want %q", got, want)
	}
	if strings.Contains(views[0].Subtitle, block) {
		t.Fatalf("raw block ID leaked in subtitle %q", views[0].Subtitle)
	}
}

type failingPaneTitleRex struct{ paneNamesRex }

func (r *failingPaneTitleRex) Title(context.Context, string, string) (string, error) {
	return "", errors.New("title unavailable")
}
