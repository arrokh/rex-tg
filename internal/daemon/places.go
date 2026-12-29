package daemon

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"rex-tg/internal/agents"
	"rex-tg/internal/format"
	"rex-tg/internal/miniapp"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

// The agent lists (/agents, /attach, and the Mini App) follow Rex: the
// sessions, their tabs, and the panes of a tab come in the order that Rex
// shows. The order comes from the cache in rex_names.go.

const (
	noTitleYet     = "No title yet"
	unnamedSession = "unnamed session"
	unnamedTab     = "unnamed tab"
	// rexNamesWait is how long a new list waits for the first names.
	rexNamesWait = 2 * time.Second
)

// setWindows keeps the names and the order of the tabs of a session.
func (s *rexPaneSession) setWindows(windows []rex.Window, now time.Time) {
	s.windows = make(map[string]string, len(windows))
	s.tabPos = make(map[string]int, len(windows))
	s.panePos = map[string]int{}
	for i, w := range windows {
		if w.ID == "" {
			continue
		}
		s.windows[w.ID], _ = bareTab(w.Label)
		s.tabPos[w.ID] = i + 1
		for j, block := range w.Blocks {
			s.panePos[block] = j + 1
		}
	}
	s.windowsAt = now
}

// place is where Rex shows a pane. It is called under the cache lock.
func (c *rexPaneNameCache) place(p store.Pane) registry.Place {
	s := c.sessions[p.Session]
	pl := registry.Place{SessionPos: s.pos}
	if !s.labelAt.IsZero() {
		pl.Session = usefulRexPaneLabel(s.label)
	}
	block, ok := s.blocks[p.Block]
	if !ok {
		return pl
	}
	pl.Window = block.WindowID
	pl.Tab = usefulRexPaneLabel(s.windows[block.WindowID])
	pl.TabPos = s.tabPos[block.WindowID]
	pl.PanePos = s.panePos[p.Block]
	return pl
}

// agentTitle is the title that an agent gave its terminal. Claude Code shows
// its session title there and does not report it in another way. It is called
// under the cache lock.
func (c *rexPaneNameCache) agentTitle(v registry.AgentView) string {
	if !needsAgentTitle(v) {
		return ""
	}
	p := v.Pane
	return usefulRexPaneLabel(c.titles[rexPaneTitleKey{session: p.Session, block: p.Block, conversationID: p.ConversationID}].value)
}

func needsAgentTitle(v registry.AgentView) bool {
	return v.Runtime == agents.Claude && v.Conversation != nil && strings.TrimSpace(v.Conversation.Title) == ""
}

// arrange puts views in the order of Rex and adds what the lists show: the
// place in Rex and the names. It returns a new slice.
func (d *daemon) arrange(ctx context.Context, views []registry.AgentView) []registry.AgentView {
	views = slices.Clone(views)
	d.labelRexPaneViews(ctx, views)
	c := &d.paneNames
	c.mu.Lock()
	for i := range views {
		views[i].Place = c.place(views[i].Pane)
		views[i].Title = c.agentTitle(views[i])
	}
	c.mu.Unlock()
	for i, v := range views {
		if v.Thread == nil || v.Thread.Status == store.ThreadClosed || d.st == nil {
			continue
		}
		if name, ok, err := d.st.Get(ctx, tabUserKey(v.Thread.ID)); err == nil && ok {
			views[i].UserName = strings.TrimSpace(name)
		}
	}
	slices.SortStableFunc(views, compareInRex)
	return views
}

// arrangeNow is arrange for a list that is sent once: when a place is not
// known yet, it waits a moment for the running refresh.
func (d *daemon) arrangeNow(ctx context.Context, views []registry.AgentView) []registry.AgentView {
	out := d.arrange(ctx, views)
	if !slices.ContainsFunc(out, func(v registry.AgentView) bool { return v.Place.TabPos == 0 }) {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, rexNamesWait)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for d.paneNames.isRefreshing() {
		select {
		case <-ctx.Done():
			return out
		case <-tick.C:
		}
	}
	return d.arrange(ctx, views)
}

func (c *rexPaneNameCache) isRefreshing() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refreshing
}

