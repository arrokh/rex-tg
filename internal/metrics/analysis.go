package metrics

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	analysisSchema = 1
	// maxAnalysisValues bounds the metric values in the breakdown rows, and so
	// the size of a page response and of an export.
	maxAnalysisValues = 50_000
	maxAnalysisGaps   = 100
	analysisReadLimit = 3 * time.Second
	// A displayed comparison can be read again, for example by an export,
	// for this long.
	analysisReplay = time.Hour
	// Detail within this window outlives every replay and maintenance run.
	analysisDetail = detailRetention - analysisReplay - 2*interval
)

var (
	// ErrDetail reports a request for sub-day data that is no longer retained.
	ErrDetail = errors.New("hourly detail is not retained for this range")
	// ErrStale reports an as-of time that can no longer be reproduced.
	ErrStale = errors.New("the displayed snapshot is too old")
	// ErrTooLarge reports a result above the documented limits.
	ErrTooLarge = errors.New("the dashboard result is too large")
)

// AnalysisQuery selects two sides of a comparison. Base "previous" compares a
// range with the time before it; "version" compares two builds in one range.
type AnalysisQuery struct {
	Range       string `json:"range"`
	From        string `json:"from,omitempty"`
	To          string `json:"to,omitempty"`
	Base        string `json:"base"`
	Version     string `json:"version,omitempty"`
	BaseVersion string `json:"base_version,omitempty"`
	Dimension   string `json:"dimension"`
	Granularity string `json:"granularity"`
	AsOf        int64  `json:"as_of"`
}

// Analysis is the single model behind the comparison view and both exports.
type Analysis struct {
	Schema          int                `json:"schema"`
	Snapshot        string             `json:"snapshot"`
	GeneratedAt     int64              `json:"generated_at"`
	GeneratedUTC    string             `json:"generated_utc"`
	Zone            string             `json:"zone"`
	Watermark       int64              `json:"watermark"` // end of the newest bucket used
	CollectionStart int64              `json:"collection_start"`
	Resolution      string             `json:"resolution"` // "five_minutes" or "day"
	Filters         AnalysisQuery      `json:"filters"`
	Current         Period             `json:"current"`
	Baseline        Period             `json:"baseline"`
	Comparable      bool               `json:"comparable"`
	Notices         []Notice           `json:"notices"`
	ClockChanges    []ClockChange      `json:"clock_changes"`
	Metrics         []MetricComparison `json:"metrics"`
	RowMetrics      []MetricSpec       `json:"row_metrics"` // names the values of each row
	Rows            []BreakdownRow     `json:"rows"`
	Heatmap         Heatmap            `json:"heatmap"`
	Versions        []VersionHistory   `json:"versions,omitempty"` // choices for the page, not exported
}

// Period describes one side. Counts outside its covered time are unknown.
type Period struct {
	From              int64       `json:"from"`
	To                int64       `json:"to"`
	FromUTC           string      `json:"from_utc"`
	ToUTC             string      `json:"to_utc"`
	Version           string      `json:"version,omitempty"`
	Available         bool        `json:"available"`
	SpanMS            int64       `json:"span_ms"`
	CoveredMS         int64       `json:"covered_ms"`
	ActivityCoveredMS int64       `json:"activity_covered_ms"`
	MatchedCoveredMS  int64       `json:"matched_covered_ms"`
	Versions          []string    `json:"versions"`
	PollMS            []int64     `json:"poll_ms"`
	Zones             []string    `json:"zones"`       // zones of the stored days, if they differ
	StoredDays        []StoredDay `json:"stored_days"` // those days with their original labels
	MissingMS         int64       `json:"missing_ms"`
	GapCount          int         `json:"gap_count"`
	Gaps              []Gap       `json:"gaps"` // first maxAnalysisGaps
}

// StoredDay is a daily total under another reporting timezone. It keeps its
// own date and bounds and takes no part in the comparison.
type StoredDay struct {
	Day       string `json:"day"`
	Zone      string `json:"zone"`
	Start     int64  `json:"start"`
	End       int64  `json:"end"`
	CoveredMS int64  `json:"covered_ms"`
}

// Gap has exact bounds in detail. In daily data, a partly covered day only
// says how much of it was covered.
type Gap struct {
	Start     int64 `json:"start"`
	End       int64 `json:"end"`
	CoveredMS int64 `json:"covered_ms"`
}

