package sender

import (
	"context"
	"time"

	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
)

// progOp is a queued progress operation.
type progOp struct {
	kind         ProgressKind
	html         string
	seq          uint64
	attempts     int
	retryRequest bool
	notBefore    time.Time
}

// Progress queues a change to a topic's progress message. Operations of a topic
// run in order, but a pending edit merges into the operation before it: the
// latest HTML wins.
func (s *Sender) Progress(threadID int64, op ProgressOp) {
	s.mu.Lock()
	if s.blocked || s.gone[threadID] {
		s.mu.Unlock()
		return
	}
	q := s.prog[threadID]
	var last *progOp
	if len(q) > 0 {
		last = q[len(q)-1]
	}
	switch op.Kind {
	case Edit:
		if last != nil {
			if last.kind != Finish && last.kind != Remove {
				last.html = op.HTML
			}
			s.mu.Unlock()
			return
		}
	case Finish, Remove:
		if last != nil && last.kind == Edit {
			q = q[:len(q)-1]
		}
	case Repost:
		if last != nil && last.kind != Edit {
			s.mu.Unlock()
			return // the message is about to move or to end anyway
		}
		if last != nil {
			q = q[:len(q)-1] // the new message has the newest text
		}
	case Show:
	default:
		s.mu.Unlock()
		return
	}
	s.seq++
	s.prog[threadID] = append(q, &progOp{kind: op.Kind, html: op.HTML, seq: s.seq})
	s.mu.Unlock()
	s.Wake()
}

// finishQueued reports whether the next queued operation of the topic is a
// Finish.
func (s *Sender) finishQueued(tid int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.prog[tid]
	return len(q) > 0 && (q[0].kind == Finish || q[0].kind == Remove)
}

// requeue puts op back at the front of its topic's queue after a delay.
// Edits behind it are merged into it, and a stale edit is dropped.
func (s *Sender) requeue(tid int64, op *progOp, delay time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delay = max(delay, s.held) // a hold: wait for its end (pauseFor)
	s.held = 0
	op.notBefore = s.now().Add(delay)
	q := s.prog[tid]
	if op.kind == Edit && len(q) > 0 && (q[0].kind == Edit || q[0].kind == Finish || q[0].kind == Remove) {
		return
	}
	if op.kind != Edit {
		for len(q) > 0 && q[0].kind == Edit {
			op.html = q[0].html
			q = q[1:]
		}
	}
	s.prog[tid] = append([]*progOp{op}, q...)
}

func (s *Sender) runProgress(ctx context.Context, tid int64, op *progOp) {
	bg := context.WithoutCancel(ctx)
	th, err := s.st.Thread(ctx, tid)
	if err != nil {
		s.log.Warn("progress: topic not found", "thread", tid, "err", err)
		return
	}
	row, has, err := s.st.Progress(ctx, tid)
	if err != nil {
		s.log.Warn("progress: read failed", "thread", tid, "err", err)
		return
	}
	// A row stuck in "sending" means a send of unknown outcome.
	if has && row.State == store.ProgressSending {
		row.State = store.ProgressUnknown
		_ = s.st.SaveProgress(bg, row)
	}
	progressCtx := telegram.WithSource(ctx, "progress")
	if op.retryRequest {
		progressCtx = telegram.WithRetry(progressCtx)
	}
	pr := &progRun{s: s, ctx: progressCtx, bg: bg, th: th, row: row, has: has, op: op}
	switch op.kind {
	case Show:
		if !has && op.attempts == 0 && op.notBefore.IsZero() && s.finishQueued(tid) {
			// The turn ended before its progress message could go out (the
			// Show was starved behind answers). Posting it now would show
			// "Working…" below newer messages, so post nothing; the Finish
			// behind it finds no row and does nothing. This Show was never
			// sent (a sent or retried one is not dropped), and the sender
			// runs one operation at a time, so no send is in flight.
			return
		}
		pr.show()
	case Edit:
		pr.edit()
	case Repost:
		if s.finishQueued(tid) {
			return // the turn ended: its summary goes into the old message
		}
		pr.repost()
	case Finish:
		pr.finish()
	case Remove:
		pr.remove()
	}
}

