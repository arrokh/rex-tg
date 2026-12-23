package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestIncidentTimelineKeepsCategoriesSeparateAcrossDSTDay(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2025, 11, 2, 0, 0, 0, 0, zone)
	end := start.AddDate(0, 0, 1)
	w := window{start: start, end: end, daily: true, step: end.Sub(start)}
	startMS, endMS := start.UnixMilli(), end.UnixMilli()
	events := []IncidentEvent{
		{AtMS: startMS - int64(30*time.Minute/time.Millisecond), SinceMS: startMS - int64(30*time.Minute/time.Millisecond), Category: "network", State: "opened", Count: 1},
		{AtMS: startMS + int64(time.Hour/time.Millisecond), SinceMS: startMS - int64(30*time.Minute/time.Millisecond), UntilMS: startMS + int64(time.Hour/time.Millisecond), Category: "network", State: "resolved", Count: 1},
		{AtMS: startMS - int64(20*time.Minute/time.Millisecond), SinceMS: startMS - int64(20*time.Minute/time.Millisecond), UntilMS: startMS + int64(2*time.Hour/time.Millisecond), Category: "chat_hold", State: "opened", Method: "sendMessage", Count: 1},
		{AtMS: startMS + int64(5*time.Minute/time.Millisecond), SinceMS: startMS + int64(5*time.Minute/time.Millisecond), UntilMS: startMS + int64(15*time.Minute/time.Millisecond), Category: "method_cooldown", State: "observed", Method: "sendMessage", Count: 1},
		{AtMS: startMS + int64(5*time.Minute/time.Millisecond), Category: "telegram_429", State: "observed", Method: "sendMessage", Count: 1},
		{AtMS: startMS + int64(10*time.Minute/time.Millisecond), Category: "delivery_unknown", State: "opened", Count: 1},
	}
	rows := []Batch{{Start: startMS, End: endMS, CoveredMS: endMS - startMS}}
	incidents, status := incidentsForReport(w, rows, events, nil, 30_000, end)
	byCategory := make(map[string][]Incident)
	for _, incident := range incidents {
		byCategory[incident.Category] = append(byCategory[incident.Category], incident)
	}
	if end.Sub(start) != 25*time.Hour || len(byCategory["network"]) != 1 || len(byCategory["chat_hold"]) != 1 ||
		len(byCategory["telegram_429"]) != 1 || len(byCategory["method_cooldown"]) != 1 || len(byCategory["delivery_unknown"]) != 1 {
		t.Fatalf("incident categories or DST duration: %s %+v", end.Sub(start), incidents)
	}
	network := byCategory["network"][0]
	hold := byCategory["chat_hold"][0]
	if network.Status != "resolved" || network.StartedInRange || network.DurationMS != int64(time.Hour/time.Millisecond) || network.End != startMS+int64(time.Hour/time.Millisecond) {
		t.Fatalf("network incident = %+v", network)
	}
	if hold.Status != "resolved" || hold.DurationMS != int64(2*time.Hour/time.Millisecond) || hold.End != startMS+int64(2*time.Hour/time.Millisecond) {
		t.Fatalf("chat hold was incorrectly resolved by the network response: %+v", hold)
	}
	if byCategory["telegram_429"][0].Status != "observed" || byCategory["method_cooldown"][0].Status != "resolved" {
		t.Fatalf("429 observation and method cooldown were conflated: %+v", incidents)
	}
	unknown := byCategory["delivery_unknown"][0]
	if unknown.Status != "active" || unknown.End != 0 || unknown.StartedInRange != true {
		t.Fatalf("unknown delivery was closed without evidence: %+v", unknown)
	}
	if status.State != "cold_start" {
		t.Fatalf("empty anomaly history state = %q, want cold_start", status.State)
	}
}

func TestOpenNetworkIncidentBecomesUnknownAcrossTrailingCoverageGap(t *testing.T) {
	start := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	from, to := start.UnixMilli(), start.Add(15*time.Minute).UnixMilli()
	w := window{start: start, end: start.Add(15 * time.Minute), step: interval}
	events := []IncidentEvent{{AtMS: from + 1_000, SinceMS: from + 1_000, Category: "network", State: "opened", Count: 1}}
	rows := []Batch{{Start: from, End: from + 10*60_000, CoveredMS: 10 * 60_000}}
	gaps := coverageGaps(w, rows, to)
	got := networkIncidents(events, gaps, from, to)
	if len(got) != 1 || got[0].Status != "unknown" || got[0].End != 0 || got[0].DurationMS != 0 {
		t.Fatalf("network outage ended on a reporting gap: %+v; gaps=%+v", got, gaps)
	}
}