type Notice struct {
	Code    string `json:"code"`
	Level   string `json:"level"` // "info" or "warn"
	Message string `json:"message"`
}

type ClockChange struct {
	At              int64  `json:"at"`
	AtUTC           string `json:"at_utc"`
	Kind            string `json:"kind"` // "repeated" or "skipped"
	OffsetBeforeSec int    `json:"offset_before_sec"`
	OffsetAfterSec  int    `json:"offset_after_sec"`
}

type VersionHistory struct {
	Version   string `json:"version"`
	FirstDay  int64  `json:"first_day"`
	LastDay   int64  `json:"last_day"`
	CoveredMS int64  `json:"covered_ms"`
}

// BreakdownRow holds one time bucket of one item. Values are in the order of
// the bounded metric list of the chosen dimension.
type BreakdownRow struct {
	Period    string        `json:"period"`
	Start     int64         `json:"start"`
	End       int64         `json:"end"`
	OffsetSec int           `json:"offset_sec"` // separates a repeated hour
	Item      string        `json:"item"`
	CoveredMS int64         `json:"covered_ms"`
	Values    []MetricValue `json:"values"`
}

// Heatmap covers the part of the current range that has five-minute detail.
type Heatmap struct {
	Available bool         `json:"available"`
	From      int64        `json:"from"`
	To        int64        `json:"to"`
	Clipped   bool         `json:"clipped"`
	Metrics   []MetricSpec `json:"metrics"` // names the values of each cell
	Cells     []HeatCell   `json:"cells"`
}

// HeatCell sums one local weekday and hour. Day 0 is Monday.
type HeatCell struct {
	Day       int           `json:"day"`
	Hour      int           `json:"hour"`
	SpanMS    int64         `json:"span_ms"`
	CoveredMS int64         `json:"covered_ms"`
	Values    []MetricValue `json:"values"`
}

type span struct{ start, end int64 }

func (s span) contains(b Batch) bool { return b.Start >= s.start && b.End <= s.end }

type analysisPlan struct {
	query             AnalysisQuery
	zone              *time.Location
	current, baseline span
	heat              span
	heatClipped       bool
	daily             bool
	notices           notices
}

type notices []Notice

func (n *notices) note(level, code, format string, args ...any) {
	*n = append(*n, Notice{Code: code, Level: level, Message: fmt.Sprintf(format, args...)})
}

func oneOf(value *string, fallback string, allowed ...string) bool {
	if *value == "" {
		*value = fallback
	}
	return slices.Contains(allowed, *value)
}

