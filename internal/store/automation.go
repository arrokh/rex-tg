package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"rex-tg/internal/automation"
	"rex-tg/internal/metrics"
)

const schemaV9 = `
CREATE TABLE automation (
  id TEXT PRIMARY KEY,
  owner INTEGER NOT NULL,
  revision INTEGER NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('draft','active','paused','finished','deleted')),
  next_due INTEGER,
  definition TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
) STRICT;
CREATE INDEX automation_due ON automation(state,next_due);
CREATE TABLE automation_run (
  id TEXT PRIMARY KEY,
  automation_id TEXT NOT NULL REFERENCES automation(id),
  revision INTEGER NOT NULL,
  occurrence TEXT NOT NULL,
  origin INTEGER NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('running','succeeded','failed','unknown','skipped','resolved')),
  started INTEGER NOT NULL,
  result TEXT NOT NULL DEFAULT '',
  UNIQUE (automation_id,occurrence)
) STRICT;
CREATE INDEX automation_inbox ON automation_run(origin,started);
CREATE TABLE automation_observation (
  automation_id TEXT PRIMARY KEY REFERENCES automation(id),
  revision INTEGER NOT NULL,
  generation TEXT NOT NULL,
  ready INTEGER NOT NULL CHECK (ready IN (0,1))
) STRICT;
CREATE TABLE automation_generation (
  automation_id TEXT NOT NULL REFERENCES automation(id),
  generation TEXT NOT NULL,
  ready INTEGER NOT NULL CHECK (ready IN (0,1)),
  PRIMARY KEY (automation_id,generation)
) STRICT;
`

