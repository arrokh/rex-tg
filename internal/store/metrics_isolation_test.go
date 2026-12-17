package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rex-tg/internal/metrics"
)

// Metrics locking/schema rejection must not share the delivery connection or
// mutate its schema, pending rows or deduplication state.
func TestMetricsDatabaseIsIndependentOfPendingDelivery(t *testing.T) {
	deliveryPath := filepath.Join(t.TempDir(), "state", "rex-tg.db")
	s, err := Open(deliveryPath)
	noErr(t, err)
	defer func() { s.Close() }()
	th, _ := topic(t, s, 101)
	id, _, err := s.Enqueue(ctx, item(th.ID, "metrics-isolation", "synthetic reply"))
	noErr(t, err)
	var before string
	noErr(t, s.db.QueryRow("SELECT group_concat(sql,';') FROM (SELECT sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name)").Scan(&before))
	path := filepath.Join(filepath.Dir(deliveryPath), "metrics.db")
	history, err := metrics.OpenStorage(path, "UTC")
	noErr(t, err)
	locker, err := sql.Open("sqlite", path)
	noErr(t, err)
	tx, err := locker.BeginTx(t.Context(), nil)
	noErr(t, err)
	_, err = tx.Exec("INSERT INTO metrics_metadata VALUES('test-lock','1')")
	noErr(t, err)
	at := time.Now().Truncate(5 * time.Minute)
	batch := metrics.Batch{Key: strings.Repeat("a", 32), Version: "dev", Start: at.UnixMilli(), End: at.Add(time.Minute).UnixMilli(), CoveredMS: 60000}
	if history.Write(t.Context(), batch) == nil {
		t.Fatal("expected locked metrics failure")
	}
	// A normal committed delivery succeeds while metrics still holds its lock.
	noErr(t, s.MarkPartSent(ctx, id, 0, 501))
	noErr(t, tx.Rollback())
	noErr(t, locker.Close())
	noErr(t, history.Close())
	next, _, err := s.Enqueue(ctx, item(th.ID, "metrics-pending", "pending across downgrade"))
	noErr(t, err)
	future, err := sql.Open("sqlite", path)
	noErr(t, err)
	_, err = future.Exec("PRAGMA user_version=2")
	noErr(t, err)
	noErr(t, future.Close())
	if _, err := metrics.OpenStorage(path, "UTC"); err == nil {
		t.Fatal("future metrics schema accepted")
	}
	// Reopen delivery while the sibling metrics schema remains too new.
	noErr(t, s.Close())
	s, err = Open(deliveryPath)
	noErr(t, err)
	row, err := s.OutboxRow(ctx, next)
	noErr(t, err)
	if row.State != OutboxPending {
		t.Fatal(row.State)
	}
	_, inserted, err := s.Enqueue(ctx, item(th.ID, "metrics-pending", "not inserted again"))
	noErr(t, err)
	if inserted {
		t.Fatal("lost delivery deduplication key")
	}
	var after string
	noErr(t, s.db.QueryRow("SELECT group_concat(sql,';') FROM (SELECT sql FROM sqlite_master WHERE sql IS NOT NULL ORDER BY name)").Scan(&after))
	if before != after || strings.Contains(after, "metrics_") {
		t.Fatal("metrics modified delivery schema")
	}
}
