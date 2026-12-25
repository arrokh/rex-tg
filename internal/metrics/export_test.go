package metrics

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

type csvRow map[string]string

func parseCSV(t testing.TB, raw []byte) []csvRow {
	t.Helper()
	records, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	var rows []csvRow
	for _, record := range records[1:] {
		row := csvRow{}
		for i, name := range records[0] {
			row[name] = record[i]
		}
		rows = append(rows, row)
	}
	return rows
}

func findRow(t testing.TB, rows []csvRow, want csvRow) csvRow {
	t.Helper()
	for _, row := range rows {
		match := true
		for key, value := range want {
			match = match && row[key] == value
		}
		if match {
			return row
		}
	}
	t.Fatalf("no CSV row with %v", want)
	return nil
}

func exportBoth(t testing.TB, a Analysis) (Analysis, []csvRow) {
	t.Helper()
	rawJSON, err := Export(a, "json")
	if err != nil {
		t.Fatal(err)
	}
	var decoded Analysis
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatal(err)
	}
	rawCSV, err := Export(a, "csv")
	if err != nil {
		t.Fatal(err)
	}
	return decoded, parseCSV(t, rawCSV)
}

func TestExportsAgreeWithTheAnalysis(t *testing.T) {
	s := newAnalysisStore(t, "Asia/Jakarta")
	end := analysisNow.Truncate(interval)
	at := end.Add(-3 * time.Hour)
	turns := func(n int64) map[string]RuntimeActivity {
		return map[string]RuntimeActivity{"pi": {Outcomes: map[string]int64{"final": n}}}
	}
	s.add("v1", at, func(b *Batch) { b.Counts.Attempts, b.Counts.ActivityCoveredMS = 30, 0 })
	s.add("v1", at.Add(interval), func(b *Batch) {
		b.Counts.Attempts, b.Counts.Activity = 10, turns(3)
		b.Counts.Sources = map[string]int64{"outbox.sendMessage": 10}
	})
	s.add("v1", at.Add(2*interval), func(b *Batch) { b.CoveredMS, b.Counts.Activity = 0, turns(8) })
	a := s.analyze(AnalysisQuery{Range: "24h", Dimension: "source", Granularity: "day"})
	decoded, rows := exportBoth(t, a)

	if decoded.Snapshot != a.Snapshot || decoded.Schema != 1 || decoded.Zone != "Asia/Jakarta" || decoded.Current.FromUTC != "2026-06-16T12:00:00Z" ||
		decoded.Filters != a.Filters || decoded.GeneratedUTC == "" || decoded.Resolution != "five_minutes" || len(decoded.Versions) != 0 {
		t.Fatalf("JSON metadata: %+v", decoded)
	}
	for key, want := range map[string]string{
		"schema": "1", "snapshot": a.Snapshot, "timezone": "Asia/Jakarta", "resolution": "five_minutes",
		"generated_utc": a.GeneratedUTC, "filter_range": "24h", "filter_dimension": "source", "filter_granularity": "day",
	} {
		if got := findRow(t, rows, csvRow{"record": "meta", "metric": key})["text"]; got != want {
			t.Errorf("meta %s = %q, want %q", key, got, want)
		}
	}
	for i, m := range a.Metrics {
		if m.Key != decoded.Metrics[i].Key {
			t.Fatal("metric order differs")
		}
		for period, value := range map[string]MetricValue{"current": m.Current, "baseline": m.Baseline} {
			row := findRow(t, rows, csvRow{"record": "metric", "period": period, "metric": m.Key})
			if value.Value == nil {
				if row["value"] != "" || row["status"] != "not_available" {
					t.Errorf("%s %s: a missing value became %q", period, m.Key, row["value"])
				}
				continue
			}
			got, err := strconv.ParseFloat(row["value"], 64)
			if err != nil || got != *value.Value || row["status"] != "ok" || row["unit"] != m.Unit {
				t.Errorf("%s %s: %v, want exactly %v", period, m.Key, row, *value.Value)
			}
		}
	}
	perTurn := findRow(t, rows, csvRow{"record": "metric", "period": "current", "metric": "requests_per_turn"})
	if perTurn["numerator"] != "10" || perTurn["denominator"] != "3" || perTurn["value"] != "3.3333333333333335" || perTurn["matched_covered_ms"] != "300000" {
		t.Fatalf("matched ratio: %v", perTurn)
	}
	zero := findRow(t, rows, csvRow{"record": "metric", "period": "current", "metric": "retries"})
	if zero["value"] != "0" {
		t.Fatalf("a covered zero must be zero: %v", zero)
	}
	source := findRow(t, rows, csvRow{"record": "breakdown", "period": "current", "item": "outbox.sendMessage", "metric": "attempts", "value": "10"})
	if source["start_utc"] == "" || source["timezone"] != "Asia/Jakarta" || source["utc_offset_seconds"] != "25200" {
		t.Fatalf("breakdown row: %v", source)
	}
	findRow(t, rows, csvRow{"record": "heatmap", "metric": "attempts_per_hour", "item": "Wed 16:00"})
	findRow(t, rows, csvRow{"record": "notice", "metric": "no_data"})
	findRow(t, rows, csvRow{"record": "period", "period": "current", "metric": "gap_count", "value": strconv.Itoa(a.Current.GapCount)})
	findRow(t, rows, csvRow{"record": "heatmap", "item": "Mon 10:00", "status": "outside_range"})
	findRow(t, rows, csvRow{"record": "heatmap", "item": "Wed 17:00", "status": "not_available"})
}

