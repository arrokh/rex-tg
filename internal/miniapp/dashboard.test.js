"use strict";

var assert = require("node:assert/strict");
var fs = require("node:fs");
var path = require("node:path");
var test = require("node:test");
var dashboard = require("./dashboard.js");
var fixture = JSON.parse(fs.readFileSync(path.join(__dirname, "dashboard.fixture.json"), "utf8"));

function cloneFixture() {
  var copy = JSON.parse(JSON.stringify(fixture));
  copy.anomaly = { state: "normal", poll_ms: fixture.poll_ms, valid_samples: 24, required_samples: 12 };
  copy.incidents = copy.incidents.filter(function (incident) { return incident.category !== "traffic_anomaly"; });
  return copy;
}

test("synthetic traffic counts distinguish attempts, refusals, and resolved outcomes", function () {
  var totals = fixture.totals;
  var outcomes = dashboard.outcomeSummary(fixture);
  assert.equal(totals.initial + totals.retries + totals.fallback, 13);
  assert.equal(totals.attempts, 13);
  assert.equal(totals.refused, 4);
  assert.equal(outcomes.success, 9);
  assert.equal(outcomes.failures, 3);
  assert.equal(outcomes.unresolved, 1);
  assert.equal(outcomes.resolved, 12);
  assert.equal(outcomes.successRate, 9 / 12);
});

test("partial coverage and current queue gauges remain separate", function () {
  var summary = dashboard.summarizeReport(cloneFixture());
  assert.equal(summary.status, "Partial coverage");
  assert.equal(summary.tone, "warn");
  assert.equal(summary.coverage, 75600000 / 86400000);
  assert.equal(summary.gauges.pending, 2);
  assert.equal(summary.gauges.unknown, 0);
});

test("unresolved current delivery work is not reported as healthy", function () {
  var report = cloneFixture();
  report.gauges.unknown = 2;
  var summary = dashboard.summarizeReport(report);
  assert.equal(summary.status, "Delivery attention");
  assert.match(summary.reason, /unknown outcome/);
});

test("rate-limit holds and unrecovered outages produce explicit status", function () {
  var held = cloneFixture();
  held.hold_until = held.now + 30000;
  assert.equal(dashboard.summarizeReport(held).status, "Rate-limit hold");
  var outage = cloneFixture();
  outage.outage_since = outage.now - 60000;
  outage.totals.last_recovery = outage.outage_since - 1;
  assert.equal(dashboard.summarizeReport(outage).status, "Network issue");
});

test("missing coverage, stale data, and unavailable current gauges are not healthy", function () {
  var empty = cloneFixture();
  empty.covered_ms = 0;
  assert.equal(dashboard.summarizeReport(empty).status, "No coverage");
  var stale = cloneFixture();
  stale.last_flush = stale.now - 16 * 60 * 1000;
  assert.equal(dashboard.summarizeReport(stale).status, "Data is stale");
  var unavailable = cloneFixture();
  unavailable.gauges = null;
  assert.equal(dashboard.summarizeReport(unavailable).status, "Current state unavailable");
});

test("chart buckets preserve counts and distinguish covered, partial, and missing intervals", function () {
  var bins = dashboard.chartBuckets(fixture.series, 2);
  assert.equal(bins.length, 2);
  assert.equal(bins.reduce(function (sum, bin) { return sum + bin.attempts; }, 0), 13);
  assert.equal(bins.reduce(function (sum, bin) { return sum + bin.polls; }, 0), 3);
  assert.equal(bins.reduce(function (sum, bin) { return sum + bin.limits; }, 0), 1);
  assert.equal(bins.reduce(function (sum, bin) { return sum + bin.coveredMS; }, 0), 75600000);
  assert.equal(bins[0].spanMS, 57600000);
  assert.equal(bins[0].coverage, 1);
  assert.equal(bins[1].coverage, 0.625);

  var partial = dashboard.chartBuckets([{ start: 0, end: 4000, covered_ms: 3000, attempts: 1, polls: 0, limits: 0 }], 120)[0];
  assert.equal(partial.spanMS, 4000);
  assert.equal(partial.coverage, 0.75);
  var missing = dashboard.chartBuckets([{ start: 10, end: 20, covered_ms: 0, attempts: 0, polls: 0, limits: 0 }], 120)[0];
  assert.equal(missing.spanMS, 10);
  assert.equal(missing.coverage, 0);
});

test("range and selected-day queries match the dashboard API query contract", function () {
  assert.equal(dashboard.buildQuery({ range: "7d" }), "?range=7d");
  assert.equal(dashboard.buildQuery({ range: "bogus" }), "?range=24h");
  assert.equal(dashboard.buildQuery({ day: "2025-12-16", range: "24h" }), "?day=2025-12-16");
  assert.equal(dashboard.buildQuery({ day: "2025-02-30", range: "today" }), "?range=today");
  assert.equal(dashboard.isDay("2024-02-29"), true);
  assert.equal(dashboard.isDay("2025-02-29"), false);
});