// SaveAutomationDraft inserts a draft or replaces exactly the owner's known
// revision. An edit always returns the definition to draft.
func (s *Store) SaveAutomationDraft(ctx context.Context, d automation.Definition) (bool, error) {
	if err := d.Validate(); err != nil {
		return false, err
	}
	// Persist only the definition; callers cannot supply lifecycle state.
	d.State, d.Next = "", time.Time{}
	body, err := json.Marshal(d)
	if err != nil {
		return false, err
	}
	if d.Revision == 0 {
		return automationChanged(s.db.ExecContext(ctx, `INSERT OR IGNORE INTO automation(id,owner,revision,state,definition,created_at,updated_at)
VALUES(?,?,1,'draft',?,?,?)`, d.ID, d.Owner, string(body), s.now().UnixMilli(), s.now().UnixMilli()))
	}
	var saved bool
	err = s.tx(ctx, func(tx *sql.Tx) error {
		existing, err := getAutomation(ctx, tx, d.Owner, d.ID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil || existing.Revision != d.Revision || existing.State == automation.Deleted {
			return err
		}
		if existing.Origin != d.Origin || existing.Thread != d.Thread || existing.Runtime != d.Runtime {
			return errors.New("an automation cannot change its origin")
		}
		saved, err = automationChanged(tx.ExecContext(ctx, `UPDATE automation SET revision=revision+1,state='draft',next_due=NULL,definition=?,updated_at=?
WHERE id=? AND owner=? AND revision=?`, string(body), s.now().UnixMilli(), d.ID, d.Owner, d.Revision))
		return err
	})
	return saved && err == nil, err
}

func automationChanged(r sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

func getAutomation(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, owner int64, id string) (automation.Definition, error) {
	var revision int64
	var next sql.NullInt64
	var state, body string
	err := q.QueryRowContext(ctx, `SELECT revision,state,next_due,definition FROM automation WHERE id=? AND owner=?`,
		id, owner).Scan(&revision, &state, &next, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return automation.Definition{}, ErrNotFound
	}
	var d automation.Definition
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		return d, err
	}
	d.Owner, d.Revision, d.State, d.Next = owner, revision, state, time.Time{}
	if next.Valid {
		d.Next = time.UnixMilli(next.Int64).UTC()
	}
	return d, nil
}

func (s *Store) Automation(ctx context.Context, owner int64, id string) (automation.Definition, error) {
	return getAutomation(ctx, s.db, owner, id)
}

func automationDue(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

// EnableAutomation enables only the exact draft or paused revision.
// The admission module must check owner authorization and available resources
// before calling this method; this method does not grant them.
func (s *Store) EnableAutomation(ctx context.Context, owner int64, id string, revision int64, now time.Time) (bool, error) {
	return s.enableAutomation(ctx, owner, id, revision, now, nil)
}

// EnableEventAutomation enables an event revision and stores its source
// baseline in the same transaction, so the watcher cannot race approval.
func (s *Store) EnableEventAutomation(ctx context.Context, owner int64, id string, revision int64, now time.Time, baseline automation.Observation) (bool, error) {
	if !baseline.Valid() {
		return false, errors.New("invalid event baseline")
	}
	return s.enableAutomation(ctx, owner, id, revision, now, &baseline)
}

func (s *Store) enableAutomation(ctx context.Context, owner int64, id string, revision int64, now time.Time, baseline *automation.Observation) (bool, error) {
	var enabled bool
	err := s.tx(ctx, func(tx *sql.Tx) error {
		d, err := getAutomation(ctx, tx, owner, id)
		if err != nil {
			return err
		}
		if d.Revision != revision || (d.State != automation.Draft && d.State != automation.Paused) ||
			!d.Expires.IsZero() && !d.Expires.After(now) {
			return nil
		}
		// Resuming a paused item must not replay occurrences during pause.
		next := d.Trigger.Next(now)
		if d.Trigger.Kind == automation.Event {
			next = now
			if baseline != nil {
				next = now.Add(time.Duration(d.Trigger.Minutes) * time.Minute)
			}
		}
		if d.Trigger.Kind != automation.Event && next.IsZero() {
			return nil
		}
		if !d.Expires.IsZero() && !next.IsZero() && !next.Before(d.Expires) {
			return nil
		}
		enabled, err = automationChanged(tx.ExecContext(ctx, `UPDATE automation
SET state='active',next_due=?,revision=revision+1,updated_at=? WHERE id=? AND owner=? AND revision=?`, automationDue(next), now.UnixMilli(), id, owner, revision))
		if err != nil || !enabled || baseline == nil {
			return err
		}
		newRevision := revision + 1
		if _, err := tx.ExecContext(ctx, `INSERT INTO automation_observation(automation_id,revision,generation,ready) VALUES(?,?,?,?)
ON CONFLICT(automation_id) DO UPDATE SET revision=excluded.revision,generation=excluded.generation,ready=excluded.ready`,
			id, newRevision, baseline.Generation, baseline.Ready); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO automation_generation(automation_id,generation,ready) VALUES(?,?,?)
ON CONFLICT(automation_id,generation) DO UPDATE SET ready=excluded.ready`, id, baseline.Generation, baseline.Ready)
		return err
	})
	return enabled && err == nil, err
}

// StopAutomation pauses or deletes the expected revision. A running external
// action is not canceled by editing its definition.
func (s *Store) StopAutomation(ctx context.Context, owner int64, id string, revision int64, deleteItem bool) (bool, error) {
	if deleteItem {
		return automationChanged(s.db.ExecContext(ctx, `UPDATE automation SET state='deleted',next_due=NULL,revision=revision+1,updated_at=?
WHERE id=? AND owner=? AND revision=? AND state!='deleted'`, s.now().UnixMilli(), id, owner, revision))
	}
	return automationChanged(s.db.ExecContext(ctx, `UPDATE automation SET state='paused',next_due=NULL,revision=revision+1,updated_at=?
WHERE id=? AND owner=? AND revision=? AND state='active'`, s.now().UnixMilli(), id, owner, revision))
}

// ClaimClockRun records a launch intent and advances the cursor in one
// transaction. No caller starts external work when claimed is false.
func (s *Store) ClaimClockRun(ctx context.Context, owner int64, id string, revision int64, now time.Time) (run automation.Run, claimed bool, err error) {
	return s.claimClockRun(ctx, 0, false, owner, id, revision, now)
}

// ClaimClockRunIfOwnerChat is ClaimClockRun, but only while ownerChat is
// still the paired owner's chat, checked in the same transaction as the
// claim (the EnqueueIfOwnerChat pattern): an unpair committing between a
// caller's owner check and the claim leaves no claim row and does not
// advance the cursor. claimed is false, with no error, when the owner
// changed.
func (s *Store) ClaimClockRunIfOwnerChat(ctx context.Context, ownerChat, owner int64, id string, revision int64, now time.Time) (run automation.Run, claimed bool, err error) {
	return s.claimClockRun(ctx, ownerChat, true, owner, id, revision, now)
}

func (s *Store) claimClockRun(ctx context.Context, ownerChat int64, checkOwner bool, owner int64, id string, revision int64, now time.Time) (run automation.Run, claimed bool, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if checkOwner {
			paired, err := ownerChatStillPaired(ctx, tx, ownerChat)
			if err != nil || !paired {
				return err
			}
		}
		d, err := getAutomation(ctx, tx, owner, id)
		if err != nil || d.Revision != revision || d.State != automation.Active {
			return err
		}
		if !d.Expires.IsZero() && !d.Expires.After(now) {
			_, err = tx.ExecContext(ctx, `UPDATE automation SET state='finished',next_due=NULL,updated_at=? WHERE id=?`, now.UnixMilli(), id)
			return err
		}
		due, ok := d.Trigger.Advance(d.Next, now, d.Action == automation.Reminder)
		if !ok {
			return nil
		}
		run = automation.Run{
			ID: fmt.Sprintf("%s:%s", id, due.Key), Automation: id, Revision: revision,
			Occurrence: due.Key, Origin: d.Origin, State: due.State, Started: now,
		}
		var running bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_run WHERE automation_id=? AND state IN ('running','unknown'))`, id).Scan(&running); err != nil {
			return err
		}
		if running {
			run.State = automation.Skipped
		}
		claimed, err = automationChanged(tx.ExecContext(ctx, `INSERT OR IGNORE INTO automation_run
(id,automation_id,revision,occurrence,origin,state,started) VALUES(?,?,?,?,?,?,?)`,
			run.ID, id, revision, run.Occurrence, run.Origin, run.State, now.UnixMilli()))
		if err != nil {
			return err
		}
		state := automation.Active
		if due.Next.IsZero() || !d.Expires.IsZero() && !due.Next.Before(d.Expires) {
			state, due.Next = automation.Finished, time.Time{}
		}
		if state == automation.Finished {
			_, err = tx.ExecContext(ctx, `UPDATE automation SET state=?,next_due=?,updated_at=? WHERE id=?`, state, automationDue(due.Next), now.UnixMilli(), id)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE automation SET state=?,next_due=? WHERE id=?`, state, automationDue(due.Next), id)
		}
		return err
	})
	return run, claimed && err == nil, err
}

// SkipAutomationRun records why an admitted occurrence did not start work.
func (s *Store) SkipAutomationRun(ctx context.Context, id, result string) (bool, error) {
	if len(result) > 16000 {
		return false, errors.New("invalid automation run result")
	}
	return automationChanged(s.db.ExecContext(ctx, `UPDATE automation_run SET state='skipped',result=? WHERE id=? AND state IN ('running','skipped')`, result, id))
}

func (s *Store) CompleteAutomationRun(ctx context.Context, id, state, result string) (bool, error) {
	completed, _, err := s.CompleteAutomationRunForOrigin(ctx, 0, id, state, result, nil)
	return completed, err
}

// CompleteAutomationRunForOrigin stores the result and, when the exact source
// conversation still owns the target topic and that owner is still paired,
// enqueues its notice in the same transaction. A relink never redirects the
// result to the replacement agent, and a run that finishes after unpair (or
// after a different account paired) saves its result without queueing a
// notice to the old owner's topic.
func (s *Store) CompleteAutomationRunForOrigin(ctx context.Context, owner int64, id, state, result string, notice *OutboxItem) (completed, queued bool, err error) {
	if (state != automation.Succeeded && state != automation.Failed && state != automation.Unknown) || len(result) > 16000 {
		return false, false, errors.New("invalid automation run result")
	}
	var events []metrics.Event
	err = s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE automation_run SET state=?,result=? WHERE id=? AND state='running'`, state, result, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return err
		}
		completed = true
		if notice == nil || owner == 0 || notice.ThreadID <= 0 {
			return nil
		}
		var paired bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM kv WHERE key='owner_user_id' AND value=?)`, fmt.Sprint(owner)).Scan(&paired); err != nil {
			return err
		}
		if !paired {
			return nil
		}
		var current bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM automation_run r JOIN automation a ON a.id=r.automation_id
JOIN thread t ON t.id=? AND t.current_conversation_id=r.origin AND t.status IN ('live','offline')
JOIN conversation c ON c.id=r.origin AND c.thread_id=t.id
WHERE r.id=? AND a.owner=? AND r.origin=t.current_conversation_id)`, notice.ThreadID, id, owner).Scan(&current); err != nil {
			return err
		}
		if !current {
			return nil
		}
		_, queued, err = insertItem(ctx, tx, *notice, s.now(), s.schemaVersion >= 7, &events)
		return err
	})
	if err == nil {
		s.emitDeliveryMetrics(events)
	}
	return completed && err == nil, queued && err == nil, err
}