type progRun struct {
	s   *Sender
	ctx context.Context
	bg  context.Context
	th  store.Thread
	row store.Progress
	has bool
	op  *progOp
}

func (p *progRun) save(row store.Progress) {
	if err := p.s.st.SaveProgress(p.bg, row); err != nil {
		p.s.log.Error("progress: save failed", "thread", p.th.ID, "err", err)
	}
}

func (p *progRun) drop() {
	p.s.setFinished(p.th.ID, false)
	if err := p.s.st.DeleteProgress(p.bg, p.th.ID); err != nil {
		p.s.log.Error("progress: delete failed", "thread", p.th.ID, "err", err)
	}
}

func (p *progRun) retry(delay time.Duration) { p.s.requeue(p.th.ID, p.op, delay) }

// backoffOrDrop retries an idempotent request later; it reports false when the
// attempts ran out.
func (p *progRun) backoffOrDrop() bool {
	p.op.retryRequest = true
	if h := p.s.takeHeld(); h > 0 {
		p.retry(h)
		return true
	}
	p.op.attempts++
	if p.op.attempts >= maxAttempts {
		p.s.log.Warn("progress: giving up", "thread", p.th.ID, "kind", p.op.kind)
		return false
	}
	p.retry(backoff(p.op.attempts - 1))
	return true
}

func (s *Sender) setFinished(tid int64, v bool) {
	s.mu.Lock()
	if v {
		s.finished[tid] = true
	} else {
		delete(s.finished, tid)
	}
	s.mu.Unlock()
}

func (s *Sender) isFinished(tid int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finished[tid]
}

// finishedTurnKey marks a kept summary row in the store, so the mark also
// holds after a restart (the in-memory flag is lost then).
const finishedTurnKey = "finished"

// rowFinished reports whether the topic's row is a finished summary.
func (p *progRun) rowFinished() bool {
	return p.s.isFinished(p.th.ID) || (p.has && p.row.TurnKey == finishedTurnKey)
}

// startFresh forgets a finished summary row so that a new message is posted.
func (p *progRun) startFresh() {
	if p.has && p.rowFinished() {
		p.drop()
		p.has = false
		p.row = store.Progress{}
	}
}

func (p *progRun) show() {
	p.startFresh()
	if p.has {
		switch p.row.State {
		case store.ProgressShown:
			p.edit()
			return
		case store.ProgressUnknown, store.ProgressSending:
			return // never retried within the turn
		}
	}
	p.post(p.op.html, 0)
}

// post sends a new progress message and stores it. keepOld is the message ID
// of the message that a repost replaces (0 for a plain Show).
func (p *progRun) post(html string, keepOld int64) {
	now := p.s.now()
	row := store.Progress{ThreadID: p.th.ID, State: store.ProgressSending, StartedAt: now}
	if p.has {
		row.TurnKey, row.Headline, row.Rows = p.row.TurnKey, p.row.Headline, p.row.Rows
		if !p.row.StartedAt.IsZero() {
			row.StartedAt = p.row.StartedAt
		}
	}
	if keepOld == 0 {
		p.save(row)
	}
	sent, noted := p.s.noteProgressSend(p.bg, p.th, html)
	id, v, _ := p.s.sendText(p.ctx, p.th.ID, p.th.ChatID, p.th.MessageThreadID, html, true, true, nil)
	if noted && v == vUnknown {
		p.s.findLostProgress(sent)
	} else if noted {
		defer p.s.forgetProgressSend(p.bg, sent) // after the number is stored
	}
	switch v {
	case vOK:
		row.State, row.TGMessageID, row.EditedAt = store.ProgressShown, id, p.s.now()
		p.save(row)
		if keepOld != 0 {
			p.s.deleteMessage(p.th, keepOld)
		}
	case vUnknown:
		if keepOld != 0 {
			return // the old message is still there, and it gets the summary
		}
		row.State = store.ProgressUnknown
		p.save(row)
	case vRetry:
		if keepOld == 0 {
			if p.has {
				p.save(p.row)
			} else {
				p.drop()
			}
		}
		p.backoffOrDrop()
	case vBlocked:
		if keepOld == 0 {
			p.drop()
		}
	default: // topic gone or a clear refusal: no progress message this turn
		if keepOld == 0 {
			p.drop()
		}
	}
}

