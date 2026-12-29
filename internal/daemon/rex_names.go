package daemon

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"rex-tg/internal/format"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
)

const (
	rexPaneNamesTTL       = 20 * time.Second
	rexPaneTitleTTL       = 30 * time.Second    // shared across Mini App polling and /agents refreshes
	rexPaneCacheMaxStale  = 3 * rexPaneTitleTTL // span the 60s idle board recheck plus jitter
	rexPaneTitleTimeout   = 3 * time.Second
	rexPaneRefreshTimeout = 10 * time.Second
	rexPaneTitleWorkers   = 4
	maxRexPaneLabelRunes  = 60
)

var generatedWindowName = regexp.MustCompile(`(?i)^window\s+(?:[0-9a-f]+|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)
var uuidPaneName = regexp.MustCompile(`(?i)^(?:block:)?(?:[0-9a-f]{32}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)

type rexPaneTitle struct {
	at    time.Time
	value string
}

type rexPaneTitleKey struct {
	session        string
	block          string
	conversationID int64
}

func (key rexPaneTitleKey) paneKey() string { return rexPaneKey(key.session, key.block) }

type rexPaneSession struct {
	pos       int // its place in Rex's list, from 1
	label     string
	labelAt   time.Time
	blocks    map[string]rex.Block
	blocksAt  time.Time
	windows   map[string]string
	tabPos    map[string]int // by window ID, from 1
	panePos   map[string]int // by block ID, from 1 in its tab
	windowsAt time.Time
}

type rexPaneNameCache struct {
	mu sync.Mutex

	refreshAt  time.Time // last metadata refresh start; failed refreshes are throttled too
	refreshing bool
	generation uint64

	sessions           map[string]rexPaneSession
	titles             map[rexPaneTitleKey]rexPaneTitle
	titleAttempts      map[rexPaneTitleKey]time.Time
	activeConversation map[string]int64 // current registry conversation for each pane key
}

func rexPaneKey(session, block string) string { return session + "\x00" + block }

func (d *daemon) labelRexPaneViews(ctx context.Context, views []registry.AgentView) {
	_, _, subtitles := d.rexPaneNames(ctx, views)
	for i := range views {
		views[i].Subtitle = subtitles[rexPaneKey(views[i].Pane.Session, views[i].Pane.Block)]
	}
}

func (d *daemon) invalidateRexPaneNames() {
	c := &d.paneNames
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.refreshAt = time.Time{}
	c.sessions = nil
	c.titles = nil
	c.titleAttempts = nil
	c.activeConversation = nil
}

// rexPaneNames returns the best cached Rex labels immediately. Expired data
// triggers one background refresh, so Mini App polling and /agents never wait
// for the Rex CLI.
func (d *daemon) rexPaneNames(ctx context.Context, views []registry.AgentView) (sessions, tabs, subtitles map[string]string) {
	c := &d.paneNames
	c.mu.Lock()
	now := d.now()
	pruneRexPaneNameCache(c, now)
	if c.sessions == nil {
		c.sessions = map[string]rexPaneSession{}
	}
	if c.titles == nil {
		c.titles = map[rexPaneTitleKey]rexPaneTitle{}
	}
	if c.titleAttempts == nil {
		c.titleAttempts = map[rexPaneTitleKey]time.Time{}
	}
	if c.activeConversation == nil {
		c.activeConversation = map[string]int64{}
	}

	// A terminal title belongs to the conversation currently using its pane,
	// not just to the Rex block. Forget the old conversation's title as soon
	// as the registry reports a replacement.
	for _, view := range views {
		if view.Pane.Session == "" || view.Pane.Block == "" {
			continue
		}
		paneKey := rexPaneKey(view.Pane.Session, view.Pane.Block)
		if previous, ok := c.activeConversation[paneKey]; ok && previous != view.Pane.ConversationID {
			for key := range c.titles {
				if key.paneKey() == paneKey {
					delete(c.titles, key)
				}
			}
			for key := range c.titleAttempts {
				if key.paneKey() == paneKey {
					delete(c.titleAttempts, key)
				}
			}
		}
		c.activeConversation[paneKey] = view.Pane.ConversationID
	}

	sessions, tabs = rexPaneSessionLabels(c.sessions)
	subtitles = make(map[string]string, len(views))
	for _, view := range views {
		key := rexPaneKey(view.Pane.Session, view.Pane.Block)
		label, found := c.subtitle(view)
		subtitles[key] = label
		if found && (tabs[key] == "" || generatedWindowName.MatchString(tabs[key])) {
			tabs[key] = label
		}
	}
	titleRequests := rexPaneTitleRequestsForViews(views, c.sessions, c.titles, c.titleAttempts, now)
	metadataDue := c.refreshAt.IsZero() || now.Sub(c.refreshAt) >= rexPaneNamesTTL
	startRefresh := !c.refreshing && d.rx != nil && (metadataDue || len(titleRequests) > 0)
	generation := c.generation
	if startRefresh {
		c.refreshing = true
		if metadataDue {
			c.refreshAt = now
		}
		for _, request := range titleRequests {
			c.titleAttempts[request.key] = now
		}
	}
	c.mu.Unlock()

	if startRefresh {
		d.startRexPaneNameRefresh(ctx, generation, metadataDue, titleRequests, views)
	}
	return sessions, tabs, subtitles
}

type evRexNamesChanged struct{}

// subtitle is called under the cache lock. The bool distinguishes a known
// block from a temporary display fallback without tab metadata.
func (c *rexPaneNameCache) subtitle(view registry.AgentView) (string, bool) {
	p := view.Pane
	session := c.sessions[p.Session]
	block, ok := session.blocks[p.Block]
	if !ok {
		return fallbackRexPaneLabel(p.Label), false
	}
	if tab := usefulRexPaneLabel(session.windows[block.WindowID]); tab != "" {
		return tab, true
	}
	title := c.titles[rexPaneTitleKey{session: p.Session, block: p.Block, conversationID: p.ConversationID}]
	return titleOrPaneLabel(title.value, block.Label, p.Label), true
}

func rexPaneSessionLabels(source map[string]rexPaneSession) (map[string]string, map[string]string) {
	sessions := make(map[string]string, len(source))
	tabs := make(map[string]string)
	for sessionID, session := range source {
		if !session.labelAt.IsZero() {
			if name := usefulRexPaneLabel(session.label); name != "" {
				sessions[sessionID] = name
			}
		}
		if session.blocksAt.IsZero() {
			continue
		}
		for _, block := range session.blocks {
			if block.ID == "" {
				continue
			}
			key := rexPaneKey(sessionID, block.ID)
			name := ""
			if !session.windowsAt.IsZero() {
				name = usefulRexPaneLabel(session.windows[block.WindowID])
			}
			if name == "" {
				name = usefulRexPaneLabel(block.Label)
			}
			if name != "" {
				tabs[key] = name
			}
		}
	}
	return sessions, tabs
}

func pruneRexPaneNameCache(c *rexPaneNameCache, now time.Time) {
	for sessionID, session := range c.sessions {
		if !session.labelAt.IsZero() && now.Sub(session.labelAt) >= rexPaneCacheMaxStale {
			session.label, session.labelAt = "", time.Time{}
		}
		if !session.blocksAt.IsZero() && now.Sub(session.blocksAt) >= rexPaneCacheMaxStale {
			session.blocks, session.blocksAt = nil, time.Time{}
		}
		if !session.windowsAt.IsZero() && now.Sub(session.windowsAt) >= rexPaneCacheMaxStale {
			session.windows, session.tabPos, session.panePos, session.windowsAt = nil, nil, nil, time.Time{}
		}
		c.sessions[sessionID] = session
	}
	for key, title := range c.titles {
		if now.Sub(title.at) >= rexPaneCacheMaxStale {
			delete(c.titles, key)
		}
	}
	for key, attemptedAt := range c.titleAttempts {
		if now.Sub(attemptedAt) >= rexPaneTitleTTL {
			delete(c.titleAttempts, key)
		}
	}
	pruneRexPaneTitlesForSessions(c.titles, c.sessions)
	for paneKey := range c.activeConversation {
		sessionID, blockID, ok := strings.Cut(paneKey, "\x00")
		session, sessionOK := c.sessions[sessionID]
		if !ok || !sessionOK || session.blocksAt.IsZero() {
			delete(c.activeConversation, paneKey)
			continue
		}
		if _, blockOK := session.blocks[blockID]; !blockOK {
			delete(c.activeConversation, paneKey)
		}
	}
}

func pruneRexPaneTitlesForSessions(titles map[rexPaneTitleKey]rexPaneTitle, sessions map[string]rexPaneSession) {
	for key := range titles {
		session, ok := sessions[key.session]
		block, blockOK := session.blocks[key.block]
		if !ok || session.blocksAt.IsZero() || !blockOK || block.ID == "" {
			delete(titles, key)
		}
	}
}

type rexPaneTitleRequest struct {
	key rexPaneTitleKey
}

type rexPaneTitleResult struct {
	key   rexPaneTitleKey
	title string
	ok    bool
}

func (d *daemon) startRexPaneNameRefresh(ctx context.Context, generation uint64, refreshMetadata bool, requests []rexPaneTitleRequest, views []registry.AgentView) {
	parent := d.ctx
	if parent == nil {
		parent = context.WithoutCancel(ctx)
	}
	refreshCtx, cancel := context.WithTimeout(parent, rexPaneRefreshTimeout)
	views = slices.Clone(views)
	go func() {
		defer cancel()
		d.refreshRexPaneNameCache(refreshCtx, generation, refreshMetadata, requests, views)
	}()
}

func (d *daemon) refreshRexPaneNameCache(ctx context.Context, generation uint64, refreshMetadata bool, requests []rexPaneTitleRequest, views []registry.AgentView) {
	c := &d.paneNames
	c.mu.Lock()
	oldSessions := cloneRexPaneSessions(c.sessions)
	oldTitles := cloneRexPaneTitles(c.titles)
	oldAttempts := cloneRexPaneTitleAttempts(c.titleAttempts)
	c.mu.Unlock()

	sessions := oldSessions
	if refreshMetadata {
		if refreshed, ok := d.fetchRexPaneSessions(ctx, oldSessions, d.now()); ok {
			sessions = refreshed
		}
	}
	pruneRexPaneTitlesForSessions(oldTitles, sessions)
	requests = append(requests, rexPaneTitleRequestsForViews(views, sessions, oldTitles, oldAttempts, d.now())...)

	validRequests := make([]rexPaneTitleRequest, 0, len(requests))
	requestSeen := make(map[rexPaneTitleKey]bool, len(requests))
	for _, request := range requests {
		if requestSeen[request.key] {
			continue
		}
		requestSeen[request.key] = true
		session, ok := sessions[request.key.session]
		if !ok || session.blocksAt.IsZero() {
			continue
		}
		block, ok := session.blocks[request.key.block]
		if !ok || block.ID == "" {
			continue
		}
		validRequests = append(validRequests, request)
	}
	results := d.readRexPaneTitles(ctx, validRequests)

	c.mu.Lock()
	changed := false
	if c.generation == generation {
		for i := range views {
			views[i].Subtitle, _ = c.subtitle(views[i])
			views[i].Place, views[i].Title = c.place(views[i].Pane), c.agentTitle(views[i])
		}
		if refreshMetadata {
			c.sessions = sessions
		}
		pruneRexPaneNameCache(c, d.now())
		pruneRexPaneTitlesForSessions(c.titles, c.sessions)
		for _, result := range results {
			if active, ok := c.activeConversation[result.key.paneKey()]; !ok || active != result.key.conversationID {
				continue
			}
			if result.ok {
				c.titles[result.key] = rexPaneTitle{at: d.now(), value: result.title}
				delete(c.titleAttempts, result.key)
			} else {
				c.titleAttempts[result.key] = d.now()
			}
		}
		pruneRexPaneTitlesForSessions(c.titles, c.sessions)
		for _, view := range views {
			if label, _ := c.subtitle(view); label != view.Subtitle || c.place(view.Pane) != view.Place || c.agentTitle(view) != view.Title {
				changed = true
				break
			}
		}
	}
	c.refreshing = false
	c.mu.Unlock()
	if changed && d.events != nil {
		select {
		case d.events <- evRexNamesChanged{}:
		case <-ctx.Done():
		}
	}
}

func (d *daemon) fetchRexPaneSessions(ctx context.Context, old map[string]rexPaneSession, now time.Time) (map[string]rexPaneSession, bool) {
	if d.rx == nil {
		return old, false
	}
	sessions, err := d.rx.Sessions(ctx)
	if err != nil {
		return old, false
	}

	refreshed := make(map[string]rexPaneSession, len(sessions))
	for i, session := range sessions {
		if session.ID == "" {
			continue
		}
		cached := old[session.ID]
		cached.pos = i + 1
		cached.label = usefulRexPaneLabel(session.Label)
		cached.labelAt = now

		blocks, blockErr := d.rx.Blocks(ctx, session.ID)
		windows, windowErr := d.rx.Windows(ctx, session.ID)
		if blockErr == nil {
			cached.blocks = make(map[string]rex.Block, len(blocks))
			for _, block := range blocks {
				if block.ID != "" {
					cached.blocks[block.ID] = block
				}
			}
			cached.blocksAt = now
		}
		if windowErr == nil {
			cached.setWindows(windows, now)
		}
		refreshed[session.ID] = cached
	}
	return refreshed, true
}

func cloneRexPaneSessions(source map[string]rexPaneSession) map[string]rexPaneSession {
	out := make(map[string]rexPaneSession, len(source))
	for sessionID, session := range source {
		if session.blocks != nil {
			blocks := make(map[string]rex.Block, len(session.blocks))
			for id, block := range session.blocks {
				blocks[id] = block
			}
			session.blocks = blocks
		}
		if session.windows != nil {
			windows := make(map[string]string, len(session.windows))
			for id, label := range session.windows {
				windows[id] = label
			}
			session.windows = windows
		}
		out[sessionID] = session
	}
	return out
}

func cloneRexPaneTitles(source map[rexPaneTitleKey]rexPaneTitle) map[rexPaneTitleKey]rexPaneTitle {
	out := make(map[rexPaneTitleKey]rexPaneTitle, len(source))
	for key, title := range source {
		out[key] = title
	}
	return out
}

func cloneRexPaneTitleAttempts(source map[rexPaneTitleKey]time.Time) map[rexPaneTitleKey]time.Time {
	out := make(map[rexPaneTitleKey]time.Time, len(source))
	for key, at := range source {
		out[key] = at
	}
	return out
}

func rexPaneTitleRequestsForViews(views []registry.AgentView, sessions map[string]rexPaneSession, titles map[rexPaneTitleKey]rexPaneTitle, attempts map[rexPaneTitleKey]time.Time, now time.Time) []rexPaneTitleRequest {
	var requests []rexPaneTitleRequest
	seen := make(map[rexPaneTitleKey]bool)
	for _, view := range views {
		if view.Pane.Session == "" || view.Pane.Block == "" {
			continue
		}
		session, ok := sessions[view.Pane.Session]
		if !ok || session.blocksAt.IsZero() {
			continue
		}
		block, ok := session.blocks[view.Pane.Block]
		if !ok || block.ID == "" || usefulRexPaneLabel(session.windows[block.WindowID]) != "" && !needsAgentTitle(view) {
			continue
		}
		key := rexPaneTitleKey{session: view.Pane.Session, block: view.Pane.Block, conversationID: view.Pane.ConversationID}
		if seen[key] {
			continue
		}
		if title, ok := titles[key]; ok && now.Sub(title.at) < rexPaneTitleTTL {
			continue
		}
		if at, ok := attempts[key]; ok && now.Sub(at) < rexPaneTitleTTL {
			continue
		}
		seen[key] = true
		requests = append(requests, rexPaneTitleRequest{key: key})
	}
	return requests
}

func (d *daemon) readRexPaneTitles(ctx context.Context, requests []rexPaneTitleRequest) []rexPaneTitleResult {
	if len(requests) == 0 || d.rx == nil {
		return nil
	}
	workers := min(rexPaneTitleWorkers, len(requests))
	jobs := make(chan rexPaneTitleRequest)
	results := make(chan rexPaneTitleResult, len(requests))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for request := range jobs {
				callCtx, cancel := context.WithTimeout(ctx, rexPaneTitleTimeout)
				title, err := d.rx.Title(callCtx, request.key.session, request.key.block)
				cancel()
				result := rexPaneTitleResult{key: request.key}
				if err == nil {
					result.title = sanitizeRexTerminalTitle(title)
					result.ok = true
				}
				results <- result
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, request := range requests {
			select {
			case jobs <- request:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()
	out := make([]rexPaneTitleResult, 0, len(requests))
	for result := range results {
		out = append(out, result)
	}
	return out
}

func titleOrPaneLabel(title, currentPaneLabel, storedPaneLabel string) string {
	for _, candidate := range []string{title, currentPaneLabel, storedPaneLabel} {
		if label := usefulRexPaneLabel(candidate); label != "" {
			return label
		}
	}
	return "unnamed pane"
}

func fallbackRexPaneLabel(label string) string {
	if useful := usefulRexPaneLabel(label); useful != "" {
		return useful
	}
	return "unnamed pane"
}

func usefulRexPaneLabel(value string) string {
	label := cleanRexDisplayLabel(value)
	if label == "" || genericPaneLabels[strings.ToLower(label)] || strings.EqualFold(label, "Claude Code") || generatedWindowName.MatchString(label) ||
		strings.HasPrefix(strings.ToLower(label), "block:") || uuidPaneName.MatchString(label) {
		return ""
	}
	return format.Truncate(format.Redact(label), maxRexPaneLabelRunes)
}

func cleanRexDisplayLabel(value string) string {
	value = strings.ToValidUTF8(value, "")
	_, value = sgrOnly(value)
	// Claude Code appends its marker and prompt metadata to terminal titles.
	// Keep the useful prefix and discard the marker suffix, including prompts.
	if i := strings.IndexRune(value, '⑂'); i >= 0 {
		value = value[:i]
	}
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == 0x7f {
			return ' '
		}
		return r
	}, value)
	return strings.Join(strings.Fields(value), " ")
}

func sanitizeRexTerminalTitle(title string) string {
	return format.Redact(cleanRexDisplayLabel(title))
}
