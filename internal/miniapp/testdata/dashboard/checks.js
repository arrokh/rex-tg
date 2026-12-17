(async function () {
  function ensure(ok, label) { if (!ok) throw Error(label); }
  var count = 0, active = 0, max = 0, original = window.dashboardFetch;
  window.dashboardFetch = function (query, signal) {
    count++; active++; max = Math.max(max, active);
    return original(query, signal).finally(function () { active--; });
  };
  await window.__advance(59999);
  ensure(count === 0, "auto refresh ran before a minute");
  await window.__advance(1);
  ensure(count === 1 && max === 1, "refresh cadence or concurrency");
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  document.dispatchEvent(new Event("visibilitychange"));
  await window.__advance(180000);
  ensure(count === 1, "hidden page refreshed");
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "visible" });
  document.dispatchEvent(new Event("visibilitychange"));
  await window.__advance(0);
  ensure(count === 2, "visible page did not resume");
  window.dispatchEvent(new Event("pagehide"));
  await window.__advance(180000);
  ensure(count === 2, "closed page refreshed");
  ensure(!location.hash, "one-use ticket remained in URL");
  ensure(document.querySelector("#series-table-body"), "chart lacks text table");
  var navigation = Array.from(document.querySelectorAll(".section-nav a"));
  ensure(navigation.map(function (link) { return link.textContent.trim(); }).join(",") === "Overview,Traffic,Delivery,Rate limits,Network,Data quality", "dashboard section navigation changed");
  ensure(navigation.every(function (link) { return document.querySelector(link.getAttribute("href")); }), "a dashboard link has no target");
  navigation[1].click();
  ensure(location.hash === "#traffic", "traffic navigation did not follow its link");
  var details = document.querySelector("#series-data");
  ensure(details && !details.open && /7 intervals/.test(details.querySelector("summary").textContent), "chart data disclosure label or default changed");
  var chart = document.querySelector("#traffic-chart svg");
  ensure(chart && chart.querySelector("pattern#chart-gap-pattern"), "chart lacks a missing-coverage pattern");
  ensure(chart.querySelectorAll(".chart-gap").length === 2, "partial and missing coverage are not visible");
  ensure(chart.querySelectorAll(".chart-axis-tick").length === 3, "time axis lacks readable date anchors");
  ensure(chart.querySelectorAll("rect > title").length > 0 && chart.querySelectorAll("circle > title").length > 0, "chart data points lack hover details");
  ensure(/Highest observed interval/.test(document.querySelector("#chart-context").textContent), "chart summary lacks a useful peak description");
  details.open = true;
  ensure(document.querySelectorAll("#series-table-body tr").length === 7, "chart data disclosure hides the text alternative");
  details.open = false;
  var button = document.querySelector("#refresh-button");
  button.focus();
  ensure(document.activeElement === button, "refresh keyboard focus");
  window.dashboardFetch = original;
  return { refreshes: count, maxConcurrentRequests: max, hiddenPaused: true, pagehideStopped: true };
})()
