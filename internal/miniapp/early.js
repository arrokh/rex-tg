// The first script of the page. The page's data is asked for before the big
// scripts load and run, and the Terminal's library loads next to them. app.js
// takes over what is here (window.rexEarly); without it, app.js does the same
// work later.
(function () {
  var q = new URLSearchParams(location.search), go = q.get("go") || "", id = q.get("p") || "", from = q.get("from") || "";
  function kept(store, k) { try { return store().getItem(k) || ""; } catch (e) { return ""; } }

  // The size that the Terminal had last time on this phone, with this text
  // size. The Mac can then open the pane before this page can measure anything.
  window.rexTerminalHint = function () {
    if (go !== "screen" && !id) { return ""; }
    try {
      var s = JSON.parse(kept(function () { return localStorage; }, "rex-tg.term") || "null");
      if (s && s.w === window.innerWidth && s.z === (kept(function () { return localStorage; }, "rex-tg.scale") || "") && s.c > 0 && s.r > 0) {
        return "&cols=" + Number(s.c) + "&rows=" + Number(s.r);
      }
    } catch (e) { /* no size */ }
    return "";
  };

  if (/^external/.test(from) || q.get("local") === "1" || (!go && !id)) { return; }
  var early = window.rexEarly = {};
  if (go === "screen") {
    var css = document.createElement("link");
    css.rel = "stylesheet";
    css.href = "xterm-5.5.0.css";
    document.head.appendChild(css);
    early.terminal = new Promise(function (resolve, reject) {
      var js = document.createElement("script");
      js.src = "xterm-5.5.0.js";
      js.onload = resolve;
      js.onerror = reject;
      document.head.appendChild(js);
    });
    early.terminal.catch(function () {}); // app.js tells it
  }

  // The same identity as in app.js: Telegram's signature, else the button's key.
  var signed = new URLSearchParams(location.hash.slice(1)).get("tgWebAppData") || "";
  var key = q.get("k") || kept(function () { return sessionStorage; }, "rex-tg.key");
  if (!signed && !key || !window.fetch || !window.AbortController) { return; }
  early.path = "api/open?" + (id ? "id=" + encodeURIComponent(id) : "go=" + encodeURIComponent(go) + (q.get("t") ? "&t=" + encodeURIComponent(q.get("t")) : "")) + window.rexTerminalHint();
  early.header = signed ? "X-Telegram-Init-Data" : "X-Rex-Key";
  early.value = signed || key;
  early.stop = new AbortController();
  var headers = {};
  headers[early.header] = early.value;
  early.answer = fetch(early.path, { headers: headers, credentials: "same-origin", signal: early.stop.signal });
  early.answer.catch(function () {}); // app.js tells it
})();
