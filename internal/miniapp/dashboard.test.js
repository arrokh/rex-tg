"use strict";

var assert = require("node:assert/strict");
var fs = require("node:fs");
var path = require("node:path");
var test = require("node:test");
var dashboard = require("./dashboard.js");
var fixture = JSON.parse(fs.readFileSync(path.join(__dirname, "dashboard.fixture.json"), "utf8"));

function cloneFixture() {
  return JSON.parse(JSON.stringify(fixture));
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
  var summary = dashboard.summarizeReport(fixture);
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

test("duration labels use compact units", function () {
  assert.equal(dashboard.formatDuration(30000), "30s");
  assert.equal(dashboard.formatDuration(3600000), "1h 0m");
});
