package metrics

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

const maxVersionHistory = 200

type storedHistory struct {
	start    int64
	versions []VersionHistory
}

type snapshotReader struct{ tx *sql.Tx }

// readSnapshot runs read in one read transaction on a separate read-only
// connection. A long analysis so never makes the metrics writer wait.
func (s *Storage) readSnapshot(ctx context.Context, read func(snapshotReader) error) error {
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("metrics: begin history read: %w", err)
	}
	defer tx.Rollback()
	return read(snapshotReader{tx})
}

func (r snapshotReader) history(ctx context.Context) (storedHistory, error) {
	var h storedHistory
	if err := r.tx.QueryRowContext(ctx, `SELECT coalesce(min(start_ms),0) FROM metrics_batch_key`).Scan(&h.start); err != nil {
		return h, fmt.Errorf("metrics: read collection start: %w", err)
	}
	// Detail orders the versions that ran last on the same day.
	rows, err := r.tx.QueryContext(ctx, `SELECT version,min(day_start_ms),max(day_end_ms),sum(covered_ms)
		FROM metrics_daily LEFT JOIN (SELECT version,max(end_ms) AS seen FROM metrics_detail GROUP BY version) USING (version)
		GROUP BY version ORDER BY max(day_end_ms) DESC,max(seen) DESC,version DESC LIMIT ?`, maxVersionHistory)
	if err != nil {
		return h, fmt.Errorf("metrics: read versions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v VersionHistory
		if err := rows.Scan(&v.Version, &v.FirstDay, &v.LastDay, &v.CoveredMS); err != nil {
			return h, fmt.Errorf("metrics: scan version: %w", err)
		}
		h.versions = append(h.versions, v)
	}
	if err := rows.Err(); err != nil {
		return h, fmt.Errorf("metrics: read versions: %w", err)
	}
	return h, nil
}

// rows streams overlapping records at one resolution, so that a year of
// history is never held in memory at once.
func (r snapshotReader) rows(ctx context.Context, from, to int64, daily bool, use func(Batch) error) error {
	query := `SELECT start_ms,end_ms,covered_ms,version,poll_ms,zone,counts_json
		FROM metrics_detail WHERE start_ms < ? AND end_ms > ? ORDER BY start_ms,end_ms LIMIT ?`
	if daily {
		query = `SELECT day_start_ms,day_end_ms,covered_ms,version,poll_ms,zone,counts_json
			FROM metrics_daily WHERE day_start_ms < ? AND day_end_ms > ? ORDER BY day_start_ms,version,poll_ms,zone LIMIT ?`
	}
	rows, err := r.tx.QueryContext(ctx, query, to, from, maxStorageRows+1)
	if err != nil {
		return fmt.Errorf("metrics: read history: %w", err)
	}
	defer rows.Close()
	for n := 0; rows.Next(); n++ {
		if n == maxStorageRows {
			return ErrTooLarge
		}
		var b Batch
		var raw sql.RawBytes
		if err := rows.Scan(&b.Start, &b.End, &b.CoveredMS, &b.Version, &b.PollMS, &b.Zone, &raw); err != nil {
			return fmt.Errorf("metrics: scan history: %w", err)
		}
		if err := json.Unmarshal(raw, &b.Counts); err != nil {
			return fmt.Errorf("metrics: decode history: %w", err)
		}
		if err := use(b); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("metrics: read history: %w", err)
	}
	return nil
}
