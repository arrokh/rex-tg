package metrics

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	storageSchemaVersion      = 3
	metricsBusyTimeoutMS      = 250
	maxStorageRows            = 20000
	maxIncidentEvents         = 20000
	maxIncidentEventsPerBatch = 64
	bucketMaxMS               = int64(5 * time.Minute / time.Millisecond)
	detailRetention           = 30 * 24 * time.Hour
	dailyRetention            = 365 * 24 * time.Hour
)

var (
	errStorageKeyReuse = errors.New("metrics: batch key reused with different data")
	errStorageOverlap  = errors.New("metrics: batch interval overlaps stored data")
	versionPattern     = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,128}$`)
)

const storageSchema = `
CREATE TABLE metrics_metadata (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
) STRICT;
CREATE TABLE metrics_batch_key (
  key TEXT PRIMARY KEY,
  day_end_ms INTEGER NOT NULL,
  start_ms INTEGER NOT NULL,
  end_ms INTEGER NOT NULL,
  payload_hash BLOB NOT NULL CHECK(length(payload_hash) = 32),
  CHECK(end_ms > start_ms),
  CHECK(end_ms - start_ms <= 300000)
) STRICT;
CREATE INDEX metrics_batch_interval ON metrics_batch_key(start_ms, end_ms);
CREATE TABLE metrics_detail (
  key TEXT PRIMARY KEY,
  version TEXT NOT NULL,
  poll_ms INTEGER NOT NULL CHECK(poll_ms >= 0),
  zone TEXT NOT NULL,
  start_ms INTEGER NOT NULL,
  end_ms INTEGER NOT NULL,
  covered_ms INTEGER NOT NULL CHECK(covered_ms >= 0 AND covered_ms <= end_ms - start_ms),
  counts_json TEXT NOT NULL CHECK(json_valid(counts_json)),
  CHECK(end_ms > start_ms),
  CHECK(end_ms - start_ms <= 300000)
) STRICT;
CREATE INDEX metrics_detail_overlap ON metrics_detail(start_ms, end_ms);
CREATE TABLE metrics_daily (
  day_start_ms INTEGER NOT NULL,
  day_end_ms INTEGER NOT NULL,
  version TEXT NOT NULL,
  poll_ms INTEGER NOT NULL CHECK(poll_ms >= 0),
  zone TEXT NOT NULL,
  covered_ms INTEGER NOT NULL CHECK(covered_ms >= 0),
  counts_json TEXT NOT NULL CHECK(json_valid(counts_json)),
  PRIMARY KEY(day_start_ms, version, poll_ms, zone),
  CHECK(day_end_ms > day_start_ms)
) STRICT;
CREATE INDEX metrics_daily_overlap ON metrics_daily(day_start_ms, day_end_ms);
CREATE TABLE metrics_incident_event (
  batch_key TEXT NOT NULL,
  ordinal INTEGER NOT NULL CHECK(ordinal >= 0 AND ordinal < 64),
  at_ms INTEGER NOT NULL,
  since_ms INTEGER NOT NULL CHECK(since_ms >= 0),
  until_ms INTEGER NOT NULL CHECK(until_ms >= 0),
  category TEXT NOT NULL CHECK(category IN ('network','telegram_429','method_cooldown','chat_hold','delivery_unknown','other')),
  state TEXT NOT NULL CHECK(state IN ('opened','extended','resolved','observed','other')),
  method TEXT NOT NULL CHECK(length(method) <= 64),
  count INTEGER NOT NULL CHECK(count > 0),
  version TEXT NOT NULL,
  poll_ms INTEGER NOT NULL CHECK(poll_ms >= 0),
  zone TEXT NOT NULL,
  PRIMARY KEY(batch_key, ordinal)
) STRICT, WITHOUT ROWID;
CREATE INDEX metrics_incident_time ON metrics_incident_event(at_ms, category, state);
`

// Storage is an independently versioned, private SQLite database for bounded
// dashboard aggregates. Detail is retained for 30 days and local-day rollups
// for 365 days; delivery state is never stored here.
type Storage struct {
	db     *sql.DB
	reader *sql.DB // read-only, for analysis
	zone   *time.Location
}

// OpenStorage opens the absolute SQLite filename, applying an optional IANA
// timezone override. The named system timezone is captured once as the default
// and retained separately, so removing an override restores that default.
func OpenStorage(path, zone string) (*Storage, error) {
	return openStorage(path, zone, detectSystemZone)
}

func openStorage(path, zone string, detect func() (string, error)) (*Storage, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("metrics: storage path must be absolute")
	}
	var override *time.Location
	var err error
	if zone != "" {
		override, err = loadReportingZone(zone)
		if err != nil {
			return nil, fmt.Errorf("metrics: invalid reporting timezone: %w", err)
		}
	}

	path = filepath.Clean(path)
	if err := secureStorageDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if err := secureStorageFile(path); err != nil {
		return nil, err
	}

	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", metricsBusyTimeoutMS))
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "wal_autocheckpoint(1000)")
	u := url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("metrics: open storage: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("metrics: connect storage: %w", err)
	}
	if err := migrateStorage(context.Background(), db); err != nil {
		_ = db.Close()
		return nil, err
	}
	defaultZone, err := storedDefaultZone(context.Background(), db, detect, override)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if override != nil {
		defaultZone = override
	}
	q = url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", metricsBusyTimeoutMS))
	q.Add("_pragma", "query_only(1)")
	u.RawQuery = q.Encode()
	reader, err := sql.Open("sqlite", u.String())
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("metrics: open storage reader: %w", err)
	}
	reader.SetMaxOpenConns(1)
	reader.SetMaxIdleConns(1)
	return &Storage{db: db, reader: reader, zone: defaultZone}, nil
}

// Zone returns the effective reporting timezone for this open handle.
func (s *Storage) Zone() *time.Location { return s.zone }

// Close closes the independent metrics database.
func (s *Storage) Close() error { return errors.Join(s.reader.Close(), s.db.Close()) }

// Write atomically stores an immutable batch and updates its local-day rollup.
// Replaying a committed key is a no-op; reusing it for changed data or writing
// an overlapping covered interval is rejected. Batch counters are content-free
// and each interval must be no longer than five minutes.
func (s *Storage) Write(ctx context.Context, b Batch) error {
	b, countsJSON, loc, err := s.normalizeBatch(b)
	if err != nil {
		return err
	}
	dayStart, dayEnd := reportingDay(b.Start, loc)
	hash, err := batchHash(b, countsJSON)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("metrics: begin batch write: %w", err)
	}
	defer tx.Rollback()

	var oldHash []byte
	err = tx.QueryRowContext(ctx, `SELECT payload_hash FROM metrics_batch_key WHERE key=?`, b.Key).Scan(&oldHash)
	if err == nil {
		if !bytes.Equal(oldHash, hash[:]) {
			return errStorageKeyReuse
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("metrics: read batch key: %w", err)
	}

	var overlap int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM metrics_batch_key WHERE start_ms < ? AND end_ms > ? LIMIT 1`, b.End, b.Start).Scan(&overlap)
	if err == nil {
		return errStorageOverlap
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("metrics: check batch interval: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO metrics_batch_key(key,day_end_ms,start_ms,end_ms,payload_hash)
		VALUES(?,?,?,?,?)`, b.Key, dayEnd, b.Start, b.End, hash[:]); err != nil {
		return fmt.Errorf("metrics: store batch key: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO metrics_detail(key,version,poll_ms,zone,start_ms,end_ms,covered_ms,counts_json)
		VALUES(?,?,?,?,?,?,?,?)`, b.Key, b.Version, b.PollMS, b.Zone, b.Start, b.End, b.CoveredMS, countsJSON); err != nil {
		return fmt.Errorf("metrics: store detail: %w", err)
	}
	if err := addDaily(ctx, tx, b, dayStart, dayEnd, countsJSON); err != nil {
		return fmt.Errorf("metrics: update daily rollup: %w", err)
	}
	for ordinal, event := range b.IncidentEvents {
		if _, err := tx.ExecContext(ctx, `INSERT INTO metrics_incident_event(
			batch_key,ordinal,at_ms,since_ms,until_ms,category,state,method,count,version,poll_ms,zone)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, b.Key, ordinal, event.AtMS, event.SinceMS, event.UntilMS, event.Category, event.State, event.Method, event.Count, b.Version, b.PollMS, b.Zone); err != nil {
			return fmt.Errorf("metrics: store incident event: %w", err)
		}
	}
	if len(b.IncidentEvents) > 0 {
		var incidentCount int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM metrics_incident_event`).Scan(&incidentCount); err != nil {
			return fmt.Errorf("metrics: count incident events: %w", err)
		}
		if incidentCount > maxIncidentEvents {
			if _, err := tx.ExecContext(ctx, `DELETE FROM metrics_incident_event
				WHERE (batch_key,ordinal) NOT IN (
					SELECT batch_key,ordinal FROM metrics_incident_event
					ORDER BY at_ms DESC,batch_key DESC,ordinal DESC LIMIT ?)
				`, maxIncidentEvents); err != nil {
				return fmt.Errorf("metrics: bound incident events: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("metrics: commit batch: %w", err)
	}
	return nil
}

// Read returns overlapping records at exactly one resolution. Detail reads do
// not include rollups; daily reads return only full reporting-day rollups.
// Results preserve version, poll configuration, and timezone attribution.
func (s *Storage) ReadIncidentEvents(ctx context.Context, from, to time.Time) ([]IncidentEvent, error) {
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return nil, ErrRange
	}
	rows, err := s.db.QueryContext(ctx, `SELECT at_ms,since_ms,until_ms,category,state,method,count
		FROM metrics_incident_event WHERE at_ms >= ? AND at_ms < ?
		ORDER BY at_ms,batch_key,ordinal LIMIT ?`, from.UnixMilli(), to.UnixMilli(), maxIncidentEvents+1)
	if err != nil {
		return nil, fmt.Errorf("metrics: read incident events: %w", err)
	}
	defer rows.Close()
	out := make([]IncidentEvent, 0)
	for rows.Next() {
		var event IncidentEvent
		if err := rows.Scan(&event.AtMS, &event.SinceMS, &event.UntilMS, &event.Category, &event.State, &event.Method, &event.Count); err != nil {
			return nil, fmt.Errorf("metrics: scan incident event: %w", err)
		}
		if len(out) == maxIncidentEvents {
			return nil, ErrRange
		}
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("metrics: read incident events: %w", err)
	}
	return out, nil
}

func (s *Storage) Read(ctx context.Context, from, to time.Time, daily bool) ([]Batch, error) {
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return nil, ErrRange
	}
	fromMS, toMS := from.UnixMilli(), to.UnixMilli()
	if toMS <= fromMS {
		return nil, ErrRange
	}

	var query string
	if daily {
		query = `SELECT day_start_ms,day_end_ms,covered_ms,version,poll_ms,zone,counts_json
			FROM metrics_daily WHERE day_start_ms < ? AND day_end_ms > ?
			ORDER BY day_start_ms,version,poll_ms,zone LIMIT ?`
	} else {
		query = `SELECT start_ms,end_ms,covered_ms,key,version,poll_ms,zone,counts_json
			FROM metrics_detail WHERE start_ms < ? AND end_ms > ?
			ORDER BY start_ms,end_ms,key LIMIT ?`
	}
	rows, err := s.db.QueryContext(ctx, query, toMS, fromMS, maxStorageRows+1)
	if err != nil {
		return nil, fmt.Errorf("metrics: read storage: %w", err)
	}
	defer rows.Close()

	out := make([]Batch, 0)
	for rows.Next() {
		var b Batch
		var raw string
		if daily {
			err = rows.Scan(&b.Start, &b.End, &b.CoveredMS, &b.Version, &b.PollMS, &b.Zone, &raw)
		} else {
			err = rows.Scan(&b.Start, &b.End, &b.CoveredMS, &b.Key, &b.Version, &b.PollMS, &b.Zone, &raw)
		}
		if err != nil {
			return nil, fmt.Errorf("metrics: scan storage: %w", err)
		}
		if len(out) == maxStorageRows {
			return nil, ErrRange
		}
		if err := json.Unmarshal([]byte(raw), &b.Counts); err != nil {
			return nil, fmt.Errorf("metrics: decode stored counts: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("metrics: read storage rows: %w", err)
	}
	return out, nil
}

// Maintenance prunes detail older than 30 days, daily rollups and incident
// events older than 365 days, and the corresponding idempotency receipts in one bounded transaction.
// Daily rollups are maintained transactionally by Write, so rerunning this
// method cannot double-count a batch.
func (s *Storage) Maintenance(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		return ErrRange
	}
	detailCutoff := now.UTC().Add(-detailRetention).UnixMilli()
	dailyCutoff := now.UTC().Add(-dailyRetention).UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("metrics: begin maintenance: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM metrics_detail WHERE end_ms <= ?`, detailCutoff); err != nil {
		return fmt.Errorf("metrics: prune detail: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM metrics_daily WHERE day_end_ms <= ?`, dailyCutoff); err != nil {
		return fmt.Errorf("metrics: prune daily rollups: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM metrics_batch_key WHERE day_end_ms <= ?`, dailyCutoff); err != nil {
		return fmt.Errorf("metrics: prune batch keys: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM metrics_incident_event WHERE at_ms <= ?`, dailyCutoff); err != nil {
		return fmt.Errorf("metrics: prune incident events: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("metrics: commit maintenance: %w", err)
	}
	return nil
}

// Add merges the additive counters and keeps the greatest values for maxima
// and last-observed timestamps. It mutates only the receiver.
func (c *Counts) Add(other Counts) {
	if c == nil {
		return
	}
	c.mergeHistogramSchema(other)
	c.Uncovered.add(other.Uncovered)
	c.Attempts = addCounter(c.Attempts, other.Attempts)
	c.Polls = addCounter(c.Polls, other.Polls)
	c.Responses = addCounter(c.Responses, other.Responses)
	c.Initial = addCounter(c.Initial, other.Initial)
	c.Retries = addCounter(c.Retries, other.Retries)
	c.Fallback = addCounter(c.Fallback, other.Fallback)
	c.Refused = addCounter(c.Refused, other.Refused)
	c.Switches = addCounter(c.Switches, other.Switches)
	c.Limits = addCounter(c.Limits, other.Limits)
	c.Outages = addCounter(c.Outages, other.Outages)
	c.Recoveries = addCounter(c.Recoveries, other.Recoveries)
	c.LatencyMS = addCounter(c.LatencyMS, other.LatencyMS)
	c.ActivityCoveredMS = addCounter(c.ActivityCoveredMS, other.ActivityCoveredMS)
	c.Matched.CoveredMS = addCounter(c.Matched.CoveredMS, other.Matched.CoveredMS)
	c.Matched.NonPollAttempts = addCounter(c.Matched.NonPollAttempts, other.Matched.NonPollAttempts)
	c.Matched.CompletedTurns = addCounter(c.Matched.CompletedTurns, other.Matched.CompletedTurns)
	c.Matched.ProgressAttempts = addCounter(c.Matched.ProgressAttempts, other.Matched.ProgressAttempts)
	c.Matched.Polls = addCounter(c.Matched.Polls, other.Matched.Polls)
	c.Matched.PollOnlyCoveredMS = addCounter(c.Matched.PollOnlyCoveredMS, other.Matched.PollOnlyCoveredMS)
	c.Matched.ActiveCoveredMS = addCounter(c.Matched.ActiveCoveredMS, other.Matched.ActiveCoveredMS)
	c.Matched.BoardEditAttempts = addCounter(c.Matched.BoardEditAttempts, other.Matched.BoardEditAttempts)
	for i := range c.Latency {
		c.Latency[i] = addCounter(c.Latency[i], other.Latency[i])
	}
	if other.MaxRetryMS > c.MaxRetryMS {
		c.MaxRetryMS = other.MaxRetryMS
	}
	if other.LastOutage > c.LastOutage {
		c.LastOutage = other.LastOutage
	}
	if other.LastRecovery > c.LastRecovery {
		c.LastRecovery = other.LastRecovery
	}
	if other.CooldownUntil > c.CooldownUntil {
		c.CooldownUntil = other.CooldownUntil
	}
	addCountMap(&c.Outcomes, other.Outcomes)
	addCountMap(&c.Network, other.Network)
	addCountMap(&c.Routes, other.Routes)
	addCountMap(&c.Sources, other.Sources)
	addCountMap(&c.RetrySources, other.RetrySources)
	addCountMap(&c.FallbackSources, other.FallbackSources)
	addCountMap(&c.LimitSources, other.LimitSources)
	addCountMap(&c.Delivery, other.Delivery)
	addRuntimeActivity(&c.Activity, other.Activity)
	addCountMap(&c.Board, other.Board)
}

// alignCoverage derives the components that hourly rates and ratios need
// from one batch. Only a single batch has them; a rollup adds them up.
func (c *Counts) alignCoverage(coveredMS, spanMS int64) {
	c.Matched = matchedCounts(*c, coveredMS, spanMS)
	c.Uncovered = TrafficCounts{}
	if coveredMS == 0 {
		c.Uncovered = trafficCounts(*c)
	}
}

// mergeHistogramSchema marks a sum of samples with different bucket edges.
func (c *Counts) mergeHistogramSchema(other Counts) {
	switch {
	case c.HistogramSchema == other.HistogramSchema || !other.hasDurationSamples():
	case !c.hasDurationSamples():
		c.HistogramSchema = other.HistogramSchema
	default:
		c.HistogramSchema = mixedHistograms
	}
}

func (c Counts) hasDurationSamples() bool {
	if c.Latency != [8]int64{} {
		return true
	}
	for _, runtime := range c.Activity {
		if runtime.TurnDurationSamples > 0 || runtime.ToolDurationSamples > 0 {
			return true
		}
	}
	return false
}

func addRuntimeActivity(dst *map[string]RuntimeActivity, src map[string]RuntimeActivity) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[string]RuntimeActivity, len(src))
	}
	for runtime, value := range src {
		current := (*dst)[runtime]
		current.Started = addCounter(current.Started, value.Started)
		current.TurnDurationMS = addCounter(current.TurnDurationMS, value.TurnDurationMS)
		current.TurnDurationSamples = addCounter(current.TurnDurationSamples, value.TurnDurationSamples)
		current.VisibleAnswers = addCounter(current.VisibleAnswers, value.VisibleAnswers)
		current.VisibleParts = addCounter(current.VisibleParts, value.VisibleParts)
		current.ToolDurationMS = addCounter(current.ToolDurationMS, value.ToolDurationMS)
		current.ToolDurationSamples = addCounter(current.ToolDurationSamples, value.ToolDurationSamples)
		for i := range current.TurnDurations {
			current.TurnDurations[i] = addCounter(current.TurnDurations[i], value.TurnDurations[i])
			current.ToolDurations[i] = addCounter(current.ToolDurations[i], value.ToolDurations[i])
		}
		addCountMap(&current.Outcomes, value.Outcomes)
		addCountMap(&current.Progress, value.Progress)
		addCountMap(&current.ToolCalls, value.ToolCalls)
		addCountMap(&current.ToolResults, value.ToolResults)
		(*dst)[runtime] = current
	}
}

func addCounter(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func addCountMap(dst *map[string]int64, src map[string]int64) {
	if len(src) == 0 {
		return
	}
	if *dst == nil {
		*dst = make(map[string]int64, len(src))
	}
	for key, value := range src {
		(*dst)[key] = addCounter((*dst)[key], value)
	}
}

func (s *Storage) normalizeBatch(b Batch) (Batch, string, *time.Location, error) {
	if !validBatchKey(b.Key) {
		return Batch{}, "", nil, errors.New("metrics: invalid batch key")
	}
	if b.Version == "" {
		b.Version = "unknown"
	}
	if !versionPattern.MatchString(b.Version) {
		return Batch{}, "", nil, errors.New("metrics: invalid build label")
	}
	if b.PollMS < 0 || b.PollMS > int64((24*time.Hour)/time.Millisecond) {
		return Batch{}, "", nil, errors.New("metrics: invalid poll timeout")
	}
	if b.Start <= 0 || b.End <= b.Start || b.End-b.Start > bucketMaxMS || b.CoveredMS < 0 || b.CoveredMS > b.End-b.Start || b.Counts.ActivityCoveredMS < 0 || b.Counts.ActivityCoveredMS > b.End-b.Start {
		return Batch{}, "", nil, ErrRange
	}
	b.Counts.Matched = MatchedCounts{}
	if b.Zone == "" {
		b.Zone = s.zone.String()
	}
	loc, err := loadReportingZone(b.Zone)
	if err != nil {
		return Batch{}, "", nil, fmt.Errorf("metrics: invalid batch timezone: %w", err)
	}
	b.Counts, err = normalizeCounts(b.Counts)
	if err != nil {
		return Batch{}, "", nil, err
	}
	b.Counts.alignCoverage(b.CoveredMS, b.End-b.Start)
	b.IncidentEvents, err = normalizeIncidentEvents(b.IncidentEvents, b.Start, b.End)
	if err != nil {
		return Batch{}, "", nil, err
	}
	raw, err := json.Marshal(b.Counts)
	if err != nil {
		return Batch{}, "", nil, fmt.Errorf("metrics: encode counts: %w", err)
	}
	return b, string(raw), loc, nil
}

func normalizeIncidentEvents(events []IncidentEvent, start, end int64) ([]IncidentEvent, error) {
	if len(events) > maxIncidentEventsPerBatch {
		return nil, errors.New("metrics: too many incident events in batch")
	}
	out := make([]IncidentEvent, len(events))
	for i, event := range events {
		if event.AtMS < start || event.AtMS >= end || event.SinceMS < 0 || event.UntilMS < 0 || event.Count <= 0 || event.Count > maxStorageRows {
			return nil, ErrRange
		}
		event.Category = normalizeEnum(event.Category, "network", "telegram_429", "method_cooldown", "chat_hold", "delivery_unknown", "other")
		event.State = normalizeEnum(event.State, "opened", "extended", "resolved", "observed", "other")
		if event.Method != "" && !allowedMethod(event.Method) {
			event.Method = "other"
		}
		if len(event.Method) > 64 {
			event.Method = "other"
		}
		out[i] = event
	}
	return out, nil
}

func validBatchKey(key string) bool {
	if len(key) < 16 || len(key) > 128 || len(key)%2 != 0 {
		return false
	}
	for _, c := range key {
		if !(c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func normalizeCounts(c Counts) (Counts, error) {
	for _, n := range []int64{
		c.Attempts, c.Polls, c.Responses, c.Initial, c.Retries, c.Fallback, c.Refused, c.Switches,
		c.Limits, c.MaxRetryMS, c.LatencyMS, c.ActivityCoveredMS, c.Outages, c.Recoveries, c.LastOutage,
		c.Matched.CoveredMS, c.Matched.NonPollAttempts, c.Matched.CompletedTurns, c.Matched.ProgressAttempts,
		c.Matched.Polls, c.Matched.PollOnlyCoveredMS, c.Matched.ActiveCoveredMS, c.Matched.BoardEditAttempts,
		c.LastRecovery, c.CooldownUntil,
	} {
		if n < 0 {
			return Counts{}, errors.New("metrics: negative count")
		}
	}
	for _, n := range c.Latency {
		if n < 0 {
			return Counts{}, errors.New("metrics: negative latency count")
		}
	}
	if c.Matched.CoveredMS > c.ActivityCoveredMS || c.Matched.PollOnlyCoveredMS > c.Matched.CoveredMS || c.Matched.ActiveCoveredMS > c.Matched.CoveredMS {
		return Counts{}, errors.New("metrics: invalid matched coverage components")
	}
	var err error
	if c.Activity, err = normalizeRuntimeActivity(c.Activity); err != nil {
		return Counts{}, err
	}
	if c.Board, err = normalizeEnumMap("board decisions", c.Board, "updated", "unchanged", "obsolete", "suppressed", "failed", "other"); err != nil {
		return Counts{}, err
	}
	if c.Outcomes, err = normalizeEnumMap("outcomes", c.Outcomes, "success", "api_error", "dns", "timeout", "connection", "network", "cancelled", "unknown", "other"); err != nil {
		return Counts{}, err
	}
	if c.Network, err = normalizeEnumMap("network", c.Network, "dns", "timeout", "connection", "network", "cancelled", "other"); err != nil {
		return Counts{}, err
	}
	if c.Routes, err = normalizeEnumMap("routes", c.Routes, "direct", "proxy", "other"); err != nil {
		return Counts{}, err
	}
	if c.Delivery, err = normalizeEnumMap("delivery", c.Delivery, "sent", "failed", "skipped", "unknown", "other"); err != nil {
		return Counts{}, err
	}
	if c.Sources, err = normalizeSourceMap("sources", c.Sources); err != nil {
		return Counts{}, err
	}
	if c.RetrySources, err = normalizeSourceMap("retry sources", c.RetrySources); err != nil {
		return Counts{}, err
	}
	if c.FallbackSources, err = normalizeSourceMap("fallback sources", c.FallbackSources); err != nil {
		return Counts{}, err
	}
	if c.LimitSources, err = normalizeSourceMap("limit sources", c.LimitSources); err != nil {
		return Counts{}, err
	}
	return c, nil
}

func normalizeRuntimeActivity(values map[string]RuntimeActivity) (map[string]RuntimeActivity, error) {
	if len(values) > 4096 {
		return nil, errors.New("metrics: too many activity runtimes")
	}
	if values == nil {
		return nil, nil
	}
	out := make(map[string]RuntimeActivity, min(len(values), 4))
	for key, value := range values {
		for _, n := range []int64{value.Started, value.TurnDurationMS, value.TurnDurationSamples, value.VisibleAnswers, value.VisibleParts, value.ToolDurationMS, value.ToolDurationSamples} {
			if n < 0 {
				return nil, errors.New("metrics: negative activity count")
			}
		}
		for _, n := range value.TurnDurations {
			if n < 0 {
				return nil, errors.New("metrics: negative activity duration count")
			}
		}
		for _, n := range value.ToolDurations {
			if n < 0 {
				return nil, errors.New("metrics: negative tool duration count")
			}
		}
		var err error
		if value.Outcomes, err = normalizeEnumMap("activity outcomes", value.Outcomes, "final", "error", "interrupted", "other"); err != nil {
			return nil, err
		}
		if value.Progress, err = normalizeEnumMap("progress actions", value.Progress, "show", "normalize", "finish", "remove", "other"); err != nil {
			return nil, err
		}
		if value.ToolCalls, err = normalizeEnumMap("tool calls", value.ToolCalls, "read", "edit", "shell", "search", "web", "subagent", "plan", "other"); err != nil {
			return nil, err
		}
		if value.ToolResults, err = normalizeToolResults(value.ToolResults); err != nil {
			return nil, err
		}
		runtime := normalizeRuntime(key)
		current := out[runtime]
		current.Started = addCounter(current.Started, value.Started)
		current.TurnDurationMS = addCounter(current.TurnDurationMS, value.TurnDurationMS)
		current.TurnDurationSamples = addCounter(current.TurnDurationSamples, value.TurnDurationSamples)
		current.VisibleAnswers = addCounter(current.VisibleAnswers, value.VisibleAnswers)
		current.VisibleParts = addCounter(current.VisibleParts, value.VisibleParts)
		current.ToolDurationMS = addCounter(current.ToolDurationMS, value.ToolDurationMS)
		current.ToolDurationSamples = addCounter(current.ToolDurationSamples, value.ToolDurationSamples)
		for i := range current.TurnDurations {
			current.TurnDurations[i] = addCounter(current.TurnDurations[i], value.TurnDurations[i])
			current.ToolDurations[i] = addCounter(current.ToolDurations[i], value.ToolDurations[i])
		}
		addCountMap(&current.Outcomes, value.Outcomes)
		addCountMap(&current.Progress, value.Progress)
		addCountMap(&current.ToolCalls, value.ToolCalls)
		addCountMap(&current.ToolResults, value.ToolResults)
		out[runtime] = current
	}
	return out, nil
}

func normalizeToolResults(values map[string]int64) (map[string]int64, error) {
	return normalizeEnumMap("tool results", values, "ok", "failed", "other")
}

func normalizeEnumMap(name string, values map[string]int64, allowed ...string) (map[string]int64, error) {
	const maxInputDimensions = 4096
	if len(values) > maxInputDimensions {
		return nil, fmt.Errorf("metrics: too many %s dimensions", name)
	}
	if values == nil {
		return nil, nil
	}
	out := make(map[string]int64, len(values))
	for key, value := range values {
		if value < 0 {
			return nil, fmt.Errorf("metrics: invalid %s count", name)
		}
		valid := false
		for _, candidate := range allowed {
			if key == candidate {
				valid = true
				break
			}
		}
		if !valid {
			key = "other"
		}
		out[key] = addCounter(out[key], value)
	}
	return out, nil
}

func normalizeSourceMap(name string, values map[string]int64) (map[string]int64, error) {
	const (
		maxInputDimensions  = 4096
		maxSourceDimensions = 512
	)
	if len(values) > maxInputDimensions {
		return nil, fmt.Errorf("metrics: too many %s dimensions", name)
	}
	if values == nil {
		return nil, nil
	}
	out := make(map[string]int64, min(len(values), maxSourceDimensions))
	for key, value := range values {
		if value < 0 {
			return nil, fmt.Errorf("metrics: invalid %s count", name)
		}
		if len(key) > 128 {
			key = "other.other"
		} else {
			source, method, ok := strings.Cut(key, ".")
			if !ok || !allowedSource(source) {
				source = "other"
			}
			if !ok || !allowedMethod(method) {
				method = "other"
			}
			key = source + "." + method
		}
		out[key] = addCounter(out[key], value)
	}
	if len(out) <= maxSourceDimensions {
		return out, nil
	}

	keys := make([]string, 0, len(out)-1)
	other := out["other.other"]
	for key := range out {
		if key != "other.other" {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for i, key := range keys {
		if i < maxSourceDimensions-1 {
			continue
		}
		other = addCounter(other, out[key])
		delete(out, key)
	}
	out["other.other"] = other
	return out, nil
}

func allowedMethod(method string) bool {
	switch method {
	case "other", "download", "downloadFile", "getMe", "getUpdates", "sendMessage", "sendRichMessage", "sendDocument", "sendPhoto",
		"editMessageText", "sendMessageDraft", "editMessageReplyMarkup", "deleteMessage", "setMessageReaction",
		"sendChatAction", "createForumTopic", "editForumTopic", "closeForumTopic", "deleteForumTopic",
		"answerCallbackQuery", "setMyCommands", "getMyCommands", "getFile", "forwardMessage":
		return true
	default:
		return false
	}
}

func allowedSource(source string) bool {
	switch source {
	case "direct", "other", "agents_board", "agents_refresh", "alert", "delivery_check", "dialog",
		"immediate", "mac_notice", "outbox", "polling", "progress", "reminder", "schedule",
		"topic_name_sync", "topic_open_existing_check", "topic_presence_check", "topic_rename",
		"topic_send_failure", "wait_notice":
		return true
	default:
		return false
	}
}

func loadReportingZone(name string) (*time.Location, error) {
	if name == "" || name == "Local" || strings.Contains(name, "..") || filepath.IsAbs(name) {
		return nil, errors.New("use a named IANA timezone")
	}
	loc, err := time.LoadLocation(name)
	if err != nil || loc.String() != name {
		return nil, fmt.Errorf("unknown named timezone %q", name)
	}
	return loc, nil
}

func reportingDay(startMS int64, loc *time.Location) (int64, int64) {
	at := time.UnixMilli(startMS).In(loc)
	return localDay(at, 0).UnixMilli(), localDay(at, 1).UnixMilli()
}

// localDay returns the first instant of the local date of at, moved by days.
// A clock change can skip or repeat midnight, and time.Date then does not
// promise which side it returns.
func localDay(at time.Time, days int) time.Time {
	year, month, day := at.Date()
	t := time.Date(year, month, day+days, 0, 0, 0, 0, at.Location())
	if t.Hour() > 12 {
		_, change := t.ZoneBounds()
		return change.In(at.Location())
	}
	if change, _ := t.ZoneBounds(); !change.IsZero() {
		_, now := t.Zone()
		_, before := change.Add(-time.Second).In(at.Location()).Zone()
		if first := t.Add(time.Duration(now-before) * time.Second); before > now && first.Before(change) {
			return first
		}
	}
	return t
}

func batchHash(b Batch, countsJSON string) ([32]byte, error) {
	payload := struct {
		Version, Zone  string
		PollMS         int64
		Start, End     int64
		CoveredMS      int64
		Counts         json.RawMessage
		IncidentEvents []IncidentEvent
	}{b.Version, b.Zone, b.PollMS, b.Start, b.End, b.CoveredMS, json.RawMessage(countsJSON), b.IncidentEvents}
	raw, err := json.Marshal(payload)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(raw), nil
}

func addDaily(ctx context.Context, tx *sql.Tx, b Batch, dayStart, dayEnd int64, countsJSON string) error {
	var oldCovered int64
	var oldJSON string
	err := tx.QueryRowContext(ctx, `SELECT covered_ms,counts_json FROM metrics_daily
		WHERE day_start_ms=? AND version=? AND poll_ms=? AND zone=?`, dayStart, b.Version, b.PollMS, b.Zone).Scan(&oldCovered, &oldJSON)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `INSERT INTO metrics_daily(day_start_ms,day_end_ms,version,poll_ms,zone,covered_ms,counts_json)
			VALUES(?,?,?,?,?,?,?)`, dayStart, dayEnd, b.Version, b.PollMS, b.Zone, b.CoveredMS, countsJSON)
		return err
	}
	if err != nil {
		return err
	}
	var previous Counts
	if err := json.Unmarshal([]byte(oldJSON), &previous); err != nil {
		return err
	}
	previous.Add(b.Counts)
	mergedJSON, err := json.Marshal(previous)
	if err != nil {
		return err
	}
	covered := addCounter(oldCovered, b.CoveredMS)
	_, err = tx.ExecContext(ctx, `UPDATE metrics_daily SET covered_ms=?,counts_json=?
		WHERE day_start_ms=? AND version=? AND poll_ms=? AND zone=?`, covered, string(mergedJSON), dayStart, b.Version, b.PollMS, b.Zone)
	return err
}

func secureStorageDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("metrics: create storage directory: %w", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("metrics: inspect storage directory: %w", err)
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("metrics: storage directory must be private (mode %04o)", fi.Mode().Perm())
	}
	return nil
}

func secureStorageFile(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			return secureStorageFile(path)
		}
		if err != nil {
			return fmt.Errorf("metrics: create storage file: %w", err)
		}
		return f.Close()
	}
	if err != nil {
		return fmt.Errorf("metrics: inspect storage file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return errors.New("metrics: storage path must be a regular file")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("metrics: restrict storage file permissions: %w", err)
	}
	return nil
}

func migrateStorage(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("metrics: read schema version: %w", err)
	}
	if version > storageSchemaVersion {
		return fmt.Errorf("metrics: database schema %d is newer than supported schema %d", version, storageSchemaVersion)
	}
	if version == storageSchemaVersion {
		return nil
	}
	if version == 1 {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("metrics: begin schema migration: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 2`); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("metrics: upgrade schema version: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("metrics: commit schema migration: %w", err)
		}
		version = 2
	}
	if version == 2 {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("metrics: begin incident migration: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE metrics_incident_event (
			batch_key TEXT NOT NULL,
			ordinal INTEGER NOT NULL CHECK(ordinal >= 0 AND ordinal < 64),
			at_ms INTEGER NOT NULL,
			since_ms INTEGER NOT NULL CHECK(since_ms >= 0),
			until_ms INTEGER NOT NULL CHECK(until_ms >= 0),
			category TEXT NOT NULL CHECK(category IN ('network','telegram_429','method_cooldown','chat_hold','delivery_unknown','other')),
			state TEXT NOT NULL CHECK(state IN ('opened','extended','resolved','observed','other')),
			method TEXT NOT NULL CHECK(length(method) <= 64),
			count INTEGER NOT NULL CHECK(count > 0),
			version TEXT NOT NULL,
			poll_ms INTEGER NOT NULL CHECK(poll_ms >= 0),
			zone TEXT NOT NULL,
			PRIMARY KEY(batch_key, ordinal)
		) STRICT, WITHOUT ROWID; CREATE INDEX metrics_incident_time ON metrics_incident_event(at_ms, category, state);`); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("metrics: create incident event schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, storageSchemaVersion)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("metrics: set incident schema version: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("metrics: commit incident migration: %w", err)
		}
		return nil
	}
	var existing int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`).Scan(&existing); err != nil {
		return fmt.Errorf("metrics: inspect schema: %w", err)
	}
	if existing != 0 {
		return errors.New("metrics: unversioned database is not an empty metrics store")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("metrics: begin migration: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, storageSchema); err != nil {
		return fmt.Errorf("metrics: create schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, storageSchemaVersion)); err != nil {
		return fmt.Errorf("metrics: set schema version: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("metrics: commit schema: %w", err)
	}
	return nil
}

func storedDefaultZone(ctx context.Context, db *sql.DB, detect func() (string, error), override *time.Location) (*time.Location, error) {
	var name string
	err := db.QueryRowContext(ctx, `SELECT value FROM metrics_metadata WHERE key='default_zone'`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		name, err = detect()
		if err != nil {
			// Keep the Mac default unset until detection works. An explicit
			// override can serve this run without silently replacing it.
			if override != nil {
				return override, nil
			}
			return nil, err
		}
		if _, err := loadReportingZone(name); err != nil {
			return nil, fmt.Errorf("metrics: detected timezone is invalid: %w", err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO metrics_metadata(key,value) VALUES('default_zone',?) ON CONFLICT(key) DO NOTHING`, name); err != nil {
			return nil, fmt.Errorf("metrics: persist default timezone: %w", err)
		}
		if err := db.QueryRowContext(ctx, `SELECT value FROM metrics_metadata WHERE key='default_zone'`).Scan(&name); err != nil {
			return nil, fmt.Errorf("metrics: read default timezone: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("metrics: read default timezone: %w", err)
	}
	loc, err := loadReportingZone(name)
	if err != nil {
		return nil, fmt.Errorf("metrics: stored default timezone is invalid: %w", err)
	}
	return loc, nil
}

func detectSystemZone() (string, error) {
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" {
		if loc, err := loadReportingZone(tz); err == nil {
			return loc.String(), nil
		}
		if name := zoneFromPath(tz); name != "" {
			if loc, err := loadReportingZone(name); err == nil {
				return loc.String(), nil
			}
		}
	}
	if raw, err := os.ReadFile("/etc/timezone"); err == nil {
		if name := strings.TrimSpace(string(raw)); name != "" {
			if loc, err := loadReportingZone(name); err == nil {
				return loc.String(), nil
			}
		}
	}
	if path, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if name := zoneFromPath(path); name != "" {
			if loc, err := loadReportingZone(name); err == nil {
				return loc.String(), nil
			}
		}
	}
	if loc := time.Local; loc != nil && loc.String() != "Local" {
		if named, err := loadReportingZone(loc.String()); err == nil {
			return named.String(), nil
		}
	}
	return "", errors.New("metrics: cannot detect a named system timezone; set dashboard.timezone to an IANA timezone")
}

func zoneFromPath(path string) string {
	path = filepath.ToSlash(path)
	const marker = "/zoneinfo/"
	if i := strings.LastIndex(path, marker); i >= 0 {
		return strings.TrimPrefix(path[i+len(marker):], "/")
	}
	return ""
}