// planAnalysis validates the query and picks one resolution for both sides.
func planAnalysis(q AnalysisQuery, now time.Time, zone *time.Location) (analysisPlan, error) {
	if !oneOf(&q.Range, "24h", "today", "24h", "7d", "30d", "custom") ||
		!oneOf(&q.Base, "previous", "previous", "version") ||
		!oneOf(&q.Dimension, "total", "total", "source", "runtime", "version") ||
		!oneOf(&q.Granularity, "total", "total", "day", "hour") {
		return analysisPlan{}, ErrRange
	}
	for _, version := range []string{q.Version, q.BaseVersion} {
		if version != "" && !versionPattern.MatchString(version) {
			return analysisPlan{}, ErrRange
		}
	}
	if q.Base == "version" && (q.Version == "" || q.BaseVersion == "" || q.Version == q.BaseVersion) || q.Base == "previous" && q.BaseVersion != "" {
		return analysisPlan{}, ErrRange
	}
	latest := now.Truncate(interval)
	if q.AsOf == 0 {
		q.AsOf = latest.UnixMilli()
	}
	if q.AsOf%interval.Milliseconds() != 0 || q.AsOf > latest.UnixMilli() {
		return analysisPlan{}, ErrRange
	}
	if q.AsOf < latest.Add(-analysisReplay).UnixMilli() {
		return analysisPlan{}, ErrStale
	}
	asOf := time.UnixMilli(q.AsOf).In(zone)
	today := localDay(asOf, 0)
	detailFrom := asOf.Add(-analysisDetail)

	p := analysisPlan{query: q, zone: zone}
	from, to := today, asOf
	var days int       // calendar days in a calendar range
	var whole = false  // the range ends at a local midnight
	var rolling = true // the range is a fixed duration
	switch q.Range {
	case "today":
		days, rolling = 1, false
	case "24h":
		from = asOf.Add(-24 * time.Hour)
	case "7d":
		from = asOf.Add(-7 * 24 * time.Hour)
	case "30d":
		if q.Base == "version" {
			from = detailFrom
			p.notices.note("info", "range_rounded", "The range starts at the oldest retained five-minute detail, slightly less than 30 days ago.")
			break
		}
		days, whole, rolling = 30, true, false
		from, to = localDay(today, -30), today
		p.notices.note("info", "range_rounded", "Two 30-day periods need daily totals. The range is the 30 complete reporting days before today.")
	case "custom":
		first, err1 := parseDay(q.From, zone)
		last, err2 := parseDay(q.To, zone)
		if err1 != nil || err2 != nil || last.Before(first) || last.After(today) || first.Before(localDay(today, -364)) {
			return analysisPlan{}, ErrRange
		}
		rolling = false
		from, to = first, localDay(last, 1)
		whole = !last.Equal(today)
		if !whole {
			to = asOf
		}
		for day := first; !day.After(last); day = localDay(day, 1) {
			days++
		}
	}
	if q.Range != "custom" && (q.From != "" || q.To != "") {
		return analysisPlan{}, ErrRange
	}

	previous := func() (time.Time, time.Time) {
		if rolling {
			return from.Add(-to.Sub(from)), from
		}
		start := localDay(from, -days)
		if whole {
			return start, from
		}
		end := start.Add(to.Sub(from))
		if end.After(from) {
			end = from
		}
		return start, end
	}
	baseFrom, baseTo := from, to
	if q.Base == "previous" {
		baseFrom, baseTo = previous()
	}
	p.daily = baseFrom.Before(detailFrom)
	if p.daily && !whole {
		// Daily totals cannot be cut at the current time of day.
		days, whole, to = days-1, true, today
		p.notices.note("warn", "today_excluded", "This range needs daily totals, so today is excluded: a partial day cannot be compared with complete days.")
		baseFrom, baseTo = from, to
		if q.Base == "previous" {
			baseFrom, baseTo = previous()
		}
	}
	if p.daily && q.Granularity == "hour" {
		return analysisPlan{}, ErrDetail
	}
	p.current = span{from.UnixMilli(), to.UnixMilli()}
	p.baseline = span{baseFrom.UnixMilli(), baseTo.UnixMilli()}
	p.heat = span{max(p.current.start, detailFrom.UnixMilli()), p.current.end}
	p.heatClipped = p.heat.start > p.current.start
	if !rolling && !whole {
		p.notices.note("info", "partial_day", "Today is not complete. The baseline is cut to the same elapsed time.")
	} else if rolling {
		p.notices.note("info", "bounds_rounded", "The end of the range is rounded down to a five-minute boundary.")
	}
	if a, b := p.current.end-p.current.start, p.baseline.end-p.baseline.start; a != b {
		p.notices.note("info", "unequal_duration", "The periods differ in length because of a clock change. Rates use covered time.")
	}
	return p, nil
}

// aggregate merges whole batches. It never splits a batch between two sides.
type aggregate struct {
	counts    Counts
	coveredMS int64
	versions  map[string]bool
	polls     map[int64]bool
}

func (g *aggregate) add(b Batch, daily bool) {
	counts := b.Counts
	if !daily {
		// The daily rollup already stores these aligned components.
		counts.alignCoverage(b.CoveredMS, b.End-b.Start)
		if counts.ActivityCoveredMS <= 0 {
			counts.Activity, counts.Board = nil, nil
		}
	}
	g.counts.Add(counts)
	g.coveredMS = addCounter(g.coveredMS, b.CoveredMS)
	if g.versions == nil {
		g.versions, g.polls = make(map[string]bool), make(map[int64]bool)
	}
	g.versions[b.Version] = true
	g.polls[b.PollMS] = true
}

type side struct {
	name    string
	version string
	bounds  span
	total   aggregate
	buckets []span
	// parts holds one aggregate per bucket and, for that dimension, version.
	parts map[partKey]*aggregate
	zones map[string]bool

	stored  []StoredDay
	cursor  int64           // end of continuous detail coverage
	covered map[int64]int64 // covered time per stored day
	gaps    []Gap
}

