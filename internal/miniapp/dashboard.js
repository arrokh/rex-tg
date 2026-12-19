(function (root, factory) {
  var dashboard = factory();
  if (typeof module === "object" && module.exports) { module.exports = dashboard; }
  if (root && root.document) { dashboard.start(root, root.document); }
})(typeof window === "undefined" ? null : window, function () {
  "use strict";

  var RANGES = ["today", "24h", "7d", "30d"];
  var TRANSPORT_OUTCOMES = ["dns", "timeout", "connection", "network"];
  var REFRESH_MS = 60 * 1000;
  var STALE_MS = 15 * 60 * 1000;
  var NUMBER = new Intl.NumberFormat();
  var PERCENT = new Intl.NumberFormat(undefined, { maximumFractionDigits: 0 });

  function count(value) {
    var n = Number(value);
    return Number.isFinite(n) && n > 0 ? n : 0;
  }

  function timestamp(value) {
    var n = Number(value);
    return Number.isFinite(n) && n > 0 ? n : 0;
  }

  function mapValue(map, key) {
    return map && Object.prototype.hasOwnProperty.call(map, key) ? count(map[key]) : 0;
  }

  function isDay(value) {
    if (!/^\d{4}-\d{2}-\d{2}$/.test(String(value || ""))) { return false; }
    var parts = value.split("-").map(Number);
    var date = new Date(Date.UTC(parts[0], parts[1] - 1, parts[2]));
    return date.getUTCFullYear() === parts[0] && date.getUTCMonth() === parts[1] - 1 && date.getUTCDate() === parts[2];
  }

  function formatCount(value) {
    return NUMBER.format(count(value));
  }

  function formatDuration(value) {
    var ms = count(value);
    if (ms < 1000) { return ms + " ms"; }
    var seconds = Math.floor(ms / 1000);
    var days = Math.floor(seconds / 86400);
    var hours = Math.floor((seconds % 86400) / 3600);
    var minutes = Math.floor((seconds % 3600) / 60);
    var remainingSeconds = seconds % 60;
    if (days) { return days + "d " + hours + "h"; }
    if (hours) { return hours + "h " + minutes + "m"; }
    if (minutes) { return minutes + "m " + remainingSeconds + "s"; }
    return remainingSeconds + "s";
  }

  function formatMilliseconds(value) {
    var ms = count(value);
    if (ms < 1000) { return Math.round(ms) + " ms"; }
    return (ms / 1000).toLocaleString(undefined, { maximumFractionDigits: 1 }) + " s";
  }

  function formatCoverage(fraction) {
    var value = Math.max(0, Math.min(1, Number(fraction) || 0));
    return (value * 100).toLocaleString(undefined, { maximumFractionDigits: 1 }) + "%";
  }

  function formatter(zone, options) {
    try {
      return new Intl.DateTimeFormat(undefined, Object.assign({ timeZone: zone || "UTC" }, options));
    } catch (error) {
      return new Intl.DateTimeFormat(undefined, Object.assign({ timeZone: "UTC" }, options));
    }
  }

  function formatStamp(value, zone, includeDate) {
    var ms = timestamp(value);
    if (!ms) { return "Not recorded"; }
    return formatter(zone, includeDate
      ? { dateStyle: "medium", timeStyle: "short" }
      : { timeStyle: "short" }).format(new Date(ms));
  }

  function formatRange(from, to, zone) {
    var start = timestamp(from), end = timestamp(to);
    if (!start || !end) { return "Range unavailable"; }
    return formatStamp(start, zone, true) + " – " + formatStamp(end, zone, true);
  }

  function formatRatio(value, percent) {
    if (value == null || !Number.isFinite(Number(value)) || Number(value) < 0) { return "Not available"; }
    var n = Number(value);
    return percent
      ? (n * 100).toLocaleString(undefined, { maximumFractionDigits: 1 }) + "%"
      : n.toLocaleString(undefined, { maximumFractionDigits: 2 });
  }

  function efficiencyDisplay(efficiency) {
    var e = efficiency || {};
    var matched = count(e.matched_covered_ms);
    var completed = count(e.completed_turns);
    var attempts = count(e.non_poll_attempts);
    var progress = count(e.progress_attempts);
    var polls = count(e.polls);
    var ratio = formatRatio(e.requests_per_turn, false);
    var overhead = formatRatio(e.progress_overhead, true);
    var pollsPerHour = formatRatio(e.polls_per_covered_hour, false);
    return {
      requestsPerTurn: ratio === "Not available" || !matched ? "Not available" : ratio + " (" + formatCount(attempts) + " / " + formatCount(completed) + ")",
      progressOverhead: overhead === "Not available" || !matched ? "Not available" : overhead + " (" + formatCount(progress) + " / " + formatCount(attempts) + ")",
      pollsPerCoveredHour: pollsPerHour === "Not available" || !matched
        ? "Not available"
        : pollsPerHour + " (" + formatCount(polls) + " polls / " + formatDuration(matched) + " matched)",
      matchedCoverage: matched ? formatDuration(matched) : "Not available",
      pollOnlyCoverage: matched ? formatDuration(count(e.poll_only_covered_ms)) : "Not available",
      activeCoverage: matched ? formatDuration(count(e.active_covered_ms)) : "Not available",
      noRequestCoverage: matched ? formatDuration(Math.max(0, matched - count(e.poll_only_covered_ms) - count(e.active_covered_ms))) : "Not available",
      completedTurns: matched ? formatCount(completed) : "Not available",
      boardEditAttempts: matched ? formatCount(e.board_edit_attempts) : "Not available"
    };
  }

  function incidentDisplay(incident, zone) {
    var i = incident || {};
    var categoryLabels = {
      network: "Network outage",
      telegram_429: "Telegram 429",
      method_cooldown: "Method cooldown",
      chat_hold: "Chat-wide hold",
      delivery_unknown: "Unknown delivery",
      telemetry_gap: "Telemetry gap",
      traffic_anomaly: "Traffic anomaly"
    };
    var statusLabels = { active: "Active", resolved: "Resolved", unknown: "Unknown", observed: "Observed" };
    var methodLabels = {
      answerCallbackQuery: "Answer callback", closeForumTopic: "Close forum topic", createForumTopic: "Create forum topic",
      deleteMessage: "Delete message", deleteForumTopic: "Delete forum topic", editForumTopic: "Edit forum topic",
      editMessageReplyMarkup: "Edit message buttons", editMessageText: "Edit message", getFile: "Get file",
      getMe: "Get bot details", getMyCommands: "Get commands", getUpdates: "Get updates", sendChatAction: "Send chat action",
      sendDocument: "Send document", sendMessage: "Send message", sendMessageDraft: "Send draft", sendPhoto: "Send photo",
      sendRichMessage: "Send rich message", setMessageReaction: "Set reaction", setMyCommands: "Set commands", download: "Download", other: "Other Telegram method"
    };
    var category = categoryLabels[i.category] || "Other incident";
    var status = statusLabels[i.status] || "Unknown";
    var start = timestamp(i.start), end = timestamp(i.end);
    var dailyGapEnvelope = i.category === "telemetry_gap" && String(i.evidence || "").indexOf("exact gap boundaries unavailable") >= 0;
    var when = start ? (i.category === "telegram_429" ? "Observed " : "Started ") + formatStamp(start, zone, true) : "Start unavailable";
    if (status === "Resolved" && end) {
      when += " · ended " + formatStamp(end, zone, true);
    } else if (end && (i.category === "chat_hold" || i.category === "method_cooldown")) {
      when += " · deadline " + formatStamp(end, zone, true);
    } else if (status === "Unknown" && end) {
      if (dailyGapEnvelope) {
        when = "Reporting-day envelope " + formatStamp(start, zone, true) + " – " + formatStamp(end, zone, true);
      } else {
        when += " · observed through " + formatStamp(end, zone, true) + " · recovery unknown";
      }
    } else if (status === "Active") {
      when += " · ongoing; no end confirmed";
    } else if (!end && status !== "Observed") {
      when += " · End not observed";
    }
    var duration = status === "Unknown"
      ? "Duration unknown"
      : status === "Observed"
        ? "Point observation"
        : count(i.duration_ms) > 0
          ? (status === "Active" ? "Elapsed in selection: " : "Duration: ") + formatDuration(i.duration_ms)
          : "Duration not available";
    var details = [];
    if (i.method) { details.push("Method " + (methodLabels[i.method] || methodLabels.other)); }
    if (count(i.count) > 1) { details.push("Count " + formatCount(i.count)); }
    if (i.category === "traffic_anomaly") {
      details.push("Actual " + formatCount(i.actual) + " · median " + Number(i.baseline || 0).toLocaleString(undefined, { maximumFractionDigits: 1 }) +
        " · threshold " + Number(i.threshold || 0).toLocaleString(undefined, { maximumFractionDigits: 1 }) +
        " · " + formatCount(i.sample_size) + " baseline samples · " + formatDuration(i.poll_ms) + " polling setting");
    } else if (i.category === "network") {
      details.push(status === "Resolved" ? "A normal response confirmed recovery." : status === "Active" ? "A transport failure was observed." : "No recovery observation is available.");
    } else if (i.category === "telegram_429") {
      details.push("Telegram returned HTTP 429.");
    } else if (i.category === "method_cooldown") {
      details.push("A retry_after deadline was recorded.");
    } else if (i.category === "chat_hold") {
      details.push("A chat-wide Telegram hold was recorded.");
    } else if (i.category === "delivery_unknown") {
      details.push(status === "Resolved" ? "A committed delivery transition resolved the outstanding count." : "Aggregate delivery state is unresolved or lacks a retained resolution.");
    } else if (i.category === "telemetry_gap") {
      details.push(i.evidence || "Coverage is missing; absence is not zero.");
    }
    return { category: category, status: status, when: when, duration: duration, details: details.join(" · ") || "No additional details." };
  }

  function filterIncidents(incidents, category, status) {
    if (!Array.isArray(incidents)) { return []; }
    return incidents.filter(function (item) {
      return item && (category === "all" || item.category === category) && (status === "all" || item.status === status);
    });
  }

  function formatAxisStamp(value, zone, spanMS) {
    var ms = timestamp(value);
    if (!ms) { return "Not recorded"; }
    var options = spanMS < 12 * 60 * 60 * 1000
      ? { timeStyle: "short" }
      : spanMS <= 3 * 24 * 60 * 60 * 1000
        ? { month: "short", day: "numeric", hour: "numeric" }
        : { month: "short", day: "numeric" };
    return formatter(zone, options).format(new Date(ms));
  }

  function formatRelative(value, now, zone) {
    var ms = timestamp(value);
    if (!ms) { return "Not recorded"; }
    var age = Math.max(0, timestamp(now) - ms);
    if (age < 60 * 1000) { return "Just now"; }
    if (age < 60 * 60 * 1000) { return Math.floor(age / 60000) + " min ago"; }
    if (age < 24 * 60 * 60 * 1000) { return Math.floor(age / 3600000) + " hr ago"; }
    return formatStamp(ms, zone, true);
  }

  function outcomeSummary(report) {
    var totals = report && report.totals || {};
    var outcomes = totals.outcomes || {};
    var success = mapValue(outcomes, "success");
    var apiErrors = mapValue(outcomes, "api_error");
    var transport = TRANSPORT_OUTCOMES.reduce(function (sum, key) { return sum + mapValue(outcomes, key); }, 0);
    var cancelled = mapValue(outcomes, "cancelled");
    var unresolved = mapValue(outcomes, "unknown");
    var resolved = success + apiErrors + transport;
    return {
      success: success,
      apiErrors: apiErrors,
      transport: transport,
      failures: apiErrors + transport,
      cancelled: cancelled,
      unresolved: unresolved,
      resolved: resolved,
      successRate: resolved ? success / resolved : null
    };
  }

  function summarizeReport(report) {
    if (!report || typeof report !== "object") {
      return { hasCoverage: false, status: "No metrics", tone: "neutral", reason: "No metrics report is available." };
    }
    var totals = report.totals || {};
    var gauges = report.gauges || null;
    var now = timestamp(report.now);
    var from = timestamp(report.from), to = timestamp(report.to);
    var windowMS = Math.max(0, to - from);
    var coveredMS = count(report.covered_ms);
    var coverage = windowMS ? Math.min(1, coveredMS / windowMS) : 0;
    var holdUntil = timestamp(report.hold_until);
    var outageSince = timestamp(report.outage_since);
    var activeHold = !!holdUntil && holdUntil > now;
    var activeOutage = !!outageSince && timestamp(totals.last_recovery) < outageSince;
    var anomaly = report.anomaly || {};
    var activeAnomaly = anomaly.state === "active" || (Array.isArray(report.incidents) && report.incidents.some(function (item) {
      return item && item.category === "traffic_anomaly" && item.status === "active";
    }));
    var lastFlush = timestamp(report.last_flush);
    var stale = !lastFlush || (now > lastFlush && now - lastFlush > STALE_MS);
    var hasCoverage = coveredMS > 0;
    var status = "Healthy", tone = "good", reason = "Metrics are current and no active delivery or network issues were reported.";
    if (!hasCoverage) {
      status = "No coverage"; tone = "warn";
      reason = "No covered intervals were recorded for this window. Quiet traffic is different from missing data.";
    } else if (report.degraded || count(report.dropped) > 0) {
      status = "Data gaps"; tone = "bad";
      reason = count(report.dropped) > 0
        ? formatCount(report.dropped) + " telemetry batches were dropped. Delivery work is independent of these metrics."
        : "The metrics collector reported degraded storage. Some observations may be missing.";
    } else if (activeOutage) {
      status = "Network issue"; tone = "bad";
      reason = "A network outage is still open; no confirmed recovery has been recorded.";
    } else if (activeHold) {
      status = "Rate-limit hold"; tone = "warn";
      reason = "Telegram calls are on an active rate-limit hold until " + formatStamp(holdUntil, report.zone, true) + ".";
    } else if (gauges && (count(gauges.unknown) > 0 || count(gauges.failed) > 0)) {
      status = "Delivery attention"; tone = "warn";
      reason = count(gauges.unknown) > 0
        ? formatCount(gauges.unknown) + " current outbox item(s) have an unknown outcome. They are not shown as sent."
        : formatCount(gauges.failed) + " current outbox item(s) are failed and need attention.";
    } else if (activeAnomaly) {
      status = "Traffic anomaly"; tone = "warn";
      reason = "A local traffic anomaly met the configured threshold in two comparable covered buckets. No remote alert was sent.";
    } else if (anomaly.state === "recovering") {
      status = "Anomaly recovering"; tone = "warn";
      reason = "One covered normal bucket is recorded; a second is required to resolve the local anomaly.";
    } else if (anomaly.state === "unknown") {
      status = "Anomaly state unknown"; tone = "warn";
      reason = "A coverage or configuration gap prevents a current anomaly comparison. Missing data is not recovery.";
    } else if (!gauges) {
      status = "Current state unavailable"; tone = "warn";
      reason = "Metrics are recorded, but current delivery gauges are unavailable.";
    } else if (stale) {
      status = "Data is stale"; tone = "warn";
      reason = "The last successful metrics flush is missing or older than 15 minutes.";
    } else if (coverage < 0.999) {
      status = "Partial coverage"; tone = "warn";
      reason = formatCoverage(coverage) + " of the selected window has recorded coverage.";
    }
    return {
      hasCoverage: hasCoverage,
      status: status,
      tone: tone,
      reason: reason,
      now: now,
      from: from,
      to: to,
      windowMS: windowMS,
      coveredMS: coveredMS,
      coverage: coverage,
      lastFlush: lastFlush,
      stale: stale,
      gauges: gauges,
      activeHold: activeHold,
      holdUntil: holdUntil,
      activeOutage: activeOutage,
      outageSince: outageSince,
      activeAnomaly: activeAnomaly,
      anomalyState: anomaly.state || "unavailable",
      outcomes: outcomeSummary(report)
    };
  }

  function buildQuery(state) {
    var params = new URLSearchParams();
    if (state && isDay(state.day)) { params.set("day", state.day); }
    else { params.set("range", RANGES.indexOf(state && state.range) >= 0 ? state.range : "24h"); }
    return "?" + params.toString();
  }

  function chartBuckets(series, maxBuckets) {
    if (!Array.isArray(series) || !series.length) { return []; }
    var cap = Math.max(1, Number(maxBuckets) || 120);
    var groupSize = Math.max(1, Math.ceil(series.length / cap));
    var buckets = [];
    for (var offset = 0; offset < series.length; offset += groupSize) {
      var rows = series.slice(offset, offset + groupSize);
      var first = rows[0] || {};
      var last = rows[rows.length - 1] || {};
      var start = timestamp(first.start);
      var end = timestamp(last.end) || timestamp(last.start);
      var spanMS = Math.max(0, end - start);
      var coveredMS = rows.reduce(function (sum, row) { return sum + count(row.covered_ms); }, 0);
      buckets.push({
        start: start,
        end: end,
        spanMS: spanMS,
        coverage: spanMS ? Math.min(1, coveredMS / spanMS) : 0,
        attempts: rows.reduce(function (sum, row) { return sum + count(row.attempts); }, 0),
        polls: rows.reduce(function (sum, row) { return sum + count(row.polls); }, 0),
        limits: rows.reduce(function (sum, row) { return sum + count(row.limits); }, 0),
        coveredMS: coveredMS
      });
    }
    return buckets;
  }

  function chartBinTooltip(bin, zone) {
    var coverage = bin.coverage >= 0.999
      ? "Full recorded coverage."
      : bin.coveredMS > 0
        ? "Partial recorded coverage; counts are observed, not estimates."
        : "No coverage was recorded; visible counts are observations only.";
    return formatRange(bin.start, bin.end, zone) + ". " + formatCount(bin.attempts) + " outbound attempts, " +
      formatCount(bin.polls) + " long polls, and " + formatCount(bin.limits) + " rate limits. " +
      formatDuration(bin.coveredMS) + " covered of " + formatDuration(bin.spanMS) + ". " + coverage;
  }

  function chartSummary(bins, zone) {
    var attempts = bins.reduce(function (sum, bin) { return sum + bin.attempts; }, 0);
    var peak = bins.reduce(function (best, bin) {
      if (bin.coveredMS === 0 && bin.attempts === 0) { return best; }
      return !best || bin.attempts > best.attempts ? bin : best;
    }, null);
    var limits = bins.reduce(function (sum, bin) { return sum + bin.limits; }, 0);
    var incomplete = bins.filter(function (bin) { return bin.coverage < 0.999; }).length;
    var text = bins.length + " grouped intervals · " + formatCount(attempts) + " observed outbound attempts and " +
      formatCount(limits) + " remote 429 response" + (limits === 1 ? ". " : "s. ");
    if (peak && peak.attempts > 0) {
      text += "Highest observed interval: " + formatRange(peak.start, peak.end, zone) + " with " + formatCount(peak.attempts) + " attempts. ";
    } else if (bins.some(function (bin) { return bin.coveredMS > 0; })) {
      text += "No outbound attempts were observed in the covered intervals. ";
    } else {
      text += "No outbound attempts are recorded. ";
    }
    text += incomplete
      ? incomplete + " of " + bins.length + " intervals have partial or missing coverage; hatched intervals are not quiet periods."
      : "Every interval has full recorded coverage.";
    return text;
  }

  function themeColor(value) {
    return /^#[\da-f]{3,8}$/i.test(String(value || "")) ? String(value) : "";
  }

  function applyTheme(win, doc) {
    var root = doc.documentElement;
    var tg = win.Telegram && win.Telegram.WebApp;
    if (tg) {
      try { if (tg.ready) { tg.ready(); } if (tg.expand) { tg.expand(); } } catch (error) { /* Older Telegram clients may omit these methods. */ }
    }
    function sync() {
      var dark = tg && (tg.colorScheme === "dark" || tg.colorScheme === "light")
        ? tg.colorScheme === "dark"
        : !!(win.matchMedia && win.matchMedia("(prefers-color-scheme: dark)").matches);
      root.setAttribute("data-theme", dark ? "dark" : "light");
      var params = tg && tg.themeParams || {};
      var colors = {
        bg_color: "--page",
        secondary_bg_color: "--surface",
        text_color: "--ink",
        hint_color: "--muted",
        link_color: "--accent",
        button_color: "--accent"
      };
      Object.keys(colors).forEach(function (key) {
        var color = themeColor(params[key]);
        if (color) { root.style.setProperty(colors[key], color); }
      });
    }
    sync();
    if (tg && typeof tg.onEvent === "function") {
      try { tg.onEvent("themeChanged", sync); } catch (error) { /* Theme changes are optional. */ }
    }
    var media = win.matchMedia && win.matchMedia("(prefers-color-scheme: dark)");
    if (media && typeof media.addEventListener === "function" && !tg) {
      media.addEventListener("change", sync);
    }
  }

  function start(win, doc) {
    var state = {
      range: "24h",
      day: "",
      incidentCategory: "all",
      incidentStatus: "all",
      report: null,
      lastSuccessAt: 0,
      lastRequestAt: 0,
      request: null,
      controller: null,
      chartObserver: null,
      timer: null,
      sessionExpired: false,
      stopped: false,
      error: null
    };
    var elements = {};
    [
      "health-badge", "health-label", "health-reason", "daemon-version", "daemon-uptime", "active-agents", "active-turns", "poll-timeout",
      "range-group", "reporting-day", "refresh-button", "request-status", "error-banner", "interval-title", "interval-details", "timezone-label",
      "attempts-value", "attempts-note", "polls-value", "polls-note", "success-value", "success-note", "failure-value", "failure-note",
      "timeline-resolution", "traffic-chart", "chart-context", "series-data-summary", "series-table-body", "summary-title", "summary-subtitle", "summary-copy", "retry-count", "fallback-count",
      "refused-count", "unknown-count", "source-list", "gauge-list", "delivery-latency", "delivery-transitions", "limit-list", "hold-status",
      "network-list", "outage-status", "collector-list", "coverage-status", "refresh-list", "refresh-note",
      "efficiency-requests", "efficiency-progress", "efficiency-polls", "efficiency-coverage", "efficiency-poll-only", "efficiency-active", "efficiency-no-request", "efficiency-board-edits",
      "activity-list", "board-list", "anomaly-status", "incident-category", "incident-status-filter", "incident-filter-status", "incident-count", "incident-list"
    ].forEach(function (id) { elements[id] = doc.getElementById(id); });

    var sectionNav = doc.querySelector(".section-nav");
    var sectionLinks = sectionNav ? Array.prototype.slice.call(sectionNav.querySelectorAll("a[href^='#']")) : [];
    var currentSectionLink = null;
    function setCurrentSection(active) {
      if (currentSectionLink === active) { return; }
      currentSectionLink = active;
      sectionLinks.forEach(function (link) {
        if (link === active) { link.setAttribute("aria-current", "location"); }
        else { link.removeAttribute("aria-current"); }
      });
    }
    function syncCurrentSection() {
      if (!sectionNav || !sectionLinks.length || state.stopped) { return; }
      var threshold = sectionNav.getBoundingClientRect().bottom + 24;
      var current = sectionLinks[0];
      sectionLinks.forEach(function (link) {
        var target = doc.getElementById(link.hash.slice(1));
        if (target && target.getBoundingClientRect().top <= threshold) { current = link; }
      });
      setCurrentSection(current);
    }
    if (sectionNav) {
      sectionNav.addEventListener("click", function (event) {
        var target = event.target;
        var link = target && typeof target.closest === "function" ? target.closest("a[href^='#']") : null;
        if (link && sectionNav.contains(link)) { setCurrentSection(link); }
      });
      win.addEventListener("scroll", syncCurrentSection, { passive: true });
      win.addEventListener("resize", syncCurrentSection);
      syncCurrentSection();
    }

    function setText(id, value) {
      if (elements[id]) { elements[id].textContent = String(value == null ? "" : value); }
    }

    function makeListItem(label, value) {
      var item = doc.createElement("li");
      var name = doc.createElement("span");
      var result = doc.createElement("strong");
      name.textContent = String(label);
      result.textContent = String(value);
      item.appendChild(name);
      item.appendChild(result);
      return item;
    }

    function fillList(id, rows, emptyText) {
      var list = elements[id];
      if (!list) { return; }
      list.replaceChildren();
      if (!rows || !rows.length) {
        var empty = doc.createElement("li");
        empty.className = "empty-row";
        empty.textContent = emptyText || "No observations recorded.";
        list.appendChild(empty);
        return;
      }
      rows.forEach(function (row) { list.appendChild(makeListItem(row[0], row[1])); });
    }

    function setTone(id, tone) {
      var element = elements[id];
      if (element) { element.setAttribute("data-tone", tone || "neutral"); }
    }

    function setRequestStatus(message, tone) {
      setText("request-status", message);
      setTone("request-status", tone);
    }

    function queryFromLocation() {
      var params = new URLSearchParams(win.location.search || "");
      var day = params.get("day") || "";
      if (isDay(day)) { state.day = day; return; }
      var range = params.get("range") || "24h";
      state.range = RANGES.indexOf(range) >= 0 ? range : "24h";
    }

    function syncControls() {
      var group = elements["range-group"];
      if (group && group.api && typeof group.api.setValue === "function") {
        group.api.setValue(state.day ? [] : [state.range]);
      }
      var dayInput = elements["reporting-day"];
      if (dayInput) { dayInput.value = state.day || ""; }
    }

    function syncURL() {
      try {
        var url = new URL(win.location.href);
        url.searchParams.delete("range");
        url.searchParams.delete("day");
        if (state.day) { url.searchParams.set("day", state.day); }
        else { url.searchParams.set("range", state.range); }
        win.history.replaceState(win.history.state, "", url.pathname + url.search + url.hash);
      } catch (error) { /* Some embedded browsers do not allow history updates. */ }
    }

    function setTextTone(element, tone) {
      if (element) { element.setAttribute("data-tone", tone || "neutral"); }
    }

    function writeStatus(report) {
      var summary = summarizeReport(report);
      var badge = elements["health-badge"];
      if (badge) { badge.setAttribute("data-tone", summary.tone); }
      setText("health-label", summary.status);
      setText("health-reason", summary.reason);
      setText("daemon-version", report.version || "Unknown");
      setText("daemon-uptime", report.uptime_ms ? formatDuration(report.uptime_ms) : "Not reported");
      setText("active-agents", Number(report.active_agents) >= 0 ? formatCount(report.active_agents) : "Not reported");
      setText("active-turns", report.gauges ? formatCount(report.gauges.active_turns) : "Not reported");
      setText("poll-timeout", report.poll_ms ? formatDuration(report.poll_ms) : "Not reported");
      setText("timezone-label", "Timezone " + (report.zone || "UTC"));

      var daily = !!state.day || state.range === "today";
      setText("interval-title", daily ? (state.day ? "Daily summary" : "Today so far") : "Selected interval");
      setText("interval-details", formatRange(report.from, report.to, report.zone) + " · " + formatCount(summary.coveredMS) + " ms covered");
      var coveragePct = formatCoverage(summary.coverage);
      setText("attempts-value", formatCount(report.totals && report.totals.attempts));
      var attemptsCoveredMinutes = summary.coveredMS / 60000;
      var attemptRate = attemptsCoveredMinutes > 0 ? (count(report.totals && report.totals.attempts) / attemptsCoveredMinutes).toLocaleString(undefined, { maximumFractionDigits: 2 }) : "—";
      setText("attempts-note", attemptRate + " attempts per covered minute · " + coveragePct + " covered");
      setText("polls-value", formatCount(report.totals && report.totals.polls));
      setText("polls-note", formatCount(report.totals && report.totals.polls) + " long polls within the selected interval");
      setText("success-value", formatCount(summary.outcomes.success));
      setText("success-note", summary.outcomes.successRate == null
        ? "No resolved outcomes to calculate a success rate."
        : PERCENT.format(summary.outcomes.successRate * 100) + "% of " + formatCount(summary.outcomes.resolved) + " resolved outcomes");
      setText("failure-value", formatCount(summary.outcomes.failures));
      setText("failure-note", formatCount(summary.outcomes.apiErrors) + " API errors · " + formatCount(summary.outcomes.transport) + " transport failures");

      var totals = report.totals || {};
      setText("summary-title", daily ? "Daily traffic summary" : "Observed traffic summary");
      setText("summary-subtitle", daily
        ? "Observed local-day activity · current queue problems are shown separately."
        : "Selected interval only · current queue problems are shown separately.");
      setText("summary-copy", daily
        ? (state.day ? "Selected reporting day: " + state.day + " in " + (report.zone || "UTC") + "." : "Today in " + (report.zone || "UTC") + ", through the latest available snapshot.")
        : "Traffic, failures and retry counts describe this interval; they do not imply message delivery.");
      setText("retry-count", formatCount(totals.retries));
      setText("fallback-count", formatCount(totals.fallback));
      setText("refused-count", formatCount(totals.refused));
      setText("unknown-count", formatCount(summary.outcomes.unresolved));
      renderSources(totals, attemptsCoveredMinutes);
      renderGauges(summary.gauges);
      renderDelivery(totals, summary.gauges);
      renderEfficiency(report);
      renderActivity(report);
      renderIncidents(report);
      renderLimits(report, totals, summary);
      renderNetwork(report, totals, summary);
      renderCollector(report, summary);
      renderRefresh(report, summary);
      renderSeries(report);

      if (!summary.hasCoverage) {
        setRequestStatus("No covered data for this window. Missing coverage is not a quiet period.", "warn");
      } else if (summary.status === "Partial coverage") {
        setRequestStatus("Partial coverage · " + coveragePct + " of the selected interval is recorded.", "warn");
      } else if (summary.stale) {
        setRequestStatus("Data is stale · last metrics flush " + formatRelative(report.last_flush, report.now, report.zone) + ".", "warn");
      } else {
        setRequestStatus("Snapshot updated " + formatStamp(state.lastSuccessAt, undefined, true) + ".", "neutral");
      }
      var banner = elements["error-banner"];
      if (banner) { banner.hidden = !state.error; banner.textContent = state.error || ""; }
      if (state.lastSuccessAt) { setText("refresh-note", "Automatic refresh runs at most once per minute while visible. Last successful refresh: " + formatStamp(state.lastSuccessAt, undefined, true) + "."); }
      return summary;
    }

    function renderSources(totals, minutes) {
      var sources = totals.sources;
      var entries = Object.keys(sources || {}).map(function (key) { return [key, count(sources[key])]; });
      entries.sort(function (a, b) { return b[1] - a[1] || a[0].localeCompare(b[0]); });
      var rows = entries.map(function (entry) {
        var key = entry[0], n = entry[1];
        var retries = count((totals.retry_sources || {})[key]);
        var fallback = count((totals.fallback_sources || {})[key]);
        var rate = minutes > 0 ? (n / minutes).toLocaleString(undefined, { maximumFractionDigits: 3 }) + "/min" : "—";
        var label = key + " · " + formatCount(n - retries - fallback) + " initial · " +
          formatCount(retries) + " retries · " + formatCount(fallback) + " fallback";
        return [label, formatCount(n) + " · " + rate];
      });
      fillList("source-list", rows, "No source and method counts recorded.");
    }

    function renderGauges(gauges) {
      if (!gauges) {
        fillList("gauge-list", [], "Current delivery gauges are unavailable.");
        return;
      }
      fillList("gauge-list", [
        ["Inbound queued", formatCount(gauges.queued)],
        ["Typing", formatCount(gauges.typing)],
        ["Outbox pending", formatCount(gauges.pending)],
        ["Outbox sending", formatCount(gauges.sending)],
        ["Outcome unknown", formatCount(gauges.unknown)],
        ["Failed", formatCount(gauges.failed)]
      ]);
    }

    function renderDelivery(totals, gauges) {
      var latencySamples = (totals.latency || []).reduce(function (sum, value) { return sum + count(value); }, 0);
      var latency = elements["delivery-latency"];
      if (latency) {
        latency.textContent = latencySamples
          ? "Enqueue-to-confirmation average: " + formatMilliseconds(count(totals.latency_ms) / latencySamples) + " across " + formatCount(latencySamples) + " sent-message sample(s). This is recorded confirmation, not user receipt."
          : "Enqueue-to-confirmation latency is unavailable; no valid sent-message samples were recorded.";
      }
      var delivery = totals.delivery || {};
      fillList("delivery-transitions", [
        ["Sent transitions", formatCount(mapValue(delivery, "sent"))],
        ["Failed transitions", formatCount(mapValue(delivery, "failed"))],
        ["Skipped transitions", formatCount(mapValue(delivery, "skipped"))],
        ["Unknown transitions", formatCount(mapValue(delivery, "unknown"))]
      ], "No delivery transitions recorded.");
      if (gauges && count(gauges.unknown) > 0) { setText("delivery-latency", latency.textContent + " Current unknown work remains outstanding."); }
    }

    function renderEfficiency(report) {
      var display = efficiencyDisplay(report.efficiency);
      setText("efficiency-requests", display.requestsPerTurn);
      setText("efficiency-progress", display.progressOverhead);
      setText("efficiency-polls", display.pollsPerCoveredHour);
      setText("efficiency-coverage", display.matchedCoverage);
      setText("efficiency-poll-only", display.pollOnlyCoverage);
      setText("efficiency-active", display.activeCoverage);
      setText("efficiency-no-request", display.noRequestCoverage);
      setText("efficiency-board-edits", display.boardEditAttempts);
    }

    function renderActivity(report) {
      var list = elements["activity-list"];
      if (!list) { return; }
      list.replaceChildren();
      var activity = report.activity || {};
      var runtimes = Object.keys(activity).sort();
      if (!runtimes.length) {
        var empty = doc.createElement("li");
        empty.className = "empty-row";
        empty.textContent = "No committed turn activity is available for this interval. Missing activity is not zero.";
        list.appendChild(empty);
      }
      var runtimeLabels = { pi: "Pi", claude: "Claude Code (including CUX)", codex: "Codex", other: "Other runtime" };
      var toolLabels = { read: "read", edit: "edit", shell: "shell", search: "search", web: "web", subagent: "subagent", plan: "plan", other: "other" };
      var outcomeLabels = { final: "final", error: "error", interrupted: "interrupted", other: "other" };
      var resultLabels = { ok: "ok", failed: "failed", other: "other" };
      var progressLabels = { show: "show", normalize: "normalize", finish: "finish", remove: "remove", other: "other" };
      function sum(values) {
        return Object.keys(values || {}).reduce(function (total, key) { return total + count(values[key]); }, 0);
      }
      function breakdown(values, allowed, labels) {
        var counts = {};
        Object.keys(values || {}).forEach(function (key) {
          var normalized = allowed.indexOf(key) >= 0 ? key : "other";
          counts[normalized] = count(counts[normalized]) + count(values[key]);
        });
        return allowed.filter(function (key) { return count(counts[key]) > 0; }).map(function (key) {
          return labels[key] + " " + formatCount(counts[key]);
        }).join(", ") || "none";
      }
      function percentile(summary, key) {
        if (!summary || count(summary.samples) === 0) { return "N/A"; }
        if (summary[key + "_over_5m"]) { return "5m+"; }
        var value = summary[key + "_ms"];
        return value == null ? "N/A" : formatDuration(value);
      }
      runtimes.forEach(function (runtime) {
        var value = activity[runtime] || {};
        var outcomes = value.outcomes || {};
        var calls = value.tool_calls || {};
        var results = value.tool_results || {};
        var progress = value.progress || {};
        var turnDuration = value.turn_duration || {};
        var toolDuration = value.tool_duration || {};
        var details = [
          "Started " + formatCount(value.started) + " · completed " + formatCount(value.completed) +
            " (final " + formatCount(outcomes.final) + ", error " + formatCount(outcomes.error) + ", interrupted " + formatCount(outcomes.interrupted) + ").",
          "Queued answers " + formatCount(value.visible_answers) + " across " + formatCount(value.visible_parts) +
            " visible parts; queued does not mean delivered.",
          "Tool calls " + formatCount(sum(calls)) + " (" + breakdown(calls, ["read", "edit", "shell", "search", "web", "subagent", "plan", "other"], toolLabels) +
            ") · results " + formatCount(sum(results)) + " (" + breakdown(results, ["ok", "failed", "other"], resultLabels) + ").",
          "Progress actions requested " + formatCount(sum(progress)) + " (" + breakdown(progress, ["show", "normalize", "finish", "remove", "other"], progressLabels) + ").",
          "Turn duration p50 " + percentile(turnDuration, "p50") + " · p95 " + percentile(turnDuration, "p95") + " (" + formatCount(turnDuration.samples) +
            " samples); tool duration p50 " + percentile(toolDuration, "p50") + " · p95 " + percentile(toolDuration, "p95") + " (" + formatCount(toolDuration.samples) + " samples)."
        ];
        var item = doc.createElement("li");
        item.className = "activity-entry";
        var heading = doc.createElement("h3");
        heading.textContent = runtimeLabels[runtime] || "Other runtime";
        var summary = doc.createElement("p");
        summary.textContent = details.join(" ");
        item.appendChild(heading);
        item.appendChild(summary);
        list.appendChild(item);
      });
      var board = report.totals && report.totals.board || {};
      var boardRows = [];
      [
        ["updated", "Updated (confirmed content change)"],
        ["unchanged", "Unchanged"],
        ["obsolete", "Superseded"],
        ["suppressed", "Suppressed"],
        ["failed", "Failed"],
        ["other", "Other decision"]
      ].forEach(function (entry) {
        if (Object.prototype.hasOwnProperty.call(board, entry[0])) { boardRows.push([entry[1], formatCount(board[entry[0]])]); }
      });
      fillList("board-list", boardRows, "No board decision samples recorded for this interval.");
    }

    function renderAnomalyStatus(report) {
      var anomaly = report.anomaly || {};
      var samples = formatCount(anomaly.valid_samples);
      var required = formatCount(anomaly.required_samples || 12);
      var polling = anomaly.poll_ms ? formatDuration(anomaly.poll_ms) : "unknown";
      var message;
      var tone = "neutral";
      switch (anomaly.state) {
      case "cold_start":
        message = "Warm-up: " + samples + " of " + required + " prior complete, comparable five-minute buckets for the " + polling + " polling setting. Gaps and configuration changes do not count as samples.";
        break;
      case "normal":
        message = "Baseline ready: " + samples + " comparable buckets are available for the " + polling + " polling setting. No current anomaly is detected.";
        break;
      case "candidate":
        message = "Candidate only: one complete bucket crossed the local threshold. A second consecutive covered breach is required before an anomaly is shown.";
        break;
      case "active":
        tone = "warn";
        message = "Local anomaly: the threshold held for two consecutive comparable buckets. Values and baseline are shown below; no Telegram message or automated action was sent.";
        break;
      case "recovering":
        tone = "warn";
        message = "Recovery is not confirmed: one covered normal bucket is recorded; a second is required. A gap is not recovery.";
        break;
      case "unknown":
        tone = "warn";
        message = "Anomaly state unknown: a coverage gap or polling-configuration change prevents comparison. No recovery is inferred.";
        break;
      case "unavailable":
        message = "Anomaly detection is unavailable for this selection or retained detail. No anomaly state is inferred.";
        break;
      default:
        message = "Anomaly status is not available.";
      }
      setText("anomaly-status", message);
      setTextTone(elements["anomaly-status"], tone);
    }

    function renderIncidents(report) {
      var all = Array.isArray(report.incidents) ? report.incidents : [];
      var category = state.incidentCategory || "all";
      var status = state.incidentStatus || "all";
      var filtered = filterIncidents(all, category, status);
      var list = elements["incident-list"];
      if (list) {
        list.replaceChildren();
        if (!filtered.length) {
          var empty = doc.createElement("li");
          empty.className = "empty-row";
          empty.textContent = all.length ? "No incidents match these filters." : "No incidents are recorded in this interval.";
          list.appendChild(empty);
        }
        filtered.forEach(function (incident) {
          var display = incidentDisplay(incident, report.zone);
          var item = doc.createElement("li");
          item.className = "incident-item";
          var statusToken = ["active", "resolved", "unknown", "observed"].indexOf(incident.status) >= 0 ? incident.status : "unknown";
          item.setAttribute("data-status", statusToken);
          var heading = doc.createElement("div");
          heading.className = "incident-heading";
          var title = doc.createElement("h3");
          title.textContent = display.category;
          var badge = doc.createElement("span");
          badge.className = "incident-status";
          badge.textContent = display.status;
          heading.appendChild(title);
          heading.appendChild(badge);
          var when = doc.createElement("p");
          when.className = "incident-when";
          when.textContent = display.when;
          var duration = doc.createElement("p");
          duration.className = "incident-duration";
          duration.textContent = display.duration;
          var details = doc.createElement("p");
          details.className = "incident-details";
          details.textContent = display.details;
          item.appendChild(heading);
          item.appendChild(when);
          item.appendChild(duration);
          item.appendChild(details);
          list.appendChild(item);
        });
      }
      setText("incident-count", filtered.length + " / " + all.length);
      var categoryLabels = { all: "all categories", network: "network outages", telegram_429: "Telegram 429s", method_cooldown: "method cooldowns", chat_hold: "chat holds", delivery_unknown: "unknown deliveries", telemetry_gap: "telemetry gaps", traffic_anomaly: "traffic anomalies" };
      var statusLabels = { all: "all statuses", active: "active", resolved: "resolved", unknown: "unknown", observed: "observed" };
      setText("incident-filter-status", "Showing " + formatCount(filtered.length) + " of " + formatCount(all.length) + " incidents · " +
        (categoryLabels[category] || "selected category") + " · " + (statusLabels[status] || "selected status") + ".");
      renderAnomalyStatus(report);
    }

    function renderLimits(report, totals, summary) {
      fillList("limit-list", [
        ["Telegram 429 responses", formatCount(totals.limits)],
        ["Longest observed retry_after", totals.max_retry_ms ? formatMilliseconds(totals.max_retry_ms) : "Not recorded"],
        ["Local refusals (not attempts)", formatCount(totals.refused)],
        ["Cooldown expiry", timestamp(totals.cooldown_until) ? formatStamp(totals.cooldown_until, report.zone, true) : "Not recorded"]
      ]);
      var status = elements["hold-status"];
      if (!status) { return; }
      if (summary.activeHold) {
        status.textContent = "Active hold until " + formatStamp(summary.holdUntil, report.zone, true) + ". This is a current gauge, not a new HTTP attempt.";
        setTextTone(status, "warn");
      } else {
        status.textContent = "No active rate-limit hold was reported.";
        setTextTone(status, "neutral");
      }
    }

    function renderNetwork(report, totals, summary) {
      var outcomes = totals.network || totals.outcomes || {};
      var routes = totals.routes || {};
      fillList("network-list", [
        ["Direct attempts", formatCount(mapValue(routes, "direct"))],
        ["Proxy attempts", formatCount(mapValue(routes, "proxy"))],
        ["Route switches", formatCount(totals.switches)],
        ["Last outage start", timestamp(totals.last_outage) ? formatStamp(totals.last_outage, report.zone, true) : "Not recorded"],
        ["DNS failures", formatCount(mapValue(outcomes, "dns"))],
        ["Timeouts", formatCount(mapValue(outcomes, "timeout"))],
        ["Connection failures", formatCount(mapValue(outcomes, "connection"))],
        ["Other network failures", formatCount(mapValue(outcomes, "network"))],
        ["Cancellations", formatCount(mapValue(outcomes, "cancelled"))],
        ["Recorded recoveries", formatCount(totals.recoveries)]
      ]);
      var status = elements["outage-status"];
      if (!status) { return; }
      if (summary.activeOutage) {
        status.textContent = "Outage started " + formatStamp(summary.outageSince, report.zone, true) + "; no confirmed recovery is recorded.";
        setTextTone(status, "bad");
      } else {
        status.textContent = timestamp(totals.last_recovery)
          ? "Last confirmed recovery " + formatStamp(totals.last_recovery, report.zone, true) + "."
          : "No active outage was reported.";
        setTextTone(status, "neutral");
      }
    }

    function renderCollector(report, summary) {
      fillList("collector-list", [
        ["Schema", report.schema == null ? "Not reported" : String(report.schema)],
        ["Covered time", formatDuration(summary.coveredMS)],
        ["Selected window", formatDuration(summary.windowMS)],
        ["Collector dropped", formatCount(report.dropped)],
        ["Last successful metrics flush", formatStamp(report.last_flush, report.zone, true)]
      ]);
      var status = elements["coverage-status"];
      if (!status) { return; }
      if (!summary.hasCoverage) {
        status.textContent = "No covered interval is available for this selection.";
        setTextTone(status, "warn");
      } else if (summary.coverage < 0.999) {
        status.textContent = formatCoverage(summary.coverage) + " coverage. The uncovered part of this range must not be treated as zero activity.";
        setTextTone(status, "warn");
      } else {
        status.textContent = "The selected window has recorded coverage. Coverage is not daemon uptime.";
        setTextTone(status, "neutral");
      }
    }

    function renderRefresh(report, summary) {
      fillList("refresh-list", [
        ["Last successful page refresh", state.lastSuccessAt ? formatStamp(state.lastSuccessAt, undefined, true) : "Not yet"],
        ["Last metrics flush", formatRelative(report.last_flush, report.now, report.zone)],
        ["Metrics freshness", summary.stale ? "Stale" : "Current"],
        ["Refresh schedule", "At most once per minute while visible"]
      ]);
    }

    function renderSeries(report) {
      var chart = elements["traffic-chart"];
      var body = elements["series-table-body"];
      var bins = chartBuckets(report.series || [], 120);
      setText("timeline-resolution", report.resolution_ms ? formatDuration(report.resolution_ms) + " resolution" : "Resolution not reported");
      setText("series-data-summary", bins.length ? "Show chart data (" + formatCount(bins.length) + " intervals)" : "Show chart data (no intervals)");
      setText("chart-context", bins.length ? chartSummary(bins, report.zone) : "No time-series intervals are available. Missing coverage is not a quiet period.");
      if (body) { body.replaceChildren(); }
      if (!bins.length) {
        if (chart) {
          var empty = doc.createElement("div");
          empty.className = "chart-empty";
          empty.textContent = "No time-series coverage recorded for this selection.";
          chart.replaceChildren(empty);
        }
        if (body) {
          var row = doc.createElement("tr"), cell = doc.createElement("td");
          cell.colSpan = 5; cell.textContent = "No interval data recorded."; row.appendChild(cell); body.appendChild(row);
        }
        return;
      }
      drawChart(chart, bins, report.zone);
      if (body) {
        bins.forEach(function (bin) {
          var row = doc.createElement("tr");
          [formatRange(bin.start, bin.end, report.zone), formatCount(bin.attempts), formatCount(bin.polls), formatCount(bin.limits), formatDuration(bin.coveredMS)].forEach(function (value) {
            var cell = doc.createElement("td");
            cell.textContent = value;
            row.appendChild(cell);
          });
          body.appendChild(row);
        });
      }
    }

    function drawChart(host, bins, zone) {
      if (!host) { return; }
      var NS = "http://www.w3.org/2000/svg";
      var width = Math.max(300, Math.round(host.clientWidth || 900));
      var height = 230, left = 50, right = 14, top = 18, bottom = 42;
      var plotWidth = width - left - right, plotHeight = height - top - bottom;
      var gap = bins.length ? plotWidth / bins.length : plotWidth;
      var max = bins.reduce(function (value, bin) { return Math.max(value, bin.attempts, bin.polls, bin.limits); }, 0);
      max = Math.max(1, max);
      var svg = doc.createElementNS(NS, "svg");
      svg.setAttribute("viewBox", "0 0 " + width + " " + height);
      svg.setAttribute("role", "img");
      svg.setAttribute("aria-labelledby", "chart-svg-title chart-svg-desc");
      var title = doc.createElementNS(NS, "title");
      title.id = "chart-svg-title";
      title.textContent = "Outbound attempts, long polls, and rate-limit responses over time";
      var desc = doc.createElementNS(NS, "desc");
      desc.id = "chart-svg-desc";
      desc.textContent = bins.length + " grouped intervals. Triangles show remote HTTP 429 responses; hatched columns show partial or missing coverage. Expand the chart data below for exact values and covered duration.";
      svg.appendChild(title); svg.appendChild(desc);

      var defs = doc.createElementNS(NS, "defs");
      var pattern = doc.createElementNS(NS, "pattern");
      pattern.id = "chart-gap-pattern";
      pattern.setAttribute("width", "8"); pattern.setAttribute("height", "8");
      pattern.setAttribute("patternUnits", "userSpaceOnUse"); pattern.setAttribute("patternTransform", "rotate(45)");
      var patternBase = doc.createElementNS(NS, "rect");
      patternBase.setAttribute("width", "8"); patternBase.setAttribute("height", "8"); patternBase.setAttribute("fill", "var(--surface-soft)");
      var hatch = doc.createElementNS(NS, "line");
      hatch.setAttribute("x1", "0"); hatch.setAttribute("y1", "0"); hatch.setAttribute("x2", "0"); hatch.setAttribute("y2", "8");
      hatch.setAttribute("stroke", "var(--chart-gap)"); hatch.setAttribute("stroke-width", "2"); hatch.setAttribute("opacity", ".35");
      pattern.appendChild(patternBase); pattern.appendChild(hatch); defs.appendChild(pattern); svg.appendChild(defs);

      bins.forEach(function (bin, index) {
        if (bin.coverage >= 0.999) { return; }
        var gapRect = doc.createElementNS(NS, "rect");
        gapRect.setAttribute("class", "chart-gap");
        gapRect.setAttribute("x", String(left + gap * index + gap * .08)); gapRect.setAttribute("y", String(top));
        gapRect.setAttribute("width", String(gap * .84)); gapRect.setAttribute("height", String(plotHeight));
        gapRect.setAttribute("fill", "url(#chart-gap-pattern)"); gapRect.setAttribute("aria-hidden", "true");
        var gapTitle = doc.createElementNS(NS, "title");
        gapTitle.textContent = chartBinTooltip(bin, zone);
        gapRect.appendChild(gapTitle); svg.appendChild(gapRect);
      });

      [0, .5, 1].forEach(function (fraction) {
        var y = top + plotHeight * fraction;
        var line = doc.createElementNS(NS, "line");
        line.setAttribute("x1", String(left)); line.setAttribute("x2", String(width - right));
        line.setAttribute("y1", String(y)); line.setAttribute("y2", String(y));
        line.setAttribute("stroke", "var(--line)"); line.setAttribute("stroke-width", "1");
        svg.appendChild(line);
        var label = doc.createElementNS(NS, "text");
        label.setAttribute("x", String(left - 9)); label.setAttribute("y", String(y + 4)); label.setAttribute("text-anchor", "end");
        label.setAttribute("fill", "var(--muted)"); label.setAttribute("font-size", "11");
        label.textContent = formatCount(Math.round(max * (1 - fraction)));
        svg.appendChild(label);
      });

      var barWidth = Math.max(1, Math.min(16, gap * .58));
      var lineSegments = [], segment = [];
      function finishSegment() {
        if (segment.length > 1) { lineSegments.push(segment); }
        segment = [];
      }
      bins.forEach(function (bin, index) {
        var center = left + gap * index + gap / 2;
        var tooltip = chartBinTooltip(bin, zone);
        if (bin.attempts > 0) {
          var barHeight = (bin.attempts / max) * plotHeight;
          var rect = doc.createElementNS(NS, "rect");
          rect.setAttribute("x", String(center - barWidth / 2)); rect.setAttribute("y", String(top + plotHeight - barHeight));
          rect.setAttribute("width", String(barWidth)); rect.setAttribute("height", String(barHeight));
          rect.setAttribute("rx", String(Math.min(3, barWidth / 3))); rect.setAttribute("fill", "var(--chart-attempt)");
          rect.setAttribute("aria-hidden", "true");
          var barTitle = doc.createElementNS(NS, "title"); barTitle.textContent = tooltip; rect.appendChild(barTitle);
          svg.appendChild(rect);
        }
        if (bin.coveredMS > 0) {
          segment.push(center + "," + (top + plotHeight - (bin.polls / max) * plotHeight));
        } else {
          finishSegment();
        }
        if (bin.polls > 0) {
          var dot = doc.createElementNS(NS, "circle");
          dot.setAttribute("cx", String(center)); dot.setAttribute("cy", String(top + plotHeight - (bin.polls / max) * plotHeight));
          dot.setAttribute("r", "3.5"); dot.setAttribute("fill", "var(--surface)");
          dot.setAttribute("stroke", "var(--chart-poll)"); dot.setAttribute("stroke-width", "2"); dot.setAttribute("aria-hidden", "true");
          var dotTitle = doc.createElementNS(NS, "title"); dotTitle.textContent = tooltip; dot.appendChild(dotTitle);
          svg.appendChild(dot);
        }
      });
      finishSegment();
      lineSegments.forEach(function (points) {
        var linePath = doc.createElementNS(NS, "polyline");
        linePath.setAttribute("points", points.join(" "));
        linePath.setAttribute("fill", "none"); linePath.setAttribute("stroke", "var(--chart-poll)");
        linePath.setAttribute("stroke-width", "2.5"); linePath.setAttribute("stroke-linecap", "round"); linePath.setAttribute("stroke-linejoin", "round");
        linePath.setAttribute("aria-hidden", "true"); svg.appendChild(linePath);
      });
      bins.forEach(function (bin, index) {
        if (bin.limits <= 0) { return; }
        var center = left + gap * index + gap / 2 + Math.min(6, gap * .14);
        var valueY = top + plotHeight - (bin.limits / max) * plotHeight;
        var marker = doc.createElementNS(NS, "polygon");
        marker.setAttribute("class", "chart-limit-point");
        marker.setAttribute("points", center + "," + valueY + " " + (center + 4) + "," + (valueY + 7) + " " + (center - 4) + "," + (valueY + 7));
        marker.setAttribute("fill", "var(--chart-limit)"); marker.setAttribute("stroke", "var(--surface)");
        marker.setAttribute("stroke-width", "1.5"); marker.setAttribute("stroke-linejoin", "round"); marker.setAttribute("aria-hidden", "true");
        var markerTitle = doc.createElementNS(NS, "title"); markerTitle.textContent = chartBinTooltip(bin, zone); marker.appendChild(markerTitle);
        svg.appendChild(marker);
      });

      var spanMS = Math.max(0, bins[bins.length - 1].end - bins[0].start);
      var midTime = bins[0].start + spanMS / 2;
      [
        { x: left, value: bins[0].start, anchor: "start" },
        { x: left + plotWidth / 2, value: midTime, anchor: "middle" },
        { x: width - right, value: bins[bins.length - 1].end, anchor: "end" }
      ].forEach(function (tick) {
        var label = doc.createElementNS(NS, "text");
        label.setAttribute("class", "chart-axis-tick");
        label.setAttribute("x", String(tick.x)); label.setAttribute("y", String(height - 9));
        label.setAttribute("text-anchor", tick.anchor); label.setAttribute("fill", "var(--muted)"); label.setAttribute("font-size", "11");
        label.textContent = formatAxisStamp(tick.value, zone, spanMS);
        svg.appendChild(label);
      });
      host.replaceChildren(svg);
    }

    function showSessionExpired() {
      state.sessionExpired = true;
      state.error = "Dashboard session expired. " + (new URLSearchParams(win.location.search || "").get("local") === "1"
        ? "Run rex-tg dashboard again to open a fresh local session."
        : "Close this view and reopen the dashboard from the owner-only command.");
      var banner = elements["error-banner"];
      if (banner) { banner.hidden = false; banner.textContent = state.error; }
      setText("health-label", "Session expired");
      setText("health-reason", state.error);
      setTone("health-badge", "bad");
      setRequestStatus("Access expired · automatic refresh stopped.", "bad");
      if (elements["refresh-button"]) { elements["refresh-button"].disabled = true; }
      if (state.timer) { win.clearTimeout(state.timer); state.timer = null; }
    }

    function scheduleRefresh() {
      if (state.timer) { win.clearTimeout(state.timer); state.timer = null; }
      if (state.stopped || state.sessionExpired || doc.visibilityState === "hidden") { return; }
      var delay = Math.max(0, REFRESH_MS - (Date.now() - state.lastRequestAt));
      state.timer = win.setTimeout(function () {
        state.timer = null;
        refresh(false);
      }, delay);
    }

    function refresh(manual) {
      if (state.request || state.stopped || state.sessionExpired || doc.visibilityState === "hidden") { return state.request; }
      if (!manual && Date.now() - state.lastRequestAt < REFRESH_MS) { scheduleRefresh(); return null; }
      if (state.timer) { win.clearTimeout(state.timer); state.timer = null; }
      if (typeof win.dashboardFetch !== "function") {
        state.error = "Dashboard data access is unavailable. Reload this page or reopen it from rex-tg.";
        setRequestStatus(state.error, "bad");
        var unavailable = elements["error-banner"];
        if (unavailable) { unavailable.hidden = false; unavailable.textContent = state.error; }
        return null;
      }
      var controller = typeof win.AbortController === "function" ? new win.AbortController() : null;
      state.controller = controller;
      state.lastRequestAt = Date.now();
      state.error = null;
      setRequestStatus(state.report ? "Refreshing the read-only snapshot…" : "Loading dashboard…", "neutral");
      if (elements["error-banner"]) { elements["error-banner"].hidden = true; }
      if (elements["refresh-button"]) { elements["refresh-button"].disabled = true; }
      var fetchResult;
      try {
        fetchResult = win.dashboardFetch(buildQuery(state), controller && controller.signal);
      } catch (error) {
        fetchResult = Promise.reject(error);
      }
      state.request = Promise.resolve(fetchResult).then(function (report) {
        if (controller && controller.signal.aborted) { return; }
        if (!report || typeof report !== "object") { throw new Error("The dashboard returned an invalid report."); }
        state.report = report;
        state.lastSuccessAt = Date.now();
        state.error = null;
        writeStatus(report);
      }).catch(function (error) {
        if (controller && controller.signal.aborted) { return; }
        if (error && (error.status === 401 || error.status === 403)) { showSessionExpired(); return; }
        state.error = error && error.status === 503
          ? "Metrics are temporarily unavailable. Try again later."
          : "Could not refresh the dashboard. Check the connection and try again.";
        if (state.report) {
          setRequestStatus("Refresh failed · showing the last successful snapshot.", "bad");
        } else {
          setRequestStatus("Dashboard data could not be loaded.", "bad");
        }
        var banner = elements["error-banner"];
        if (banner) { banner.hidden = false; banner.textContent = state.error; }
      }).then(function () {
        if (state.controller === controller) { state.controller = null; }
        state.request = null;
        if (elements["refresh-button"] && !state.sessionExpired) { elements["refresh-button"].disabled = false; }
        scheduleRefresh();
      });
      return state.request;
    }

    applyTheme(win, doc);
    if (typeof win.ResizeObserver === "function" && elements["traffic-chart"]) {
      state.chartObserver = new win.ResizeObserver(function () {
        if (!state.report || state.stopped) { return; }
        drawChart(elements["traffic-chart"], chartBuckets(state.report.series || [], 120), state.report.zone);
      });
      state.chartObserver.observe(elements["traffic-chart"]);
    }
    queryFromLocation();
    syncControls();
    var categoryFilter = elements["incident-category"];
    var statusFilter = elements["incident-status-filter"];
    if (categoryFilter && typeof categoryFilter.value === "string" && categoryFilter.value) { state.incidentCategory = categoryFilter.value; }
    if (statusFilter && typeof statusFilter.value === "string" && statusFilter.value) { state.incidentStatus = statusFilter.value; }
    var group = elements["range-group"];
    if (group) {
      group.addEventListener("valuechange", function (event) {
        var value = event && event.detail && event.detail.value;
        if (!Array.isArray(value)) { value = value ? [value] : []; }
        var selected = value.length ? String(value[0]) : "";
        if (RANGES.indexOf(selected) < 0 || selected === state.range && !state.day) { return; }
        state.range = selected;
        state.day = "";
        syncURL();
        if (elements["reporting-day"]) { elements["reporting-day"].value = ""; }
        refresh(true);
      });
    }
    function selectDay(day) {
      day = day || "";
      if (day && !isDay(day)) { return; }
      if (day === state.day) { return; }
      state.day = day;
      if (!day) { state.range = "24h"; }
      if (group && group.api && typeof group.api.setValue === "function") { group.api.setValue(day ? [] : [state.range]); }
      syncURL();
      refresh(true);
    }
    if (elements["reporting-day"]) {
      elements["reporting-day"].addEventListener("change", function (event) { selectDay(event.target.value); });
    }
    var dayControl = doc.querySelector(".day-field ui-input");
    if (dayControl) {
      dayControl.addEventListener("valuechange", function (event) { selectDay(event.detail && event.detail.value); });
    }
    function onIncidentFilterChange(event, key, allowed) {
      var value = event && event.detail && event.detail.value;
      if (Array.isArray(value)) { value = value[0]; }
      value = typeof value === "string" && allowed.indexOf(value) >= 0 ? value : "all";
      if (state[key] === value) { return; }
      state[key] = value;
      if (state.report) { renderIncidents(state.report); }
    }
    if (categoryFilter) {
      categoryFilter.addEventListener("valuechange", function (event) {
        onIncidentFilterChange(event, "incidentCategory", ["all", "network", "telegram_429", "method_cooldown", "chat_hold", "delivery_unknown", "telemetry_gap", "traffic_anomaly"]);
      });
    }
    if (statusFilter) {
      statusFilter.addEventListener("valuechange", function (event) {
        onIncidentFilterChange(event, "incidentStatus", ["all", "active", "resolved", "unknown", "observed"]);
      });
    }
    var refreshWrapper = doc.querySelector(".refresh");
    if (refreshWrapper) { refreshWrapper.addEventListener("action", function () { refresh(true); }); }
    if (doc.visibilityState === "visible") { refresh(false); }
    doc.addEventListener("visibilitychange", function () {
      if (doc.visibilityState === "hidden") {
        if (state.timer) { win.clearTimeout(state.timer); state.timer = null; }
        if (state.controller) { state.controller.abort(); }
        setRequestStatus("Automatic refresh paused while this page is hidden.", "neutral");
      } else if (!state.sessionExpired) {
        scheduleRefresh();
      }
    });
    win.addEventListener("pagehide", function () {
      state.stopped = true;
      if (state.timer) { win.clearTimeout(state.timer); state.timer = null; }
      if (state.controller) { state.controller.abort(); }
      if (state.chartObserver) { state.chartObserver.disconnect(); }
    });
    if (typeof win.rexTgCreateUIAgent === "function") {
      win.rexTgUIAgent = win.rexTgCreateUIAgent();
    }
  }

  return {
    RANGES: RANGES.slice(),
    buildQuery: buildQuery,
    chartBuckets: chartBuckets,
    efficiencyDisplay: efficiencyDisplay,
    filterIncidents: filterIncidents,
    incidentDisplay: incidentDisplay,
    formatCoverage: formatCoverage,
    formatDuration: formatDuration,
    isDay: isDay,
    outcomeSummary: outcomeSummary,
    summarizeReport: summarizeReport,
    start: start
  };
});