func TestDailyCoverageGapsStayCoarseWhenSettingsSplitTheDay(t *testing.T) {
	start := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	w := window{start: start, end: end, daily: true, step: 24 * time.Hour}
	startMS, endMS := start.UnixMilli(), end.UnixMilli()
	full := []Batch{
		{Start: startMS, End: endMS, CoveredMS: 12 * 60 * 60 * 1000, Version: "v1", PollMS: 30_000, Zone: "UTC"},
		{Start: startMS, End: endMS, CoveredMS: 12 * 60 * 60 * 1000, Version: "v2", PollMS: 60_000, Zone: "UTC"},
	}
	if gaps := coverageGaps(w, full, endMS); len(gaps) != 0 {
		t.Fatalf("split full-day coverage was reported as missing: %+v", gaps)
	}
	partial := []Batch{
		{Start: startMS, End: endMS, CoveredMS: 4 * 60 * 60 * 1000, Version: "v1", PollMS: 30_000, Zone: "UTC"},
		{Start: startMS, End: endMS, CoveredMS: 2 * 60 * 60 * 1000, Version: "v2", PollMS: 60_000, Zone: "UTC"},
	}
	gaps := coverageGaps(w, partial, endMS)
	if len(gaps) != 1 || gaps[0].Status != "unknown" || gaps[0].Start != startMS || gaps[0].End != endMS || gaps[0].DurationMS != 0 || !strings.Contains(gaps[0].Evidence, "exact gap boundaries unavailable") {
		t.Fatalf("partial daily coverage invented precise gap boundaries: %+v", gaps)
	}
}

func TestOpenIncidentsBecomeUnknownAcrossInteriorCoverageGaps(t *testing.T) {
	start := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	from, to := start.UnixMilli(), start.Add(15*time.Minute).UnixMilli()
	w := window{start: start, end: start.Add(15 * time.Minute), step: interval}
	rows := []Batch{
		{Start: from, End: from + 5*60_000, CoveredMS: 5 * 60_000},
		{Start: from + 10*60_000, End: to, CoveredMS: 5 * 60_000},
	}
	gaps := coverageGaps(w, rows, to)
	networkEvent := []IncidentEvent{{AtMS: from + 1_000, SinceMS: from + 1_000, Category: "network", State: "opened", Count: 1}}
	network := networkIncidents(networkEvent, gaps, from, to)
	if len(network) != 1 || network[0].Status != "unknown" || network[0].End != 0 || network[0].DurationMS != 0 {
		t.Fatalf("open outage stayed active through an interior gap: %+v", network)
	}
	deliveryEvent := []IncidentEvent{{AtMS: from + 1_000, Category: "delivery_unknown", State: "opened", Count: 1}}
	delivery := deliveryUnknownIncidents(deliveryEvent, gaps, from, to)
	if len(delivery) != 1 || delivery[0].Status != "unknown" || delivery[0].DurationMS != 0 {
		t.Fatalf("unknown delivery stayed active through an interior gap: %+v", delivery)
	}
	report := Report{From: from, To: to, Now: to, OutageSince: from + 1_000, Incidents: append(gaps, network[0])}
	ReconcileSnapshotIncidents(&report)
	for _, incident := range report.Incidents {
		if incident.Category == "network" && (incident.Status != "unknown" || incident.End != 0 || incident.DurationMS != 0) {
			t.Fatalf("snapshot reconciliation erased gap uncertainty: %+v", incident)
		}
	}
}

func TestSnapshotReconciliationUsesAggregateEvidenceWithoutInventingTimes(t *testing.T) {
	r := Report{From: 100, To: 200, Now: 200, Gauges: &Gauges{Unknown: 2}}
	ReconcileSnapshotIncidents(&r)
	if len(r.Incidents) != 1 || r.Incidents[0].Category != "delivery_unknown" || r.Incidents[0].Status != "active" || r.Incidents[0].Count != 2 || r.Incidents[0].Start != 0 || r.Incidents[0].End != 0 {
		t.Fatalf("current aggregate did not reconcile safely: %+v", r.Incidents)
	}

	r.Incidents = []Incident{{Category: "delivery_unknown", Status: "active", Start: 120, Count: 1}}
	r.Gauges.Unknown = 0
	ReconcileSnapshotIncidents(&r)
	if got := r.Incidents[0]; got.Status != "unknown" || got.End != 0 || got.Count != 0 {
		t.Fatalf("missing resolution transition invented a close: %+v", got)
	}
}

func TestSnapshotReconciliationAcceptsSmallCurrentRangeLag(t *testing.T) {
	r := Report{To: 1_000, Now: 1_500, OutageSince: 600}
	ReconcileSnapshotIncidents(&r)
	if len(r.Incidents) != 1 || r.Incidents[0].Category != "network" || r.Incidents[0].Status != "active" {
		t.Fatalf("current snapshot was ignored because its query ended slightly earlier: %+v", r.Incidents)
	}
}