func TestExportStatesAnUnavailableHeatmap(t *testing.T) {
	s := newAnalysisStore(t, "UTC")
	s.add("v1", time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC), nil)
	_, rows := exportBoth(t, s.analyze(AnalysisQuery{Range: "custom", From: "2026-04-15", To: "2026-04-15"}))
	if row := findRow(t, rows, csvRow{"record": "heatmap"}); row["status"] != "not_available" || row["value"] != "" {
		t.Fatalf("heatmap: %v", row)
	}
}

func TestExportNeutralizesFormulasAndEscapesText(t *testing.T) {
	for in, want := range map[string]string{
		"=1+1": "'=1+1", "+x": "'+x", "-2": "'-2", "@SUM(A1)": "'@SUM(A1)", " \t=1": "' \t=1", "\r\n=1": "'\n=1",
		"\u00a0=1": "'\u00a0=1", "\x00=1": "'\x00=1", "\uff1d1": "'\uff1d1", "\tplain": "'\tplain",
		`a "b", c` + "\nd": `a "b", c` + "\nd", "v1-2": "v1-2", "": "",
	} {
		a := Analysis{Notices: []Notice{{Code: "x", Message: in}}}
		raw, err := Export(a, "csv")
		if err != nil {
			t.Fatal(err)
		}
		if got := findRow(t, parseCSV(t, raw), csvRow{"record": "notice"})["text"]; got != want {
			t.Errorf("cell %q became %q, want %q", in, got, want)
		}
	}
	s := newAnalysisStore(t, "UTC")
	s.add("+evil", analysisNow.Truncate(interval).Add(-time.Hour), nil)
	raw, err := Export(s.analyze(AnalysisQuery{Dimension: "version"}), "csv")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), ",+evil") {
		t.Fatal("a version label can start a formula")
	}
}

func TestExportRejectsOversizeAndUnknownFormat(t *testing.T) {
	a := Analysis{Notices: []Notice{{Message: strings.Repeat("x", MaxExportBytes)}}}
	for _, format := range []string{"csv", "json"} {
		if raw, err := Export(a, format); !errors.Is(err, ErrTooLarge) || raw != nil {
			t.Errorf("%s: %d bytes, %v", format, len(raw), err)
		}
	}
	if _, err := Export(Analysis{}, "xlsx"); !errors.Is(err, ErrRange) {
		t.Errorf("unknown format: %v", err)
	}
}
