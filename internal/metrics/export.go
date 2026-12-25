package metrics

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// MaxExportBytes bounds one encoded export.
const MaxExportBytes = 16 << 20

var exportColumns = []string{
	"record", "period", "start_utc", "end_utc", "timezone", "utc_offset_seconds", "item", "metric", "unit", "value", "status",
	"numerator", "denominator", "samples", "covered_ms", "matched_covered_ms", "text",
}

// Export encodes the analysis that the page shows. It returns either the
// complete file or an error, never a partial file.
func Export(a Analysis, format string) ([]byte, error) {
	a.Versions = nil
	out := &limitedBuffer{}
	var err error
	switch format {
	case "json":
		err = json.NewEncoder(out).Encode(a)
	case "csv":
		err = writeCSV(out, a)
	default:
		return nil, ErrRange
	}
	if errors.Is(err, ErrTooLarge) {
		return nil, ErrTooLarge
	}
	if err != nil {
		return nil, fmt.Errorf("metrics: encode export: %w", err)
	}
	return out.Bytes(), nil
}

type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > MaxExportBytes {
		return 0, ErrTooLarge
	}
	return b.Buffer.Write(p)
}

type exportRow struct {
	record, period, startUTC, endUTC, zone, item, metric, unit, status, text string
	offset, covered, matched                                                 *int64
	value                                                                    MetricValue
}

type csvExport struct {
	w    *csv.Writer
	zone string
	err  error
}

func (e *csvExport) row(r exportRow) {
	if e.err != nil {
		return
	}
	if r.zone == "" {
		r.zone = e.zone
	}
	value := ""
	if r.value.Value != nil {
		value = strconv.FormatFloat(*r.value.Value, 'f', -1, 64)
	}
	e.err = e.w.Write([]string{
		r.record, r.period, r.startUTC, r.endUTC, safeCell(r.zone), integer(r.offset), safeCell(r.item), r.metric, r.unit, value, r.status,
		integer(r.value.Numerator), integer(r.value.Denominator), integer(r.value.Samples), integer(r.covered), integer(r.matched), safeCell(r.text),
	})
}

func (e *csvExport) metric(r exportRow, v MetricValue) {
	r.value, r.status = v, "ok"
	if v.Value == nil {
		r.status = "not_available"
	} else if v.OverLimit {
		r.status = "over_limit"
	}
	e.row(r)
}

func (e *csvExport) meta(key, text string) { e.row(exportRow{record: "meta", metric: key, text: text}) }

func integer(n *int64) string {
	if n == nil {
		return ""
	}
	return strconv.FormatInt(*n, 10)
}

// safeCell stops a spreadsheet from reading text as a formula. Numbers are
// written separately and stay numbers.
func safeCell(text string) string {
	trimmed := strings.TrimLeftFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == '\ufeff' })
	first, _ := firstRune(trimmed)
	lead, ok := firstRune(text)
	if strings.ContainsRune("=+-@\uff1d\uff0b\uff0d\uff20", first) && trimmed != "" || ok && unicode.IsControl(lead) {
		return "'" + text
	}
	return text
}

func firstRune(text string) (rune, bool) {
	for _, r := range text {
		return r, true
	}
	return 0, false
}