func TestTrafficAnomalyNeedsWarmupAndTwoBreachesThenTwoNormalBuckets(t *testing.T) {
	start := time.Date(2025, 3, 2, 0, 0, 0, 0, time.UTC)
	rows := make([]Batch, 0, 16)
	for i := 0; i < 12; i++ {
		rows = append(rows, anomalyBatch(start, i, 30_000, 4, interval.Milliseconds()))
	}
	rows = append(rows, anomalyBatch(start, 12, 30_000, 20, interval.Milliseconds()))
	w := window{start: start, end: start.Add(13 * interval), step: interval}
	oneBreach, state := detectTrafficAnomalies(rows, 30_000, w, rows[len(rows)-1].End)
	if len(oneBreach) != 0 || state.State != "candidate" || state.ValidSamples != 13 {
		t.Fatalf("one breach activated warning: incidents=%+v state=%+v", oneBreach, state)
	}

	rows = append(rows, anomalyBatch(start, 13, 30_000, 20, interval.Milliseconds()))
	w.end = start.Add(14 * interval)
	active, state := detectTrafficAnomalies(rows, 30_000, w, rows[len(rows)-1].End)
	if len(active) != 1 || active[0].Status != "active" || active[0].Start != rows[12].Start ||
		active[0].Actual != 20 || active[0].Baseline != 4 || active[0].Threshold != 20 || active[0].SampleSize != 13 ||
		state.State != "active" {
		t.Fatalf("two-bucket anomaly = %+v state=%+v", active, state)
	}

	rows = append(rows, anomalyBatch(start, 14, 30_000, 4, interval.Milliseconds()))
	w.end = start.Add(15 * interval)
	recovering, state := detectTrafficAnomalies(rows, 30_000, w, rows[len(rows)-1].End)
	if len(recovering) != 1 || recovering[0].Status != "active" || state.State != "recovering" {
		t.Fatalf("one normal bucket resolved anomaly: %+v state=%+v", recovering, state)
	}
	rows = append(rows, anomalyBatch(start, 15, 30_000, 4, interval.Milliseconds()))
	w.end = start.Add(16 * interval)
	resolved, state := detectTrafficAnomalies(rows, 30_000, w, rows[len(rows)-1].End)
	if len(resolved) != 1 || resolved[0].Status != "resolved" || resolved[0].End != rows[15].End ||
		resolved[0].DurationMS != int64(20*time.Minute/time.Millisecond) || state.State != "normal" {
		t.Fatalf("two normal buckets did not resolve anomaly: %+v state=%+v", resolved, state)
	}
}

func TestTrafficAnomalyStatusIsUnknownWhenLatestCompleteBucketIsMissing(t *testing.T) {
	start := time.Date(2025, 3, 4, 0, 0, 0, 0, time.UTC)
	rows := make([]Batch, 0, 12)
	for i := 0; i < 12; i++ {
		rows = append(rows, anomalyBatch(start, i, 30_000, 0, interval.Milliseconds()))
	}
	w := window{start: start, end: start.Add(14 * interval), step: interval}
	incidents, status := detectTrafficAnomalies(rows, 30_000, w, w.end.UnixMilli())
	if len(incidents) != 0 || status.State != "unknown" || status.ValidSamples != 12 {
		t.Fatalf("missing complete bucket was treated as zero traffic: incidents=%+v status=%+v", incidents, status)
	}
}

func TestTrafficAnomalyDoesNotResolveAcrossCoverageGapOrConfigurationChange(t *testing.T) {
	start := time.Date(2025, 3, 3, 0, 0, 0, 0, time.UTC)
	rows := make([]Batch, 0, 16)
	for i := 0; i < 12; i++ {
		rows = append(rows, anomalyBatch(start, i, 30_000, 0, interval.Milliseconds()))
	}
	rows = append(rows, anomalyBatch(start, 12, 30_000, 20, interval.Milliseconds()))
	rows = append(rows, anomalyBatch(start, 13, 30_000, 20, interval.Milliseconds()))
	rows = append(rows, anomalyBatch(start, 14, 30_000, 0, 0))
	rows = append(rows, anomalyBatch(start, 15, 30_000, 0, interval.Milliseconds()))
	w := window{start: start, end: start.Add(16 * interval), step: interval}
	gapResult, _ := detectTrafficAnomalies(rows, 30_000, w, rows[15].End)
	if len(gapResult) != 1 || gapResult[0].Status != "active" {
		t.Fatalf("a gap was treated as two normal samples: %+v", gapResult)
	}

	rows = append(rows, anomalyBatch(start, 16, 60_000, 0, interval.Milliseconds()))
	rows = append(rows, anomalyBatch(start, 17, 60_000, 0, interval.Milliseconds()))
	w.end = start.Add(18 * interval)
	reconfigured, state := detectTrafficAnomalies(rows, 60_000, w, rows[17].End)
	if len(reconfigured) != 1 || reconfigured[0].Status != "unknown" || reconfigured[0].End != 0 ||
		state.State != "cold_start" || state.ValidSamples != 2 {
		t.Fatalf("config change closed an old incident or reused its baseline: %+v state=%+v", reconfigured, state)
	}
}

func anomalyBatch(day time.Time, index int, pollMS, nonPoll, covered int64) Batch {
	start := day.Add(time.Duration(index) * interval).UnixMilli()
	return Batch{
		Start: start, End: start + interval.Milliseconds(), CoveredMS: covered, PollMS: pollMS,
		Counts: Counts{Attempts: nonPoll},
	}
}
