"use strict";

var assert = require("node:assert/strict");
var fs = require("node:fs");
var path = require("node:path");
var test = require("node:test");
var vm = require("node:vm");
var compare = require("./dashboard_analysis.js");

test("queries send only the filters of the chosen comparison", function () {
  var state = { range: "24h", base: "previous", version: "", baseVersion: "v1", from: "2026-01-01", to: "2026-01-02", dimension: "total", granularity: "total" };
  assert.equal(compare.stateQuery(state), "range=24h&base=previous&dimension=total&granularity=total");
  state.range = "custom"; state.base = "version"; state.version = "v2+dev";
  assert.equal(compare.stateQuery(state), "range=custom&from=2026-01-01&to=2026-01-02&base=version&version=v2%2Bdev&base_version=v1&dimension=total&granularity=total");
  assert.equal(compare.stateProblem(state), "");
  state.from = "2026-01-03";
  assert.match(compare.stateProblem(state), /start date/);
  state.from = "";
  assert.match(compare.stateProblem(state), /both dates/);
  state.range = "7d"; state.baseVersion = "v2+dev";
  assert.match(compare.stateProblem(state), /two different versions/);
});

test("an export query repeats the displayed filters and as-of time", function () {
  assert.equal(compare.filterQuery({ range: "24h", base: "previous", dimension: "total", granularity: "day", as_of: 1750161600000 }),
    "range=24h&base=previous&dimension=total&granularity=day&as_of=1750161600000");
});

test("values keep zero, missing and over-limit apart", function () {
  assert.equal(compare.formatValue({ value: 0 }, "count"), "0");
  assert.equal(compare.formatValue({ value: null }, "count"), "Not available");
  assert.equal(compare.formatValue({ value: 0.125 }, "ratio"), "12.5%");
  assert.equal(compare.formatValue({ value: 300000, over_limit: true }, "ms"), "Over 5 min");
  assert.equal(compare.formatValue({ value: 1500 }, "ms"), "1.5 s");
});

test("changes show percentage points, new and not available", function () {
  assert.equal(compare.formatChange({ change: 30, change_unit: "per_hour" }), "+30");
  assert.equal(compare.formatChange({ change: -12.5, change_unit: "percentage_points" }), "\u221212.5 pp");
  assert.equal(compare.formatChange({ change: null, change_unit: "count" }), "N/A");
  assert.equal(compare.formatRelative({ relative: 0.5, relative_state: "ok" }), "+50%");
  assert.equal(compare.formatRelative({ relative: null, relative_state: "new" }), "New");
  assert.equal(compare.formatRelative({ relative: null, relative_state: "not_available" }), "N/A");
});

test("heatmap cells separate missing, unused and quiet hours", function () {
  assert.equal(compare.heatState({ span_ms: 0, covered_ms: 0, values: [{ value: null }] }, 0), "outside");
  assert.equal(compare.heatState({ span_ms: 10, covered_ms: 0, values: [{ value: null }] }, 0), "missing");
  assert.equal(compare.heatState({ span_ms: 10, covered_ms: 10, values: [{ value: 0 }] }, 0), "zero");
  assert.equal(compare.heatState({ span_ms: 10, covered_ms: 5, values: [{ value: 2 }] }, 0), "value");
});

test("Telegram phones get the fallback, desktop clients may try", function () {
  function win(platform) {
    return {
      URL: { createObjectURL: function () {} }, HTMLAnchorElement: { prototype: { download: "" } },
      Telegram: platform && { WebApp: { initData: "signed", platform: platform } }
    };
  }
  assert.equal(compare.downloadSupport(win("")), "yes");
  assert.equal(compare.downloadSupport(win("tdesktop")), "maybe");
  assert.equal(compare.downloadSupport(win("ios")), "no");
  assert.equal(compare.downloadSupport(win("android")), "no");
  assert.equal(compare.downloadSupport({ HTMLAnchorElement: { prototype: {} } }), "no");
});

function exportDeps(changes) {
  var log = { saved: [], shown: [] };
  var deps = {
    displayed: { snapshot: "one", filters: { range: "24h", as_of: 5 } },
    format: "csv",
    support: "yes",
    current: function () { return true; },
    fetchExport: function (query) { log.query = query; return Promise.resolve({ blob: "file", filename: "x.csv", snapshot: "one" }); },
    fetchAnalysis: function () { return Promise.resolve({ snapshot: "two", filters: {} }); },
    show: function (analysis) { log.shown.push(analysis.snapshot); },
    save: function (file) { log.saved.push(file.snapshot); }
  };
  Object.assign(deps, changes);
  return { deps: deps, log: log };
}

