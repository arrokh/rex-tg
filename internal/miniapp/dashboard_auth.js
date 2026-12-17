(function () {
  "use strict";

  function dashboardError(message, status) {
    var error = new Error(message || "The dashboard request failed.");
    error.status = status || 0;
    return error;
  }

  function responseJSON(response) {
    return response.json().catch(function () {
      throw dashboardError("The dashboard returned an unreadable response.", response.status);
    }).then(function (body) {
      if (!response.ok) {
        throw dashboardError(body && body.error, response.status);
      }
      return body;
    });
  }

  function queryString(query) {
    if (query instanceof URLSearchParams) return query.toString();
    if (typeof query === "string") return query.replace(/^\?/, "");
    if (query && typeof query === "object") return new URLSearchParams(query).toString();
    return "";
  }

  function redeemLocalTicket() {
    var fragment = window.location.hash;
    var value = fragment.charAt(0) === "#" ? fragment.slice(1) : fragment;
    if (value.indexOf("rex-tg-local=") !== 0) return Promise.resolve();

    var ticket = value.slice("rex-tg-local=".length);
    window.history.replaceState(window.history.state, "", window.location.pathname + window.location.search);
    if (!/^[0-9a-f]{64}$/.test(ticket)) {
      return Promise.reject(dashboardError("This local dashboard link is not valid. Run rex-tg dashboard again.", 400));
    }

    return fetch("/api/local/redeem", {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ticket: ticket })
    }).then(responseJSON);
  }

  var localSession = redeemLocalTicket();

  window.dashboardFetch = function (query, signal) {
    var suffix = queryString(query);
    var url = "/api/dashboard/summary" + (suffix ? "?" + suffix : "");
    return localSession.then(function () {
      var headers = {};
      var initData = window.Telegram && window.Telegram.WebApp && window.Telegram.WebApp.initData;
      if (initData) headers["X-Telegram-Init-Data"] = initData;
      return fetch(url, {
        method: "GET",
        credentials: "same-origin",
        headers: headers,
        signal: signal
      }).then(responseJSON);
    });
  };
})();
