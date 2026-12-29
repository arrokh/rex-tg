// Package sender is the only component that writes to Telegram. It delivers
// outbox parts in order, keeps progress messages, and owns the shared rate
// budget and the priorities of design sections 9.1 to 9.3.
//
// One goroutine (Run) performs every request, one at a time. That keeps the
// rule "one request in flight per topic" trivially true and makes the budget
// exact. Message text and tokens are never logged.
package sender

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
)

// Priority orders work when the rate budget is short. A lower value goes first.
type Priority int

// Priorities, from most to least important (design section 9.3).
const (
	// PriorityAnswer is for outbox answers and notices.
	PriorityAnswer Priority = iota
	// PriorityAlert is for permission prompts and questions.
	PriorityAlert
	// PriorityNewProgress is for new progress messages (Show, Repost).
	PriorityNewProgress
	// PriorityEdit is for progress edits and finishes.
	PriorityEdit
	// PriorityTyping is for "typing…" actions. They are dropped when the budget is short.
	PriorityTyping
	// PriorityDraft is for drafts of text that an agent is writing
	// (sendMessageDraft). They go last; a newer draft makes an older one moot.
	PriorityDraft
)

// EventKind says what an Event reports.
type EventKind int

// Event kinds.
const (
	// ThreadGone: Telegram says the topic does not exist. The daemon closes it.
	ThreadGone EventKind = iota + 1
	// Blocked: the user blocked the bot. Sending stops until Run restarts.
	Blocked
	// Conflict: a call reported another poller for the same token.
	Conflict
	// PartUnknown: an outbox part may or may not have arrived.
	PartUnknown
)

// Event is a fact the daemon must act on.
type Event struct {
	Kind     EventKind
	ThreadID int64
	OutboxID int64
	Part     int
}

// ProgressKind is the operation of a ProgressOp.
type ProgressKind int

// Progress operations.
const (
	// Show posts the progress message (an Edit when it is already shown).
	Show ProgressKind = iota + 1
	// Edit changes the text of the progress message.
	Edit
	// Repost posts a new progress message, then deletes the old one.
	Repost
	// Finish edits the progress message a last time and forgets it.
	Finish
	// Remove deletes the progress message of a turn and forgets it.
	Remove
)

// ProgressOp is one change to a topic's progress message.
type ProgressOp struct {
	Kind ProgressKind
	HTML string
}

// Errors returned by Call.
var (
	// ErrBlocked means the bot is blocked by the user and sending is paused.
	ErrBlocked = errors.New("sender: bot is blocked")
	// ErrStopped means Run ended before the call could run.
	ErrStopped = errors.New("sender: stopped")
)

// Options configures a Sender.
type Options struct {
	// RatePerSecond is the refill rate of the budget (default 1).
	RatePerSecond float64
	// Burst is the size of the budget (default 5).
	Burst int
	// Now is the clock (default time.Now).
	Now func() time.Time
	// Sleep waits for d or until ctx ends (default: a real timer). Tests inject
	// a fake that advances their clock.
	Sleep func(ctx context.Context, d time.Duration) error
	// Logger receives diagnostics, never message text (nil discards).
	Logger *slog.Logger
	// CheckDelay is how long after a part's unknown outcome its arrival is
	// checked (default 60 s; see checkPart).
	CheckDelay time.Duration
	// Markup gives the buttons of a text part that are not the sender's own,
	// or nil (nil Markup: none). It is called when the part is sent.
	Markup func(p store.Part) *telegram.InlineKeyboardMarkup
	// Keyboard gives the reply keyboard of an HTML or plain text part that
	// has no buttons, or nil (nil Keyboard: none). It is called when the
	// part is sent. An edit cannot change or remove a reply keyboard, so
	// such a part should not be edited later.
	Keyboard func(p store.Part) *telegram.ReplyKeyboardMarkup
	// PolledSince tells whether a getUpdates call finished at or after t,
	// so that every message the user sent before t has its number in the
	// store. The check of an unknown part waits for it (nil: no wait).
	PolledSince func(t time.Time) bool
	// EditsPerMinute is the chat-wide budget of progress edits (default 20,
	// burst 3). Telegram punishes a chat that gets many edits, and progress
	// edits are most of the requests. An edit over the budget waits and
	// merges with newer edits of its topic. After a 429 from Telegram the
	// budget runs at half its rate for an hour.
	EditsPerMinute float64
}