// ObserveAutomation stores a baseline or atomically claims a not-ready to
// ready transition. A new revision gets a new baseline, but a previously
// claimed generation does not run again. The caller validates source identity.
func (s *Store) ObserveAutomation(ctx context.Context, owner int64, id string, revision int64, sample automation.Observation, now time.Time) (run automation.Run, claimed bool, err error) {
	return s.observeAutomation(ctx, 0, false, owner, id, revision, sample, now)
}

// ObserveAutomationIfOwnerChat is ObserveAutomation, but only while
// ownerChat is still the paired owner's chat, checked in the same
// transaction as the observation and claim: after unpair it writes no
// baseline, poll time, or claim row. claimed is false, with no error,
// when the owner changed.
func (s *Store) ObserveAutomationIfOwnerChat(ctx context.Context, ownerChat, owner int64, id string, revision int64, sample automation.Observation, now time.Time) (run automation.Run, claimed bool, err error) {
	return s.observeAutomation(ctx, ownerChat, true, owner, id, revision, sample, now)
}

func (s *Store) observeAutomation(ctx context.Context, ownerChat int64, checkOwner bool, owner int64, id string, revision int64, sample automation.Observation, now time.Time) (run automation.Run, claimed bool, err error) {
	if !sample.Valid() {
		return run, false, errors.New("invalid automation observation")
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if checkOwner {
			paired, err := ownerChatStillPaired(ctx, tx, ownerChat)
			if err != nil || !paired {
				return err
			}
		}
		d, err := getAutomation(ctx, tx, owner, id)
		if err != nil || d.Revision != revision || d.State != automation.Active || d.Trigger.Kind != automation.Event {
			return err
		}
		if !d.Expires.After(now) {
			_, err := tx.ExecContext(ctx, `UPDATE automation SET state='finished',next_due=NULL,updated_at=? WHERE id=?`, now.UnixMilli(), id)
			return err
		}
		var old automation.Observation
		var oldRevision int64
		err = tx.QueryRowContext(ctx, `SELECT revision,generation,ready FROM automation_observation WHERE automation_id=?`,
			id).Scan(&oldRevision, &old.Generation, &old.Ready)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO automation_observation(automation_id,revision,generation,ready) VALUES(?,?,?,?)
ON CONFLICT(automation_id) DO UPDATE SET revision=excluded.revision,generation=excluded.generation,ready=excluded.ready`,
			id, revision, sample.Generation, sample.Ready)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE automation SET next_due=? WHERE id=? AND owner=? AND revision=?`,
			now.Add(time.Duration(d.Trigger.Minutes)*time.Minute).UnixMilli(), id, owner, revision); err != nil {
			return err
		}
		var generationSeen bool
		var priorReady int
		err = tx.QueryRowContext(ctx, `SELECT ready FROM automation_generation WHERE automation_id=? AND generation=?`, id, sample.Generation).Scan(&priorReady)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		generationSeen = err == nil
		if !generationSeen {
			_, err = tx.ExecContext(ctx, `INSERT INTO automation_generation(automation_id,generation,ready) VALUES(?,?,?)`, id, sample.Generation, sample.Ready)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE automation_generation SET ready=? WHERE automation_id=? AND generation=?`, sample.Ready, id, sample.Generation)
		}
		if err != nil {
			return err
		}
		if oldRevision != revision || !sample.Ready || generationSeen && priorReady != 0 {
			return nil
		}
		key := "event:" + d.Trigger.Source + ":" + sample.Generation
		run = automation.Run{ID: id + ":" + key, Automation: id, Revision: revision, Occurrence: key,
			Origin: d.Origin, State: automation.Running, Started: now}
		var running bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_run WHERE automation_id=? AND
(state IN ('running','unknown') OR started>?))`, id, now.Add(-time.Duration(d.Trigger.Minutes)*time.Minute).UnixMilli()).Scan(&running); err != nil {
			return err
		}
		if running {
			run.State = automation.Skipped
		}
		claimed, err = automationChanged(tx.ExecContext(ctx, `INSERT OR IGNORE INTO automation_run
(id,automation_id,revision,occurrence,origin,state,started) VALUES(?,?,?,?,?,?,?)`,
			run.ID, id, revision, key, run.Origin, run.State, now.UnixMilli()))
		return err
	})
	return run, claimed && err == nil, err
}