// compareInRex orders by session, tab, and pane. A place that is not known
// comes last.
func compareInRex(a, b registry.AgentView) int {
	last := func(pos int) int {
		if pos == 0 {
			return 1 << 30
		}
		return pos
	}
	return cmp.Or(
		cmp.Compare(last(a.Place.SessionPos), last(b.Place.SessionPos)),
		cmp.Compare(a.Pane.Session, b.Pane.Session),
		cmp.Compare(last(a.Place.TabPos), last(b.Place.TabPos)),
		cmp.Compare(a.Place.Window, b.Place.Window),
		cmp.Compare(last(a.Place.PanePos), last(b.Place.PanePos)),
		cmp.Compare(a.Pane.ID, b.Pane.ID),
	)
}

// rexTabText is "Tab 2 · shop-api".
func rexTabText(p registry.Place) string {
	name := p.Tab
	if name == "" {
		name = unnamedTab
	}
	if p.TabPos == 0 {
		return name
	}
	return fmt.Sprintf("Tab %d · %s", p.TabPos, name)
}

func rexSessionText(p registry.Place) string {
	if p.Session == "" {
		return unnamedSession
	}
	return p.Session
}

// rexPlaceText is "work › Tab 2 · shop-api".
func rexPlaceText(p registry.Place) string { return rexSessionText(p) + " › " + rexTabText(p) }

// programName is the agent as the user started it: cux runs Claude Code.
func programName(rt agents.Runtime, p store.Pane) string {
	if rt == agents.Claude && p.ProcessName == "cux" {
		return "cux"
	}
	return runtimeName(rt)
}

func needsUser(v registry.AgentView) bool { return v.Pane.State == "blocked" }

// writeAgentList writes a numbered list, starting at number first: the agents
// that wait for the user, then the others under their Rex session. views are
// in Rex's order. line gives the state text of an agent. It stops before the
// text gets longer than maxBoardText and returns the agents that it wrote, in
// the order of their numbers.
func writeAgentList(b *strings.Builder, views []registry.AgentView, first, limit int, state func(registry.AgentView) string) []registry.AgentView {
	views = needsUserFirst(views)
	head := ""
	for i, v := range views {
		if i >= limit || b.Len() >= maxBoardText {
			return views[:i]
		}
		h, where := "s:"+v.Pane.Session, rexTabText(v.Place)
		title := rexSessionText(v.Place)
		if needsUser(v) {
			h, title, where = "needs", "Needs you", rexPlaceText(v.Place)
		}
		if h != head {
			head = h
			fmt.Fprintf(b, "\n\n<b>%s</b>", esc(noAutoLink(title)))
		}
		emoji, _ := stateEmoji(v.Pane.State)
		fmt.Fprintf(b, "\n%d. %s <b>%s</b>\n   %s\n   %s · %s", first+i, emoji, esc(noAutoLink(agentDisplayName(v))),
			esc(noAutoLink(where)), format.Escape(programName(v.Runtime, v.Pane)), state(v))
	}
	return views
}

// needsUserFirst moves the agents that wait for the user to the front.
func needsUserFirst(views []registry.AgentView) []registry.AgentView {
	views = slices.Clone(views)
	slices.SortStableFunc(views, func(a, b registry.AgentView) int {
		switch {
		case needsUser(a) == needsUser(b):
			return 0
		case needsUser(a):
			return -1
		}
		return 1
	})
	return views
}

// newSessionChoices lists the Rex sessions that a new agent can go to, in
// Rex's order. The default one is in the list also before it exists.
func (d *daemon) newSessionChoices() []miniapp.RexSession {
	own, _, _ := d.st.Get(d.ctx, newSessionKey)
	want := strings.TrimSpace(d.cfg.Rex.NewSession)
	out, def := []miniapp.RexSession{}, -1
	c := &d.paneNames
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := slices.SortedFunc(maps.Keys(c.sessions), func(a, b string) int {
		return cmp.Or(cmp.Compare(c.sessions[a].pos, c.sessions[b].pos), cmp.Compare(a, b))
	})
	byName := false
	for _, id := range ids {
		s := c.sessions[id]
		if s.labelAt.IsZero() {
			continue
		}
		// The first session with the name wins, as in ownSession.
		if named := strings.EqualFold(strings.TrimSpace(s.label), want); named && !byName || id == own && def < 0 {
			def, byName = len(out), named
		}
		out = append(out, miniapp.RexSession{ID: id, Name: cmp.Or(usefulRexPaneLabel(s.label), unnamedSession)})
	}
	if def < 0 {
		def = len(out)
		out = append(out, miniapp.RexSession{Name: want})
	}
	out[def].Default = true
	return out
}