func (p *progRun) edit() {
	if !p.has || p.rowFinished() {
		return // the turn is over; its summary is final
	}
	switch p.row.State {
	case store.ProgressShown:
	case store.ProgressWaiting:
		p.post(p.op.html, 0)
		return
	default:
		return
	}
	v := p.editText(p.op.html)
	switch v {
	case vOK, vNotModified:
		p.row.EditedAt = p.s.now()
		p.save(p.row)
	case vEditGone:
		p.drop()
		p.has = false
		p.post(p.op.html, 0)
	case vRetry, vUnknown:
		p.backoffOrDrop()
	case vGone:
		p.drop()
	}
}

// editText edits the shown message, falling back to plain text when Telegram
// cannot parse the HTML.
func (p *progRun) editText(html string) verdict {
	e := telegram.EditMessageTextParams{ChatID: p.th.ChatID, MessageID: p.row.TGMessageID, Text: html, ParseMode: "HTML"}
	if p.s.token(p.ctx) != nil {
		return vUnknown
	}
	_, err := p.s.tg.EditMessageText(p.ctx, e)
	v := p.s.judge(err, p.th.ID)
	if v == vParse {
		e.ParseMode, e.Text = "", PlainFromHTML(html)
		if p.s.token(p.ctx) != nil {
			return vUnknown
		}
		_, err = p.s.tg.EditMessageText(p.ctx, e)
		v = p.s.judge(err, p.th.ID)
	}
	return v
}

func (p *progRun) repost() {
	p.startFresh()
	if !p.has || p.row.State == store.ProgressWaiting {
		p.post(p.op.html, 0)
		return
	}
	if p.row.State != store.ProgressShown {
		return
	}
	p.post(p.op.html, p.row.TGMessageID)
}

func (p *progRun) finish() {
	if !p.has {
		return
	}
	if p.row.State != store.ProgressShown {
		p.drop()
		return
	}
	switch p.editText(p.op.html) {
	case vOK, vNotModified:
		// Keep the row: a corrected summary may follow a late final answer.
		// The next Show for this topic starts a new message.
		p.row.EditedAt = p.s.now()
		p.row.TurnKey = finishedTurnKey
		p.save(p.row)
		p.s.setFinished(p.th.ID, true)
	case vRetry, vUnknown:
		if !p.backoffOrDrop() {
			p.drop()
		}
	case vBlocked:
		// Sending is paused; the row stays for the next run.
	default:
		p.drop()
	}
}

// remove deletes the progress message of the turn that is running and
// forgets its row. A kept summary belongs to an earlier turn and stays; a
// message whose send has an unknown outcome has no number to delete.
func (p *progRun) remove() {
	if !p.has || p.rowFinished() {
		return
	}
	if p.row.State == store.ProgressShown && p.row.TGMessageID != 0 {
		p.s.deleteMessage(p.th, p.row.TGMessageID)
	}
	p.drop()
}

// deleteMessage deletes a message as an idempotent job, retried with backoff.
func (s *Sender) deleteMessage(th store.Thread, messageID int64) {
	j := &job{prio: PriorityEdit}
	j.run = func(ctx context.Context, j *job) jobResult {
		if err := s.token(ctx); err != nil {
			return jobResult{}
		}
		switch s.judge(s.tg.DeleteMessage(ctx, th.ChatID, messageID), th.ID) {
		case vRetry, vUnknown:
			if h := s.takeHeld(); h > 0 {
				j.retryRequest = true
				return jobResult{retry: true, delay: h}
			}
			if j.attempts++; j.attempts < maxAttempts {
				j.retryRequest = true
				return jobResult{retry: true, delay: backoff(j.attempts - 1)}
			}
			s.log.Warn("delete: giving up", "thread", th.ID)
		case vFailed:
			s.log.Warn("delete refused", "thread", th.ID)
		}
		return jobResult{}
	}
	s.addJob(j)
}
