package daemon

import (
	"time"

	"rex-tg/internal/sender"
	"rex-tg/internal/store"
	"rex-tg/internal/turn"
)

// progressPlace is what the core knows about the place of a topic's working
// message.
type progressPlace struct {
	next  time.Time // the next look
	below time.Time // since when a newer message is known
	tried int64     // the message that was moved last: a move is tried once
}

// keepProgressLast moves the working message below newer messages of its
// topic, so the end of the topic always shows that the agent works (core).
// Messages that come close together move it once. While a prompt is open, the
// prompt stays last: its buttons wait for the user.
func (d *daemon) keepProgressLast(th store.Thread, tr *turn.Tracker, now time.Time) {
	html, shown := tr.Progress()
	if !shown {
		delete(d.progressPlaces, th.ID)
		return
	}
	p := d.progressPlaces[th.ID]
	if p == nil {
		p = &progressPlace{}
		d.progressPlaces[th.ID] = p
	}
	if now.Before(p.next) {
		return
	}
	p.next = now.Add(d.timing.ProgressMove / 3)
	row, ok, err := d.st.Progress(d.ctx, th.ID)
	if err != nil || !ok || row.State != store.ProgressShown || row.TGMessageID == 0 || row.TGMessageID == p.tried {
		return
	}
	newer := false
	if v, ok := d.lastDirect.Load(th.MessageThreadID); ok {
		newer = v.(int64) > row.TGMessageID
	}
	if !newer {
		if newer, err = d.st.TopicMessageAfter(d.ctx, th.ID, row.TGMessageID); err != nil {
			return
		}
	}
	if !newer {
		p.below = time.Time{}
		return
	}
	if p.below.IsZero() {
		p.below = now
	}
	if now.Sub(p.below) < d.timing.ProgressMove {
		return
	}
	if als, err := d.st.OpenAlerts(d.ctx, th.ID); err != nil || len(als) > 0 {
		return
	}
	p.tried, p.below = row.TGMessageID, time.Time{}
	d.snd.Progress(th.ID, sender.ProgressOp{Kind: sender.Repost, HTML: html})
}

// noteDirect remembers the newest message that was sent to a topic without the
// outbox, such as a prompt or a waiting notice (any goroutine).
func (d *daemon) noteDirect(thread, msg int64) {
	for {
		old, loaded := d.lastDirect.LoadOrStore(thread, msg)
		if !loaded || old.(int64) >= msg || d.lastDirect.CompareAndSwap(thread, old, msg) {
			return
		}
	}
}
