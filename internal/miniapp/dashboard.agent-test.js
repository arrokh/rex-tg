(function (root) {
  "use strict";

  function ensure(condition, message) {
    if (!condition) { throw new Error(message); }
  }

  function waitFor(predicate, message) {
    return new Promise(function (resolve, reject) {
      var started = Date.now();
      function check() {
        if (predicate()) { resolve(); return; }
        if (Date.now() - started > 5000) { reject(new Error("Timed out waiting for " + message + ".")); return; }
        root.setTimeout(check, 20);
      }
      check();
    });
  }

  async function testDashboardAgent(agent) {
    agent = agent || root.rexTgUIAgent;
    ensure(agent && typeof agent.snapshot === "function", "The dashboard agent bridge is unavailable.");
    await waitFor(function () {
      var status = root.document.getElementById("request-status");
      return status && !/^(Loading dashboard|Refreshing the read-only snapshot)/.test(status.textContent);
    }, "the initial dashboard snapshot");
    var entries = agent.snapshot().filter(function (entry) { return !entry.offPage && entry.component !== "more"; });
    var labels = entries.map(function (entry) { return entry.label; });
    var missing = ["Reporting window", "Today", "24 hours", "7 days", "30 days", "Reporting day", "Refresh"].filter(function (label) {
      return labels.indexOf(label) < 0;
    });
    ensure(missing.length === 0, "Missing named dashboard controls: " + missing.join(", "));
    ensure(entries.every(function (entry) { return !!entry.label; }), "Every UI component needs an accessible name.");
    ensure(entries.every(function (entry) { return Array.isArray(entry.actions) && entry.actions.length > 0; }), "Every dashboard control needs an agent action.");

    var originalFetch = root.dashboardFetch;
    var calls = [];
    var active = 0;
    var maxActive = 0;
    root.dashboardFetch = function (query, signal) {
      calls.push(query);
      active += 1;
      maxActive = Math.max(maxActive, active);
      return Promise.resolve(originalFetch(query, signal)).finally(function () { active -= 1; });
    };
    try {
      var rangeResult = await agent.act({ steps: [{ ref: "Reporting window", action: "setValue", args: [["30d"]] }] });
      ensure(rangeResult.ok, "An agent could not select a reporting range.");
      await waitFor(function () { return calls.length >= 1 && active === 0; }, "the range query");
      ensure(calls[0] === "?range=30d", "The range control requested an unexpected query.");

      var dayResult = await agent.act({ steps: [{ ref: "Reporting day", action: "setValue", args: ["2025-12-16"] }] });
      ensure(dayResult.ok, "An agent could not select a reporting day.");
      await waitFor(function () { return calls.length >= 2 && active === 0; }, "the day query");
      ensure(calls[1] === "?day=2025-12-16", "The day field did not request the selected local day.");

      var refreshResult = await agent.act({ steps: [{ ref: "Refresh", action: "press", args: [] }] });
      ensure(refreshResult.ok, "An agent could not refresh the dashboard.");
      await waitFor(function () { return calls.length >= 3 && active === 0; }, "the manual refresh");
      ensure(calls[2] === "?day=2025-12-16", "Manual refresh changed the selected reporting day.");
      ensure(maxActive === 1, "Dashboard refreshes overlapped.");

      root.document.getElementById("incidents").scrollIntoView();
      var filterLabels = agent.snapshot().filter(function (entry) { return !entry.offPage && entry.component !== "more"; }).map(function (entry) { return entry.label; });
      ensure(filterLabels.indexOf("Incident category") >= 0 && filterLabels.indexOf("Incident status") >= 0, "Incident filters are not named and reachable.");
      var categoryResult = await agent.act({ steps: [{ ref: "Incident category", action: "setValue", args: ["chat_hold"] }] });
      ensure(categoryResult.ok, "An agent could not filter incident category.");
      var statusResult = await agent.act({ steps: [{ ref: "Incident status", action: "setValue", args: ["active"] }] });
      ensure(statusResult.ok, "An agent could not filter incident status.");
      await waitFor(function () { return root.document.getElementById("incident-count").textContent === "1 / 7"; }, "combined incident filters");
      ensure(/Chat-wide hold/.test(root.document.getElementById("incident-list").textContent), "The filtered incident is missing.");
      ensure(!/Traffic anomaly/.test(root.document.getElementById("incident-list").textContent), "The incident filters did not combine.");
      ensure(calls.length === 3, "Client-side incident filters made an API request.");
      await agent.act({ steps: [{ ref: "Incident category", action: "setValue", args: ["all"] }] });
      await agent.act({ steps: [{ ref: "Incident status", action: "setValue", args: ["all"] }] });
      await waitFor(function () { return root.document.getElementById("incident-count").textContent === "7 / 7"; }, "incident filter reset");
      root.scrollTo(0, 0);
      root.dispatchEvent(new Event("scroll"));
      await waitFor(function () {
        var current = root.document.querySelector(".section-nav a[aria-current='location']");
        return current && current.getAttribute("href") === "#overview";
      }, "overview navigation reset");
      return { labels: labels, filterLabels: filterLabels, queries: calls, maxConcurrentRequests: maxActive };
    } finally {
      root.dashboardFetch = originalFetch;
    }
  }

  if (typeof module === "object" && module.exports) { module.exports = testDashboardAgent; }
  if (root && root.document) { root.dashboardAgentTest = testDashboardAgent; }
})(typeof window === "undefined" ? null : window);
