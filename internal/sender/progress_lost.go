package sender

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"rex-tg/internal/store"
	"rex-tg/internal/telegram"
)

// A progress message whose send got no answer can be in the chat, but its
// number is not known: nothing edits or deletes it, and it says "Working…" for
// good. So the send is noted first, with the newest message number known then,
// and the note goes when the answer comes. A note that stays, also after a
// crash, leads to a search: the lost message has one of the numbers after it
// that rex-tg has not seen. Forwarding a message returns its text and its
// author without changing it, but not its topic. A message of the bot with
// exactly the text of the progress message and an unknown number is a lost one,
// of this topic or of another, so it is deleted and never used again.

// LostProgressPrefix starts the store keys of the noted sends. Unpair deletes
// them: nothing is searched in the chat of an earlier owner.
const LostProgressPrefix = "progress_send:"

const (
	// maxLostNumbers is how many unknown numbers are looked at.
	maxLostNumbers = 5
	// maxLostForwards is how many forwards may get no answer. Each can leave a
	// copy in the topic.
	maxLostForwards = 3
	// lostProgressAge is how long a bot can delete a message, with a margin.
	lostProgressAge = 47 * time.Hour
)

type progressSend struct {
	Thread int64  `json:"thread"`
	Floor  int64  `json:"floor"` // the newest message number known before the send
	Text   string `json:"text"`
	At     int64  `json:"at"` // Unix milliseconds
	// Delete are messages that are still to be deleted: copies that the search
	// made, and lost messages that it found.
	Delete []int64 `json:"delete,omitempty"`
	Failed int     `json:"failed,omitempty"` // forwards without an answer

	stored string // the value in the store
	gone   bool   // rex-tg unpair deleted the note: the search must end
}

func (r progressSend) key() string { return fmt.Sprintf("%s%d:%d", LostProgressPrefix, r.Thread, r.At) }

// saveSearch keeps the state of a search, unless its note is gone.
func (s *Sender) saveSearch(ctx context.Context, r *progressSend) {
	b, err := json.Marshal(r)
	if err != nil || r.gone {
		return
	}
	ok, err := s.st.UpdateKVIf(ctx, r.key(), r.stored, map[string]string{r.key(): string(b)}, nil)
	switch {
	case err != nil:
		s.log.Warn("progress: keep the search", "thread", r.Thread, "err", err)
	case !ok:
		r.gone = true
	default:
		r.stored = string(b)
	}
}

// noteProgressSend notes a send that starts now. ok is false when the lost
// message could not be found again: no number is known yet.
func (s *Sender) noteProgressSend(ctx context.Context, th store.Thread, html string) (r progressSend, ok bool) {
	floor, known, err := s.st.MaxMessage(ctx, th.ChatID)
	if err != nil || !known {
		return r, false
	}
	r = progressSend{Thread: th.ID, Floor: floor, Text: PlainFromHTML(html), At: s.now().UnixMilli()}
	b, err := json.Marshal(r)
	if err == nil {
		err = s.st.Set(ctx, r.key(), string(b))
	}
	if err != nil {
		s.log.Warn("progress: note the send", "thread", th.ID, "err", err)
		return r, false
	}
	r.stored = string(b)
	return r, true
}

func (s *Sender) forgetProgressSend(ctx context.Context, r progressSend) {
	if err := s.st.Delete(ctx, r.key()); err != nil && ctx.Err() == nil {
		s.log.Warn("progress: forget the send", "thread", r.Thread, "err", err)
	}
}

// recoverLostProgress starts the searches that a stop or a crash left.
func (s *Sender) recoverLostProgress(ctx context.Context) error {
	keys, err := s.st.KeysWithPrefix(ctx, LostProgressPrefix)
	if err != nil {
		return fmt.Errorf("sender: recover lost progress: %w", err)
	}
	for _, key := range keys {
		v, ok, err := s.st.Get(ctx, key)
		if err != nil {
			return fmt.Errorf("sender: recover lost progress: %w", err)
		}
		var r progressSend
		if !ok || json.Unmarshal([]byte(v), &r) != nil || r.key() != key {
			_ = s.st.Delete(ctx, key)
			continue
		}
		r.stored = v
		s.findLostProgress(r)
	}
	return nil
}

// findLostProgress searches for the message once the network had time to
// recover and the user's own messages are fetched (see checkPart).
func (s *Sender) findLostProgress(r progressSend) {
	j := &job{prio: PriorityEdit, notBefore: s.now().Add(s.checkDelay)}
	var since time.Time
	j.run = func(ctx context.Context, j *job) jobResult {
		if since.IsZero() {
			since = s.now()
		}
		return s.searchLostProgress(ctx, j, &r, since)
	}
	if err := s.addJob(j); err != nil {
		s.log.Warn("progress: search not started", "thread", r.Thread, "err", err) // the next start does it
	}
}