const (
	maxAttempts  = 6
	backoffBase  = time.Second
	backoffCap   = 30 * time.Second
	netDownCap   = 3 * time.Second // longest pause after a request that never left the machine
	idlePoll     = 2 * time.Second
	eventBufSize = 256
	editBurst    = 3         // progress edits that may go out at once
	slowAfter429 = time.Hour // how long the edit budget runs at half rate after a 429
)

// Sender writes to Telegram.
type Sender struct {
	// Bounded, process-local telemetry owned by the send loop.
	recentAttempts [128]partAttempt
	nextAttempt    int
	inflight       atomic.Int64 // requests to Telegram under way (execute)
	st             *store.Store
	tg             *telegram.Client
	now            func() time.Time
	sleep          func(ctx context.Context, d time.Duration) error
	log            *slog.Logger
	checkDelay     time.Duration
	markup         func(store.Part) *telegram.InlineKeyboardMarkup
	keyboard       func(store.Part) *telegram.ReplyKeyboardMarkup
	polled         func(time.Time) bool

	events chan Event
	wake   chan struct{}

	mu       sync.Mutex
	bucket   bucket
	edits    bucket // budget of progress edits, on top of bucket
	editRate float64
	// slowUntil ends the hour of half-rate edits that follows a 429.
	slowUntil time.Time
	jobs      []*job
	prog      map[int64][]*progOp
	seq       uint64
	blocked   bool
	stopped   bool
	finished  map[int64]bool // topics whose progress row holds a finished summary
	gone      map[int64]bool
	served    map[int64]uint64
	// reactionMu serializes the durable desired value and the in-memory
	// generation so concurrent updates cannot persist out of order.
	reactionMu sync.Mutex
	// reactions holds the newest reaction per message. An older reaction
	// that has not been sent yet is skipped, so a message always ends with
	// the newest one, also when an older one waits for a retry.
	reactions map[[2]int64]uint64
	reactGen  uint64
	// netFails counts requests in a row that never left this machine; it
	// sets the pause before the next try (see netDown).
	netFails int
	// held is the time left of a hold (telegram.HoldAfter) that the
	// running work met; execute makes that work wait for it.
	held time.Duration
	// partHold keeps a topic's outbox parts back until the hold that one of
	// them met has ended.
	partHold map[int64]time.Time
}

// New returns a Sender. Call Run to start it.
func New(st *store.Store, tg *telegram.Client, opt Options) *Sender {
	if opt.RatePerSecond <= 0 {
		opt.RatePerSecond = 1
	}
	if opt.Burst <= 0 {
		opt.Burst = 5
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Sleep == nil {
		opt.Sleep = realSleep
	}
	if opt.Logger == nil {
		opt.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opt.CheckDelay <= 0 {
		opt.CheckDelay = 60 * time.Second
	}
	if opt.EditsPerMinute <= 0 {
		opt.EditsPerMinute = 20
	}
	return &Sender{
		st: st, tg: tg, now: opt.Now, sleep: opt.Sleep, log: opt.Logger, checkDelay: opt.CheckDelay, markup: opt.Markup, keyboard: opt.Keyboard, polled: opt.PolledSince,
		events:    make(chan Event, eventBufSize),
		wake:      make(chan struct{}, 1),
		bucket:    newBucket(opt.RatePerSecond, opt.Burst, opt.Now()),
		edits:     newBucket(opt.EditsPerMinute/60, editBurst, opt.Now()),
		editRate:  opt.EditsPerMinute / 60,
		prog:      map[int64][]*progOp{},
		gone:      map[int64]bool{},
		finished:  map[int64]bool{},
		served:    map[int64]uint64{},
		partHold:  map[int64]time.Time{},
		reactions: map[[2]int64]uint64{},
	}
}

func realSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Events returns the channel of events. If nobody reads it, events are dropped
// once its buffer is full.
func (s *Sender) Events() <-chan Event { return s.events }

func (s *Sender) emit(ev Event) {
	select {
	case s.events <- ev:
	default:
		s.log.Warn("sender event dropped", "kind", ev.Kind, "thread", ev.ThreadID)
	}
}

// Wake tells the sender that new outbox rows exist.
func (s *Sender) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// job is a one-off request: a Call, a reaction, typing, or a delete.
type job struct {
	prio         Priority
	seq          uint64
	notBefore    time.Time
	attempts     int
	retryRequest bool
	typing       bool
	run          func(ctx context.Context, j *job) jobResult
	done         chan error
}

type jobResult struct {
	retry bool
	delay time.Duration
	err   error
}

func (s *Sender) addJob(j *job) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return ErrStopped
	}
	if s.blocked {
		s.mu.Unlock()
		return ErrBlocked
	}
	s.seq++
	j.seq = s.seq
	s.jobs = append(s.jobs, j)
	s.mu.Unlock()
	s.Wake()
	return nil
}