test("an export of the displayed snapshot is saved", async function () {
  var t = exportDeps();
  assert.equal(await compare.exportFile(t.deps), "saved");
  assert.equal(t.log.query, "range=24h&as_of=5&format=csv");
  assert.deepEqual([t.log.saved, t.log.shown], [["one"], []]);
});

test("a revised snapshot refreshes the comparison before the file is saved", async function () {
  var t = exportDeps({ fetchExport: function () { return Promise.resolve({ snapshot: "two" }); } });
  assert.equal(await compare.exportFile(t.deps), "revised");
  assert.deepEqual([t.log.saved, t.log.shown], [["two"], ["two"]]);
  t = exportDeps({ fetchExport: function () { return Promise.resolve({ snapshot: "three" }); } });
  assert.equal(await compare.exportFile(t.deps), "changed");
  assert.deepEqual(t.log.saved, []);
});

test("an export of filters that are no longer chosen is dropped", async function () {
  var late = function () { return false; };
  var t = exportDeps({ current: late });
  assert.equal(await compare.exportFile(t.deps), "superseded");
  assert.deepEqual([t.log.saved, t.log.shown], [[], []]);
  var checks = 0;
  t = exportDeps({ current: function () { return ++checks === 1; }, fetchExport: function () { return Promise.resolve({ snapshot: "two" }); } });
  assert.equal(await compare.exportFile(t.deps), "superseded");
  assert.deepEqual([t.log.saved, t.log.shown], [[], []]);
});

test("unsupported clients and failed requests save nothing", async function () {
  var t = exportDeps({ support: "no" });
  assert.equal(await compare.exportFile(t.deps), "unsupported");
  assert.equal(t.log.query, undefined);
  t = exportDeps({ fetchExport: function () { return Promise.reject(Object.assign(new Error("x"), { status: 403 })); } });
  await assert.rejects(compare.exportFile(t.deps), { status: 403 });
  assert.deepEqual(t.log.saved, []);
});

function authWindow(respond, initData) {
  var requests = [];
  var win = {
    location: { hash: "", pathname: "/dashboard", search: "" },
    Telegram: initData ? { WebApp: { initData: initData } } : undefined
  };
  var context = vm.createContext({
    window: win, URLSearchParams: URLSearchParams,
    fetch: function (url, options) { requests.push({ url: url, options: options }); return Promise.resolve(respond()); }
  });
  vm.runInContext(fs.readFileSync(path.join(__dirname, "dashboard_auth.js"), "utf8"), context);
  return { win: win, requests: requests };
}

function fileResponse(headers) {
  return new Response("record\n", { headers: Object.assign({
    "Content-Type": "text/csv; charset=utf-8", "X-Dashboard-Snapshot": "abc",
    "Content-Disposition": "attachment; filename=rex-tg-dashboard-20261116T100000Z.csv"
  }, headers) });
}

test("a Mini App download signs the request in a header, never in the URL", async function () {
  var t = authWindow(function () { return fileResponse(); }, "synthetic-signature");
  var file = await t.win.dashboardExport("range=24h&format=csv");
  assert.equal(file.filename, "rex-tg-dashboard-20261116T100000Z.csv");
  assert.equal(file.snapshot, "abc");
  assert.equal(await file.blob.text(), "record\n");
  assert.equal(t.requests[0].url, "/api/dashboard/export?range=24h&format=csv");
  assert.equal(t.requests[0].options.headers["X-Telegram-Init-Data"], "synthetic-signature");
  assert.equal(t.requests[0].options.credentials, "same-origin");
});

test("error pages and unexpected responses never become a file", async function () {
  var denied = authWindow(function () { return new Response('{"error":"Open it again."}', { status: 403, headers: { "Content-Type": "application/json" } }); });
  await assert.rejects(denied.win.dashboardExport("format=csv"), { status: 403, message: "Open it again." });
  var proxy = authWindow(function () { return new Response("<html>login</html>", { headers: { "Content-Type": "text/html" } }); });
  await assert.rejects(proxy.win.dashboardExport("format=csv"), /not a dashboard export/);
  var name = authWindow(function () { return fileResponse({ "Content-Disposition": "attachment; filename=../../evil.csv" }); });
  await assert.rejects(name.win.dashboardExport("format=csv"), /not a dashboard export/);
});
