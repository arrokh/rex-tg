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
	mu              sync.Mutex
	sessions        []rex.Session
	sessionsErr     error
	sessionsStarted chan struct{}
	sessionsGate    <-chan struct{}
	blocks          map[string][]rex.Block
	blocksErr       map[string]error
	windows         map[string][]rex.Window
	windowsErr      map[string]error
	titles          map[string]string
	titleErr        map[string]error
	calls           map[string]int
	sessionCalls    int
	active          int
	maxActive       int
	delay           time.Duration
}

func (r *paneNamesRex) Sessions(ctx context.Context) ([]rex.Session, error) {
	r.mu.Lock()
	r.sessionCalls++
	sessions := append([]rex.Session(nil), r.sessions...)
	err, started, gate := r.sessionsErr, r.sessionsStarted, r.sessionsGate
	r.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return sessions, err
}

func (r *paneNamesRex) Blocks(_ context.Context, session string) ([]rex.Block, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rex.Block(nil), r.blocks[session]...), r.blocksErr[session]
}

func (r *paneNamesRex) Windows(_ context.Context, session string) ([]rex.Window, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rex.Window(nil), r.windows[session]...), r.windowsErr[session]
}

func (r *paneNamesRex) Title(_ context.Context, session, block string) (string, error) {
	r.mu.Lock()
	key := rexPaneKey(session, block)
	r.calls[key]++
	r.active++
	if r.active > r.maxActive {
		r.maxActive = r.active
	}
	title, delay, err := r.titles[key], r.delay, r.titleErr[key]
	r.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	r.mu.Lock()
	r.active--
	r.mu.Unlock()
	return title, err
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
	waitForRexPaneNameRefresh(t, d)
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
	text, _ := d.renderAgents(d.arrange(context.Background(), views), nil, time.Now())
	if !strings.Contains(text, "<b>Main task</b>") || !strings.Contains(text, "Tab 2 · unnamed tab") {
		t.Errorf("/agents did not show the title and the tab: %s", text)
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
	waitForRexPaneNameRefresh(t, d)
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
	waitForRexPaneNameRefresh(t, d)
	d.labelRexPaneViews(context.Background(), view)
	if view[0].Subtitle != "Old task title" {
		t.Fatalf("initial subtitle = %q", view[0].Subtitle)
	}

	// The Rex list no longer contains the pane. The current call stays
	// nonblocking, then the confirmed missing pane and its cached title drop.
	rx.blocks[session] = nil
	now = now.Add(rexPaneNamesTTL + time.Second)
	d.labelRexPaneViews(context.Background(), view)
	waitForRexPaneNameRefresh(t, d)
	d.labelRexPaneViews(context.Background(), view)
	if got, want := view[0].Subtitle, "unnamed pane"; got != want {
		t.Fatalf("stale pane subtitle = %q, want %q", got, want)
	}
	if strings.Contains(view[0].Subtitle, block) {
		t.Fatalf("raw block ID leaked in subtitle %q", view[0].Subtitle)
	}
}

func TestRexPaneNameRefreshIsNonblockingAndSingleFlight(t *testing.T) {
	const session = "session:a"
	const block = "block:0123456789abcdef0123456789abcdef"
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	rx := &paneNamesRex{
		sessions:        []rex.Session{{ID: session, Label: "Work"}},
		sessionsStarted: started,
		sessionsGate:    release,
		blocks:          map[string][]rex.Block{session: {{ID: block, Label: "task"}}},
		windows:         map[string][]rex.Window{session: {}},
		titles:          map[string]string{},
		calls:           map[string]int{},
	}
	d := &daemon{rx: rx, now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	views := []registry.AgentView{{Pane: store.Pane{ID: 1, Session: session, Block: block, Label: "fallback", ConversationID: 9}}}

	d.events = make(chan any, 2)
	began := time.Now()
	d.rexPaneNames(context.Background(), views)
	if time.Since(began) > 250*time.Millisecond {
		t.Fatal("rexPaneNames waited for the Rex refresh")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("background session refresh did not start")
	}
	for range 8 {
		d.rexPaneNames(context.Background(), views)
	}
	rx.mu.Lock()
	calls := rx.sessionCalls
	rx.mu.Unlock()
	if calls != 1 {
		t.Fatalf("concurrent refreshes started %d session calls, want one", calls)
	}
	close(release)
	select {
	case ev := <-d.events:
		if _, ok := ev.(evRexNamesChanged); !ok {
			t.Fatalf("unexpected event: %T", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("changed title did not notify board")
	}
	waitForRexPaneNameRefresh(t, d)
	_, _, subtitles := d.rexPaneNames(context.Background(), views)
	if got, want := subtitles[rexPaneKey(session, block)], "task"; got != want {
		t.Fatalf("refreshed pane subtitle = %q, want %q", got, want)
	}
}

func TestRexPaneCacheRetainsTemporaryFailuresUntilBoundedExpiry(t *testing.T) {
	const session = "session:a"
	const block = "block:0123456789abcdef0123456789abcdef"
	rx := &paneNamesRex{
		sessions: []rex.Session{{ID: session, Label: "Work"}},
		blocks:   map[string][]rex.Block{session: {{ID: block, Label: "shell", WindowID: "window:1"}}},
		windows:  map[string][]rex.Window{session: {{ID: "window:1", Label: "Window 0123456789abcdef"}}},
		titles:   map[string]string{rexPaneKey(session, block): "Known task"},
		calls:    map[string]int{},
	}
	initial := time.Now()
	now := initial
	d := &daemon{rx: rx, now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	view := []registry.AgentView{{Pane: store.Pane{ID: 1, Session: session, Block: block, Label: "fallback", ConversationID: 11}}}
	d.labelRexPaneViews(context.Background(), view)
	waitForRexPaneNameRefresh(t, d)
	d.labelRexPaneViews(context.Background(), view)
	if got, want := view[0].Subtitle, "Known task"; got != want {
		t.Fatalf("initial subtitle = %q, want %q", got, want)
	}

	rx.mu.Lock()
	rx.blocksErr = map[string]error{session: errors.New("temporary blocks failure")}
	rx.windowsErr = map[string]error{session: errors.New("temporary windows failure")}
	rx.titleErr = map[string]error{rexPaneKey(session, block): errors.New("temporary title failure")}
	rx.titles[rexPaneKey(session, block)] = "unavailable"
	rx.mu.Unlock()
	now = initial.Add(61 * time.Second) // next idle board refresh, including tick jitter
	d.labelRexPaneViews(context.Background(), view)
	waitForRexPaneNameRefresh(t, d)
	d.labelRexPaneViews(context.Background(), view)
	if got, want := view[0].Subtitle, "Known task"; got != want {
		t.Fatalf("temporary failure lost good title: got %q, want %q", got, want)
	}

	now = initial.Add(rexPaneCacheMaxStale + time.Second)
	d.labelRexPaneViews(context.Background(), view)
	if got, want := view[0].Subtitle, "fallback"; got != want {
		t.Fatalf("expired stale title/metadata = %q, want %q", got, want)
	}
}

func TestRexPaneTitleCacheIsScopedToConversation(t *testing.T) {
	const session = "session:a"
	const block = "block:0123456789abcdef0123456789abcdef"
	key := rexPaneKey(session, block)
	rx := &paneNamesRex{
		sessions: []rex.Session{{ID: session}},
		blocks:   map[string][]rex.Block{session: {{ID: block, Label: "shell"}}},
		windows:  map[string][]rex.Window{session: {}},
		titles:   map[string]string{key: "Conversation one"},
		calls:    map[string]int{},
	}
	d := &daemon{rx: rx, now: time.Now, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	first := []registry.AgentView{{Pane: store.Pane{ID: 1, Session: session, Block: block, Label: "pane", ConversationID: 1}}}
	d.labelRexPaneViews(context.Background(), first)
	waitForRexPaneNameRefresh(t, d)
	d.labelRexPaneViews(context.Background(), first)
	if first[0].Subtitle != "Conversation one" {
		t.Fatalf("first conversation subtitle = %q", first[0].Subtitle)
	}

	rx.mu.Lock()
	rx.titles[key] = "Conversation two"
	rx.mu.Unlock()
	second := []registry.AgentView{{Pane: store.Pane{ID: 1, Session: session, Block: block, Label: "pane", ConversationID: 2}}}
	d.labelRexPaneViews(context.Background(), second)
	if got, want := second[0].Subtitle, "pane"; got != want {
		t.Fatalf("reused another conversation's title: got %q, want %q", got, want)
	}
	waitForRexPaneNameRefresh(t, d)
	d.labelRexPaneViews(context.Background(), second)
	if got, want := second[0].Subtitle, "Conversation two"; got != want {
		t.Fatalf("new conversation subtitle = %q, want %q", got, want)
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
	waitForRexPaneNameRefresh(t, d)
	d.labelRexPaneViews(context.Background(), views)
	if got, want := views[0].Subtitle, "review work"; got != want {
		t.Fatalf("fallback subtitle = %q, want %q", got, want)
	}
	if strings.Contains(views[0].Subtitle, block) {
		t.Fatalf("raw block ID leaked in subtitle %q", views[0].Subtitle)
	}
}

func waitForRexPaneNameRefresh(t *testing.T, d *daemon) {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		d.paneNames.mu.Lock()
		refreshing := d.paneNames.refreshing
		d.paneNames.mu.Unlock()
		if !refreshing {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("timed out waiting for Rex pane-name refresh")
		case <-ticker.C:
		}
	}
}

type failingPaneTitleRex struct{ paneNamesRex }

func (r *failingPaneTitleRex) Title(context.Context, string, string) (string, error) {
	return "", errors.New("title unavailable")
}