// Call runs fn with the Telegram client once the budget allows, in the order of
// prio, and returns fn's error. A 429 answer pauses the budget and runs fn
// again. Use it for topics, alerts, and callback answers.
func (s *Sender) Call(prio Priority, fn func(ctx context.Context, tg *telegram.Client) error) error {
	return s.call(prio, fn, true)
}

// Settle waits until the work queued so far with prio or a higher priority had
// its turn. While Telegram holds the chat, nothing gets a turn, so it waits for
// the end of the hold. It sends nothing to Telegram.
func (s *Sender) Settle(prio Priority) error {
	j := &job{prio: prio, done: make(chan error, 1)}
	j.run = func(ctx context.Context, _ *job) jobResult {
		if err := s.token(ctx); err != nil {
			return jobResult{err: err}
		}
		// A held topic starts again a moment after the hold: partHold is
		// counted from when the refusal came back.
		h, _ := s.tg.CurrentHold()
		until := h.Until
		s.mu.Lock()
		for _, t := range s.partHold {
			if t.After(until) {
				until = t
			}
		}
		s.mu.Unlock()
		if w := until.Sub(s.now()); w > 0 {
			return jobResult{retry: true, delay: w}
		}
		return jobResult{}
	}
	if err := s.addJob(j); err != nil {
		return err
	}
	return <-j.done
}

// TryEdit spends one request from the same budget as Call. The caller owns
// retries so a later attempt can recompute the current board or topic name.
func (s *Sender) TryEdit(fn func(context.Context, *telegram.Client) error) error {
	return s.call(PriorityEdit, fn, false)
}

func (s *Sender) call(prio Priority, fn func(context.Context, *telegram.Client) error, retry bool) error {
	j := &job{prio: prio, done: make(chan error, 1)}
	j.run = func(ctx context.Context, j *job) jobResult {
		if err := s.token(ctx); err != nil {
			return jobResult{err: err}
		}
		err := fn(j.requestContext(ctx), s.tg)
		switch telegram.Classify(err) {
		case telegram.ClassNone:
			s.netUp()
		case telegram.ClassUnknownOutcome:
			if telegram.IsRateLimited(err) {
				s.pauseFor(err) // honor the wait without replaying fn
			}
		case telegram.ClassRateLimited:
			// Pairing updates the optional command menu outside the chat
			// limit. The client enforces that method's own cooldown.
			var api *telegram.APIError
			if errors.As(err, &api) && api.Method == "setMyCommands" {
				return jobResult{err: err}
			}
			s.pauseFor(err)
			if !retry {
				s.takeHeld()
				return jobResult{err: err}
			}
			if heldErr(err) {
				// Typing, a draft, or the answer to a button press is worth
				// nothing an hour later (Telegram drops a button's answer
				// after seconds). Other work waits for the end of the hold
				// (execute), without using its attempts.
				if j.prio >= PriorityTyping || api.Method == "answerCallbackQuery" {
					s.takeHeld()
					return jobResult{err: err}
				}
				j.retryRequest = true
				return jobResult{retry: true}
			}
			if j.attempts++; j.attempts < maxAttempts {
				j.retryRequest = true
				return jobResult{retry: true, delay: backoff(j.attempts - 1)}
			}
		case telegram.ClassNotSent:
			s.netDown()
			if j.attempts++; retry && j.attempts < maxAttempts {
				j.retryRequest = true
				return jobResult{retry: true}
			}
		case telegram.ClassBlocked:
			s.block(0)
		case telegram.ClassConflict:
			s.emit(Event{Kind: Conflict})
		}
		return jobResult{err: err}
	}
	if err := s.addJob(j); err != nil {
		return err
	}
	return <-j.done
}