type partKey struct {
	bucket  int
	version string
}

func bucketAt(buckets []span, at int64) int {
	i := sort.Search(len(buckets), func(i int) bool { return buckets[i].end > at })
	if i == len(buckets) || buckets[i].start > at {
		return -1
	}
	return i
}

func (s *side) add(b Batch, p analysisPlan) {
	if p.daily && b.Zone != p.zone.String() {
		if b.Start < s.bounds.end && b.End > s.bounds.start && (s.version == "" || s.version == b.Version) {
			s.storedDay(b)
		}
		return
	}
	if !s.bounds.contains(b) {
		return
	}
	if p.daily {
		s.covered[b.Start] = addCounter(s.covered[b.Start], b.CoveredMS)
	} else if b.CoveredMS > 0 {
		s.gap(s.cursor, b.Start)
		s.cursor = b.End
	}
	if s.version != "" && b.Version != s.version {
		return
	}
	s.total.add(b, p.daily)
	bucket := bucketAt(s.buckets, b.Start)
	if bucket < 0 {
		return
	}
	key := partKey{bucket: bucket}
	if p.query.Dimension == "version" {
		key.version = b.Version
	}
	part := s.parts[key]
	if part == nil {
		part = &aggregate{}
		s.parts[key] = part
	}
	part.add(b, p.daily)
}

func (s *side) storedDay(b Batch) {
	s.zones[b.Zone] = true
	for i := range s.stored {
		if day := &s.stored[i]; day.Start == b.Start && day.Zone == b.Zone {
			day.CoveredMS = addCounter(day.CoveredMS, b.CoveredMS)
			return
		}
	}
	label := stampUTC(b.Start)
	if zone, err := loadReportingZone(b.Zone); err == nil {
		label = time.UnixMilli(b.Start).In(zone).Format(time.DateOnly)
	}
	s.stored = append(s.stored, StoredDay{Day: label, Zone: b.Zone, Start: b.Start, End: b.End, CoveredMS: b.CoveredMS})
}

func (s *side) gap(start, end int64) {
	if end-start >= time.Second.Milliseconds() {
		s.gaps = append(s.gaps, Gap{Start: start, End: end})
	}
}

// finishGaps lists time without coverage by any version.
func (s *side) finishGaps(p analysisPlan) {
	if len(s.zones) > 0 {
		return // days of another zone are present, but have other bounds
	}
	if !p.daily {
		s.gap(s.cursor, s.bounds.end)
		return
	}
	for _, day := range localBuckets(s.bounds, p.zone, "day") {
		covered := s.covered[day.start]
		if covered >= day.end-day.start-time.Second.Milliseconds() {
			continue
		}
		if n := len(s.gaps); covered == 0 && n > 0 && s.gaps[n-1].CoveredMS == 0 && s.gaps[n-1].End == day.start {
			s.gaps[n-1].End = day.end
			continue
		}
		s.gaps = append(s.gaps, Gap{Start: day.start, End: day.end, CoveredMS: covered})
	}
}

func (s *side) period() Period {
	p := Period{
		From: s.bounds.start, To: s.bounds.end, FromUTC: stampUTC(s.bounds.start), ToUTC: stampUTC(s.bounds.end),
		Version: s.version, SpanMS: s.bounds.end - s.bounds.start, CoveredMS: s.total.coveredMS,
		ActivityCoveredMS: s.total.counts.ActivityCoveredMS, MatchedCoveredMS: s.total.counts.Matched.CoveredMS,
		Versions: sortedKeys(s.total.versions), PollMS: sortedKeys(s.total.polls), Zones: sortedKeys(s.zones), StoredDays: s.stored,
		GapCount: len(s.gaps), Gaps: s.gaps[:min(len(s.gaps), maxAnalysisGaps)],
	}
	if p.Gaps == nil {
		p.Gaps = []Gap{}
	}
	for _, gap := range s.gaps {
		p.MissingMS += gap.End - gap.Start - gap.CoveredMS
	}
	p.Available = p.CoveredMS > 0 && len(p.Zones) == 0
	return p
}

