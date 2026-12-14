package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"rex-tg/internal/registry"
	"rex-tg/internal/telegram"
)

// The live /agents board (design section 8.7). The newest /agents message
// shows every agent with its state, the ones that wait for you first, and
// rex-tg edits it when an agent comes, goes, or changes its state. So one
// message tells at a glance which agent works, waits, or is idle; pin it to
// keep it at hand. Edits make no sound, are spaced by Timing.BoardEdit, and
// happen only when the list or its buttons change. Keep a digest alongside
// the chat and message number so a restart doesn't refresh just the ages.

const boardKey = "agents_board"

// board is the live /agents message (core).
type board struct {
	chat, msg int64
	digest    string // last confirmed content, excluding elapsed times
	dirty     bool   // the agents may have changed
	busy      bool   // a redraw is on its way
	retry     autoEdit
	last      time.Time // the last redraw
}

// evBoard reports a new board (a posted or refreshed /agents message), or the
// end of a redraw.
type evBoard struct {
	chat, msg int64
	digest    string
	redraw    bool  // the end of a redraw, not a new board
	gone      bool  // the message was deleted
	failed    error // failed edit of digest; never mark it as shown
}

// boardDigest includes button targets: a new session may have the same
// visible name. A zero clock omits only the relative ages. Keep neither the
// rendered text nor the button payloads in the board's store entry.
func (d *daemon) boardDigest(views []registry.AgentView, mac map[int64]bool) string {
	text, markup := d.renderAgents(views, mac, time.Time{})
	buttons, _ := json.Marshal(markup)
	return fmt.Sprintf("%x", sha256.Sum256(append(buttons, text...)))
}

// macThreads lists the topics whose session is in use on the Mac (core), for
// a list drawn in a worker.
func (d *daemon) macThreads() map[int64]bool {
	out := map[int64]bool{}
	for id, t := range d.trackers {
		if t.OnMac() {
			out[id] = true
		}
	}
	return out
}

// boardOf returns the live board, loading it after a restart (core).
func (d *daemon) boardOf() *board {
	if d.board != nil || d.boardLoaded {
		return d.board
	}
	d.boardLoaded = true
	v, ok, err := d.st.Get(d.ctx, boardKey)
	if err != nil || !ok {
		return nil
	}
	b := &board{dirty: true} // redraw once: the agents may have changed while it was down
	// Older entries have no digest. Reconcile them once.
	if n, _ := fmt.Sscanf(v, "%d:%d:%s", &b.chat, &b.msg, &b.digest); n < 2 || b.msg == 0 {
		return nil
	}
	d.board = b
	return b
}

// boardDirty asks for a redraw of the board (core).
func (d *daemon) boardDirty() {
	if b := d.boardOf(); b != nil {
		b.dirty = true
	}
}

// onBoard takes a new board or the end of a redraw (core).
func (d *daemon) onBoard(e evBoard) {
	b := d.boardOf()
	if e.redraw {
		if b == nil || b.chat != e.chat || b.msg != e.msg {
			return // a newer /agents took over meanwhile
		}
		b.busy = false
		if e.gone {
			d.board = nil
			if err := d.st.Delete(d.ctx, boardKey); err != nil {
				d.log.Warn("agents board: forget", "err", err)
			}
			return
		}
		if e.failed != nil {
			b.retry.failed(e.digest, e.failed, d.now())
			b.dirty = b.retry.failures < maxAutoEdits || b.dirty
			return
		}
		if b.digest == e.digest {
			return
		}
		b.digest = e.digest
		b.retry = autoEdit{}
	} else {
		// A change may have come between the drawing and now.
		d.board = &board{chat: e.chat, msg: e.msg, digest: e.digest, last: d.now(), dirty: true}
	}
	if err := d.st.Set(d.ctx, boardKey, fmt.Sprintf("%d:%d:%s", e.chat, e.msg, e.digest)); err != nil {
		d.log.Warn("agents board: save", "err", err)
	}
}

// tickBoard redraws the board when it may have changed (core). It also
// checks local state every Timing.BoardRefresh for changes without an event.
func (d *daemon) tickBoard(now time.Time) {
	b := d.boardOf()
	if b == nil || b.busy || now.Before(b.retry.next) {
		return
	}
	if now.Sub(b.last) >= d.timing.BoardRefresh {
		b.dirty = true
	}
	if !b.dirty || now.Sub(b.last) < d.timing.BoardEdit {
		return
	}
	b.dirty, b.busy, b.last = false, true, now
	chat, msg, shown, retry := b.chat, b.msg, b.digest, b.retry
	mac := d.macThreads()
	d.spawn(func() {
		res := evBoard{chat: chat, msg: msg, digest: shown, redraw: true}
		defer func() { d.emit(res) }()
		views, err := d.reg.Agents(d.ctx) // the registry's state; no Rex scan
		if err != nil {
			return
		}
		digest := d.boardDigest(views, mac)
		if digest == shown || !retry.ready(digest, now) {
			return
		}
		text, markup := d.renderAgents(views, mac, d.now())
		err = d.snd.TryEdit(func(ctx context.Context, tg *telegram.Client) error {
			_, err := tg.EditMessageText(telegram.WithSource(ctx, "agents_board"), telegram.EditMessageTextParams{
				ChatID: chat, MessageID: msg, Text: text, ParseMode: "HTML", ReplyMarkup: markup,
			})
			if telegram.Classify(err) == telegram.ClassNotModified {
				return nil
			}
			return err
		})
		switch {
		case err == nil:
			res.digest = digest
		case telegram.Classify(err) == telegram.ClassEditTargetGone:
			res.gone = true
		case d.ctx.Err() == nil:
			res.digest, res.failed = digest, err
			d.log.Debug("agents board: edit", "result", telegram.Classify(err).String())
		}
	})
}