// React sets a reaction on a message. It waits for budget; errors are logged.
// A newer reaction for the same message replaces an older one that was not
// sent yet.
func (s *Sender) React(chatID, messageID int64, emoji string) {
	r := store.PendingReaction{ChatID: chatID, MessageID: messageID, Emoji: emoji, UpdatedAt: s.now()}
	s.reactionMu.Lock()
	defer s.reactionMu.Unlock()
	if err := s.st.SavePendingReaction(context.Background(), r); err != nil {
		s.log.Warn("save pending reaction", "chat", chatID, "message", messageID, "err", err)
	}
	s.queueReaction(r)
}

func (s *Sender) queueReaction(r store.PendingReaction) {
	key := [2]int64{r.ChatID, r.MessageID}
	s.mu.Lock()
	s.reactGen++
	gen := s.reactGen
	s.reactions[key] = gen
	s.mu.Unlock()
	j := &job{prio: PriorityNewProgress}
	j.run = func(ctx context.Context, j *job) jobResult {
		if !s.reactionCurrent(key, gen) {
			return jobResult{} // a newer reaction for this message is queued
		}
		if s.now().Sub(r.UpdatedAt) > store.PendingReactionRetention {
			s.finishReaction(ctx, key, gen, r)
			return jobResult{}
		}
		if err := s.token(ctx); err != nil {
			return jobResult{err: err}
		}
		if !s.reactionCurrent(key, gen) {
			return jobResult{}
		}
		err := s.tg.SetMessageReaction(ctx, r.ChatID, r.MessageID, r.Emoji)
		v := s.judge(err, 0)
		retry := (v == vRetry || v == vUnknown) && (heldErr(err) || j.attempts+1 < maxAttempts)
		if retry {
			// Reactions are idempotent. A long hold defers the desired
			// reaction without spending attempts.
			if heldErr(err) {
				j.retryRequest = true
				return jobResult{retry: true}
			}
			j.attempts++
			j.retryRequest = true
			return jobResult{retry: true, delay: backoff(j.attempts - 1)}
		}
		if v != vOK {
			s.log.Warn("reaction failed", "chat", r.ChatID, "message", r.MessageID, "verdict", v, "class", telegram.Classify(err).String())
		}
		s.finishReaction(ctx, key, gen, r)
		return jobResult{}
	}
	if err := s.addJob(j); err != nil {
		s.log.Warn("queue reaction", "chat", r.ChatID, "message", r.MessageID, "err", err)
		return
	}
}

func (s *Sender) finishReaction(ctx context.Context, key [2]int64, gen uint64, r store.PendingReaction) {
	if err := s.st.DeletePendingReaction(ctx, r); err != nil {
		s.log.Warn("delete pending reaction", "chat", r.ChatID, "message", r.MessageID, "err", err)
	}
	s.mu.Lock()
	if s.reactions[key] == gen {
		delete(s.reactions, key)
	}
	s.mu.Unlock()
}

// reactionCurrent reports whether gen is still the newest reaction for key.
func (s *Sender) reactionCurrent(key [2]int64, gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reactions[key] == gen
}