test("coverage percentages preserve partial state near full coverage", function () {
  assert.equal(dashboard.formatCoverage(0.875), "87.5%");
  assert.equal(dashboard.formatCoverage(0.99899), "99.9%");
  assert.equal(dashboard.formatCoverage(1), "100%");
});

test("efficiency values expose unavailable ratios instead of inventing zeroes", function () {
  var display = dashboard.efficiencyDisplay({
    matched_covered_ms: 3600000,
    non_poll_attempts: 45,
    completed_turns: 10,
    requests_per_turn: 4.5,
    progress_attempts: 9,
    progress_overhead: 0.2,
    polls: 60,
    polls_per_covered_hour: 60,
    board_edit_attempts: 3
  });
  assert.equal(display.requestsPerTurn, "4.5 (45 / 10)");
  assert.equal(display.progressOverhead, "20% (9 / 45)");
  assert.equal(display.pollsPerCoveredHour, "60 (60 polls / 1h 0m matched)");
  assert.equal(display.matchedCoverage, "1h 0m");
  assert.equal(display.completedTurns, "10");
  assert.equal(display.boardEditAttempts, "3");
  assert.equal(dashboard.efficiencyDisplay({}).requestsPerTurn, "Not available");
  assert.equal(dashboard.efficiencyDisplay({ matched_covered_ms: 0, completed_turns: 0 }).completedTurns, "Not available");
});

test("incident filters combine category and status without mutating the report", function () {
  var incidents = [
    { category: "network", status: "active" },
    { category: "network", status: "resolved" },
    { category: "chat_hold", status: "active" },
    { category: "traffic_anomaly", status: "active" }
  ];
  assert.deepEqual(dashboard.filterIncidents(incidents, "network", "active"), [{ category: "network", status: "active" }]);
  assert.deepEqual(dashboard.filterIncidents(incidents, "all", "observed"), [{ category: "traffic_anomaly", status: "active" }]);
  assert.equal(incidents.length, 4);
});

test("incident methods are reduced to a fixed display label", function () {
  var display = dashboard.incidentDisplay({
    category: "telegram_429", status: "observed", method: "unexpected_method", start: 1000, end: 1000, count: 1
  }, "UTC");
  assert.match(display.details, /Other Telegram method/);
  assert.doesNotMatch(display.details, /unexpected_method/);
});

test("daily coverage envelopes do not claim exact gap times", function () {
  var display = dashboard.incidentDisplay({
    category: "telemetry_gap", status: "unknown", start: 1735689600000, end: 1735776000000,
    duration_ms: 0, count: 1, evidence: "daily totals show incomplete coverage; exact gap boundaries unavailable"
  }, "UTC");
  assert.match(display.when, /Reporting-day envelope/);
  assert.match(display.details, /exact gap boundaries unavailable/);
  assert.doesNotMatch(display.when, /observed through/);
  assert.equal(display.duration, "Duration unknown");
});

test("unknown incidents do not invent an end or duration", function () {
  var display = dashboard.incidentDisplay({
    category: "delivery_unknown", status: "unknown", start: 1000, end: 0,
    duration_ms: 0, count: 2, evidence: "committed state unavailable"
  }, "UTC");
  assert.equal(display.category, "Unknown delivery");
  assert.equal(display.status, "Unknown");
  assert.match(display.when, /End not observed/);
  assert.equal(display.duration, "Duration unknown");
  assert.match(display.details, /2/);
});

test("proposed anomaly observations stay informational and do not change health or delivery totals", function () {
  var report = cloneFixture();
  report.covered_ms = report.to - report.from;
  report.last_flush = report.now - 60000;
  report.anomaly = { state: "active", poll_ms: 30000, valid_samples: 24, required_samples: 12 };
  report.incidents = [{ category: "traffic_anomaly", status: "active" }];
  var summary = dashboard.summarizeReport(report);
  assert.equal(summary.status, "Healthy");
  assert.equal(summary.anomalyState, "active");
  assert.equal(summary.outcomes.unresolved, 1);
});

test("traffic anomaly timeline cards state that proposed criteria do not alert", function () {
  var display = dashboard.incidentDisplay({
    category: "traffic_anomaly", status: "active", start: 1735689600000, end: 0,
    duration_ms: 0, count: 2, actual: 24, baseline: 4, threshold: 20, sample_size: 12, poll_ms: 30000
  }, "UTC");
  assert.equal(display.category, "Traffic anomaly observation");
  assert.equal(display.status, "Observation");
  assert.match(display.details, /Informational only; proposed detector settings are not alerts/);
});

test("duration labels use compact units", function () {
  assert.equal(dashboard.formatDuration(30000), "30s");
  assert.equal(dashboard.formatDuration(3600000), "1h 0m");
});