func sortedKeys[K int64 | string](set map[K]bool) []K {
	keys := make([]K, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func stampUTC(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) }

// localBuckets cuts a range at local midnights or local hours. A repeated
// hour gives two buckets; a skipped hour gives none.
func localBuckets(within span, zone *time.Location, granularity string) []span {
	if within.end <= within.start {
		return nil
	}
	if granularity == "total" {
		return []span{within}
	}
	var out []span
	for at := within.start; at < within.end; {
		var end int64
		if granularity == "day" {
			_, end = reportingDay(at, zone)
		} else {
			_, offset := time.UnixMilli(at).In(zone).Zone()
			hour := time.Hour.Milliseconds()
			local := at + int64(offset)*1000
			end = at + hour - local%hour
			if _, change := time.UnixMilli(at).In(zone).ZoneBounds(); !change.IsZero() {
				end = min(end, change.UnixMilli())
			}
		}
		if end <= at {
			end = within.end // never loop on a zone rule that is not expected
		}
		end = min(end, within.end)
		out = append(out, span{at, end})
		at = end
	}
	return out
}

func clockChanges(zone *time.Location, spans ...span) []ClockChange {
	out := []ClockChange{}
	seen := make(map[int64]bool)
	for _, s := range spans {
		for at := time.UnixMilli(s.start).In(zone); ; {
			_, change := at.ZoneBounds()
			if change.IsZero() || change.UnixMilli() >= s.end {
				break
			}
			_, before := at.Zone()
			at = change.In(zone)
			_, after := at.Zone()
			ms := change.UnixMilli()
			if before == after || seen[ms] {
				continue
			}
			seen[ms] = true
			kind := "skipped"
			if after < before {
				kind = "repeated"
			}
			out = append(out, ClockChange{At: ms, AtUTC: stampUTC(ms), Kind: kind, OffsetBeforeSec: before, OffsetAfterSec: after})
		}
	}
	slices.SortFunc(out, func(a, b ClockChange) int { return int(a.At/1000 - b.At/1000) })
	return out
}

// Analyze compares two sides from one consistent database snapshot. It only
// reads committed buckets, so the same as-of time gives the same result until
// a late write revises it.
func (s *Storage) Analyze(ctx context.Context, q AnalysisQuery, now time.Time) (Analysis, error) {
	p, err := planAnalysis(q, now, s.zone)
	if err != nil {
		return Analysis{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, analysisReadLimit)
	defer cancel()

	current := newSide("current", p.query.Version, p.current, p)
	baselineVersion := p.query.BaseVersion
	if p.query.Base == "previous" {
		baselineVersion = p.query.Version
	}
	baseline := newSide("baseline", baselineVersion, p.baseline, p)
	heat := newHeatGrid(p)
	var watermark int64
	use := func(b Batch) error {
		current.add(b, p)
		baseline.add(b, p)
		if p.current.contains(b) || p.baseline.contains(b) {
			watermark = max(watermark, b.End)
		}
		if !p.daily {
			heat.add(b, current.version)
		}
		return nil
	}
	useHeat := func(b Batch) error {
		heat.add(b, current.version)
		return nil
	}

	var history storedHistory
	err = s.readSnapshot(ctx, func(r snapshotReader) error {
		if history, err = r.history(ctx); err != nil {
			return err
		}
		if err := r.rows(ctx, min(p.current.start, p.baseline.start), max(p.current.end, p.baseline.end), p.daily, use); err != nil {
			return err
		}
		if p.daily && p.heat.end > p.heat.start {
			return r.rows(ctx, p.heat.start, p.heat.end, false, useHeat)
		}
		return nil
	})
	if err != nil {
		return Analysis{}, err
	}
	current.finishGaps(p)
	baseline.finishGaps(p)

	a := Analysis{
		Schema: analysisSchema, Zone: s.zone.String(), Watermark: watermark, CollectionStart: history.start,
		Resolution: "five_minutes", Filters: p.query, Current: current.period(), Baseline: baseline.period(),
		RowMetrics: breakdownMetrics(p.query.Dimension), Heatmap: heat.result(), ClockChanges: clockChanges(s.zone, p.current, p.baseline),
	}
	if p.daily {
		a.Resolution = "day"
	}
	a.Comparable = a.Current.Available && a.Baseline.Available
	a.Metrics = compareSides(a, current.total, baseline.total)
	if a.Rows, err = breakdown(p, a, current, baseline); err != nil {
		return Analysis{}, err
	}
	a.Notices = append(p.notices, comparisonNotices(a)...)
	raw, err := json.Marshal(a)
	if err != nil {
		return Analysis{}, fmt.Errorf("metrics: encode analysis: %w", err)
	}
	sum := sha256.Sum256(raw)
	a.Snapshot = hex.EncodeToString(sum[:16])
	a.GeneratedAt = now.UnixMilli()
	a.GeneratedUTC = stampUTC(a.GeneratedAt)
	a.Versions = history.versions
	return a, nil
}

func newSide(name, version string, bounds span, p analysisPlan) *side {
	return &side{
		name: name, version: version, bounds: bounds, cursor: bounds.start,
		buckets: localBuckets(bounds, p.zone, p.query.Granularity),
		parts:   make(map[partKey]*aggregate), zones: make(map[string]bool), stored: []StoredDay{}, covered: make(map[int64]int64),
	}
}

type heatGrid struct {
	plan  analysisPlan
	cells [7][24]aggregate
	spans [7][24]int64
	any   bool
}

func localCell(at int64, zone *time.Location) (int, int) {
	t := time.UnixMilli(at).In(zone)
	return (int(t.Weekday()) + 6) % 7, t.Hour()
}

func newHeatGrid(p analysisPlan) *heatGrid {
	h := &heatGrid{plan: p}
	for _, hour := range localBuckets(p.heat, p.zone, "hour") {
		day, n := localCell(hour.start, p.zone)
		h.spans[day][n] += hour.end - hour.start
	}
	return h
}

func (h *heatGrid) add(b Batch, version string) {
	if !h.plan.heat.contains(b) || version != "" && b.Version != version {
		return
	}
	day, hour := localCell(b.Start, h.plan.zone)
	h.cells[day][hour].add(b, false)
	h.any = h.any || b.CoveredMS > 0
}

func (h *heatGrid) result() Heatmap {
	out := Heatmap{From: h.plan.heat.start, To: h.plan.heat.end, Clipped: h.plan.heatClipped, Available: h.any, Metrics: heatMetrics, Cells: []HeatCell{}}
	if h.plan.heat.end <= h.plan.heat.start {
		out.From, out.To = 0, 0
	}
	if !h.any {
		return out
	}
	for day := range h.cells {
		for hour := range h.cells[day] {
			cell := &h.cells[day][hour]
			out.Cells = append(out.Cells, HeatCell{
				Day: day, Hour: hour, SpanMS: h.spans[day][hour], CoveredMS: cell.coveredMS, Values: evaluate(heatMetrics, cell),
			})
		}
	}
	return out
}

// breakdown gives every bucket of a period, including the ones without data.
func breakdown(p analysisPlan, a Analysis, sides ...*side) ([]BreakdownRow, error) {
	rows := []BreakdownRow{}
	if p.query.Dimension == "total" && p.query.Granularity == "total" {
		return rows, nil
	}
	specs := breakdownMetrics(p.query.Dimension)
	values := 0
	for i, s := range sides {
		period := []Period{a.Current, a.Baseline}[i]
		if !period.Available {
			continue
		}
		items := breakdownItems(p.query.Dimension, s.total)
		values += len(items) * len(s.buckets) * len(specs)
		if values > maxAnalysisValues {
			return nil, ErrTooLarge
		}
		for n, bucket := range s.buckets {
			_, offset := time.UnixMilli(bucket.start).In(p.zone).Zone()
			for _, item := range items {
				key := partKey{bucket: n}
				if p.query.Dimension == "version" {
					key.version = item
				}
				part := s.parts[key]
				if part == nil {
					part = &aggregate{}
				}
				rows = append(rows, BreakdownRow{
					Period: s.name, Start: bucket.start, End: bucket.end, OffsetSec: offset, Item: item,
					CoveredMS: part.coveredMS, Values: evaluateItem(p.query.Dimension, item, specs, part),
				})
			}
		}
	}
	return rows, nil
}

func breakdownItems(dimension string, total aggregate) []string {
	set := make(map[string]bool)
	switch dimension {
	case "source":
		for key := range total.counts.Sources {
			set[key] = true
		}
	case "runtime":
		for key := range total.counts.Activity {
			set[key] = true
		}
	case "version":
		set = total.versions
	default:
		return []string{"all"}
	}
	return sortedKeys(set)
}

// comparisonNotices names what makes the two sides differ besides behavior.
func comparisonNotices(a Analysis) []Notice {
	var list notices
	for _, s := range []struct {
		name   string
		period Period
	}{{"current", a.Current}, {"baseline", a.Baseline}} {
		label := strings.ToUpper(s.name[:1]) + s.name[1:]
		if s.period.Version != "" {
			label += " side (version " + s.period.Version + ")"
		} else {
			label += " period"
		}
		switch {
		case len(s.period.Zones) > 0:
			list.note("warn", "zone_changed", "%s: stored days use another reporting timezone (%s). They cannot be shifted to %s without detail, so exact comparison is not available.", label, strings.Join(s.period.Zones, ", "), a.Zone)
		case s.period.To <= s.period.From:
			list.note("warn", "empty_period", "%s: no complete five-minute interval has passed yet.", label)
		case !s.period.Available:
			list.note("warn", "no_data", "%s: not available. No covered time was recorded; this is not zero activity.", label)
		default:
			if float64(s.period.CoveredMS) < 0.999*float64(s.period.SpanMS) {
				list.note("warn", "partial_coverage", "%s: %.1f%% of the range is covered. Rates use covered time only; nothing is extrapolated.", label, 100*float64(s.period.CoveredMS)/float64(s.period.SpanMS))
			}
			if s.period.MatchedCoveredMS == 0 {
				list.note("info", "no_activity", "%s: turn activity was not recorded together with traffic. Activity metrics are not available.", label)
			}
		}
		if len(s.period.Versions) > 1 {
			list.note("info", "mixed_versions", "%s: contains several versions (%s).", label, strings.Join(s.period.Versions, ", "))
		}
	}
	if len(a.ClockChanges) > 0 {
		list.note("info", "clock_change", "The range contains a clock change. A repeated hour appears twice with different UTC offsets; a skipped hour has no data.")
	}
	if !a.Comparable {
		return list
	}
	if !slices.Equal(a.Current.PollMS, a.Baseline.PollMS) {
		list.note("warn", "poll_timeout", "The long-poll timeout differs: %s in the current side, %s in the baseline. This changes the number of polls.", pollList(a.Current.PollMS), pollList(a.Baseline.PollMS))
	}
	if ratio := float64(a.Current.CoveredMS) / float64(a.Baseline.CoveredMS); ratio < 0.99 || ratio > 1.01 {
		list.note("warn", "unequal_coverage", "Covered time differs. Compare rates, not raw counts.")
	}
	if p95 := findMetric(a.Metrics, "latency_p95"); p95.Current.Samples != nil && *p95.Current.Samples > 0 && p95.Current.Value == nil ||
		p95.Baseline.Samples != nil && *p95.Baseline.Samples > 0 && p95.Baseline.Value == nil {
		list.note("warn", "histogram_schema", "Some latency samples use other histogram buckets. Percentiles cannot be combined and are not available.")
	}
	mix, turns := findMetric(a.Metrics, "poll_share"), findMetric(a.Metrics, "turns_per_hour")
	if mix.Change != nil && (*mix.Change >= 10 || *mix.Change <= -10) {
		list.note("warn", "traffic_mix", "The share of long polls in the traffic differs by 10 percentage points or more.")
	}
	if turns.RelativeState == "new" || turns.Relative != nil && (*turns.Relative >= 0.5 || *turns.Relative <= -1.0/3) {
		list.note("warn", "workload", "Completed turns per covered hour differ by a factor of 1.5 or more. The workloads are not alike.")
	}
	return list
}

func pollList(values []int64) string {
	out := make([]string, len(values))
	for i, ms := range values {
		out[i] = (time.Duration(ms) * time.Millisecond).String()
	}
	return strings.Join(out, ", ")
}

// Analyze runs one bounded comparison. It does not use the collector's open
// bucket, so it never waits for or changes the writer.
func (c *Collector) Analyze(ctx context.Context, q AnalysisQuery) (Analysis, error) {
	db := c.current.Load()
	if db == nil {
		return Analysis{}, errUnavailable
	}
	select {
	case c.analyses <- struct{}{}:
		defer func() { <-c.analyses }()
	default:
		return Analysis{}, errUnavailable
	}
	return db.Analyze(ctx, q, time.Now())
}