// AutomationInbox returns a bounded view for the exact owner/conversation,
// independent of what the topic currently points to. Authorization of the
// caller to act as that conversation is still required at the transport.
func (s *Store) AutomationInbox(ctx context.Context, owner, origin int64) ([]automation.Run, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.automation_id,r.revision,r.occurrence,r.state,r.started,r.result
FROM automation_run r JOIN automation a ON a.id=r.automation_id
WHERE a.owner=? AND r.origin=? AND r.state!='running'
ORDER BY r.started DESC,r.id DESC LIMIT 50`, owner, origin)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []automation.Run{}
	for rows.Next() {
		r := automation.Run{Origin: origin}
		var started int64
		if err := rows.Scan(&r.ID, &r.Automation, &r.Revision, &r.Occurrence, &r.State, &started, &r.Result); err != nil {
			return nil, err
		}
		r.Started = time.UnixMilli(started).UTC()
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// ResolveUnknownAutomationRun acknowledges uncertainty without replaying the
// occurrence. It releases the overlap guard for later occurrences.
func (s *Store) ResolveUnknownAutomationRun(ctx context.Context, owner int64, automationID string, revision int64, runID string) (bool, error) {
	return automationChanged(s.db.ExecContext(ctx, `UPDATE automation_run SET state=?,result=?
WHERE id=? AND automation_id=? AND revision<=? AND state=? AND automation_id IN (SELECT id FROM automation WHERE id=? AND owner=? AND revision=?)`,
		automation.Resolved, "Owner reviewed an unknown outcome. This occurrence was not retried.", runID, automationID, revision,
		automation.Unknown, automationID, owner, revision))
}

// RecoverAutomationRuns is called only during exclusive daemon startup.
func (s *Store) RecoverAutomationRuns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE automation_run SET state='unknown' WHERE state='running'`)
	return err
}

