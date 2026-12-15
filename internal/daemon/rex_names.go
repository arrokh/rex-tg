package daemon

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"rex-tg/internal/format"
	"rex-tg/internal/registry"
	"rex-tg/internal/rex"
)

const (
	rexPaneNamesTTL      = 20 * time.Second
	rexPaneTitleTTL      = 30 * time.Second // shared across Mini App polling and /agents refreshes
	rexPaneTitleTimeout  = 3 * time.Second
	rexPaneTitleWorkers  = 4
	maxRexPaneLabelRunes = 60
)

var generatedWindowName = regexp.MustCompile(`(?i)^window\s+(?:[0-9a-f]+|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)
var uuidPaneName = regexp.MustCompile(`(?i)^(?:block:)?(?:[0-9a-f]{32}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)

type rexPaneTitle struct {
	at    time.Time
	value string
}

type rexPaneNameCache struct {
	mu       sync.Mutex
	at       time.Time
	sessions map[string]string
	tabs     map[string]string // session/block -> safe display name
	blocks   map[string]rex.Block
	windows  map[string]string // session/block -> raw Rex window label, normalized before display
	titles   map[string]rexPaneTitle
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
	c.at = time.Time{}
	c.sessions = nil
	c.tabs = nil
	c.blocks = nil
	c.windows = nil
	c.titles = nil
}

// rexPaneNames returns safe session and tab labels plus the subtitle for each
// current agent pane. Rex metadata and terminal titles are cached so Mini App
// refreshes and /agents do not start another set of CLI processes each time.
func (d *daemon) rexPaneNames(ctx context.Context, views []registry.AgentView) (sessions, tabs, subtitles map[string]string) {
	c := &d.paneNames
	c.mu.Lock()
	defer c.mu.Unlock()

	now := d.now()
	if c.sessions == nil || now.Sub(c.at) >= rexPaneNamesTTL {
		d.refreshRexPaneNames(ctx, c, now)
	}
	sessions = cloneStringMap(c.sessions)
	tabs = cloneStringMap(c.tabs)
	subtitles = make(map[string]string, len(views))

	var lookups []rexPaneTitleRequest
	lookupSeen := map[string]bool{}
	for _, view := range views {
		key := rexPaneKey(view.Pane.Session, view.Pane.Block)
		block, ok := c.blocks[key]
		if !ok || view.Pane.Session == "" || view.Pane.Block == "" {
			subtitles[key] = fallbackRexPaneLabel(view.Pane.Label)
			continue
		}
		if name := usefulRexPaneLabel(c.windows[key]); name != "" {
			subtitles[key] = name
			tabs[key] = name
			delete(c.titles, key)
			continue
		}
		if cached, ok := c.titles[key]; ok && now.Sub(cached.at) < rexPaneTitleTTL {
			subtitles[key] = titleOrPaneLabel(cached.value, block.Label, view.Pane.Label)
			if tabs[key] == "" || generatedWindowName.MatchString(tabs[key]) {
				tabs[key] = subtitles[key]
			}
			continue
		}
		if !lookupSeen[key] {
			lookupSeen[key] = true
			lookups = append(lookups, rexPaneTitleRequest{key: key, session: view.Pane.Session, block: view.Pane.Block})
		}
	}

	if c.titles == nil {
		c.titles = map[string]rexPaneTitle{}
	}
	for key, title := range d.readRexPaneTitles(ctx, lookups) {
		c.titles[key] = rexPaneTitle{at: now, value: title}
	}
	for _, view := range views {
		key := rexPaneKey(view.Pane.Session, view.Pane.Block)
		if subtitles[key] != "" {
			continue
		}
		block, ok := c.blocks[key]
		if !ok || view.Pane.Session == "" || view.Pane.Block == "" {
			continue
		}
		name := ""
		if cached, ok := c.titles[key]; ok {
			name = cached.value
		}
		subtitles[key] = titleOrPaneLabel(name, block.Label, view.Pane.Label)
		if tabs[key] == "" || generatedWindowName.MatchString(tabs[key]) {
			tabs[key] = subtitles[key]
		}
	}
	return sessions, tabs, subtitles
}

func (d *daemon) refreshRexPaneNames(ctx context.Context, c *rexPaneNameCache, now time.Time) {
	c.at = now
	c.sessions = map[string]string{}
	c.tabs = map[string]string{}
	c.blocks = map[string]rex.Block{}
	c.windows = map[string]string{}
	if d.rx == nil {
		return
	}

	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sessions, err := d.rx.Sessions(callCtx)
	if err != nil {
		return
	}
	for _, session := range sessions {
		if session.ID == "" {
			continue
		}
		if name := usefulRexPaneLabel(session.Label); name != "" {
			c.sessions[session.ID] = name
		}
		blocks, blockErr := d.rx.Blocks(callCtx, session.ID)
		windows, windowErr := d.rx.Windows(callCtx, session.ID)
		if blockErr != nil {
			continue
		}
		windowLabels := map[string]string{}
		if windowErr == nil {
			for _, window := range windows {
				windowLabels[window.ID] = window.Label
			}
		}
		for _, block := range blocks {
			if block.ID == "" {
				continue
			}
			key := rexPaneKey(session.ID, block.ID)
			c.blocks[key] = block
			window := windowLabels[block.WindowID]
			c.windows[key] = window
			if name := usefulRexPaneLabel(window); name != "" {
				c.tabs[key] = name
			} else if name := usefulRexPaneLabel(block.Label); name != "" {
				c.tabs[key] = name
			}
		}
	}
	// Drop terminal titles for blocks that no longer exist. A block ID is
	// always paired with its current Rex session before its title is reused.
	for key := range c.titles {
		if _, ok := c.blocks[key]; !ok {
			delete(c.titles, key)
		}
	}
}

type rexPaneTitleRequest struct {
	key, session, block string
}

type rexPaneTitleResult struct {
	key, title string
}

func (d *daemon) readRexPaneTitles(ctx context.Context, requests []rexPaneTitleRequest) map[string]string {
	out := make(map[string]string, len(requests))
	if len(requests) == 0 || d.rx == nil {
		return out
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
				title, err := d.rx.Title(callCtx, request.session, request.block)
				cancel()
				if err != nil {
					title = ""
				}
				results <- rexPaneTitleResult{key: request.key, title: sanitizeRexTerminalTitle(title)}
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
	for result := range results {
		out[result.key] = result.title
	}
	// A cancelled lookup still gets a short negative cache entry. Mark only
	// requests that were not started as empty so a busy list cannot retry them
	// on every UI poll.
	for _, request := range requests {
		if _, ok := out[request.key]; !ok {
			out[request.key] = ""
		}
	}
	return out
}

func cloneStringMap(source map[string]string) map[string]string {
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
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
