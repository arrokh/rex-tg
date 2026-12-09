package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"rex-tg/internal/automation"
)

const schemaV9 = `
CREATE TABLE automation (
  id TEXT PRIMARY KEY,
  owner INTEGER NOT NULL,
  revision INTEGER NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('draft','active','paused','finished','deleted')),
  next_due INTEGER,
  definition TEXT NOT NULL
) STRICT;
CREATE INDEX automation_due ON automation(state,next_due);
CREATE TABLE automation_run (
  id TEXT PRIMARY KEY,
  automation_id TEXT NOT NULL REFERENCES automation(id),
  revision INTEGER NOT NULL,
  occurrence TEXT NOT NULL,
  origin INTEGER NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('running','succeeded','failed','unknown','skipped')),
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
		return automationChanged(s.db.ExecContext(ctx, `INSERT OR IGNORE INTO automation(id,owner,revision,state,definition)
VALUES(?,?,1,'draft',?)`, d.ID, d.Owner, string(body)))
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
		saved, err = automationChanged(tx.ExecContext(ctx, `UPDATE automation SET revision=revision+1,state='draft',next_due=NULL,definition=?
WHERE id=? AND owner=? AND revision=?`, string(body), d.ID, d.Owner, d.Revision))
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
		if d.Trigger.Kind != automation.Event && next.IsZero() {
			return nil
		}
		if !d.Expires.IsZero() && !next.IsZero() && !next.Before(d.Expires) {
			return nil
		}
		enabled, err = automationChanged(tx.ExecContext(ctx, `UPDATE automation
SET state='active',next_due=?,revision=revision+1 WHERE id=? AND owner=? AND revision=?`, automationDue(next), id, owner, revision))
		return err
	})
	return enabled && err == nil, err
}

// StopAutomation pauses or deletes the expected revision. A running external
// action is not canceled by editing its definition.
func (s *Store) StopAutomation(ctx context.Context, owner int64, id string, revision int64, deleteItem bool) (bool, error) {
	if deleteItem {
		return automationChanged(s.db.ExecContext(ctx, `UPDATE automation SET state='deleted',next_due=NULL,revision=revision+1
WHERE id=? AND owner=? AND revision=? AND state!='deleted'`, id, owner, revision))
	}
	return automationChanged(s.db.ExecContext(ctx, `UPDATE automation SET state='paused',next_due=NULL,revision=revision+1
WHERE id=? AND owner=? AND revision=? AND state='active'`, id, owner, revision))
}

// ClaimClockRun records a launch intent and advances the cursor in one
// transaction. No caller starts external work when claimed is false.
func (s *Store) ClaimClockRun(ctx context.Context, owner int64, id string, revision int64, now time.Time) (run automation.Run, claimed bool, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		d, err := getAutomation(ctx, tx, owner, id)
		if err != nil || d.Revision != revision || d.State != automation.Active {
			return err
		}
		if !d.Expires.IsZero() && !d.Expires.After(now) {
			_, err = tx.ExecContext(ctx, `UPDATE automation SET state='finished',next_due=NULL WHERE id=?`, id)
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
		_, err = tx.ExecContext(ctx, `UPDATE automation SET state=?,next_due=? WHERE id=?`, state, automationDue(due.Next), id)
		return err
	})
	return run, claimed && err == nil, err
}

func (s *Store) CompleteAutomationRun(ctx context.Context, id, state, result string) (bool, error) {
	if (state != automation.Succeeded && state != automation.Failed && state != automation.Unknown) || len(result) > 16000 {
		return false, errors.New("invalid automation run result")
	}
	return automationChanged(s.db.ExecContext(ctx, `UPDATE automation_run SET state=?,result=? WHERE id=? AND state='running'`,
		state, result, id))
}

// ObserveAutomation stores a baseline or atomically claims a not-ready to
// ready transition. A new revision gets a new baseline, but a previously
// claimed generation does not run again. The caller validates source identity.
func (s *Store) ObserveAutomation(ctx context.Context, owner int64, id string, revision int64, sample automation.Observation, now time.Time) (run automation.Run, claimed bool, err error) {
	if !sample.Valid() {
		return run, false, errors.New("invalid automation observation")
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		d, err := getAutomation(ctx, tx, owner, id)
		if err != nil || d.Revision != revision || d.State != automation.Active || d.Trigger.Kind != automation.Event {
			return err
		}
		if !d.Expires.After(now) {
			_, err := tx.ExecContext(ctx, `UPDATE automation SET state='finished',next_due=NULL WHERE id=?`, id)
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
		if err != nil || oldRevision != revision || !sample.Ready || old.Ready || old.Generation != sample.Generation {
			return err
		}
		key := "event:" + d.Trigger.Source + ":" + sample.Generation
		run = automation.Run{ID: id + ":" + key, Automation: id, Revision: revision, Occurrence: key,
			Origin: d.Origin, State: automation.Running, Started: now}
		var running bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM automation_run WHERE automation_id=? AND
(state IN ('running','unknown') OR started>?))`, id, now.Add(-time.Minute).UnixMilli()).Scan(&running); err != nil {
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

// RecoverAutomationRuns is called only during exclusive daemon startup.
func (s *Store) RecoverAutomationRuns(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE automation_run SET state='unknown' WHERE state='running'`)
	return err
}