// AutomationDefinitions returns the owner's bounded automation list. Deleted
// definitions remain visible as audit records.
func (s *Store) AutomationDefinitions(ctx context.Context, owner int64) ([]automation.Definition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM automation WHERE owner=? ORDER BY state,id LIMIT 200`, owner)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make([]automation.Definition, 0, len(ids))
	for _, id := range ids {
		d, err := s.Automation(ctx, owner, id)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// DueAutomationDefinitions returns active definitions whose next poll or
// occurrence is due. The scheduler rechecks revisions when it claims work.
func (s *Store) DueAutomationDefinitions(ctx context.Context, owner int64, now time.Time) ([]automation.Definition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM automation WHERE owner=? AND state='active' AND next_due<=? ORDER BY next_due,id LIMIT 100`, owner, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := make([]automation.Definition, 0, len(ids))
	for _, id := range ids {
		d, err := s.Automation(ctx, owner, id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// DeferAutomationPoll backs off a source read error without changing its
// observation baseline or claiming an occurrence.
func (s *Store) DeferAutomationPoll(ctx context.Context, owner int64, id string, revision int64, now time.Time) error {
	return s.deferAutomationPoll(ctx, 0, false, owner, id, revision, now)
}

// DeferAutomationPollIfOwnerChat is DeferAutomationPoll, but only while
// ownerChat is still the paired owner's chat, checked in the same
// transaction: after unpair the poll state is left alone.
func (s *Store) DeferAutomationPollIfOwnerChat(ctx context.Context, ownerChat, owner int64, id string, revision int64, now time.Time) error {
	return s.deferAutomationPoll(ctx, ownerChat, true, owner, id, revision, now)
}

func (s *Store) deferAutomationPoll(ctx context.Context, ownerChat int64, checkOwner bool, owner int64, id string, revision int64, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if checkOwner {
			paired, err := ownerChatStillPaired(ctx, tx, ownerChat)
			if err != nil || !paired {
				return err
			}
		}
		d, err := getAutomation(ctx, tx, owner, id)
		if err != nil || d.Revision != revision || d.State != automation.Active || d.Trigger.Kind != automation.Event {
			return err
		}
		if !d.Expires.After(now) {
			_, err = tx.ExecContext(ctx, `UPDATE automation SET state='finished',next_due=NULL,updated_at=? WHERE id=? AND owner=? AND revision=?`,
				now.UnixMilli(), id, owner, revision)
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE automation SET next_due=? WHERE id=? AND owner=? AND revision=?`,
			now.Add(time.Duration(d.Trigger.Minutes)*time.Minute).UnixMilli(), id, owner, revision)
		return err
	})
}

// UnknownAutomationRun returns the unresolved run that blocks later
// occurrences, even when a newer skipped occurrence is the latest run.
func (s *Store) UnknownAutomationRun(ctx context.Context, owner int64, id string) (*automation.Run, error) {
	var run automation.Run
	var started int64
	err := s.db.QueryRowContext(ctx, `SELECT r.id,r.automation_id,r.revision,r.occurrence,r.origin,r.state,r.started,r.result
FROM automation_run r JOIN automation a ON a.id=r.automation_id
WHERE a.owner=? AND a.id=? AND r.state='unknown'
ORDER BY r.started DESC,r.id DESC LIMIT 1`, owner, id).Scan(
		&run.ID, &run.Automation, &run.Revision, &run.Occurrence, &run.Origin, &run.State, &started, &run.Result)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	run.Started = time.UnixMilli(started).UTC()
	return &run, nil
}

// AutomationRuns returns the newest run history for one owner-reviewed item.
func (s *Store) AutomationRuns(ctx context.Context, owner int64, id string, limit int) ([]automation.Run, error) {
	if limit < 1 || limit > 100 {
		return nil, errors.New("invalid automation history limit")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.automation_id,r.revision,r.occurrence,r.origin,r.state,r.started,r.result
FROM automation_run r JOIN automation a ON a.id=r.automation_id
WHERE a.owner=? AND a.id=? ORDER BY r.started DESC,r.id DESC LIMIT ?`, owner, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]automation.Run, 0, limit)
	for rows.Next() {
		var r automation.Run
		var started int64
		if err := rows.Scan(&r.ID, &r.Automation, &r.Revision, &r.Occurrence, &r.Origin, &r.State, &started, &r.Result); err != nil {
			return nil, err
		}
		r.Started = time.UnixMilli(started).UTC()
		out = append(out, r)
	}
	return out, rows.Err()
}