// Typing shows "typing…" in a topic. It is dropped when no budget is free.
func (s *Sender) Typing(chatID, threadID int64) {
	s.mu.Lock()
	if s.blocked || !s.bucket.available(s.now()) {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	j := &job{prio: PriorityTyping, typing: true}
	j.run = func(ctx context.Context, j *job) jobResult {
		if err := s.token(ctx); err != nil {
			return jobResult{err: err}
		}
		err := s.tg.SendChatAction(ctx, chatID, threadID, "typing")
		if v := s.judge(err, 0); v != vOK {
			s.log.Debug("typing failed", "thread", threadID, "verdict", v)
		}
		return jobResult{}
	}
	s.addJob(j)
}

// Run sends until ctx ends. A blocked bot pauses sending until Run is called
// again.
func (s *Sender) Run(ctx context.Context) error {
	s.mu.Lock()
	s.blocked = false
	s.stopped = false
	// An expired persisted hold can still have a backlog at startup.
	h, _ := s.tg.CurrentHold()
	s.bucket.recoverAt(h.Until)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.stopped = true
		s.mu.Unlock()
		s.drain(ErrStopped)
	}()

	for ctx.Err() == nil {
		w := s.pick(ctx)
		switch w.kind {
		case wBlocked:
			s.drain(ErrBlocked)
			s.idle(ctx)
		case wNone:
			if w.until.IsZero() {
				s.idle(ctx)
			} else {
				s.sleepOrWake(ctx, w.until.Sub(s.now()))
			}
		default:
			s.mu.Lock()
			wait := s.bucket.wait(s.now())
			s.mu.Unlock()
			if wait > 0 {
				if w.kind == wJob && w.job.typing {
					s.removeJob(w.job)
					continue
				}
				s.sleepOrWake(ctx, wait)
				continue
			}
			s.execute(ctx, w)
		}
	}
	return nil
}

func (s *Sender) idle(ctx context.Context) {
	t := time.NewTimer(idlePoll)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-s.wake:
	case <-t.C:
	}
}

// sleepOrWake sleeps for d, but returns early when new work is signalled.
func (s *Sender) sleepOrWake(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		_ = s.sleep(cctx, d)
		close(done)
	}()
	select {
	case <-done:
	case <-s.wake:
	case <-ctx.Done():
	}
	cancel()
	<-done
}

// token waits until the budget has a request to spend, and spends it.
func (s *Sender) token(ctx context.Context) error {
	for {
		s.mu.Lock()
		w := s.bucket.reserve(s.now())
		s.mu.Unlock()
		if w <= 0 {
			return nil
		}
		if err := s.sleep(ctx, w); err != nil {
			return err
		}
	}
}

func (s *Sender) pauseBucket(d time.Duration) {
	s.mu.Lock()
	s.bucket.pause(s.now(), d)
	s.bucket.recoverAt(s.bucket.pausedUntil)
	s.mu.Unlock()
}

// pauseFor pauses the budget for the retry_after of a 429 error. A long
// wait holds the chat (telegram.HoldAfter): the client refuses every request
// that posts to it until the wait ends, without asking Telegram. Each piece
// of work that meets the hold waits for its end (execute) instead of trying
// again and again; nothing it does reaches Telegram meanwhile.
func (s *Sender) pauseFor(err error) {
	var api *telegram.APIError
	isAPI := errors.As(err, &api)
	if !isAPI || !api.Local {
		// A 429 from Telegram slows the edits down. The client's own
		// refusals during a hold do not move the hour on.
		s.mu.Lock()
		s.slowUntil = s.now().Add(slowAfter429)
		s.mu.Unlock()
	}
	if isAPI && api.Held {
		// Use the client's deadline. Adding retry_after again after
		// logging/persisting the hold would leave a burst window.
		hold, _ := s.tg.CurrentHold()
		s.mu.Lock()
		s.held = max(s.held, api.RetryAfter)
		s.bucket.recoverAt(hold.Until)
		s.mu.Unlock()
		return
	}
	d := time.Second
	if api != nil && api.RetryAfter > 0 {
		d = api.RetryAfter
	}
	s.pauseBucket(d)
}

// editWait returns how long until a progress edit may run (0 = now). It
// spends nothing. The caller holds s.mu.
func (s *Sender) editWait(now time.Time) time.Duration {
	s.edits.refill(now) // up to now at the old rate
	rate := s.editRate
	if now.Before(s.slowUntil) {
		rate /= 2
	}
	s.edits.rate = rate
	return s.edits.wait(now)
}

// heldErr reports a 429 whose method the client holds.
func heldErr(err error) bool {
	var api *telegram.APIError
	return errors.As(err, &api) && api.Code == 429 && api.Held
}

// takeHeld returns and clears the hold that the running work met.
func (s *Sender) takeHeld() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.held
	s.held = 0
	return h
}

