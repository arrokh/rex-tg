(function (root, factory) {
  var analysis = factory();
  if (typeof module === "object" && module.exports) { module.exports = analysis; }
  if (root && root.document) { analysis.start(root, root.document); }
})(typeof window === "undefined" ? null : window, function () {
  "use strict";

  var DAYS = ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"];
  var MAX_TABLE_ROWS = 200;
  var MINUS = "\u2212";
  var EXPIRED = "Dashboard session expired. Run rex-tg dashboard again on your Mac, or reopen the dashboard from Telegram.";
  var SUPERSEDED = "The comparison changed during the export. No file was saved; choose the download again.";
  var FALLBACK = "This Telegram client cannot save files. On your Mac, run rex-tg dashboard and download the file from that browser.";

  function has(value) { return value !== null && value !== undefined && Number.isFinite(Number(value)); }

  function decimal(value, digits) {
    return Number(value).toLocaleString(undefined, { maximumFractionDigits: digits });
  }

  function query(pairs) {
    var params = new URLSearchParams();
    pairs.forEach(function (pair) { if (pair[1]) { params.set(pair[0], String(pair[1])); } });
    return params.toString();
  }

  function stateQuery(state) {
    var custom = state.range === "custom", versions = state.base === "version";
    return query([
      ["range", state.range], ["from", custom && state.from], ["to", custom && state.to], ["base", state.base],
      ["version", state.version], ["base_version", versions && state.baseVersion],
      ["dimension", state.dimension], ["granularity", state.granularity]
    ]);
  }

  function stateProblem(state) {
    if (state.range === "custom") {
      if (!state.from || !state.to) { return "Choose both dates of the range."; }
      if (state.from > state.to) { return "The start date is after the end date."; }
    }
    if (state.base === "version" && (!state.version || !state.baseVersion || state.version === state.baseVersion)) {
      return "Choose two different versions to compare.";
    }
    return "";
  }

  function filterQuery(filters) {
    return query(["range", "from", "to", "base", "version", "base_version", "dimension", "granularity", "as_of"].map(function (key) {
      return [key, filters[key]];
    }));
  }

  function formatDuration(ms) {
    var seconds = Math.floor(Number(ms) / 1000);
    var days = Math.floor(seconds / 86400), hours = Math.floor(seconds % 86400 / 3600), minutes = Math.floor(seconds % 3600 / 60);
    if (days) { return days + "d " + hours + "h"; }
    if (hours) { return hours + "h " + minutes + "m"; }
    return minutes ? minutes + "m " + seconds % 60 + "s" : seconds + "s";
  }

  function formatNumber(value, unit) {
    if (unit === "ratio") { return decimal(value * 100, 1) + "%"; }
    if (unit === "ms") { return Math.abs(value) < 1000 ? decimal(value, 0) + " ms" : decimal(value / 1000, 2) + " s"; }
    if (unit === "percentage_points") { return decimal(value, 1) + " pp"; }
    return decimal(value, unit === "count" ? 0 : 2);
  }

  function formatValue(value, unit) {
    if (!value || !has(value.value)) { return "Not available"; }
    return value.over_limit ? "Over 5 min" : formatNumber(value.value, unit);
  }

  function signed(value, text) { return value > 0 ? "+" + text : value < 0 ? MINUS + text : text; }

  function formatChange(metric) {
    if (!has(metric.change)) { return "N/A"; }
    return signed(metric.change, formatNumber(Math.abs(metric.change), metric.change_unit));
  }

  function formatRelative(metric) {
    if (metric.relative_state === "new") { return "New"; }
    if (metric.relative_state !== "ok" || !has(metric.relative)) { return "N/A"; }
    return signed(metric.relative, formatNumber(Math.abs(metric.relative), "ratio"));
  }

  function formatParts(value, unit) {
    if (!value || !has(value.value)) { return ""; }
    var parts = [];
    if (has(value.numerator) && has(value.denominator)) {
      parts.push((unit === "ms" ? formatDuration(value.numerator) + " total" : decimal(value.numerator, 0)) + " / " +
        (unit === "per_hour" ? formatDuration(value.denominator) : decimal(value.denominator, 0)));
    }
    if (has(value.samples)) { parts.push(decimal(value.samples, 0) + " samples"); }
    return parts.join(" · ");
  }

  function heatState(cell, metric) {
    if (!cell.span_ms) { return "outside"; }
    var value = cell.values[metric];
    if (!value || !has(value.value)) { return "missing"; }
    return Number(value.value) === 0 ? "zero" : "value";
  }

  function downloadSupport(win) {
    if (!win.URL || typeof win.URL.createObjectURL !== "function" || !win.HTMLAnchorElement || !("download" in win.HTMLAnchorElement.prototype)) { return "no"; }
    var app = win.Telegram && win.Telegram.WebApp;
    if (!app || !app.initData) { return "yes"; }
    return ["tdesktop", "macos", "weba", "webk", "web", "unigram"].indexOf(app.platform) >= 0 ? "maybe" : "no";
  }

  // exportFile saves a file only if it matches the comparison on the page.
  function exportFile(deps) {
    if (deps.support === "no") { return Promise.resolve("unsupported"); }
    var filters = filterQuery(deps.displayed.filters);
    return deps.fetchExport(filters + "&format=" + deps.format).then(function (file) {
      if (!deps.current()) { return "superseded"; }
      if (file.snapshot === deps.displayed.snapshot) { deps.save(file); return "saved"; }
      return deps.fetchAnalysis(filters).then(function (analysis) {
        if (!deps.current()) { return "superseded"; }
        deps.show(analysis);
        if (analysis.snapshot !== file.snapshot) { return "changed"; }
        deps.save(file);
        return "revised";
      });
    });
  }

  function start(win, doc) {
    var section = doc.getElementById("compare");
    if (!section || typeof win.dashboardAnalysisFetch !== "function") { return; }
    var state = { range: "24h", base: "previous", version: "", baseVersion: "", from: "", to: "", dimension: "total", granularity: "total" };
    var shown = null, controller = null, exporting = null, objectURL = "", heatMetric = "attempts_per_hour", stopped = false;

    function byId(id) { return doc.getElementById(id); }
    function el(tag, text, className) {
      var node = doc.createElement(tag);
      if (text !== undefined) { node.textContent = text; }
      if (className) { node.className = className; }
      return node;
    }
    function status(id, text, tone) {
      byId(id).textContent = text;
      byId(id).setAttribute("data-tone", tone || "neutral");
    }
    function stamp(ms, zone) {
      if (!ms) { return "Not recorded"; }
      return new Intl.DateTimeFormat(undefined, { timeZone: zone, dateStyle: "medium", timeStyle: "short" }).format(new Date(ms));
    }
    function offset(seconds) {
      var minutes = Math.abs(seconds) / 60;
      return "UTC" + (seconds < 0 ? MINUS : "+") + String(Math.floor(minutes / 60)).padStart(2, "0") + ":" + String(minutes % 60).padStart(2, "0");
    }
    function setExports(enabled) {
      ["export-csv", "export-json"].forEach(function (id) { byId(id).disabled = !enabled; });
    }

    function syncControls() {
      var versions = state.base === "version", custom = state.range === "custom";
      byId("compare-base-version-field").hidden = !versions;
      byId("compare-from-field").hidden = !custom;
      byId("compare-to-field").hidden = !custom;
    }

    function setVersions(list) {
      var items = (list || []).map(function (v) { return { value: v.version, label: v.version }; });
      byId("compare-version").items = state.base === "version" ? items : [{ value: "", label: "All versions" }].concat(items);
      byId("compare-base-version").items = items;
    }

    function chooseVersions() {
      var known = (shown && shown.versions || []).map(function (v) { return v.version; });
      if (!state.version) { state.version = known[0] || ""; }
      if (!state.baseVersion || state.baseVersion === state.version) {
        state.baseVersion = known.filter(function (v) { return v !== state.version; })[0] || "";
      }
      byId("compare-version").value = state.version;
      byId("compare-base-version").value = state.baseVersion;
    }

    function renderPeriod(id, title, period, zone) {
      var card = byId(id);
      card.replaceChildren(el("h3", title + (period.version ? " · version " + period.version : "")));
      card.appendChild(el("p", stamp(period.from, zone) + " – " + stamp(period.to, zone)));
      card.appendChild(el("p", period.available
        ? formatDuration(period.covered_ms) + " covered of " + formatDuration(period.span_ms) + " · " + formatDuration(period.matched_covered_ms) + " matched with turns"
        : "Not available. Missing data is not zero activity."));
      card.appendChild(el("p", "Versions: " + (period.versions.join(", ") || "none recorded") + " · Poll timeout: " +
        (period.poll_ms.map(formatDuration).join(", ") || "not recorded")));
      if (period.stored_days.length) {
        var other = el("details"), days = el("ul");
        other.appendChild(el("summary", "Daily totals in another timezone (" + period.stored_days.length + ")"));
        period.stored_days.forEach(function (day) {
          days.appendChild(el("li", day.day + " in " + day.zone + " · " + formatDuration(day.covered_ms) + " covered"));
        });
        other.appendChild(days);
        card.appendChild(other);
      }
      if (period.gap_count) {
        var details = el("details");
        details.appendChild(el("summary", decimal(period.gap_count, 0) + " gap" + (period.gap_count === 1 ? "" : "s") + " in the records · " + formatDuration(period.missing_ms) + " missing"));
        var list = el("ul");
        period.gaps.slice(0, 20).forEach(function (gap) {
          list.appendChild(el("li", stamp(gap.start, zone) + " – " + stamp(gap.end, zone) + (gap.covered_ms ? " (partly covered)" : "")));
        });
        if (period.gap_count > list.children.length) { list.appendChild(el("li", "The export lists more gaps.")); }
        details.appendChild(list);
        card.appendChild(details);
      }
    }

    function renderMetrics(a) {
      var body = byId("compare-metrics");
      body.replaceChildren();
      a.metrics.forEach(function (metric) {
        var row = el("tr"), name = el("th", metric.label);
        name.scope = "row";
        row.appendChild(name);
        [metric.current, metric.baseline].forEach(function (value) {
          var cell = el("td", formatValue(value, metric.unit)), parts = formatParts(value, metric.unit);
          if (parts) { cell.appendChild(el("small", parts)); }
          row.appendChild(cell);
        });
        row.appendChild(el("td", formatChange(metric)));
        row.appendChild(el("td", formatRelative(metric)));
        body.appendChild(row);
      });
    }

    function renderRows(a) {
      var box = byId("compare-rows");
      box.hidden = !a.rows.length;
      if (!a.rows.length) { return; }
      var visible = a.rows.slice(0, MAX_TABLE_ROWS);
      byId("compare-rows-summary").textContent = "Show rows (" + (visible.length < a.rows.length
        ? "first " + decimal(visible.length, 0) + " of " + decimal(a.rows.length, 0) + "; the export has all" : decimal(a.rows.length, 0)) + ")";
      var head = byId("compare-rows-head"), body = byId("compare-rows-body");
      head.replaceChildren();
      ["Period", "Start", "Item"].concat(a.row_metrics.map(function (m) { return m.label; }), "Covered time").forEach(function (label) {
        var cell = el("th", label);
        cell.scope = "col";
        head.appendChild(cell);
      });
      body.replaceChildren();
      visible.forEach(function (row) {
        var tr = el("tr");
        [row.period === "current" ? "Current" : "Baseline", stamp(row.start, a.zone) + " (" + offset(row.offset_sec) + ")", row.item === "all" ? "All" : row.item]
          .concat(row.values.map(function (value, i) { return formatValue(value, a.row_metrics[i].unit); }), formatDuration(row.covered_ms))
          .forEach(function (text) { tr.appendChild(el("td", text)); });
        body.appendChild(tr);
      });
    }

    function renderHeatmap(a) {
      var heat = a.heatmap, area = byId("heatmap-area");
      area.hidden = !heat.available;
      if (!heat.available) {
        byId("heatmap-note").textContent = "The hourly heatmap is not available. It needs five-minute detail, which is kept for 30 days. Daily totals cannot show hours.";
        return;
      }
      var at = Math.max(0, heat.metrics.findIndex(function (m) { return m.key === heatMetric; })), spec = heat.metrics[at];
      byId("heatmap-note").textContent = "Current period" + (a.current.version ? ", version " + a.current.version : "") + ": " + stamp(heat.from, a.zone) + " – " + stamp(heat.to, a.zone) +
        ", timezone " + a.zone + "." + (heat.clipped ? " Earlier days have daily totals only and are left out." : "") +
        (a.clock_changes.length ? " A clock change is in the compared ranges: a repeated hour adds up both passes, and a skipped hour does not exist." : "");
      var max = heat.cells.reduce(function (top, cell) { return Math.max(top, Number(cell.values[at].value) || 0); }, 0);
      byId("heatmap-legend-max").textContent = max ? formatNumber(max, spec.unit) : "0";
      byId("heatmap-caption").textContent = spec.label + " by weekday and hour, " + a.zone;
      var grid = byId("heatmap-body"), table = byId("heatmap-table-body");
      grid.replaceChildren();
      table.replaceChildren();
      DAYS.forEach(function (day, n) {
        var row = el("tr"), name = el("th", day.slice(0, 3));
        name.scope = "row";
        name.setAttribute("aria-label", day);
        row.appendChild(name);
        heat.cells.slice(n * 24, n * 24 + 24).forEach(function (cell) {
          var kind = heatState(cell, at), value = cell.values[at];
          var texts = { outside: "Not in range", missing: "No data", zero: "0" };
          var td = el("td");
          td.setAttribute("data-state", kind);
          if (kind === "value") {
            td.textContent = formatNumber(value.value, spec.unit);
            td.style.setProperty("--heat", Math.round(8 + 34 * value.value / max) + "%");
          } else if (kind === "zero") {
            td.textContent = "0";
          } else {
            td.appendChild(el("span", texts[kind], "sr-only"));
          }
          row.appendChild(td);
          if (kind !== "outside") {
            var item = el("tr"), label = el("th", day + " " + String(cell.hour).padStart(2, "0") + ":00");
            label.scope = "row";
            item.appendChild(label);
            item.appendChild(el("td", kind === "missing" ? "No data" : formatNumber(value.value, spec.unit)));
            item.appendChild(el("td", kind === "missing" ? "No data" : decimal(value.numerator, 0)));
            item.appendChild(el("td", formatDuration(cell.covered_ms) + " of " + formatDuration(cell.span_ms)));
            table.appendChild(item);
          }
        });
        grid.appendChild(row);
      });
    }

    function render(a) {
      shown = a;
      byId("compare-results").hidden = false;
      setVersions(a.versions);
      byId("compare-version").value = state.version;
      byId("compare-base-version").value = state.baseVersion;
      byId("compare-tag").textContent = a.zone + " · " + (a.resolution === "day" ? "daily totals" : "five-minute detail");
      var hour = byId("compare-hour");
      if (a.resolution === "day") { hour.setAttribute("disabled", ""); } else { hour.removeAttribute("disabled"); }
      renderPeriod("compare-current", "Current", a.current, a.zone);
      renderPeriod("compare-baseline", "Baseline", a.baseline, a.zone);
      var notices = byId("compare-notices");
      notices.replaceChildren();
      a.notices.forEach(function (notice) {
        var item = el("li", notice.message);
        item.setAttribute("data-level", notice.level);
        notices.appendChild(item);
      });
      renderMetrics(a);
      renderRows(a);
      renderHeatmap(a);
    }

    function captured(a) {
      return "Captured " + stamp(a.generated_at, a.zone) + " · data to " + stamp(a.watermark, a.zone) + " · collection started " + stamp(a.collection_start, a.zone) + ".";
    }

    function expired(error) { return error && (error.status === 401 || error.status === 403); }
    function problemText(error, fallback) { return expired(error) ? EXPIRED : error && error.status ? error.message : fallback; }

    function load() {
      if (stopped) { return Promise.resolve(); }
      if (controller) { controller.abort(); controller = null; }
      if (exporting) { exporting.abort(); }
      setExports(false);
      var problem = stateProblem(state);
      if (problem) { status("compare-status", problem, "warn"); return Promise.resolve(); }
      var mine = controller = new win.AbortController();
      status("compare-status", "Loading the comparison…");
      return win.dashboardAnalysisFetch(stateQuery(state), mine.signal).then(function (a) {
        if (mine.signal.aborted) { return; }
        render(a);
        status("compare-status", (a.comparable ? "" : "An exact comparison is not available. ") + captured(a), a.comparable ? "neutral" : "warn");
        setExports(true);
      }).catch(function (error) {
        if (mine.signal.aborted) { return; }
        byId("compare-results").hidden = true;
        status("compare-status", problemText(error, "Could not load the comparison. Check the connection and try again."), "bad");
        if (expired(error)) { stopped = true; }
      }).then(function () { if (controller === mine) { controller = null; } });
    }

    function release() {
      if (objectURL) { win.URL.revokeObjectURL(objectURL); objectURL = ""; }
    }

    function save(file) {
      release();
      objectURL = win.URL.createObjectURL(file.blob);
      var link = el("a");
      link.href = objectURL;
      link.download = file.filename;
      link.hidden = true;
      doc.body.appendChild(link);
      link.click();
      link.remove();
      win.setTimeout(release, 30000);
    }

    function download(format) {
      if (!shown || exporting || controller || stopped) { return; }
      var support = downloadSupport(win);
      var mine = exporting = new win.AbortController();
      setExports(false);
      status("export-status", "Preparing the " + format.toUpperCase() + " file…");
      var target = shown;
      exportFile({
        displayed: target, format: format, support: support,
        current: function () { return !mine.signal.aborted; },
        fetchExport: function (q) { return win.dashboardExport(q, mine.signal); },
        fetchAnalysis: function (q) { return win.dashboardAnalysisFetch(q, mine.signal); },
        show: function (a) { render(a); status("compare-status", "The stored data was revised. " + captured(a), "warn"); },
        save: save
      }).then(function (result) {
        var hint = support === "maybe" ? " If no file appears, this Telegram client blocks downloads. On your Mac, run rex-tg dashboard and download it there." : "";
        var messages = {
          saved: "The download has started. It has the same snapshot as this page." + hint,
          revised: "The stored data changed since the page was loaded. The comparison was refreshed, and the file matches it." + hint,
          changed: "The stored data changed during the export. The comparison was refreshed. No file was saved; try again.",
          superseded: SUPERSEDED,
          unsupported: FALLBACK
        };
        status("export-status", messages[result], result === "saved" ? "neutral" : "warn");
      }).catch(function (error) {
        if (mine.signal.aborted) { status("export-status", SUPERSEDED, "warn"); return; }
        if (error && error.status === 409) {
          status("export-status", "The displayed snapshot was too old. The comparison is refreshed; choose the download again.", "warn");
          return load();
        }
        if (expired(error)) { stopped = true; }
        status("export-status", problemText(error, "The export failed. Check the connection and try again.") + " No file was saved.", "bad");
      }).then(function () {
        exporting = null;
        setExports(!stopped && !controller && !!shown && !byId("compare-results").hidden);
      });
    }

    function onSelect(id, apply) {
      byId(id).addEventListener("valuechange", function (event) {
        var value = event.detail && event.detail.value;
        if (Array.isArray(value)) { value = value[0]; }
        apply(value == null ? "" : String(value));
      });
    }
    function bind(id, key) {
      onSelect(id, function (value) {
        if (state[key] === value) { return; }
        state[key] = value;
        if (key === "base") {
          setVersions(shown && shown.versions);
          if (value === "version") { chooseVersions(); } else { state.version = ""; byId("compare-version").value = ""; }
        }
        syncControls();
        load();
      });
    }
    bind("compare-range", "range");
    bind("compare-base", "base");
    bind("compare-version", "version");
    bind("compare-base-version", "baseVersion");
    bind("compare-from", "from");
    bind("compare-to", "to");
    bind("compare-dimension", "dimension");
    bind("compare-granularity", "granularity");
    onSelect("heatmap-metric", function (value) {
      heatMetric = value;
      if (shown) { renderHeatmap(shown); }
    });
    byId("compare-refresh").addEventListener("action", load);
    byId("export-csv-action").addEventListener("action", function () { download("csv"); });
    byId("export-json-action").addEventListener("action", function () { download("json"); });
    win.addEventListener("pagehide", function () {
      stopped = true;
      if (controller) { controller.abort(); }
      if (exporting) { exporting.abort(); }
      release();
    });
    if (downloadSupport(win) === "no") { status("export-status", FALLBACK, "warn"); }
    syncControls();
    load();
  }

  return {
    downloadSupport: downloadSupport,
    exportFile: exportFile,
    filterQuery: filterQuery,
    formatChange: formatChange,
    formatRelative: formatRelative,
    formatValue: formatValue,
    heatState: heatState,
    stateProblem: stateProblem,
    stateQuery: stateQuery,
    start: start
  };
});