func writeCSV(out *limitedBuffer, a Analysis) error {
	e := &csvExport{w: csv.NewWriter(out), zone: a.Zone}
	e.err = e.w.Write(exportColumns)
	e.meta("schema", strconv.Itoa(a.Schema))
	e.meta("snapshot", a.Snapshot)
	e.meta("generated_utc", a.GeneratedUTC)
	e.meta("timezone", a.Zone)
	e.meta("resolution", a.Resolution)
	e.meta("watermark_utc", optionalStamp(a.Watermark))
	e.meta("collection_start_utc", optionalStamp(a.CollectionStart))
	e.meta("comparable", strconv.FormatBool(a.Comparable))
	f := a.Filters
	for _, filter := range [][2]string{
		{"range", f.Range}, {"from", f.From}, {"to", f.To}, {"base", f.Base}, {"version", f.Version}, {"base_version", f.BaseVersion},
		{"dimension", f.Dimension}, {"granularity", f.Granularity}, {"as_of_utc", optionalStamp(f.AsOf)},
	} {
		e.meta("filter_"+filter[0], filter[1])
	}
	for _, n := range a.Notices {
		e.row(exportRow{record: "notice", metric: n.Code, status: n.Level, text: n.Message})
	}
	for _, change := range a.ClockChanges {
		e.row(exportRow{record: "clock_change", startUTC: change.AtUTC, metric: change.Kind, text: fmt.Sprintf("UTC offset %d s to %d s", change.OffsetBeforeSec, change.OffsetAfterSec)})
	}

	periods := []struct {
		name string
		Period
	}{{"current", a.Current}, {"baseline", a.Baseline}}
	for _, p := range periods {
		base := exportRow{period: p.name, startUTC: p.FromUTC, endUTC: p.ToUTC, covered: &p.CoveredMS, matched: &p.MatchedCoveredMS}
		row := base
		row.record, row.metric, row.text = "period", "versions", strings.Join(p.Versions, " ")
		e.row(row)
		row.metric, row.text = "poll_timeouts", pollList(p.PollMS)
		e.row(row)
		row.metric, row.unit, row.text = "missing_time", "ms", ""
		e.metric(row, MetricValue{Value: number(p.MissingMS)})
		row.metric, row.unit = "gap_count", "count"
		e.metric(row, MetricValue{Value: number(int64(p.GapCount))})
		for _, day := range p.StoredDays {
			e.row(exportRow{record: "stored_day", period: p.name, startUTC: stampUTC(day.Start), endUTC: stampUTC(day.End), zone: day.Zone, item: day.Day, covered: &day.CoveredMS})
		}
		for _, gap := range p.Gaps {
			e.row(exportRow{record: "gap", period: p.name, startUTC: stampUTC(gap.Start), endUTC: stampUTC(gap.End), covered: &gap.CoveredMS})
		}
	}
	for _, m := range a.Metrics {
		for i, v := range []MetricValue{m.Current, m.Baseline} {
			p := periods[i]
			e.metric(exportRow{
				record: "metric", period: p.name, startUTC: p.FromUTC, endUTC: p.ToUTC, item: m.Label, metric: m.Key, unit: m.Unit,
				covered: &p.CoveredMS, matched: &p.MatchedCoveredMS,
			}, v)
		}
		e.metric(exportRow{record: "change", item: m.Label, metric: m.Key, unit: m.ChangeUnit}, MetricValue{Value: m.Change})
		row := exportRow{record: "relative_change", item: m.Label, metric: m.Key, unit: "ratio", status: m.RelativeState}
		row.value.Value = m.Relative
		e.row(row)
	}

	specs := a.RowMetrics
	for _, r := range a.Rows {
		offset := int64(r.OffsetSec)
		for i, v := range r.Values {
			e.metric(exportRow{
				record: "breakdown", period: r.Period, startUTC: stampUTC(r.Start), endUTC: stampUTC(r.End), offset: &offset,
				item: r.Item, metric: specs[i].Key, unit: specs[i].Unit, covered: &r.CoveredMS,
			}, v)
		}
	}
	heat := exportRow{record: "heatmap", period: "current", startUTC: optionalStamp(a.Heatmap.From), endUTC: optionalStamp(a.Heatmap.To)}
	if !a.Heatmap.Available {
		heat.status = "not_available"
		e.row(heat)
	}
	for _, cell := range a.Heatmap.Cells {
		for i, v := range cell.Values {
			row := heat
			row.item = fmt.Sprintf("%s %02d:00", [...]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}[cell.Day], cell.Hour)
			row.metric, row.unit, row.covered = a.Heatmap.Metrics[i].Key, a.Heatmap.Metrics[i].Unit, &cell.CoveredMS
			if cell.SpanMS == 0 {
				row.status = "outside_range"
				e.row(row)
				continue
			}
			e.metric(row, v)
		}
	}
	if e.err != nil {
		return e.err
	}
	e.w.Flush()
	return e.w.Error()
}

func optionalStamp(ms int64) string {
	if ms == 0 {
		return ""
	}
	return stampUTC(ms)
}
