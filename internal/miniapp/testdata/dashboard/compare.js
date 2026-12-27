(async function () {
  function ensure(ok, label) { if (!ok) throw Error(label); }
  function text(id) { return document.getElementById(id).textContent; }
  var nativeDelay = function () { return new Promise(function (resolve) { setTimeout(resolve, 50); }); };
  async function until(check, label) {
    for (var i = 0; i < 100; i++) { if (check()) return; await nativeDelay(); }
    throw Error("Timed out: " + label + " / " + text("compare-status") + " / " + text("export-status"));
  }
  var agent = window.rexTgUIAgent, analyses = 0, load = window.dashboardAnalysisFetch, fetchExport = window.dashboardExport;
  window.dashboardAnalysisFetch = function (query, signal) { analyses++; return load(query, signal); };
  async function set(label, value) {
    document.getElementById("compare").scrollIntoView();
    var before = analyses, result = await agent.act({ steps: [{ ref: label, action: "setValue", args: [value] }] });
    ensure(result.ok, "could not set " + label + ": " + JSON.stringify(result));
    return before;
  }
  async function ready() { await until(function () { return !document.getElementById("export-csv").disabled; }, "comparison ready"); }
  function value(label, column) {
    var row = Array.from(document.querySelectorAll("#compare-metrics tr")).find(function (tr) { return tr.cells[0].textContent === label; });
    ensure(row, "metric missing: " + label);
    return row.cells[column].firstChild.textContent;
  }

  await ready();
  ensure(/Asia\/Jakarta/.test(text("compare-tag")), "reporting timezone is not shown");
  ensure(/covered/.test(text("compare-notices")), "partial coverage is not explained");
  ensure(document.querySelectorAll("#heatmap-body td").length === 168, "heatmap cells");
  ensure(document.querySelectorAll("#heatmap-table-body tr").length > 0, "heatmap table alternative");
  await set("Heatmap metric", "turns_per_hour");
  await until(function () { return /Completed turns/.test(text("heatmap-caption")); }, "heatmap metric");

  await set("Period", "7d"); await ready();
  ["missing", "zero", "value"].forEach(function (state) { ensure(document.querySelector('#heatmap-body td[data-state="' + state + '"]'), "no heatmap state " + state); });
  ensure(Array.from(document.querySelectorAll('#heatmap-body td[data-state="missing"]')).every(function (td) { return /No data/.test(td.textContent); }), "missing cells need text");
  await set("Compare with", "version");
  await until(function () { return /version 0\.10\.0/.test(text("compare-current")) && /version 0\.9\.0/.test(text("compare-baseline")); }, "version comparison");
  await ready();
  ensure(/Covered time differs/.test(text("compare-notices")), "unequal covered time is not explained");
  await set("Rows", "hour"); await ready();
  ensure(document.querySelectorAll("#compare-rows-body tr").length > 24, "hourly rows");

  var saved = [], create = URL.createObjectURL, revoke = URL.revokeObjectURL, revoked = 0;
  URL.createObjectURL = function (blob) { saved.push(blob); return create.call(URL, blob); };
  URL.revokeObjectURL = function (url) { revoked++; return revoke.call(URL, url); };
  document.addEventListener("click", function (event) { if (event.target.download) { saved.name = event.target.download; event.preventDefault(); } }, true);
  document.getElementById("export-json").click();
  await until(function () { return saved.length === 1; }, "JSON export");
  await until(function () { return /download has started/.test(text("export-status")); }, "export status");
  var file = JSON.parse(await saved[0].text());
  ensure(/^rex-tg-dashboard-\d{8}T\d{6}Z\.json$/.test(saved.name), "file name");
  var attempts = file.metrics.find(function (m) { return m.key === "attempts"; });
  ensure(attempts.current.value.toLocaleString() === value("Outbound attempts", 1) && attempts.baseline.value.toLocaleString() === value("Outbound attempts", 2), "file and page differ");
  await window.__advance(30000);
  ensure(revoked === 1, "object URL was not released");

  await ready();
  window.dashboardExport = function (query, signal) { return new Promise(function (resolve, reject) { signal.addEventListener("abort", function () { reject(new Error("aborted")); }); }); };
  document.getElementById("export-csv").click();
  await set("Rows", "total");
  await until(function () { return /comparison changed during the export/.test(text("export-status")); }, "superseded export");
  await ready();
  ensure(saved.length === 1, "an export of old filters was saved");

  window.dashboardExport = function () { return Promise.reject(Object.assign(new Error("Synthetic failure."), { status: 503 })); };
  await ready();
  document.getElementById("export-csv").click();
  await until(function () { return /No file was saved/.test(text("export-status")); }, "failed export");
  ensure(saved.length === 1, "a failed response was saved");
  window.dashboardExport = fetchExport;

  window.Telegram = { WebApp: { initData: "synthetic", platform: "ios" } };
  await ready();
  document.getElementById("export-csv").click();
  await until(function () { return /cannot save files/.test(text("export-status")); }, "unsupported client");
  ensure(!/https?:|initData|hash=/.test(text("export-status")) && saved.length === 1, "fallback leaked a link");
  delete window.Telegram;

  await set("Period", "custom");
  await until(function () { return /Choose both dates/.test(text("compare-status")) && document.getElementById("export-csv").disabled; }, "custom dates");
  window.dashboardAnalysisFetch = load;
  URL.createObjectURL = create; URL.revokeObjectURL = revoke;
  return { analyses: analyses, saved: saved.name };
})()