// netDown pauses the budget after a request that never left this machine,
// longer each time in a row (up to netDownCap), so a network outage is not
// hammered but a queued reply goes out within seconds after the network
// returns. Nothing was posted, so the request is tried again after the pause.
func (s *Sender) netDown() {
	s.mu.Lock()
	s.netFails++
	s.bucket.pause(s.now(), min(backoff(s.netFails-1), netDownCap))
	s.mu.Unlock()
}

// netUp resets the backoff of netDown once Telegram answers again.
func (s *Sender) netUp() {
	s.mu.Lock()
	s.netFails = 0
	s.mu.Unlock()
}

// block pauses all sending until Run restarts.
func (s *Sender) block(threadID int64) {
	s.mu.Lock()
	already := s.blocked
	s.blocked = true
	s.mu.Unlock()
	if !already {
		s.emit(Event{Kind: Blocked, ThreadID: threadID})
	}
}

func (s *Sender) threadGone(threadID int64) {
	s.mu.Lock()
	first := !s.gone[threadID]
	s.gone[threadID] = true
	delete(s.prog, threadID)
	s.mu.Unlock()
	if first {
		s.emit(Event{Kind: ThreadGone, ThreadID: threadID})
	}
}

// drain fails every queued job with err and forgets queued progress work.
func (s *Sender) drain(err error) {
	s.mu.Lock()
	jobs := s.jobs
	s.jobs = nil
	if err == ErrBlocked {
		s.prog = map[int64][]*progOp{}
	}
	s.mu.Unlock()
	for _, j := range jobs {
		if j.done != nil {
			j.done <- err
		}
	}
}