func (s *Sender) searchLostProgress(ctx context.Context, j *job, r *progressSend, since time.Time) jobResult {
	ctx = telegram.WithSource(ctx, "delivery_check")
	bg := context.WithoutCancel(ctx)
	th, err := s.st.Thread(ctx, r.Thread)
	if err != nil {
		if ctx.Err() == nil {
			s.forgetProgressSend(bg, *r)
		}
		return jobResult{}
	}
	if _, ok, err := s.st.Get(ctx, r.key()); err == nil && !ok {
		return jobResult{} // unpaired meanwhile
	}
	if s.now().Sub(time.UnixMilli(r.At)) > lostProgressAge {
		s.forgetProgressSend(bg, *r)
		return jobResult{}
	}
	if res, ok := s.deleteFound(ctx, j, th, r); !ok { // what an earlier try left
		return res
	}
	if s.polled != nil && !s.polled(since) {
		// A number that is not known can still be a message of the user.
		return jobResult{retry: ctx.Err() == nil, delay: 2 * time.Second}
	}
	looked := map[int64]bool{}
	for {
		id, more, err := s.nextUnseen(ctx, th.ChatID, r.Floor, looked)
		if err != nil {
			return jobResult{retry: ctx.Err() == nil, delay: time.Second}
		}
		if !more {
			break
		}
		looked[id] = true
		if s.token(ctx) != nil {
			return jobResult{} // stopping; the next start searches again
		}
		m, err := s.tg.ForwardMessage(ctx, th.ChatID, th.MessageThreadID, id)
		switch telegram.Classify(err) {
		case telegram.ClassNone:
		case telegram.ClassRateLimited, telegram.ClassNotSent:
			return s.retryLost(j, err)
		case telegram.ClassBadRequest:
			continue // there is no such message, or it is a service message
		default:
			if ctx.Err() != nil {
				return jobResult{} // stopping; the next start searches again
			}
			if r.Failed++; telegram.Classify(err) == telegram.ClassUnknownOutcome && r.Failed < maxLostForwards {
				s.saveSearch(bg, r)
				return jobResult{retry: true, delay: s.checkDelay}
			}
			// The topic is gone, or too many forwards got no answer.
			s.log.Info("progress: search for a lost message ended", "thread", r.Thread, "class", telegram.Classify(err).String())
			s.forgetProgressSend(bg, *r)
			return jobResult{}
		}
		r.Delete = append(r.Delete, m.MessageID) // the copy
		if m.Text == r.Text && m.ForwardOrigin.FromBot() {
			r.Delete = append(r.Delete, id)
			s.log.Info("progress: found a lost message", "thread", r.Thread)
		}
		s.saveSearch(bg, r) // first: a stop must not leave the copy
		if res, ok := s.deleteFound(ctx, j, th, r); !ok {
			return res
		}
		if r.gone {
			return jobResult{}
		}
	}
	s.forgetProgressSend(bg, *r)
	return jobResult{}
}

// nextUnseen returns the first unknown message number after floor that was not
// looked at. The numbers are read again each time: a copy that a stopped search
// made shows up once a newer message is known. The lost message can be newer
// than all known ones, behind numbers that cannot be forwarded.
func (s *Sender) nextUnseen(ctx context.Context, chatID, floor int64, looked map[int64]bool) (id int64, more bool, err error) {
	if len(looked) >= maxLostNumbers {
		return 0, false, nil
	}
	newest, _, err := s.st.MaxMessage(ctx, chatID)
	if err != nil {
		return 0, false, err
	}
	ids, err := s.st.UnseenMessages(ctx, chatID, floor, newest+maxLostNumbers+1, maxLostNumbers+1)
	if err != nil {
		return 0, false, err
	}
	for _, id := range ids {
		if !looked[id] {
			return id, true, nil
		}
	}
	return 0, false, nil
}

// deleteFound deletes the messages in r.Delete. When ok is false, the search
// ends here with the result: it goes on later.
func (s *Sender) deleteFound(ctx context.Context, j *job, th store.Thread, r *progressSend) (res jobResult, ok bool) {
	bg := context.WithoutCancel(ctx)
	for len(r.Delete) > 0 {
		if s.token(ctx) != nil {
			return jobResult{}, false
		}
		id := r.Delete[0]
		err := s.tg.DeleteMessage(ctx, th.ChatID, id)
		switch telegram.Classify(err) {
		case telegram.ClassRateLimited, telegram.ClassNotSent, telegram.ClassUnknownOutcome:
			if ctx.Err() != nil {
				return jobResult{}, false // the next start goes on
			}
			return s.retryLost(j, err), false // a delete is safe to repeat
		}
		// Deleted, gone already, or refused for good. Its number is known now:
		// the check of an answer must not take it for the answer.
		if err := s.st.NoteMessage(bg, th.ChatID, id, s.now()); err != nil {
			s.log.Warn("progress: note a deleted message", "thread", r.Thread, "err", err)
		}
		r.Delete = r.Delete[1:]
		s.saveSearch(bg, r)
	}
	return jobResult{}, true
}

// retryLost waits after a request that changed nothing or is safe to repeat.
func (s *Sender) retryLost(j *job, err error) jobResult {
	if telegram.IsRateLimited(err) {
		s.pauseFor(err)
	}
	j.attempts++
	j.retryRequest = true
	return jobResult{retry: true, delay: max(s.takeHeld(), backoff(min(j.attempts-1, 6)))}
}
