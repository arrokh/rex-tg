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
  var button = document.querySelector("#refresh-button");
  button.focus();
  ensure(document.activeElement === button, "refresh keyboard focus");
  window.dashboardFetch = original;
  return { refreshes: count, maxConcurrentRequests: max, hiddenPaused: true, pagehideStopped: true };
})()
