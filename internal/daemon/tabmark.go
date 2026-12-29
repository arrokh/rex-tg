package daemon

import (
	"slices"
	"strings"

	"rex-tg/internal/rex"
	"rex-tg/internal/store"
)

// A Rex tab that holds an agent with a live topic shows it in its name:
// "<name> · rex-tg". The mark is no part of the name: rex-tg takes it off
// before it compares a tab name, shows it, or gives it to a topic.

const tabMark = " · rex-tg"

// tabMarkKey records that rex-tg marked a tab. Only a recorded mark is taken
// off again.
const tabMarkPrefix = "tab_mark:"

func tabMarkKey(window string) string { return tabMarkPrefix + window }

// bareTab is a tab name without the mark, and whether it had one.
func bareTab(label string) (string, bool) {
	if name, ok := strings.CutSuffix(label, tabMark); ok && strings.TrimSpace(name) != "" {
		return name, true
	}
	return label, false
}

// nameTab gives a tab a name, with or without the mark. The caller holds
// tabMu. The record comes first, so a mark never stays without one.
func (d *daemon) nameTab(session, window, name string, mark bool) error {
	if mark {
		if err := d.st.Set(d.ctx, tabMarkKey(window), "1"); err != nil {
			return err
		}
		name += tabMark
	}
	return d.rx.RenameWindow(d.ctx, session, window, name)
}

// checkTabMarks asks for a check of the marks. Requests during a check
// become one more check.
func (d *daemon) checkTabMarks() {
	d.topicLockMu.Lock()
	defer d.topicLockMu.Unlock()
	if d.tabMarks.running {
		d.tabMarks.dirty = true
		return
	}
	d.tabMarks.running = true
	d.spawn(func() {
		for {
			d.syncTabMarks()
			d.topicLockMu.Lock()
			again := d.tabMarks.dirty && d.ctx.Err() == nil
			d.tabMarks.running, d.tabMarks.dirty = again, false
			d.topicLockMu.Unlock()
			if !again {
				return
			}
		}
	})
}

// syncTabMarks marks the tabs that hold an agent with a live topic, in every
// Rex session, and takes the mark off the other tabs that rex-tg marked
// (worker). A failure is only logged: the next name check tries again.
func (d *daemon) syncTabMarks() {
	d.tabMu.Lock()
	defer d.tabMu.Unlock()
	panes, err := d.st.Panes(d.ctx)
	if err != nil {
		return
	}
	attached := map[string]bool{} // by pane
	var sessions []string         // the ones with such a pane first
	for _, p := range panes {
		if p.ConversationID == 0 || !p.GoneAt.IsZero() || p.Session == "" || p.Block == "" {
			continue
		}
		th, ok, err := d.st.ThreadByConversation(d.ctx, p.ConversationID)
		if err != nil {
			return
		}
		if ok && th.Status == store.ThreadLive {
			attached[p.Block] = true
			if !slices.Contains(sessions, p.Session) {
				sessions = append(sessions, p.Session)
			}
		}
	}
	keys, err := d.st.KeysWithPrefix(d.ctx, tabMarkPrefix)
	if err != nil || len(attached)+len(keys) == 0 {
		return
	}
	marked := make(map[string]bool, len(keys)) // recorded tabs that were not seen yet
	for _, k := range keys {
		marked[strings.TrimPrefix(k, tabMarkPrefix)] = true
	}
	complete := true
	check := func(session string) {
		windows, err := d.rx.Windows(d.ctx, session)
		if err != nil {
			complete = false
			d.log.Warn("mark tabs: list tabs", "err", err)
			return
		}
		for _, w := range windows {
			recorded := marked[w.ID]
			delete(marked, w.ID)
			d.syncTabMark(session, w, attached, recorded)
		}
	}
	for _, s := range sessions {
		check(s)
	}
	if len(marked) == 0 {
		return
	}
	// A marked tab without an attached agent can be in any session.
	all, err := d.rx.Sessions(d.ctx)
	if err != nil {
		return
	}
	for _, s := range all {
		if !slices.Contains(sessions, s.ID) {
			check(s.ID)
		}
	}
	if complete {
		for window := range marked { // the tab is gone
			_ = d.st.Delete(d.ctx, tabMarkKey(window))
		}
	}
}

// syncTabMark gives one tab the mark, or takes it off.
func (d *daemon) syncTabMark(session string, w rex.Window, attached map[string]bool, recorded bool) {
	if w.ID == "" || len(w.Blocks) == 0 {
		return // its panes are not known
	}
	want := slices.ContainsFunc(w.Blocks, func(b string) bool { return attached[b] })
	name, has := bareTab(w.Label)
	switch {
	case want && !has && strings.TrimSpace(name) != "", !want && has && recorded:
		if err := d.nameTab(session, w.ID, name, want); err != nil {
			d.log.Warn("mark tab", "window", w.ID, "err", err)
			return
		}
	case want && !recorded && has:
		_ = d.st.Set(d.ctx, tabMarkKey(w.ID), "1")
	}
	if !want && recorded {
		_ = d.st.Delete(d.ctx, tabMarkKey(w.ID))
	}
}