func (s *Sender) removeJob(j *job) {
	s.mu.Lock()
	for i, x := range s.jobs {
		if x == j {
			s.jobs = append(s.jobs[:i:i], s.jobs[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
}

type workKind int

const (
	wNone workKind = iota
	wBlocked
	wPart
	wJob
	wProg
)

type work struct {
	kind  workKind
	part  store.Part
	job   *job
	tid   int64
	until time.Time // wNone: the earliest time deferred work becomes ready
}

// pick chooses the most important ready work.
func (s *Sender) pick(ctx context.Context) work {
	s.mu.Lock()
	blocked := s.blocked
	s.mu.Unlock()
	if blocked {
		return work{kind: wBlocked}
	}
	parts, err := s.st.NextParts(ctx)
	if err != nil && ctx.Err() == nil {
		s.log.Warn("outbox read failed", "err", err)
	}
	now := s.now()

	s.mu.Lock()
	defer s.mu.Unlock()
	var best work
	bestPrio, bestSeq := Priority(1<<30), uint64(0)
	var until time.Time
	deferTo := func(t time.Time) {
		if until.IsZero() || t.Before(until) {
			until = t
		}
	}
	consider := func(w work, prio Priority, seq uint64) {
		if best.kind == wNone || prio < bestPrio || (prio == bestPrio && seq < bestSeq) {
			best, bestPrio, bestSeq = w, prio, seq
		}
	}
	var part *store.Part
	for i, q := range parts {
		if t, ok := s.partHold[q.ThreadID]; ok {
			if t.After(now) {
				deferTo(t)
				continue
			}
			delete(s.partHold, q.ThreadID)
		}
		if part == nil || s.served[q.ThreadID] < s.served[part.ThreadID] {
			part = &parts[i]
		}
	}
	if part != nil {
		consider(work{kind: wPart, part: *part}, PriorityAnswer, 0)
	}
	for _, j := range s.jobs {
		if j.notBefore.After(now) {
			deferTo(j.notBefore)
			continue
		}
		consider(work{kind: wJob, job: j}, j.prio, j.seq)
	}
	for tid, q := range s.prog {
		if len(q) == 0 {
			continue
		}
		op := q[0]
		if op.notBefore.After(now) {
			deferTo(op.notBefore)
			continue
		}
		if op.kind == Edit {
			if w := s.editWait(now); w > 0 {
				deferTo(now.Add(w))
				continue
			}
		}
		prio := PriorityEdit
		if op.kind == Show || op.kind == Repost {
			prio = PriorityNewProgress
		}
		consider(work{kind: wProg, tid: tid}, prio, op.seq)
	}
	if best.kind == wNone {
		best.until = until
		return best
	}
	// Do not spend the budget on work when a deferred item is due sooner than
	// the budget refills; that only matters for ordering, so keep it simple.
	if best.kind == wPart {
		s.seq++
		s.served[best.part.ThreadID] = s.seq
	}
	return best
}

// Idle reports whether no request to Telegram is under way, so a stop now
// cuts no send in half.
func (s *Sender) Idle() bool { return s.inflight.Load() == 0 }

func (s *Sender) execute(ctx context.Context, w work) {
	s.inflight.Add(1)
	defer s.inflight.Add(-1)
	s.takeHeld()
	switch w.kind {
	case wPart:
		s.sendPart(ctx, w.part)
		if h := s.takeHeld(); h > 0 {
			// The chat is held: the topic's parts wait for the end of the hold.
			s.mu.Lock()
			s.partHold[w.part.ThreadID] = s.now().Add(h)
			s.mu.Unlock()
		}
	case wJob:
		s.removeJob(w.job)
		res := w.job.run(w.job.requestContext(ctx), w.job)
		if res.retry {
			res.delay = max(res.delay, s.takeHeld())
			w.job.notBefore = s.now().Add(res.delay)
			s.mu.Lock()
			s.jobs = append(s.jobs, w.job)
			s.mu.Unlock()
			return
		}
		if w.job.done != nil {
			w.job.done <- res.err
		}
	case wProg:
		s.mu.Lock()
		q := s.prog[w.tid]
		var op *progOp
		if len(q) > 0 {
			op = q[0]
			s.prog[w.tid] = q[1:]
			if len(q) == 1 {
				delete(s.prog, w.tid)
			}
		}
		if op != nil && op.kind == Edit {
			now := s.now()
			s.editWait(now)
			s.edits.reserve(now)
		}
		s.mu.Unlock()
		if op != nil {
			s.runProgress(ctx, w.tid, op)
		}
		s.takeHeld() // a requeue took it, or the operation ended
	}
}

func (j *job) requestContext(ctx context.Context) context.Context {
	if j.retryRequest {
		return telegram.WithRetry(ctx)
	}
	return ctx
}

func backoff(attempts int) time.Duration {
	d := backoffBase << min(attempts, 10)
	return min(d, backoffCap)
}

// bucket is a token bucket with a pause for 429 answers.
type bucket struct {
	rate, burst, tokens float64
	last, pausedUntil   time.Time
	restart             time.Time // first reservation after a wait cannot use saved burst credit
}

func newBucket(rate float64, burst int, now time.Time) bucket {
	return bucket{rate: rate, burst: float64(burst), tokens: float64(burst), last: now}
}

func (b *bucket) refill(now time.Time) {
	if now.After(b.last) {
		b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
		b.last = now
	}
	if !b.restart.IsZero() && !now.Before(b.restart) {
		// A pause must not grant extra credit at very low refill rates.
		b.tokens, b.restart = min(1, b.tokens), time.Time{}
	}
}

// wait returns how long until one request may run (0 = now). It spends nothing.
func (b *bucket) wait(now time.Time) time.Duration {
	b.refill(now)
	if now.Before(b.pausedUntil) {
		return b.pausedUntil.Sub(now)
	}
	if b.tokens >= 1-1e-9 {
		return 0
	}
	return time.Duration((1 - b.tokens) / b.rate * float64(time.Second))
}

func (b *bucket) available(now time.Time) bool { return b.wait(now) == 0 }

// reserve spends one request and returns 0, or returns the wait and spends nothing.
func (b *bucket) reserve(now time.Time) time.Duration {
	if w := b.wait(now); w > 0 {
		return w
	}
	b.tokens = max(0, b.tokens-1)
	return 0
}

func (b *bucket) pause(now time.Time, d time.Duration) {
	if until := now.Add(d); until.After(b.pausedUntil) {
		b.pausedUntil = until
	}
}

// A chat hold still permits local refusals and unheld methods. Reset
// burst credit on release without blocking that work during the hold.
func (b *bucket) recoverAt(until time.Time) {
	if until.After(b.restart) {
		b.restart = until
	}
}
