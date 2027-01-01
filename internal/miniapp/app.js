// rex-tg Mini App: shows one page: an answer, the changes of a turn, the
// live screen of a topic's pane, the files of the agent's folder, the
// changes of its repository, or the control panel (the agents in Rex panes:
// open, rename, start, unlink; their screen, files and changes).
// Mini App requests carry Telegram's signed init data or the keyboard key.
// External Bookmarks and Whole answers rely on the owner's Tailscale login.
(function () {
  var scriptAt = Math.round(performance.now()); // for the page timing
  var tg = window.Telegram && window.Telegram.WebApp;
  if (tg) { tg.ready(); tg.expand(); }
  // A finger that scrolls up, or that drags over lines, must not minimize the
  // Mini App. Telegram's own bar at the top still does.
  try { if (tg && tg.disableVerticalSwipes) { tg.disableVerticalSwipes(); } } catch (e) { /* an older Telegram */ }
  function askUIAgent(message, signal) {
    return new Promise(function (resolve) {
      var settled = false;
      function finish(ok) {
        if (settled) { return; }
        settled = true;
        resolve(ok === true);
      }
      if (signal) {
        if (signal.aborted) { finish(false); return; }
        signal.addEventListener("abort", function () { finish(false); }, { once: true });
      }
      if (tg && typeof tg.showConfirm === "function") {
        try { tg.showConfirm(message, finish); return; } catch (e) { /* use the browser confirmation */ }
      }
      finish(window.confirm(message));
    });
  }
  function startUIAgent() {
    if (typeof window.rexTgCreateUIAgent !== "function") { return; }
    window.rexTgUIAgent = window.rexTgCreateUIAgent({
      allow: function (step, context) {
        return step.confirm ? askUIAgent(step.confirm, context.signal) : true;
      }
    });
  }
  startUIAgent();
  function updateSafeArea() {
    if (!tg) { return; }
    try {
      var si = tg.safeAreaInset || {}, ci = tg.contentSafeAreaInset || {};
      ["top", "bottom", "left", "right"].forEach(function (k) {
        root.style.setProperty("--sai-" + k, ((si[k] || 0) + (ci[k] || 0)) + "px");
      });
    } catch (e) { /* an older Telegram: use CSS safe-area insets */ }
  }
  var page = document.getElementById("page");
  var title = document.getElementById("title");
  var mermaidLoad = null, mermaidSequence = 0;

  // --- the top bar: text size and theme, kept on this phone ---

  var root = document.documentElement;
  updateSafeArea();
  if (tg && tg.onEvent) { ["safeAreaChanged", "contentSafeAreaChanged"].forEach(function (ev) { tg.onEvent(ev, updateSafeArea); }); }
  function load(k) {
    try { return localStorage.getItem(k); } catch (e) { return null; }
  }
  function save(k, v) {
    try {
      if (v === null) { localStorage.removeItem(k); } else { localStorage.setItem(k, v); }
    } catch (e) { /* no storage: the choice lasts while the page is open */ }
  }
  function utf8Length(s) {
    try { return unescape(encodeURIComponent(s)).length; } catch (e) { return s.length * 3; }
  }

  // The options menu of the top bar. menuItem adds an action of the page.
  var optionsMenu = document.getElementById("options");
  var optionsBox = optionsMenu.querySelector("ui-popover-content");
  var iconStart = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">';
  var openIcon = iconStart + '<path d="M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5"/></svg>';
  var chevronIcon = iconStart + '<path d="m9 5 7 7-7 7"/></svg>';
  var arrowIcon = iconStart + '<path d="M7 17 17 7M9 7h8v8"/></svg>';
  var plusIcon = iconStart + '<path d="M12 5v14M5 12h14"/></svg>';
  var refreshIcon = iconStart + '<path d="M20 11a8 8 0 1 0-.6 4M20 4v7h-7"/></svg>';
  function optionButton(text, label) {
    var b = document.createElement("button");
    b.type = "button";
    b.textContent = text;
    b.setAttribute("aria-label", label);
    return b;
  }
  function optionLabel(text) {
    var l = document.createElement("span");
    l.className = "opt-label";
    l.textContent = text;
    optionsBox.appendChild(l);
  }
  optionLabel("Text size");
  var smallerButton = optionButton("A−", "Smaller text"), resetButton = optionButton("100%", "Normal text size"), biggerButton = optionButton("A+", "Bigger text");
  var sizeRow = document.createElement("div");
  sizeRow.className = "opt-row";
  sizeRow.setAttribute("role", "group");
  sizeRow.setAttribute("aria-label", "Text size");
  [smallerButton, resetButton, biggerButton].forEach(function (b) { sizeRow.appendChild(b); });
  optionsBox.appendChild(sizeRow);
  optionLabel("Theme");
  var themeControl = document.createElement("ui-segmented-control");
  themeControl.className = "opt-row";
  themeControl.setAttribute("aria-label", "Theme");
  [["auto", "Auto"], ["light", "Light"], ["dark", "Dark"]].forEach(function (entry) {
    var item = document.createElement("ui-segmented-control-item");
    item.setAttribute("value", entry[0]);
    item.textContent = entry[1];
    themeControl.appendChild(item);
  });
  optionsBox.appendChild(themeControl);
  var optionItems = document.createElement("div");
  optionItems.className = "opt-items";
  optionsBox.appendChild(optionItems);
  function menuItem(icon, text, run) {
    var b = document.createElement("button"), label = document.createElement("span");
    b.type = "button";
    b.className = "opt-item";
    b.innerHTML = icon; // constant icons
    label.textContent = text;
    b.appendChild(label);
    b.addEventListener("click", function () { optionsMenu.open = false; run(); });
    optionItems.appendChild(b);
    b.setText = function (t) { label.textContent = t; };
    return b;
  }

  var scale = 1, scaleHooks = [];
  function setScale(s) {
    scale = Math.round(Math.min(1.6, Math.max(0.6, s)) * 10) / 10;
    root.style.setProperty("--scale", String(scale));
    save("rex-tg.scale", scale === 1 ? null : String(scale));
    resetButton.textContent = Math.round(scale * 100) + "%";
    resetButton.setAttribute("aria-label", "Text size " + resetButton.textContent + ". Tap for 100%");
    smallerButton.disabled = scale <= 0.6;
    biggerButton.disabled = scale >= 1.6;
    scaleHooks.forEach(function (f) { f(); });
  }
  smallerButton.addEventListener("click", function () { setScale(scale - 0.1); });
  biggerButton.addEventListener("click", function () { setScale(scale + 0.1); });
  resetButton.addEventListener("click", function () { setScale(1); });
  setScale(parseFloat(load("rex-tg.scale")) || 1);

  // Follow Telegram's scheme in a Mini App, or the system preference in a browser.
  function telegramDark() {
    if (tg && tg.colorScheme) { return tg.colorScheme === "dark"; }
    return !!(window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches);
  }
  function isDark() {
    var t = root.getAttribute("data-theme");
    return t ? t === "dark" : telegramDark();
  }
  function backgroundIsDark() {
    var color = getComputedStyle(root).getPropertyValue("--bg").trim();
    var hex = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i.exec(color);
    var channels;
    if (hex) {
      var value = hex[1];
      channels = value.length === 3
        ? value.split("").map(function (part) { return parseInt(part + part, 16); })
        : [parseInt(value.slice(0, 2), 16), parseInt(value.slice(2, 4), 16), parseInt(value.slice(4, 6), 16)];
    } else {
      var rgb = color.match(/[0-9.]+/g);
      if (!rgb || rgb.length < 3) { return isDark(); }
      channels = rgb.slice(0, 3).map(Number);
    }
    var linear = channels.map(function (channel) {
      var normalized = channel / 255;
      return normalized <= 0.04045 ? normalized / 12.92 : Math.pow((normalized + 0.055) / 1.055, 2.4);
    });
    return 0.2126 * linear[0] + 0.7152 * linear[1] + 0.0722 * linear[2] < 0.35;
  }
  function setTheme(t) {
    var storedTheme = t === "dark" || t === "light" ? t : null;
    if (storedTheme) { root.setAttribute("data-theme", storedTheme); }
    else if (tg && tg.colorScheme) { root.removeAttribute("data-theme"); }
    else { root.setAttribute("data-theme", telegramDark() ? "dark" : "light"); }
    root.setAttribute("data-effective-theme", backgroundIsDark() ? "dark" : "light");
    save("rex-tg.theme", storedTheme);
    themeControl.value = storedTheme || "auto";
    if (tg && tg.setHeaderColor) {
      try {
        var bg = getComputedStyle(root).getPropertyValue("--bg").trim();
        tg.setHeaderColor(storedTheme ? bg : "bg_color");
        if (tg.setBackgroundColor) { tg.setBackgroundColor(storedTheme ? bg : "bg_color"); }
      } catch (e) { /* an older Telegram: only the page changes */ }
    }
    refreshMermaidTheme(page);
  }
  themeControl.addEventListener("valuechange", function (event) {
    if (event.detail.reason !== "imperative") { setTheme(event.detail.value === "auto" ? null : event.detail.value); }
  });
  if (tg && tg.onEvent) { tg.onEvent("themeChanged", function () { setTheme(load("rex-tg.theme") || (tg.colorScheme ? null : root.getAttribute("data-theme"))); }); }
  setTheme(load("rex-tg.theme"));
  var systemColorScheme = window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)");
  if (systemColorScheme && !(tg && tg.colorScheme)) {
    var followSystemTheme = function () { if (!load("rex-tg.theme")) { setTheme(null); } };
    if (systemColorScheme.addEventListener) { systemColorScheme.addEventListener("change", followSystemTheme); }
    else if (systemColorScheme.addListener) { systemColorScheme.addListener(followSystemTheme); }
  }
  // Terminal and Annotate show their content before they load the components
  // (lateUI in speed.go). whenUI runs what needs them. A press that comes
  // before them waits, and then goes to the same place.
  var lateUI = document.querySelector("[data-late-ui]"), uiWaits = lateUI ? [] : null;
  function whenUI(run) { if (uiWaits) { uiWaits.push(run); } else { run(); } }
  function loadUI() {
    if (!lateUI) { return; }
    var js = document.createElement("script");
    js.src = lateUI.getAttribute("href");
    lateUI = null;
    js.onload = js.onerror = function () {
      var waits = uiWaits;
      uiWaits = null;
      document.removeEventListener("click", holdPress, true);
      startUIAgent();
      var theme = themeControl.value; // set before the component was there
      delete themeControl.value;
      themeControl.value = theme;
      waits.forEach(function (run) { run(); });
    };
    document.head.appendChild(js);
  }
  var heldPress = null;
  function holdPress(e) {
    if (document.body.classList.contains("terminal") && !(e.target.closest && e.target.closest("#options"))) { return; } // needs none
    e.preventDefault();
    e.stopImmediatePropagation();
    loadUI();
    if (!heldPress) { whenUI(function () { if (heldPress.isConnected) { heldPress.click(); } }); }
    heldPress = e.target; // the last one counts, once
  }
  if (uiWaits) { document.addEventListener("click", holdPress, true); }
  // Not before the content is drawn.
  function loadUISoon(ms) {
    if (lateUI) { requestAnimationFrame(function () { setTimeout(loadUI, ms || 0); }); }
  }
  var params = new URLSearchParams(location.search);
  var localBrowserMode = params.get("local") === "1";
  var localTicket = "";
  var localAuthPromise = Promise.resolve({ ok: true });
  if (localBrowserMode) {
    var ticketMatch = /^#rex-tg-local=([0-9a-f]{64})$/.exec(location.hash);
    if (ticketMatch) {
      localTicket = ticketMatch[1];
      try { history.replaceState(history.state, "", location.pathname + location.search); } catch (e) { /* the ticket expires and can be replaced with rex-tg open */ }
      localAuthPromise = fetch("/api/local/redeem", {
        method: "POST",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ticket: localTicket })
      }).then(function (r) {
        return r.json().catch(function () { return null; }).then(function (body) {
          if (!r.ok || !body || body.ok !== true) {
            var error = new Error((body && body.error) || "Could not verify local Board access.");
            error.status = r.status;
            throw error;
          }
          return { ok: true };
        });
      }).catch(function (error) { return { error: error }; });
    }
  }
  var id = params.get("p") || "";
  var externalBookmarksMode = params.get("from") === "external-bookmarks";
  var externalAnswerMode = params.get("from") === "external-answer";
  var externalAnnotateMode = params.get("from") === "external-annotate";
  var externalMode = externalBookmarksMode || externalAnswerMode || externalAnnotateMode;
  if (externalBookmarksMode) { document.body.classList.add("external-bookmarks"); }
  if (externalAnswerMode) { document.body.classList.add("external-answer"); }
  var canOpenExternalHTML = false, canOpenExternalVideo = false, canOpenExternalAudio = false, canOpenExternalPDF = false, canOpenExternalBookmarks = false, canOpenExternalAnswer = false;
  var goView = params.get("go") || "";
  var revealAt = params.get("at") || "", openAt = params.get("show") === "file"; // a file for the Project page: in its list, or open
  var initData = externalMode || localBrowserMode ? "" : (tg ? tg.initData : "");
  // The keyboard's buttons open this page with a key (k): it authorizes reads
  // and validated control-panel actions, and is kept for pages that follow.
  // External pages use only the verified Tailscale identity instead.
  var key = externalMode || localBrowserMode ? "" : (params.get("k") || "");
  if (key) {
    try { sessionStorage.setItem("rex-tg.key", key); } catch (e) { /* the key stays in the links */ }
  } else if (!externalMode && !localBrowserMode) {
    try { key = sessionStorage.getItem("rex-tg.key") || ""; } catch (e) { key = ""; }
  }
  var keyMode = !externalMode && !localBrowserMode && !initData && !!key;
  if (!initData && !key && !externalMode && !localBrowserMode) {
    page.textContent = "Open this page from its button in Telegram.";
    return;
  }

  // appURL is the address of a page of this app (q: p, from, go, t), with the key.
  function appURL(q) {
    var s = [];
    if (key) { s.push("k=" + encodeURIComponent(key)); }
    ["p", "from", "go", "t", "at", "show"].forEach(function (n) {
      if (q[n] !== undefined && q[n] !== "") { s.push(n + "=" + encodeURIComponent(q[n])); }
    });
    if (localBrowserMode) { s.push("local=1"); }
    return "app?" + s.join("&") + (localBrowserMode ? "" : location.hash);
  }
  function updateBookmarkURL(bookmarkID) {
    var url = new URL(window.location.href);
    if (bookmarkID) { url.searchParams.set("bookmark", String(bookmarkID)); }
    else { url.searchParams.delete("bookmark"); }
    try { window.history.replaceState(window.history.state, "", url.pathname + url.search + url.hash); } catch (e) { /* keep the current view if history is unavailable */ }
  }

  // api reads path; with a body it posts it as JSON. A read (no body) with
  // wait stops after wait ms; a post is never stopped, so an action does not
  // look failed while it runs.
  // The last panel and the last answers of a topic stay on this phone, so a
  // page shows them at once. Nothing on it can be used until the Mac's answer
  // is here (stale). Terminal, screen, and Peek are never kept.
  var stale = false, ready = {}, onFresh = null;
  var snapPrefix = "rex-tg.last.", snapMax = 8, snapAge = 7 * 24 * 3600 * 1000, snapSize = 400000;
  var keepsLast = !(localBrowserMode || externalBookmarksMode || externalAnswerMode || externalAnnotateMode);
  function snapNames() {
    var names = [];
    try {
      for (var i = 0; i < localStorage.length; i++) {
        if (localStorage.key(i).indexOf(snapPrefix) === 0) { names.push(localStorage.key(i)); }
      }
    } catch (e) { /* no storage */ }
    return names;
  }
  function snapRead(name) {
    if (!keepsLast) { return null; }
    try {
      var s = JSON.parse(load(name) || "null");
      return s && Date.now() - s.at < snapAge && s.open && s.open.page && s.open.data ? s : null;
    } catch (e) { return null; }
  }
  function forgetLast() { snapNames().forEach(function (n) { save(n, null); }); }
  function snapKeep(name, open) {
    if (!keepsLast || !open.data || (open.page.kind !== "control" && open.page.kind !== "annotate")) { return; }
    var text = JSON.stringify({ at: Date.now(), open: open });
    if (text.length > snapSize) { save(name, null); return; }
    save(name, text);
    var old = snapNames().map(function (n) {
      var at = 0;
      try { at = JSON.parse(load(n)).at || 0; } catch (e) { /* the oldest */ }
      return { name: n, at: at };
    }).sort(function (a, b) { return b.at - a.at; });
    old.slice(snapMax).forEach(function (x) { save(x.name, null); });
  }

  // How long the page took to open goes to rex-tg's log on the Mac: numbers
  // only. viewKind is set once the kind of the page is known.
  var viewKind = "", freshAt = 0;
  function shownSoon() {
    var view = viewKind;
    viewKind = "";
    var last = stale;
    if (!view || localBrowserMode || externalBookmarksMode || externalAnswerMode || externalAnnotateMode) { return; }
    // The next frame has the content; the timeout after it runs once it is drawn.
    requestAnimationFrame(function () {
      setTimeout(function () {
        var shown = Math.round(performance.now());
        setTimeout(function () { sendTiming(view, shown, last); }, 1500);
      }, 0);
    });
  }
  function sendTiming(view, shown, last) {
    try {
      var nav = performance.getEntriesByType("navigation")[0];
      var script = performance.getEntriesByType("resource").filter(function (e) { return /\/app\.js/.test(e.name); })[0];
      api("api/timing", {
        view: view, shown: shown, last: last, fresh: freshAt,
        shell: nav ? Math.round(nav.responseEnd) : 0, script: scriptAt,
        // Chromium says 0 for a file that it has. WebKit says 300, and no size.
        cached: !!script && (script.transferSize === 0 ? script.decodedBodySize > 0 : script.transferSize === 300 && !script.decodedBodySize)
      }).catch(function () {});
    } catch (e) { /* no timings here */ }
  }

  // A page kept from an older rex-tg loads itself again, once for each version.
  var ownVersion = ((document.currentScript && document.currentScript.src || "").match(/[?&]v=([0-9a-f]+)/) || [])[1];
  function checkVersion(now) {
    if (!now || !ownVersion || now === ownVersion) { return; }
    try {
      if (sessionStorage.getItem("rex-tg.version") === now) { return; }
      sessionStorage.setItem("rex-tg.version", now);
    } catch (e) { return; }
    location.reload();
  }

  function api(path, body, wait) {
    if (body === undefined && ready[path]) {
      var known = ready[path];
      delete ready[path];
      if (viewKind) { shownSoon(); }
      return Promise.resolve(known);
    }
    if (body !== undefined && stale && path !== "api/timing") {
      var early = new Error("The page is still updating. Try again in a moment.");
      early.status = 409; // surely not sent, so there is nothing to check or to repeat
      return Promise.reject(early);
    }
    var headers;
    if (externalBookmarksMode) { headers = { "X-Rex-External-Bookmarks": "1" }; }
    else if (externalAnswerMode) { headers = { "X-Rex-External-Answer": "1" }; }
    else if (externalAnnotateMode) { headers = { "X-Rex-External-Annotate": "1" }; }
    else if (keyMode) { headers = { "X-Rex-Key": key }; }
    else { headers = { "X-Telegram-Init-Data": initData }; }
    var opt = { headers: headers, credentials: "same-origin" };
    var timer = null, early = window.rexEarly, asked = null;
    if (body === undefined && early && early.answer && early.path === path && headers[early.header] === early.value) {
      asked = early.answer; // early.js sent this very request
      if (wait) { timer = setTimeout(function () { early.stop.abort(); }, wait); }
    }
    if (early) { early.answer = null; }
    if (body !== undefined) {
      opt.method = "POST";
      var raw = window.Blob && body instanceof Blob;
      opt.headers["Content-Type"] = raw ? body.type : "application/json";
      opt.body = raw ? body : JSON.stringify(body);
    } else if (!asked && wait && window.AbortController) {
      var ac = new AbortController();
      opt.signal = ac.signal;
      timer = setTimeout(function () { ac.abort(); }, wait);
    }
    // The timer runs until the body is read, and stops on every path.
    var request = localBrowserMode
      ? localAuthPromise.then(function (auth) {
        if (auth.error) { throw auth.error; }
        return fetch(path, opt);
      })
      : asked || fetch(path, opt);
    return request.then(function (r) {
      checkVersion(r.headers.get("X-Rex-App"));
      if (body === undefined && (r.status === 401 || r.status === 403)) { forgetLast(); }
      return r.json().catch(function (e) {
        if (e && e.name === "AbortError") { throw e; }
        return null;
      }).then(function (body) {
        if (!r.ok || !body) {
          var err = new Error(localBrowserMode && r.status === 403
            ? "Local Board access expired. Run rex-tg open again."
            : (body && body.error) || ("HTTP " + r.status));
          err.status = r.status;
          throw err;
        }
        return body;
      });
    }).then(function (answer) {
      clearTimeout(timer);
      if (viewKind && body === undefined && path.indexOf("api/open?") !== 0) { shownSoon(); }
      return answer;
    }, function (e) {
      clearTimeout(timer);
      if (body === undefined) { viewKind = ""; } // a later try would give a wrong time
      // Only the timer above aborts a request.
      if (e && e.name === "AbortError") { throw new Error("The Mac did not answer in time. Check the connection, then try again."); }
      throw e;
    });
  }

  function controlElement(component) { return component && component._nativeControl || component; }

  // tapKeepsKeyboard runs a button and leaves the phone's keyboard as it is. iOS
  // moves the focus with the click that it makes of a touch: the keyboard
  // closes, the page moves, and the click can land next to the button. So the
  // end of a touch is the tap here, and no click follows. A finger that moves is
  // no tap. A mouse, a keyboard, and a screen reader click. field returns the
  // text field that keeps the focus.
  function tapKeepsKeyboard(b, field, run) {
    var from = null;
    function go() {
      var typing = document.activeElement === field();
      run();
      if (typing && document.activeElement !== field()) { field().focus({ preventScroll: true }); }
    }
    b.addEventListener("pointerdown", function (e) { e.preventDefault(); });
    b.addEventListener("mousedown", function (e) { e.preventDefault(); });
    b.addEventListener("touchstart", function (e) {
      var t = e.touches[0];
      from = e.touches.length === 1 ? { x: t.clientX, y: t.clientY } : null;
    }, { passive: true });
    b.addEventListener("touchmove", function (e) {
      var t = e.touches[0];
      if (from && Math.abs(t.clientX - from.x) + Math.abs(t.clientY - from.y) > 10) { from = null; }
    }, { passive: true });
    b.addEventListener("touchcancel", function () { from = null; });
    b.addEventListener("touchend", function (e) {
      if (!from || !e.cancelable) { return; }
      from = null;
      e.preventDefault();
      if (!b.disabled) { go(); }
    }, { passive: false });
    b.addEventListener("click", go);
  }

  function bridgeControl(wrapper, control, tag) {
    wrapper._nativeControl = control;
    var common = ["className", "classList", "textContent", "innerHTML", "hidden", "title", "tabIndex", "style", "dataset", "value"];
    var properties = tag === "button"
      ? common.concat(["type", "name", "form", "formAction", "formMethod", "formNoValidate", "formTarget", "accessKey"])
      : common.concat(["type", "name", "placeholder", "autocomplete", "autocapitalize", "inputMode", "spellcheck", "disabled", "readOnly", "required", "min", "max", "step", "minLength", "maxLength", "pattern", "rows", "cols", "size", "multiple", "accept", "checked", "defaultValue", "defaultChecked", "selectionStart", "selectionEnd", "selectionDirection"]);
    properties.forEach(function (name) {
      if (name === "classList" || name === "style" || name === "dataset") {
        Object.defineProperty(wrapper, name, { configurable: true, get: function () { return control[name]; } });
      } else {
        Object.defineProperty(wrapper, name, { configurable: true, get: function () { return control[name]; }, set: function (value) { control[name] = value; } });
      }
    });
    if (tag === "button") {
      Object.defineProperty(wrapper, "disabled", {
        configurable: true,
        get: function () { return wrapper.hasAttribute("disabled") || control.disabled; },
        set: function (value) {
          if (value) { Element.prototype.setAttribute.call(wrapper, "disabled", ""); }
          else { Element.prototype.removeAttribute.call(wrapper, "disabled"); }
          control.disabled = !!value;
        }
      });
    }
    var nativeSetAttribute = Element.prototype.setAttribute;
    var nativeRemoveAttribute = Element.prototype.removeAttribute;
    var nativeGetAttribute = Element.prototype.getAttribute;
    var nativeHasAttribute = Element.prototype.hasAttribute;
    wrapper.setAttribute = function (name, value) {
      if (String(name).toLowerCase().indexOf("aria-") === 0) { control.setAttribute(name, value); return; }
      if (tag === "button" && String(name).toLowerCase() === "disabled") { nativeSetAttribute.call(wrapper, name, value); control.disabled = true; return; }
      nativeSetAttribute.call(wrapper, name, value);
    };
    wrapper.removeAttribute = function (name) {
      if (String(name).toLowerCase().indexOf("aria-") === 0) { nativeRemoveAttribute.call(wrapper, name); control.removeAttribute(name); return; }
      if (tag === "button" && String(name).toLowerCase() === "disabled") { nativeRemoveAttribute.call(wrapper, name); control.disabled = false; return; }
      nativeRemoveAttribute.call(wrapper, name);
    };
    wrapper.getAttribute = function (name) {
      if (String(name).toLowerCase().indexOf("aria-") === 0) { return control.getAttribute(name) || nativeGetAttribute.call(wrapper, name); }
      return nativeGetAttribute.call(wrapper, name);
    };
    wrapper.hasAttribute = function (name) {
      if (String(name).toLowerCase().indexOf("aria-") === 0) { return control.hasAttribute(name) || nativeHasAttribute.call(wrapper, name); }
      return nativeHasAttribute.call(wrapper, name);
    };
    ["click", "focus", "blur", "select", "setSelectionRange", "setRangeText", "checkValidity", "reportValidity", "setCustomValidity", "stepUp", "stepDown"].forEach(function (name) {
      if (typeof control[name] === "function") { wrapper[name] = control[name].bind(control); }
    });
    if (tag === "button") {
      wrapper.appendChild = control.appendChild.bind(control);
      wrapper.insertBefore = control.insertBefore.bind(control);
      wrapper.removeChild = control.removeChild.bind(control);
    }
    return wrapper;
  }

  function el(tag, cls, text) {
    if (tag === "button" || tag === "input" || tag === "textarea") {
      var wrapper = document.createElement(tag === "button" ? "ui-button" : tag === "input" ? "ui-input" : "ui-textarea");
      var control = document.createElement(tag);
      if (tag === "button") { control.type = "button"; }
      if (cls) { control.className = cls; }
      if (text !== undefined) { control.textContent = text; }
      wrapper.appendChild(control);
      return bridgeControl(wrapper, control, tag);
    }
    var e = document.createElement(tag);
    if (cls) { e.className = cls; }
    if (text !== undefined) { e.textContent = text; }
    return e;
  }

  function uiField(label, control, cls) {
    var field = el("ui-field", cls || "");
    field.appendChild(el("ui-field-label", "", label));
    field.appendChild(control);
    return field;
  }

  function setUISelectItems(select, items) {
    items = items || [];
    select.items = items;
    var content = select.querySelector(":scope > ui-select-content");
    if (!content) { return; }
    content.textContent = "";
    function append(rows, parent) {
      (rows || []).forEach(function (row) {
        if (row && row.type === "separator") {
          parent.appendChild(el("ui-select-separator", ""));
          return;
        }
        if (row && row.type === "group") {
          var group = el("ui-select-group", "");
          group.appendChild(el("ui-select-group-label", "", row.label || ""));
          append(row.items, group);
          parent.appendChild(group);
          return;
        }
        if (!row || row.value === undefined) { return; }
        var item = el("ui-select-item", "");
        item.setAttribute("value", String(row.value));
        if (row.disabled) { item.setAttribute("disabled", ""); }
        item.appendChild(document.createTextNode(row.label === undefined ? String(row.value) : String(row.label)));
        item.appendChild(el("ui-select-item-indicator", ""));
        parent.appendChild(item);
      });
    }
    append(items, content);
  }

  function uiSelect(cls, label, placeholder, items) {
    var select = el("ui-select", "");
    select.setAttribute("placeholder", placeholder || "Choose an option");
    if (label) { select.appendChild(el("ui-select-label", "sr-only", label)); }
    var trigger = el("ui-select-trigger", "");
    var triggerButton = document.createElement("button");
    triggerButton.type = "button";
    triggerButton.className = cls || "sel";
    triggerButton.appendChild(el("ui-select-value", ""));
    var chevron = el("span", "select-chevron");
    chevron.setAttribute("aria-hidden", "true");
    triggerButton.appendChild(chevron);
    trigger.appendChild(triggerButton);
    var content = el("ui-select-content", "");
    select.appendChild(trigger);
    select.appendChild(content);
    setUISelectItems(select, items);
    return select;
  }

  function uiDialogShell(label, cls) {
    var dialog = el("ui-dialog", "");
    var backdrop = el("ui-dialog-backdrop", "scrim");
    backdrop.hidden = true;
    var content = el("ui-dialog-content", cls || "sheet");
    content.hidden = true;
    content.appendChild(el("div", "grip"));
    content.appendChild(el("ui-dialog-title", "stitle", label));
    dialog.appendChild(backdrop);
    dialog.appendChild(content);
    return { dialog: dialog, backdrop: backdrop, content: content };
  }

  function uiDrawerShell(label, cls) {
    var drawer = el("ui-drawer", "");
    var backdrop = el("ui-drawer-backdrop", "drawer-scrim");
    backdrop.hidden = true;
    var content = el("ui-drawer-content", cls || "sheet");
    content.setAttribute("initial-focus", "content");
    content.hidden = true;
    content.appendChild(el("div", "grip"));
    content.appendChild(el("ui-drawer-title", "stitle", label));
    var scroll = el("div", "drawer-scroll");
    scroll.setAttribute("data-slot", "scroll");
    content.appendChild(scroll);
    drawer.appendChild(backdrop);
    drawer.appendChild(content);
    return { drawer: drawer, backdrop: backdrop, content: content, scroll: scroll };
  }

  var touchOnly = !!window.matchMedia && window.matchMedia("(hover: none) and (pointer: coarse)").matches; // a phone or a tablet

  // A tap outside an open menu or list closes it, and does nothing else. ui-sdk
  // waits for a click, but iOS sends none for a tap on plain text or a gap.
  var outsideTap = null;
  function openPopups() {
    return Array.prototype.filter.call(document.querySelectorAll("ui-popover, ui-select"), function (p) { return p.open; });
  }
  document.addEventListener("touchstart", function (e) {
    outsideTap = null;
    if (e.touches.length !== 1 || (e.target.closest && e.target.closest("ui-popover-content, ui-select-content"))) { return; }
    var popups = openPopups().filter(function (p) { return !p.contains(e.target); });
    if (popups.length) { outsideTap = { popups: popups, x: e.touches[0].clientX, y: e.touches[0].clientY }; }
  }, { capture: true, passive: true });
  document.addEventListener("touchend", function (e) {
    var tap = outsideTap, t = e.changedTouches[0];
    outsideTap = null;
    if (!tap || Math.abs(t.clientX - tap.x) > 10 || Math.abs(t.clientY - tap.y) > 10) { return; } // a scroll
    if (e.cancelable) { e.preventDefault(); }
    tap.popups.forEach(function (p) { p.open = false; });
  }, { capture: true, passive: false });
  document.addEventListener("touchcancel", function () { outsideTap = null; }, true);
  // With a mouse, ui-sdk closes the options menu, but the click also reaches the
  // page. The window hears the press before ui-sdk closes the menu.
  var outsidePress = false;
  window.addEventListener("pointerdown", function (e) {
    outsidePress = e.pointerType === "mouse" && optionsMenu.open && !optionsMenu.contains(e.target) && !(e.target.closest && e.target.closest("ui-popover-content"));
  }, true);
  window.addEventListener("click", function (e) {
    if (!outsidePress) { return; }
    outsidePress = false;
    e.preventDefault();
    e.stopPropagation();
    optionsMenu.open = false;
  }, true);

  function hasOpenSheet() {
    return !!document.querySelector(".scrim, .drawer-scrim[data-open]");
  }

  // scrollTables puts each table of rendered text in its own box that
  // scrolls sideways, and each cell's text in a block that caps the
  // column's width (a cell itself takes no max-width). See .tscroll.
  function scrollTables(root) {
    var tables = root.querySelectorAll("table");
    for (var i = 0; i < tables.length; i++) {
      var t = tables[i];
      if (t.parentNode.classList.contains("tscroll")) { continue; }
      var box = el("div", "tscroll");
      t.parentNode.insertBefore(box, t);
      box.appendChild(t);
      var cells = t.querySelectorAll("th, td");
      for (var j = 0; j < cells.length; j++) {
        var c = el("div", "cell");
        while (cells[j].firstChild) { c.appendChild(cells[j].firstChild); }
        cells[j].appendChild(c);
      }
    }
  }

  function note(msg) {
    page.className = "note";
    page.textContent = msg;
  }

  // The top bar: the name of the page, and one line about its topic, folder,
  // or session.
  var subtitle = document.getElementById("subtitle");
  function setTitle(name) {
    title.textContent = name || "rex-tg";
    document.title = title.textContent + (subtitle.textContent ? " · " + subtitle.textContent : "");
  }
  function setSubtitle(text) {
    subtitle.textContent = text || "";
    subtitle.hidden = !text;
    setTitle(title.textContent);
  }
  var kindTitle = {
    answer: "Answer", diff: "Changes", screen: "Terminal", files: "Files", changes: "Changes", project: "Project",
    control: "Panel", config: "Config", annotate: "Annotate", templates: "Templates", bookmarks: "Bookmarks"
  };
  var pageName = "rex-tg", pageAbout = "";
  // pageHead shows a page's own title ("⚙️ Config · topic") as its name and
  // what it is about.
  function pageHead(kind, t) {
    var name = kindTitle[kind] || "rex-tg", about = String(t || "");
    if (kind !== "answer") { about = about.replace(/^(?:✍️|⚙️|🧩|📁|📂|📝|🔖)\s*/, ""); }
    if (about.indexOf(name + " · ") === 0) { about = about.slice(name.length + 3); }
    pageName = name;
    pageAbout = kind === "control" || about === name ? "" : about;
    showPageHead();
  }
  function showPageHead() {
    setTitle(pageName);
    setSubtitle(pageAbout);
  }

  // hideRepeatedSubtitle drops an answer's own first line from the bar when
  // the page starts with it.
  function hideRepeatedSubtitle(pageTitle, contentText) {
    function clean(s) { return String(s || "").replace(/\s+/g, " ").trim(); }
    var label = clean(pageTitle).replace(/(?:…|\.\.\.)$/, "").trim();
    if (label && clean(contentText).indexOf(label) === 0) { setSubtitle(""); }
  }

  // --- the live screen ---

  // loadTerminal loads xterm.js (served by rex-tg) once.
  var terminalLoad = null;
  function loadTerminal() {
    if (window.Terminal) { return Promise.resolve(); }
    if (!terminalLoad && window.rexEarly && window.rexEarly.terminal) { terminalLoad = window.rexEarly.terminal; }
    if (!terminalLoad) {
      terminalLoad = new Promise(function (resolve, reject) {
        var css = document.createElement("link");
        css.rel = "stylesheet";
        css.href = "xterm-5.5.0.css";
        document.head.appendChild(css);
        var js = document.createElement("script");
        js.src = "xterm-5.5.0.js";
        js.onload = function () { if (window.Terminal) { resolve(); } else { reject(new Error("no terminal")); } };
        js.onerror = function () { reject(new Error("no terminal")); };
        document.head.appendChild(js);
      });
    }
    return terminalLoad;
  }

  // Mermaid stays local to the Mini App. Keep HTML labels and diagram actions
  // inert, and remove per-diagram config so it cannot weaken these settings.
  function mermaidConfig() {
    return {
      startOnLoad: false, securityLevel: "strict", secure: ["securityLevel", "startOnLoad", "maxTextSize", "maxEdges", "htmlLabels"],
      maxTextSize: 50000, maxEdges: 500, suppressErrorRendering: true, htmlLabels: false,
      flowchart: { htmlLabels: false }, theme: isDark() ? "dark" : "default"
    };
  }
  function safeMermaidSource(source) {
    return String(source || "")
      .replace(/^\s*---[ \t]*\r?\n[\s\S]*?\r?\n---[ \t]*(?:\r?\n|$)/, "\n")
      .replace(/%%\{[\s\S]*?\}%%/g, "")
      .replace(/^\s*click\s+\S+[^\r\n]*(?:\r?\n|$)/gim, "")
      .replace(/&(?:amp;)*(?:lt|gt);/gi, function (entity) { return /lt/i.test(entity) ? "<" : ">"; })
      .replace(/&(?:amp;)*(?:#0*60|#0*62|#x0*3c|#x0*3e);/gi, function (entity) { return /(?:60|3c)/i.test(entity) ? "<" : ">"; })
      .replace(/<\/?[a-z][^>]*>/gi, function (tag) { return /^<br\s*\/?>$/i.test(tag) ? "\n" : " "; })
      .replace(/url\(\s*(?!['"]?#)[^)]+\)/gi, "none");
  }
  function inertMermaidSVG(svg) {
    if (!svg) { return; }
    var nodes = [svg].concat(Array.prototype.slice.call(svg.querySelectorAll("*")));
    nodes.forEach(function (node) {
      if (!node.parentNode) { return; }
      var tag = String(node.localName || node.tagName || "").toLowerCase();
      if (["foreignobject", "script", "iframe", "object", "embed", "image", "audio", "video"].indexOf(tag) >= 0) {
        node.parentNode.removeChild(node);
        return;
      }
      if (tag === "style") {
        node.textContent = node.textContent.replace(/@import[^;]*;?/gi, "").replace(/url\(\s*(?!['"]?#)[^)]+\)/gi, "none");
        return;
      }
      if (tag === "a") {
        var parent = node.parentNode;
        while (node.firstChild) { parent.insertBefore(node.firstChild, node); }
        parent.removeChild(node);
        return;
      }
      Array.prototype.slice.call(node.attributes || []).forEach(function (attr) {
        if (/^on/i.test(attr.name) || /^(?:href|xlink:href)$/i.test(attr.name) && attr.value.trim().charAt(0) !== "#") {
          node.removeAttribute(attr.name);
        } else if (/^style$/i.test(attr.name) && /url\(/i.test(attr.value)) {
          node.setAttribute(attr.name, attr.value.replace(/url\(\s*(?!['"]?#)[^)]+\)/gi, "none"));
        }
      });
    });
  }
  function loadMermaid() {
    if (window.mermaid && typeof window.mermaid.render === "function") { return Promise.resolve(); }
    if (!mermaidLoad) {
      mermaidLoad = new Promise(function (resolve, reject) {
        var js = document.createElement("script");
        js.src = "mermaid-12.0.0.min.js";
        js.onload = function () { if (window.mermaid && typeof window.mermaid.render === "function") { resolve(); } else { reject(new Error("no Mermaid renderer")); } };
        js.onerror = function () { reject(new Error("no Mermaid renderer")); };
        document.head.appendChild(js);
      });
    }
    return mermaidLoad;
  }
  function renderMermaidHost(host) {
    var source = host._mermaidSource || "";
    if (!source.trim() || source.length > 50000) { return Promise.reject(new Error("Mermaid source is too large")); }
    var generation = (host._mermaidRenderGeneration || 0) + 1;
    host._mermaidRenderGeneration = generation;
    var renderID = "rex_tg_mermaid_" + (++mermaidSequence);
    return window.mermaid.render(renderID, source).then(function (result) {
      if (!document.documentElement.contains(host) || generation !== host._mermaidRenderGeneration) { return; }
      var rendered = new DOMParser().parseFromString(result.svg, "image/svg+xml");
      var svg = rendered.documentElement;
      if (!svg || String(svg.localName || "").toLowerCase() !== "svg" || rendered.querySelector("parsererror")) {
        throw new Error("Mermaid returned invalid SVG");
      }
      inertMermaidSVG(svg);
      svg = document.importNode(svg, true);
      svg.setAttribute("role", "img");
      svg.setAttribute("aria-label", "Mermaid diagram");
      svg.setAttribute("focusable", "false");
      var old = host.querySelector("svg");
      if (old) { host.replaceChild(svg, old); } else { host.appendChild(svg); }
      // Do not invoke bindFunctions: strict mode intentionally disables clicks.
    });
  }
  function restoreMermaidSource(host, generation) {
    if (generation !== host._mermaidRenderGeneration || host.querySelector("svg")) { return; }
    var pre = host._mermaidPre, parent = host.parentNode;
    if (!pre || !parent) { return; }
    parent.replaceChild(pre, host);
    var refs = pre._bkRegistry && pre._bkRegistry[pre._bk && pre._bk.id];
    if (refs) { for (var ri = 0; ri < refs.length; ri++) { if (refs[ri] === host) { refs[ri] = pre; } } }
  }
  function renderMermaid(container) {
    if (!container || !container.querySelectorAll) { return Promise.resolve(); }
    var codes = Array.prototype.filter.call(container.querySelectorAll("pre > code[class]"), function (code) {
      return Array.prototype.some.call(code.classList, function (name) { return /^language-mermaid$/i.test(name); });
    });
    if (!codes.length) { return Promise.resolve(); }
    return loadMermaid().then(function () {
      window.mermaid.initialize(mermaidConfig());
      return Promise.all(codes.slice(0, 10).map(function (code) {
        var pre = code.parentNode, parent = pre && pre.parentNode;
        if (!parent) { return Promise.resolve(); }
        var source = code.textContent || "";
        if (source.length > 50000) { return Promise.resolve(); }
        var host = el("div", "mermaid-diagram");
        host._mermaidSource = safeMermaidSource(source);
        host._mermaidPre = pre;
        if (pre._bk) {
          host._bk = pre._bk;
          host.setAttribute("data-bk", pre.getAttribute("data-bk") || "");
          host.setAttribute("tabindex", "0");
          var registry = pre._bkRegistry, refs = registry && registry[pre._bk.id];
          if (refs) { for (var ri = 0; ri < refs.length; ri++) { if (refs[ri] === pre) { refs[ri] = host; } } }
          host._bkRegistry = registry;
        }
        parent.replaceChild(host, pre);
        var rendering = renderMermaidHost(host), generation = host._mermaidRenderGeneration;
        return rendering.catch(function () {
          restoreMermaidSource(host, generation);
          // Keep the source visible when Mermaid cannot parse or render it.
        });
      }));
    }).catch(function () { /* the code block remains a readable fallback */ });
  }
  function refreshMermaidTheme(container) {
    if (!container || !container.querySelectorAll) { return; }
    var diagrams = Array.prototype.slice.call(container.querySelectorAll(".mermaid-diagram"));
    if (!diagrams.length) { return; }
    loadMermaid().then(function () {
      window.mermaid.initialize(mermaidConfig());
      return Promise.all(diagrams.map(function (host) {
        var rendering = renderMermaidHost(host), generation = host._mermaidRenderGeneration;
        return rendering.catch(function () { restoreMermaidSource(host, generation); });
      }));
    }).catch(function () { /* keep the current diagrams */ });
  }

  // width is the number of terminal columns of a line, about as a terminal
  // counts them: wide characters (CJK, most emoji) take two.
  function width(line) {
    var w = 0;
    for (var ch of line) {
      var c = ch.codePointAt(0);
      if (c === 0x200d || (c >= 0xfe00 && c <= 0xfe0f) || (c >= 0x300 && c <= 0x36f)) { continue; }
      w += (c >= 0x1100 && (c <= 0x115f || (c >= 0x2e80 && c <= 0xa4cf) || (c >= 0xac00 && c <= 0xd7a3) ||
        (c >= 0xf900 && c <= 0xfaff) || (c >= 0xfe30 && c <= 0xfe4f) || (c >= 0xff00 && c <= 0xff60) ||
        (c >= 0xffe0 && c <= 0xffe6) || (c >= 0x1f300 && c <= 0x1faff) || (c >= 0x20000 && c <= 0x3fffd))) ? 2 : 1;
    }
    return w;
  }

  // liveScreen opens the Terminal: the agent's real pane, with typing. When
  // rex-tg does not allow it here, the redacted preview stays.
  // The first answer of the Mac can have the ticket and the screen already (first).
  // Then the connection starts at once, while the library may still load.
  function liveScreen() {
    var path = "api/terminal?id=" + encodeURIComponent(id), first = ready[path];
    delete ready[path];
    if (first && first.cols) { first.socket = terminalSocket(first.ticket, first, !!first.screen); }
    (first ? Promise.resolve(first) : api(path, {}))
      .then(function (first) { return loadTerminal().then(function () { terminalPage(first); }); })
      .catch(function (e) {
        if (first && first.socket) { first.socket.close(); } // the Mac gets its size back
        takeWarm();
        loadUI();
        previewScreen(e.status === 403 && e.message ? e.message : ""); });
  }

  // terminalSocket connects with a ticket, at the size z. Messages wait in early
  // until the Terminal takes them. painted: the page shows the first screen.
  function terminalSocket(ticket, z, painted) {
    var s = new WebSocket((location.protocol === "https:" ? "wss://" : "ws://") + location.host + location.pathname.replace(/[^/]*$/, "") + "api/terminal/ws");
    s.binaryType = "arraybuffer";
    s.early = [];
    s.size = z.cols + "x" + z.rows;
    s.onopen = function () {
      s.send(JSON.stringify({ ticket: ticket, cols: z.cols, rows: z.rows, shown: painted }));
      s.said = true;
      if (s.whenOpen) { s.whenOpen(); }
    };
    s.onmessage = function (e) { s.early.push(e.data); };
    return s;
  }

  var terminalColors = {
    dark: {
      black: "#3b4654", red: "#ff7b72", green: "#56d364", yellow: "#e3b341", blue: "#79c0ff", magenta: "#d2a8ff", cyan: "#56d4dd", white: "#c9d1d9",
      brightBlack: "#8b98a5", brightRed: "#ffa198", brightGreen: "#7ee787", brightYellow: "#f2cc60", brightBlue: "#a5d6ff", brightMagenta: "#e2c5ff", brightCyan: "#b3f0ff", brightWhite: "#ffffff"
    },
    light: {
      black: "#1b1b1f", red: "#cf222e", green: "#1a7f37", yellow: "#875f00", blue: "#0969da", magenta: "#8250df", cyan: "#1b7c83", white: "#6e7781",
      brightBlack: "#57606a", brightRed: "#a40e26", brightGreen: "#116329", brightYellow: "#633c01", brightBlue: "#0550ae", brightMagenta: "#6639ba", brightCyan: "#0a5c63", brightWhite: "#424a53"
    }
  };

  // newTerminal makes xterm.js in its box. A Terminal that a button opens has it
  // ready before the Mac answers (warmTerminal), out of sight but in the page, so
  // that it can measure its font.
  function newTerminal(box) {
    var term = new window.Terminal({
      fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", fontSize: Math.round(13 * scale), lineHeight: 1.15,
      scrollback: 5000, cols: 80, rows: 24, cursorBlink: false, minimumContrastRatio: 4.5, theme: terminalTheme()
    });
    term.open(box);
    return term;
  }
  function terminalTheme() {
    var css = getComputedStyle(root), dark = backgroundIsDark(), t = { background: css.getPropertyValue("--bg").trim(), foreground: css.getPropertyValue("--fg").trim() };
    var colors = terminalColors[dark ? "dark" : "light"];
    Object.keys(colors).forEach(function (k) { t[k] = colors[k]; });
    t.cursor = css.getPropertyValue("--link").trim();
    t.cursorAccent = t.background;
    t.selectionBackground = dark ? "#33588a" : "#b6d7ff";
    return t;
  }
  var warm = null; // { box, term }
  function warmTerminal() {
    loadTerminal().then(function () {
      if (warm || window.rexTerminal || !document.body.classList.contains("terminal-soon")) { return; }
      var box = el("div", "terminal-box warm");
      document.body.appendChild(box);
      warm = { box: box, term: newTerminal(box) };
    }).catch(function () { /* the page tells it */ });
  }
  function takeWarm() {
    var w = warm;
    warm = null;
    document.body.classList.remove("terminal-soon");
    if (w) { w.box.remove(); }
    return w;
  }

  function terminalPage(first) {
    document.body.classList.add("fill", "terminal");
    page.className = "";
    page.textContent = "";
    if (tg) {
      try { tg.expand(); } catch (e) { /* it keeps its height */ }
    }
    var topic = pageAbout, enc = new TextEncoder();
    function setStatus(text) { setSubtitle(topic ? text + " · " + topic : text); }
    var made = takeWarm(), box = made ? made.box : el("div", "terminal-box"), notice = el("div", "terminal-note"), keys = el("div", "terminal-keys"), bar = el("div", "terminal-bar");
    box.className = "terminal-box" + (touchOnly ? " phone" : "");
    notice.hidden = true;
    notice.setAttribute("role", "status");
    keys.setAttribute("role", "group");
    keys.setAttribute("aria-label", "Terminal keys");
    // Outside the keys: it does not scroll away, and a lock does not turn it off.
    var close = optionButton("", "Close the Terminal");
    close.className = "terminal-close";
    close.innerHTML = iconStart + '<path d="M6 6l12 12M18 6L6 18"/></svg>';
    close.addEventListener("click", function () {
      if (inTelegram) { closeMiniApp(); } else if (rootBack) { rootBack(); } else { history.back(); }
    });
    close.hidden = !inTelegram && history.length < 2; // a browser does not let a page close its own tab
    bar.classList.toggle("phone", touchOnly);
    var arranging = false, arrange = optionButton("", "Arrange the keys");
    arrange.className = "terminal-close";
    arrange.innerHTML = iconStart + '<circle cx="12" cy="12" r="3"/><path d="M12 3v3M12 18v3M3 12h3M18 12h3M5.6 5.6l2.1 2.1M16.3 16.3l2.1 2.1M5.6 18.4l2.1-2.1M16.3 7.7l2.1-2.1"/><circle cx="12" cy="12" r="6.5"/></svg>';
    arrange.addEventListener("click", function () { if (!arranging) { arranging = true; whenUI(arrangeKeys); } });
    bar.appendChild(keys);
    bar.appendChild(arrange);
    bar.appendChild(close);
    var choices = el("div", "terminal-choices");
    choices.hidden = true;
    choices.setAttribute("role", "group");
    choices.setAttribute("aria-label", "Answers to the note");
    [box, notice, choices, bar].forEach(function (n) { page.appendChild(n); });

    var ws = null, open = false, paused = false, ctrl = false, lock = "", pending = 0, wait = 700, timer = null, sent = "", shown = "";
    var seeded = false, failed = 0, dead = false, painted = false, newSeed = false;
    var term = made ? made.term : newTerminal(box);
    var input = box.querySelector("textarea");
    var themes = new MutationObserver(function () { term.options.theme = terminalTheme(); });
    themes.observe(root, { attributes: true, attributeFilter: ["data-theme", "data-effective-theme"] });

    // Rex answers the questions that programs ask a terminal. This page must
    // not answer them too: its answers would be typed to the agent.
    var eat = function () { return true; }, P = term.parser;
    [{ final: "c" }, { final: "n" }, { final: "t" }, { prefix: ">", final: "c" }, { prefix: "=", final: "c" }, { prefix: "?", final: "n" }, { prefix: ">", final: "q" },
      { prefix: "?", final: "u" }, { intermediates: "$", final: "p" }, { prefix: "?", intermediates: "$", final: "p" }].forEach(function (f) { P.registerCsiHandler(f, eat); });
    ["$", "+"].forEach(function (i) { P.registerDcsHandler({ intermediates: i, final: "q" }, eat); });
    [4, 10, 11, 12].forEach(function (n) { P.registerOscHandler(n, function (d) { return d.indexOf("?") >= 0; }); });
    P.registerOscHandler(52, eat); // a program must not write to the clipboard here

    function say(text) {
      notice.textContent = lock || text || "";
      notice.hidden = !notice.textContent;
    }
    function setLock(reason) {
      if (lock === (reason || "")) { return; }
      lock = reason || "";
      keys.querySelectorAll("button").forEach(function (b) { b.disabled = !!lock; });
      say("");
    }

    // The pane takes the size of this page. It can be higher than what the page
    // shows: the phone's keyboard does not make it lower, because a program then
    // hides lines, and a cut note gets the rows that it needs (watchNote). The
    // finger moves the page over the rest.
    var fullHeight = 0, tall = 0, follow = true;
    function cellHeight() { return term._core._renderService.dimensions.css.cell.height; }
    function inside() {
      var style = getComputedStyle(box);
      return box.clientHeight - parseFloat(style.paddingTop) - parseFloat(style.paddingBottom);
    }
    function size() {
      var cell = term._core._renderService.dimensions.css.cell, style = getComputedStyle(box);
      var w = box.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight), h = inside();
      if (touchOnly) {
        if (!lowered()) { fullHeight = Math.max(fullHeight, h + choices.offsetHeight); }
        h = Math.max(h, fullHeight);
      }
      return { cols: Math.min(400, Math.max(20, Math.floor(w / cell.width))), rows: Math.min(200, Math.max(4, Math.floor(h / cell.height), tall)) };
    }
    // fit gives the terminal all of its rows, and shows its end. When the cursor
    // is above that, it shows the cursor. A place that the finger chose stays.
    function fit() {
      var need = Math.ceil(term.rows * cellHeight()), over = need > inside(), height = over ? need + "px" : "";
      if (term.element.style.height !== height) {
        var below = box.scrollHeight - box.scrollTop; // new rows come at the top: the text stands at the end
        term.element.style.height = height;
        box.scrollTop = box.scrollHeight - below;
      }
      if (!over) { follow = true; }
      clearTimeout(away);
      away = null;
      if (follow) { box.scrollTop = place(); }
      fieldSoon();
    }
    // The text field goes along in its row at once, as the user types, and to
    // another row when the cursor stays there.
    function fieldSoon() {
      if (term.buffer.active.cursorY !== fieldRow) { fieldTimer = fieldTimer || setTimeout(placeField, 150); return; }
      placeField();
    }
    function placeField() {
      clearTimeout(fieldTimer);
      fieldTimer = null;
      var at = term.buffer.active, cell = term._core._renderService.dimensions.css.cell;
      fieldRow = at.cursorY;
      input.style.setProperty("--field-x", Math.min(at.cursorX, term.cols - 1) * cell.width + "px");
      input.style.setProperty("--field-y", fieldRow * cell.height + "px");
    }
    function place() {
      var end = box.scrollHeight - box.clientHeight, cursor = (term.buffer.active.cursorY - 1) * cellHeight();
      return Math.round(Math.max(0, Math.min(end, cursor)));
    }
    // A program that draws moves the cursor up and back, many times in a second.
    // The page goes down to the cursor at once, where the input is. It goes up only
    // when the cursor stays there.
    var away = null, fieldRow = -1, fieldTimer = null;
    function fitDrawn() {
      fieldSoon();
      if (!follow) { return; }
      var to = place() - box.scrollTop;
      if (to > 1) { fit(); }
      else if (to < -1) { away = away || setTimeout(fit, 150); }
      else { clearTimeout(away); away = null; }
    }
    function sendSize(force) {
      if (!open || document.hidden) { return; }
      var s = size(), k = s.cols + "x" + s.rows;
      if (k === sent && !force) { return; }
      sent = k;
      keepSize(s);
      ws.send(JSON.stringify({ type: "size", cols: s.cols, rows: s.rows }));
    }
    // early.js tells it to the Mac next time.
    function keepSize(s) {
      if (!tall) { save("rex-tg.term", JSON.stringify({ w: window.innerWidth, z: load("rex-tg.scale") || "", c: s.cols, r: s.rows })); }
    }
    function retake() { if (open && shown && shown !== sent) { sendSize(true); } } // the Mac took the pane back

    function type(d) {
      if (!d) { return; }
      var report = /^\x1b\[(?:[IO]|<[\d;]+[Mm])$/.test(d); // focus and mouse, not keys
      if (ctrl && d.length === 1) {
        d = String.fromCharCode(d.toUpperCase().charCodeAt(0) & 31);
        setCtrl(false);
      }
      if (!report) {
        stopCoast();
        if (!follow) { follow = true; fit(); }
        var at = term.buffer.active;
        if (at.viewportY < at.baseY) { term.scrollToBottom(); } // also for the keys of the row
      }
      if (lock) { return; }
      if (d === "\x1a") { say("Ctrl+Z is off here: it would stop the agent."); return; }
      if (!open || ws.readyState !== 1) {
        if (!report) { say("Not sent: there is no connection."); }
        return;
      }
      if (!report) { retake(); }
      pending++;
      ws.send(enc.encode(d));
    }
    term.onData(type);

    function connect(first) {
      clearTimeout(timer);
      if (paused || dead || ws) { return; }
      setStatus("Connecting…");
      var asked = first && first.ticket ? Promise.resolve(first) : api("api/terminal?id=" + encodeURIComponent(id), {});
      ws = {}; // one attempt at a time
      asked.then(function (r) {
        if (paused || dead) { ws = null; return; }
        var s = r.socket || terminalSocket(r.ticket, size(), false);
        r.socket = null;
        ws = s;
        s.whenOpen = function () {
          if (paused) { s.close(); return; }
          open = true;
          sent = s.size;
          pending = 0;
          if (document.hidden) { s.send('{"type":"release"}'); return; }
          keepSize(size());
          sendSize(false); // the size of last time can be another one
        };
        s.onmessage = function (e) { if (ws === s) { message(e.data); } };
        s.onclose = function () { if (ws === s) { closed(); } };
        if (s.readyState > 1) { closed(); return; }
        if (s.said) { s.whenOpen(); }
        s.early.splice(0).forEach(message);
      }).catch(function (e) {
        ws = null;
        if (e.status === 403 || e.status === 404) { setStatus(e.message); return; }
        retry("Reconnecting…");
      });
    }
    function closed() {
      ws = null;
      open = false;
      if (pending > 0) { say("Check the screen: your last keys may not have arrived."); }
      pending = 0;
      if (paused) { setStatus("⏸ Paused"); return; }
      if (!seeded && ++failed >= 2) { giveUp(); return; }
      retry("Reconnecting…");
    }
    // The live pane never came: show the read-only preview.
    function giveUp() {
      dead = true;
      clearTimeout(timer);
      clearTimeout(settle);
      clearTimeout(away);
      clearTimeout(fieldTimer);
      clearTimeout(noteTimer);
      stopScroll();
      window.removeEventListener("resize", layout);
      if (window.visualViewport) {
        window.visualViewport.removeEventListener("resize", layout);
        window.visualViewport.removeEventListener("scroll", layout);
      }
      if (tg && tg.offEvent) { layoutEvents.forEach(function (ev) { tg.offEvent(ev, layout); }); }
      scaleHooks.splice(scaleHooks.indexOf(rescale), 1);
      themes.disconnect();
      pause.remove();
      term.dispose();
      document.body.classList.remove("terminal");
      document.body.style.height = document.body.style.top = "";
      setSubtitle(topic);
      previewScreen(lock || "The live Terminal could not connect.");
    }
    function retry(text) {
      if (dead) { return; }
      setStatus(text);
      if (document.hidden) { return; } // again when the page shows
      timer = setTimeout(connect, wait);
      wait = Math.min(5000, wait * 1.6);
    }
    function message(data) {
      if (typeof data !== "string") {
        if (newSeed) { // with its data, so that the screen is never empty in between
          newSeed = false;
          symbolRest = null;
          term.reset();
        }
        term.write(plainSymbols(new Uint8Array(data)));
        return;
      }
      var m = JSON.parse(data);
      if (m.type === "size") {
        shown = m.cols + "x" + m.rows;
        term.resize(m.cols, m.rows);
        fit();
      } else if (m.type === "note") {
        noteBusy = false;
        if (m.reason) { say(m.reason); }
        watchNote();
      } else if (m.type === "seed") {
        if (viewKind) { shownSoon(); }
        wait = 700;
        seeded = true;
        stopCoast();
        newSeed = true;
        setStatus("● Live");
        loadUISoon(300);
      } else if (m.type === "lock") {
        if (painted && !seeded) { // the screen that came first is still right
          wait = 700;
          seeded = true;
          setStatus("● Live");
        }
        setLock(m.reason);
      } else if (m.type === "input") {
        pending = Math.max(0, pending - 1);
        if (m.result === "unknown") { say("Check the screen: your last keys may not have arrived."); }
        else if (m.result === "refused") { say("Not typed."); }
        else { say(""); }
      } else if (m.type === "error") {
        wait = 5000;
        setLock(m.reason);
      }
    }

    // The keys that a phone has not.
    var ctrlKey = null;
    function setCtrl(on) {
      ctrl = on;
      ctrlKey.setAttribute("aria-pressed", String(on));
    }
    function onTap(b, run) { tapKeepsKeyboard(b, function () { return input; }, run); }
    function key(text, label, run) {
      var b = optionButton(text, label);
      onTap(b, run);
      keys.appendChild(b);
      return b;
    }
    function arrow(c) { return function () { type((term.modes.applicationCursorKeysMode ? "\x1bO" : "\x1b[") + c); }; }
    function press(d) { return function () { type(d); }; }
    // On a phone, the text field can keep the focus while its keyboard is
    // hidden. So the height of the page tells whether the keyboard is there.
    // Until the page once got lower for the keyboard, only the focus tells.
    var tallest = 0, wide = 0, asked = 0, lowers = false, wasUp = null;
    function room() {
      var v = window.visualViewport, h = v ? v.height : window.innerHeight;
      return tg && tg.viewportHeight > 0 ? Math.min(h, tg.viewportHeight) : h;
    }
    function lowered() { return room() < tallest - 100; }
    function keyboardUp() {
      if (document.activeElement !== input) { return false; }
      var low = lowered();
      if (low) { lowers = true; }
      return low || !touchOnly || !lowers || Date.now() - asked < 700;
    }
    function showKeyboardState() {
      var up = keyboardUp();
      keyboardKey.setAttribute("aria-pressed", String(up));
      keyboardKey.classList.toggle("up", up);
    }
    // Only this key shows and hides the keyboard. It needs the click, not onTap.
    var keyboardKey = optionButton("", "Keyboard");
    keyboardKey.addEventListener("pointerdown", function (e) { e.preventDefault(); });
    keyboardKey.addEventListener("click", function () {
      var up = wasUp === null ? keyboardUp() : wasUp; // a screen reader sends no pointerdown
      wasUp = null;
      if (up) {
        asked = 0;
        input.blur();
      } else {
        asked = Date.now();
        if (document.activeElement === input) { input.blur(); } // iOS shows the keyboard for a new focus only
        term.focus();
      }
      showKeyboardState();
      setTimeout(showKeyboardState, 750);
    });
    keys.appendChild(keyboardKey);
    // The state when the finger lands: later, the tap itself can have changed it.
    keyboardKey.addEventListener("pointerdown", function () { wasUp = keyboardUp(); });
    keyboardKey.addEventListener("pointercancel", function () { wasUp = null; }); // the finger scrolls the keys
    keyboardKey.innerHTML = iconStart + '<g class="keys"><rect x="2" y="5" width="20" height="14" rx="3"/><path d="M6 9h.01M10 9h.01M14 9h.01M18 9h.01M6 12.5h.01M18 12.5h.01M9 15.5h6"/></g>' +
      '<g class="hide"><rect x="2" y="2.5" width="20" height="12.5" rx="3"/><path d="M6 6.5h.01M10 6.5h.01M14 6.5h.01M18 6.5h.01M8.5 11h7M9 18.5l3 3 3-3"/></g></svg>';
    keyboardKey.setAttribute("aria-pressed", "false");
    input.addEventListener("focus", function () { asked = Date.now(); showKeyboardState(); setTimeout(showKeyboardState, 750); });
    input.addEventListener("blur", showKeyboardState);
    key("Esc", "Escape", press("\x1b"));
    key("", "Enter", press("\r")).innerHTML = iconStart + '<path d="M19 6v6a3 3 0 0 1-3 3H5M9 11l-4 4 4 4"/></svg>'; // not each phone has the sign
    key("↑", "Up", arrow("A"));
    key("↓", "Down", arrow("B"));
    key("←", "Left", arrow("D"));
    key("→", "Right", arrow("C"));
    key("Tab", "Tab", press("\t"));
    key("⇧Tab", "Shift Tab", press("\x1b[Z"));
    ctrlKey = key("Ctrl", "Control, for the next key", function () { setCtrl(!ctrl); });
    ctrlKey.setAttribute("aria-pressed", "false");
    key("^C", "Control C", press("\x03"));

    // --- the order of the keys, kept on this phone ---
    var usualKeys = Array.prototype.slice.call(keys.children);
    function keyName(b) { return b.getAttribute("aria-label"); }
    // orderKeys puts the named keys first. A key without a place comes after them.
    function orderKeys(names) {
      usualKeys.map(function (b, i) {
        var at = names.indexOf(keyName(b));
        return { key: b, at: at < 0 ? names.length + i : at };
      }).sort(function (a, b) { return a.at - b.at; }).forEach(function (k) { keys.appendChild(k.key); });
    }
    try {
      var keptOrder = JSON.parse(load("rex-tg.terminal-keys") || "null");
      if (Array.isArray(keptOrder)) { orderKeys(keptOrder); }
    } catch (e) { /* no usable order */ }
    function arrangeKeys() {
      input.blur();
      sheetUI("Arrange the keys", function (sheet, closeSheet) {
        sheet.appendChild(el("p", "shint", "Drag a key to its place. The top one is the first on the left."));
        var list = el("div", "key-list");
        list.setAttribute("role", "list");
        function rows() { return Array.prototype.slice.call(list.children); }
        function label() {
          rows().forEach(function (row, i, all) {
            row.lastChild.setAttribute("aria-label", "Move " + row.keyName + ", " + (i + 1) + " of " + all.length + ". Use the up and down arrow keys.");
          });
        }
        function keep() {
          var names = rows().map(function (row) { return row.keyName; });
          save("rex-tg.terminal-keys", JSON.stringify(names));
          orderKeys(names);
          label();
        }
        // The neighbor moves, not the row: a row that leaves the page loses the finger.
        function swap(row, down) {
          var next = down ? row.nextElementSibling : row.previousElementSibling;
          if (next) { list.insertBefore(next, down ? row : row.nextSibling); }
          return !!next;
        }
        function draw() {
          list.textContent = "";
          Array.prototype.forEach.call(keys.children, function (b) {
            var row = el("div", "key-row"), face = el("span", "key-face"), grip = optionButton("", "");
            row.setAttribute("role", "listitem");
            row.keyName = keyName(b);
            face.innerHTML = b.innerHTML;
            face.setAttribute("aria-hidden", "true");
            grip.className = "key-grip";
            grip.innerHTML = iconStart + '<path d="M5 9h14M5 15h14"/></svg>';
            row.appendChild(face);
            row.appendChild(el("span", "key-name", row.keyName));
            row.appendChild(grip);
            list.appendChild(row);
            dragRow(row, grip);
          });
          label();
        }
        function dragRow(row, grip) {
          var held = null;
          function place() {
            if (!held) { return; }
            var view = sheet.getBoundingClientRect();
            if (held.y > view.bottom - 40) { sheet.scrollTop += 6; } else if (held.y < view.top + 40) { sheet.scrollTop -= 6; }
            var h = row.offsetHeight, top = held.y - held.grab - list.getBoundingClientRect().top;
            while (top > row.offsetTop - list.offsetTop + h / 2 && swap(row, true)) { /* down */ }
            while (top < row.offsetTop - list.offsetTop - h / 2 && swap(row, false)) { /* up */ }
            row.style.transform = "translateY(" + (top - (row.offsetTop - list.offsetTop)) + "px)";
            held.frame = window.requestAnimationFrame(place);
          }
          function drop() {
            if (!held) { return; }
            window.cancelAnimationFrame(held.frame);
            held = null;
            row.classList.remove("held");
            row.style.transform = "";
            keep();
          }
          // The sheet must not move with the finger.
          grip.addEventListener("touchstart", function (e) { e.stopPropagation(); }, { passive: true });
          grip.addEventListener("pointerdown", function (e) {
            e.stopPropagation();
            if (held || e.button) { return; }
            grip.setPointerCapture(e.pointerId);
            held = { id: e.pointerId, y: e.clientY, grab: e.clientY - row.getBoundingClientRect().top };
            row.classList.add("held");
            place();
          });
          grip.addEventListener("pointermove", function (e) { if (held && e.pointerId === held.id) { held.y = e.clientY; } });
          ["pointerup", "pointercancel", "lostpointercapture"].forEach(function (ev) { grip.addEventListener(ev, function (e) { if (held && e.pointerId === held.id) { drop(); } }); });
          grip.addEventListener("keydown", function (e) {
            if (e.key !== "ArrowUp" && e.key !== "ArrowDown") { return; }
            e.preventDefault();
            if (swap(row, e.key === "ArrowDown")) { keep(); row.scrollIntoView({ block: "nearest" }); }
          });
        }
        draw();
        sheet.appendChild(list);
        var reset = button("Use the usual order", "btn");
        reset.addEventListener("click", function () { save("rex-tg.terminal-keys", null); orderKeys([]); draw(); });
        var done = button("Done", "btn primary"), foot = el("div", "key-foot");
        done.addEventListener("click", function () { closeSheet(); });
        foot.appendChild(reset);
        foot.appendChild(done);
        sheet.parentNode.appendChild(foot); // below the list, always in view
      }, function () { arranging = false; });
    }

    // iOS draws some symbols of Claude Code as wide color pictures, over the text
    // next to them. The page shows plain ones. Each has as many bytes as the
    // plain one, and a symbol can be cut between two messages.
    var symbolRest = null, symbols = { 0xb8: [0x80, 0x96], 0xb9: [0x96, 0xa0], 0xba: [0x97, 0x8f] }; // ⏸ ‖, ⏹ ■, ⏺ ●
    function plainSymbols(b) {
      if (symbolRest) {
        var whole = new Uint8Array(symbolRest.length + b.length);
        whole.set(symbolRest);
        whole.set(b, symbolRest.length);
        b = whole;
        symbolRest = null;
      }
      for (var i = b.indexOf(0xe2); i >= 0; i = b.indexOf(0xe2, i + 1)) {
        if (i + 1 >= b.length || (b[i + 1] === 0x8f && i + 2 >= b.length)) {
          symbolRest = b.slice(i);
          return b.subarray(0, i);
        }
        if (b[i + 1] === 0x8f && symbols[b[i + 2]]) { b.set(symbols[b[i + 2]], i + 1); }
      }
      return b;
    }

    // Claude Code can show a note above its input ("Heads up", "You should
    // know"). A digit answers it. On a phone its choices are buttons here. When
    // the note does not fit, "↓ 13 more" stands in their place; then the pane
    // gets more rows until the note is gone.
    var noteBusy = false, noteTimer = null, noteShown = "", noteGone = 0;
    function readNote() {
      var at = term.buffer.active, lines = [], i;
      for (i = 0; i < term.rows; i++) {
        var row = at.getLine(at.baseY + i);
        lines.push(row ? row.translateToString(true) : "");
      }
      while (lines.length && !lines[lines.length - 1].trim()) { lines.pop(); }
      var end = -1;
      for (i = lines.length - 1; i > 0 && lines.length - i <= 14; i--) {
        if (lines[i].charAt(0) === "❯" && /─{20}/.test(lines[i - 1])) { end = i - 1; break; }
      }
      if (end < 0) { return null; }
      function blanks() { while (end > 0 && !lines[end - 1].trim()) { end--; } }
      blanks();
      if (end > 0 && /^ {20}/.test(lines[end - 1])) { end--; blanks(); } // a hint at the right
      var note = { cut: 0, choices: [] }, last = lines[end - 1] || "", cut = /^\s*↓ (\d+) more\s*$/.exec(last), counting = !cut;
      if (cut) { note.cut = Number(cut[1]); }
      function withChoices(text) {
        return text.trim().split(/\s{2,}/).map(function (c) { return /^(\d): (\S.*)$/.exec(c); }).filter(Boolean)
          .map(function (c) { return { key: c[1], label: c[2] }; }).concat(note.choices);
      }
      for (i = end - 1; i >= 0; i--) {
        // The question after an answer: "Dismissed.   1: That was helpful   …   0: Dismiss".
        var rating = counting && /^ {2}[A-Z][^:]{0,40}\.\s{2,}(\d: \S.*)$/.exec(lines[i]);
        if (rating) {
          note.choices = withChoices(rating[1]);
          return note.choices.some(function (c) { return c.key === "0" && c.label === "Dismiss"; }) ? note : null;
        }
        if (/^ {2}(?:Heads up|You should know) · \S/.test(lines[i])) { return note; }
        if (lines[i].trim() && !/^ {2}/.test(lines[i]) && !(cut && i === end - 1)) { return null; }
        counting = counting && /^ {2}\d: \S/.test(lines[i]);
        if (counting) {
          note.choices = withChoices(lines[i]);
        }
      }
      return null;
    }
    function watchNote() {
      if (noteTimer) { return; } // an agent that works draws all the time
      noteTimer = setTimeout(function () {
        noteTimer = null;
        if (dead) { return; }
        var note = touchOnly && open && seeded ? readNote() : null;
        if (note) { noteGone = 0; } else if (tall && !noteGone) { noteGone = Date.now(); }
        if (note && note.cut && shown === sent && tall < 130) {
          tall = Math.min(130, term.rows + note.cut + 3);
          sendSize(false);
        } else if (tall && noteGone) {
          // The note leaves the screen for a moment when it is drawn again.
          if (Date.now() - noteGone < 1500) { watchNote(); } else { tall = noteGone = 0; sendSize(false); }
        }
        drawChoices(note ? note.choices : []);
      }, 200);
    }
    function drawChoices(list) {
      var now = JSON.stringify([list, noteBusy, lock]);
      if (now === noteShown) { return; }
      noteShown = now;
      choices.textContent = "";
      list.forEach(function (c) {
        var b = optionButton(c.label, c.label);
        b.disabled = noteBusy || !!lock;
        onTap(b, function () {
          if (c.label === "Chat in main session") { type(c.key); return; } // it fills the input, which is in sight
          if (noteBusy || !open) { return; }
          noteBusy = true;
          ws.send(JSON.stringify({ type: "note", key: c.key, label: c.label }));
          drawChoices(list);
        });
        choices.appendChild(b);
      });
      choices.hidden = !list.length;
      fit();
    }
    term.onWriteParsed(function () { fitDrawn(); watchNote(); });

    // A finger scrolls the history, and a flick goes on for a while. In a program
    // that takes the mouse it turns the wheel instead: such a program scrolls by
    // itself. In another full-screen program it does nothing, because the
    // terminal would make Up and Down keys of the wheel, and they can change an
    // answer. The page owns the gesture, so xterm's touch scrolling stays off.
    var drag = null, coast = 0;
    function scrollMode() {
      var mouse = term.modes.mouseTrackingMode; // x10 reports no wheel: xterm would send Up and Down
      if (mouse !== "none" && mouse !== "x10") { return "wheel"; }
      return term.buffer.active.type === "alternate" ? "none" : "history";
    }
    // scroll moves by the whole lines in px and returns the rest.
    function scroll(mode, px, touch) {
      var step = term._core._renderService.dimensions.css.cell.height, lines = Math.trunc(px / step);
      if (!lines) { return px; }
      if (mode === "history") { term.scrollLines(lines); }
      if (mode === "wheel") {
        var target = box.querySelector(".xterm-screen");
        for (var i = 0; i < Math.abs(lines); i++) {
          target.dispatchEvent(new WheelEvent("wheel", { deltaY: lines > 0 ? step : -step, clientX: touch.clientX, clientY: touch.clientY, bubbles: true, cancelable: true }));
        }
      }
      return px - lines * step;
    }
    // move goes over the rows that the page does not show, and then scrolls.
    function move(mode, px, touch) {
      var at = term.buffer.active, was = box.scrollTop;
      if (px < 0 ? was > 0 : mode !== "history" || at.viewportY >= at.baseY) {
        box.scrollTop = was + px;
        px -= box.scrollTop - was;
        if (box.scrollTop !== was) { follow = box.scrollTop >= box.scrollHeight - box.clientHeight - 1; }
      }
      return scroll(mode, px, touch);
    }
    function atEnd(speed) {
      var at = term.buffer.active;
      return speed < 0 ? at.viewportY <= 0 && box.scrollTop <= 0
        : at.viewportY >= at.baseY && box.scrollTop >= box.scrollHeight - box.clientHeight - 1;
    }
    function stopCoast() {
      cancelAnimationFrame(coast);
      coast = 0;
    }
    // speed is in pixels per millisecond; positive goes to newer lines.
    function startCoast(speed, rest) {
      var last = performance.now();
      coast = requestAnimationFrame(function frame(now) {
        var dt = Math.min(50, Math.max(0, now - last));
        coast = 0;
        if (scrollMode() !== "history" || atEnd(speed)) { return; }
        last = now;
        rest = move("history", rest + speed * dt);
        speed *= Math.pow(0.998, dt); // the slowing of an iOS list
        if (Math.abs(speed) >= 0.02) { coast = requestAnimationFrame(frame); }
      });
    }
    // iOS sends the rest of a touch to the element where it began, also after
    // xterm removed that element from the page. So the listeners go on it.
    function endDrag() {
      if (!drag) { return; }
      drag.target.removeEventListener("touchmove", dragMove);
      drag.target.removeEventListener("touchend", dragEnd);
      drag.target.removeEventListener("touchcancel", endDrag);
      drag = null;
    }
    function stopScroll() {
      endDrag();
      stopCoast();
    }
    function dragMove(e) {
      e.stopPropagation();
      var t = e.touches[0], y = t.clientY;
      if (!drag.moved && Math.abs(y - drag.start) < 8) { return; } // still a tap
      drag.moved = true;
      e.preventDefault();
      if (e.touches.length !== 1 || scrollMode() !== drag.mode) { drag.mode = ""; }
      if (!drag.mode) { return; }
      drag.rest = move(drag.mode, drag.rest + drag.last - y, t);
      drag.last = y;
      drag.trail.push({ time: e.timeStamp, y: y });
      while (drag.trail.length > 2 && e.timeStamp - drag.trail[0].time > 100) { drag.trail.shift(); }
    }
    function dragEnd(e) {
      var d = drag;
      endDrag();
      // No click after a drag, or after the touch that stopped a flick: it would open the keyboard.
      if ((d.moved || d.held) && e.cancelable) { e.preventDefault(); }
      if (!d.moved || d.mode !== "history" || scrollMode() !== "history" || e.touches.length) { return; }
      if (window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches) { return; }
      var from = d.trail[0], to = d.trail[d.trail.length - 1];
      if (e.timeStamp - to.time > 100 || to.time <= from.time) { return; } // the finger rested
      var speed = Math.max(-5, Math.min(5, (from.y - to.y) / (to.time - from.time)));
      if (Math.abs(speed) >= 0.2) { startCoast(speed, d.rest); }
    }
    box.addEventListener("touchstart", function (e) {
      var held = coast !== 0;
      stopCoast();
      e.stopPropagation();
      if (e.touches.length !== 1) {
        if (drag) { drag.mode = ""; }
        return;
      }
      endDrag();
      var y = e.touches[0].clientY;
      drag = { target: e.target, mode: scrollMode(), start: y, last: y, rest: 0, moved: false, held: held, trail: [{ time: e.timeStamp, y: y }] };
      drag.target.addEventListener("touchmove", dragMove, { passive: false });
      drag.target.addEventListener("touchend", dragEnd, { passive: false });
      drag.target.addEventListener("touchcancel", endDrag);
    }, { capture: true, passive: true });
    box.addEventListener("touchmove", function (e) { // a finger without a drag must not reach xterm
      if (!drag || e.target !== drag.target) { e.stopPropagation(); }
    }, { capture: true, passive: true });
    box.addEventListener("click", retake);

    // The page is as high as the space above the phone's keyboard.
    var laidOut = 0, settle = null, layoutEvents = ["viewportChanged", "safeAreaChanged", "contentSafeAreaChanged"];
    function layout() {
      var v = window.visualViewport, h = room();
      if (window.innerWidth !== wide) { wide = window.innerWidth; tallest = 0; lowers = false; fullHeight = 0; } // the phone was turned: learn both again
      tallest = Math.max(tallest, h);
      showKeyboardState();
      // Only the height counts here, not the focus: the keys must not move under a finger.
      bar.classList.toggle("above-keyboard", touchOnly && lowered());
      document.body.style.height = h + "px";
      document.body.style.top = (v ? v.offsetTop : 0) + "px";
      if (h !== laidOut) { follow = true; laidOut = h; } // iOS also tells of changes that are none
      fit();
      clearTimeout(settle);
      settle = setTimeout(function () { sendSize(false); }, 120);
    }
    window.addEventListener("resize", layout);
    if (window.visualViewport) {
      window.visualViewport.addEventListener("resize", layout);
      window.visualViewport.addEventListener("scroll", layout);
    }
    if (tg && tg.onEvent) { layoutEvents.forEach(function (ev) { tg.onEvent(ev, layout); }); }
    function rescale() { fullHeight = laidOut = 0; term.options.fontSize = Math.round(13 * scale); layout(); }
    scaleHooks.push(rescale);

    // The Mac gets its own size back while nobody looks at this page.
    document.addEventListener("visibilitychange", function () {
      if (dead) { return; }
      if (document.hidden) {
        stopScroll();
        if (open) { ws.send('{"type":"release"}'); }
      } else if (open) { sendSize(true); }
      else { connect(); }
    });
    var pause = menuItem(iconStart + '<path d="M8 5v14M16 5v14"/></svg>', "Pause", function () {
      paused = !paused;
      pause.setText(paused ? "Resume" : "Pause");
      if (!paused) { connect(); return; }
      clearTimeout(timer);
      if (open) { ws.close(); } else { setStatus("⏸ Paused"); }
    });

    window.rexTerminal = term;
    layout();
    if (first.screen) {
      painted = true;
      shown = first.cols + "x" + first.rows;
      term.resize(first.cols, first.rows);
      term.write(plainSymbols(enc.encode(first.screen)), function () { fit(); loadUISoon(300); });
      if (viewKind) { shownSoon(); }
    }
    connect(first);
  }

  function previewScreen(why) {
    document.body.classList.add("fill");
    page.className = "";
    page.textContent = "";
    var topic = subtitle.textContent;
    function setStatus(text) { setSubtitle(topic ? text + " · " + topic : text); }
    setStatus("Loading…");
    if (why) { page.appendChild(el("p", "terminal-note", "Read-only. " + why)); }
    var pause = menuItem(iconStart + '<path d="M8 5v14M16 5v14"/></svg>', "Pause", togglePause);
    var fit = menuItem(iconStart + '<path d="M4 5v14M20 5v14M8 12h8M8 12l2.5-2.5M8 12l2.5 2.5M16 12l-2.5-2.5M16 12l-2.5 2.5"/></svg>', "Fit width", function () { setFit(!fitOn); });
    var wrap = el("div", "term-wrap");
    var jump = el("button", "jump", "↓");
    jump.hidden = true;
    jump.setAttribute("aria-label", "To the bottom");
    page.appendChild(wrap);
    page.appendChild(jump);

    var fitOn = load("rex-tg.fit") !== "0", paused = false;
    var term = null, pre = null, last = null, follow = true;
    var mono = "ui-monospace, SFMono-Regular, Menlo, monospace";

    // ratio is the width of a character of the font for a size of 1px.
    var ratio = 0.6;
    try {
      var cx = document.createElement("canvas").getContext("2d");
      cx.font = "100px " + mono;
      ratio = cx.measureText("W").width / 100 || 0.6;
    } catch (e) { /* the usual ratio */ }

    function fontSize(cols) {
      var base = 13 * scale;
      if (!fitOn) { return base; }
      var px = (wrap.clientWidth - 18) / (cols * ratio);
      return Math.max(1, Math.min(base * 1.6, Math.floor(px * 10) / 10));
    }

    function atBottom() { return wrap.scrollTop + wrap.clientHeight >= wrap.scrollHeight - 24; }
    function toBottom() { wrap.scrollTop = wrap.scrollHeight; }
    wrap.addEventListener("scroll", function () {
      follow = atBottom();
      jump.hidden = follow;
    });
    jump.addEventListener("click", function () { follow = true; toBottom(); jump.hidden = true; });

    function draw() {
      if (!last) { return; }
      var plain = last.text || "";
      var lines = plain.split("\n");
      var cols = 20;
      lines.forEach(function (l) { cols = Math.max(cols, width(l) + 1); });
      if (term && last.vt) {
        var fs = fontSize(cols);
        if (term.options.fontSize !== fs) { term.options.fontSize = fs; }
        term.resize(cols, lines.length);
        // Hide the cursor, clear, and write the lines in place.
        term.write("\x1b[?25l\x1b[H\x1b[2J" + last.vt.split("\n").join("\r\n"), function () {
          if (follow) { toBottom(); }
        });
        return;
      }
      if (!pre) {
        pre = el("pre", "screen");
        wrap.textContent = "";
        wrap.appendChild(pre);
      }
      pre.style.fontSize = fontSize(cols) + "px";
      if (pre.textContent !== plain) { pre.textContent = plain; }
      if (follow) { toBottom(); }
    }

    function setFit(on) {
      fitOn = on;
      fit.setText(fitOn ? "Fit width: on" : "Fit width: off");
      wrap.classList.toggle("fit-width", fitOn);
      if (fitOn) { wrap.scrollLeft = 0; }
      fit.setAttribute("aria-pressed", String(fitOn));
      save("rex-tg.fit", fitOn ? "1" : "0");
      draw();
    }
    setFit(fitOn);
    // A+ should still zoom when Fit width is active. Otherwise the width cap
    // keeps the measured font unchanged and makes the control seem broken.
    biggerButton.addEventListener("click", function () {
      if (fitOn) { setFit(false); }
    });
    scaleHooks.push(draw);
    window.addEventListener("resize", function () { if (fitOn) { draw(); } });

    var timer = null;
    function schedule() {
      clearTimeout(timer);
      timer = setTimeout(refresh, 2000);
    }
    function togglePause() {
      paused = !paused;
      pause.setText(paused ? "Resume" : "Pause");
      if (paused) {
        clearTimeout(timer);
        setStatus("⏸ Paused" + (last && last.at ? " · " + last.at : ""));
      } else {
        refresh();
      }
    }
    function refresh() {
      if (paused) { return; }
      if (document.hidden) { schedule(); return; }
      api("api/screen?id=" + encodeURIComponent(id))
        .then(function (s) {
          if (paused) { return; }
          if (s.error) {
            setStatus(s.error);
            return;
          }
          if (!last || last.text !== s.text || last.vt !== s.vt) {
            last = s;
            draw();
          }
          setStatus("● Live · " + s.at);
        })
        .catch(function (e) {
          setStatus(e.message || "Could not read the screen.");
        })
        .then(schedule);
    }
    document.addEventListener("visibilitychange", function () {
      if (!document.hidden && !paused) { refresh(); }
    });

    loadTerminal()
      .then(function () {
        wrap.textContent = "";
        pre = null;
        term = new window.Terminal({
          disableStdin: true, cursorBlink: false, cursorStyle: "bar", cursorInactiveStyle: "none",
          scrollback: 0, fontFamily: mono, fontSize: 13 * scale, lineHeight: 1.2, cols: 80, rows: 24,
          theme: { background: "#1e1e1e", foreground: "#d4d4d4", cursor: "#1e1e1e", cursorAccent: "#1e1e1e" }
        });
        term.open(wrap);
        draw();
      })
      .catch(function () { /* no terminal: the plain text stays */ })
      .then(refresh);
  }

  // --- trees: the file explorer and the changes ---

  // Telegram's back button runs the one action set last (none: hidden).
  // rootBack returns panel-opened pages to the panel and closes keyboard-opened
  // pages; a view can set a more local action while it is open.
  // A browser has no such button, so the top bar shows one there.
  var backAction = null, rootBack = null;
  var inTelegram = !!(tg && tg.platform && tg.platform !== "unknown");
  var topBack = document.getElementById("top-back");
  topBack.addEventListener("click", function () { if (rootBack) { rootBack(); } });
  if (tg && tg.BackButton) { tg.BackButton.onClick(function () { if (backAction) { backAction(); } }); }
  function setBack(f) {
    backAction = f || rootBack;
    if (inTelegram && tg.BackButton) { if (backAction) { tg.BackButton.show(); } else { tg.BackButton.hide(); } }
    else { topBack.hidden = !rootBack; }
  }
  function backToPanel() {
    if (history.length > 1) { history.back(); } else if (tg && tg.close) { tg.close(); }
  }
  function backToBoard() {
    if (history.length > 1) { history.back(); return; }
    try {
      var saved = JSON.parse(sessionStorage.getItem("rex-tg.panel.board-return") || "null");
      if (saved && typeof saved.url === "string" && saved.url.charAt(0) === "/" && saved.url.indexOf("//") !== 0) {
        location.href = saved.url;
        return;
      }
    } catch (e) { /* no stored return path */ }
    backToPanel();
  }
  function closeMiniApp() {
    if (tg && tg.close) { tg.close(); }
  }

  function size(n) {
    if (n < 1000) { return n + " B"; }
    if (n < 1000 * 1000) { return (n / 1000).toFixed(1) + " KB"; }
    return (n / 1000 / 1000).toFixed(1) + " MB";
  }

  // Project tabs keep their own back action while hidden.
  var viewBack = new WeakMap();
  var viewNotes = new WeakMap(); // the notes of a tab's open file, see annotatePage
  // The open file of a file browser: the top bar names it, and the options
  // menu opens it in a browser when it is of a kind that can.
  var viewFile = new WeakMap(), shownFile = "";
  var fileItem = menuItem(openIcon, "Open in browser", function () { openExternalFile(shownFile); });
  fileItem.hidden = true;
  // The folder of the open file, in the list of files: of this page when it has
  // one in reach, else of the topic's Project page.
  var folderIcon = iconStart + '<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2zM8 13h8"/></svg>';
  var viewFolder = new WeakMap(), showFolder = null;
  var folderItem = menuItem(folderIcon, "Show in Project", function () { if (showFolder) { showFolder(shownFile); } });
  folderItem.hidden = true;
  function inFolder(path) { return !!path && path.charAt(0) !== "/" && path.charAt(0) !== "~"; }
  // With open set, the Project page opens the file itself, where it takes notes.
  function openProjectAt(thread, path, open) {
    location.href = appURL({ go: "project", t: thread, from: "panel", at: path, show: open ? "file" : "" }); // Back returns to this page
  }
  // Long lines of code wrap on a phone. The choice stays on this phone.
  function wrapsCode() { var kept = load("rex-tg.wrap-files"); return kept === null ? touchOnly : kept === "1"; }
  var wrapItem = menuItem(iconStart + '<path d="M4 6h16M4 12h12a3 3 0 0 1 0 6h-4M4 18h4M14 16l-2 2 2 2"/></svg>', "", function () {
    save("rex-tg.wrap-files", wrapsCode() ? "0" : "1");
    syncWrap();
  });
  function syncWrap() {
    wrapItem.setText(wrapsCode() ? "Do not wrap long lines" : "Wrap long lines");
    document.body.classList.toggle("wrap-files", wrapsCode());
  }
  syncWrap();
  wrapItem.hidden = true;
  function showFileHead(mount) {
    shownFile = viewFile.get(mount) || "";
    showFolder = viewFolder.get(mount) || null;
    fileItem.hidden = !shownFile || !opensInBrowser(shownFile);
    folderItem.hidden = !showFolder || !inFolder(shownFile);
    wrapItem.hidden = !shownFile || !mount.querySelector(".view:not([hidden]) pre");
    document.body.classList.toggle("file-open", !!shownFile);
    if (!shownFile) { showPageHead(); return; }
    var parts = shownFile.split("/");
    setTitle(parts.pop());
    setSubtitle([pageAbout].concat(parts).filter(Boolean).join(" › "));
  }

  // views makes the two views of a tree page: the list, and one item.
  function views(mount, options) {
    mount = mount || page;
    mount.className = "";
    mount.textContent = "";
    var list = el("div", "view"), item = el("div", "view");
    item.hidden = true;
    var split = null;
    if (options && options.split) {
      var layout = el("ui-resizable", "changes-split");
      layout.setAttribute("auto-save-id", "rex-tg.changes.split");
      var listPanel = el("ui-resizable-panel", "changes-list-panel");
      listPanel.setAttribute("id", "changed-files-pane");
      listPanel.setAttribute("default-size", "34");
      listPanel.setAttribute("min-size", "22");
      var handle = el("ui-resizable-handle", "changes-split-handle");
      handle.setAttribute("aria-label", "Resize changed files and preview");
      handle.hidden = true;
      var itemPanel = el("ui-resizable-panel", "changes-item-panel");
      itemPanel.setAttribute("id", "change-preview-pane");
      itemPanel.setAttribute("default-size", "66");
      itemPanel.setAttribute("min-size", "40");
      listPanel.appendChild(list);
      itemPanel.appendChild(item);
      layout.appendChild(listPanel);
      layout.appendChild(handle);
      layout.appendChild(itemPanel);
      mount.appendChild(layout);
      split = { layout: layout, handle: handle, listPanel: listPanel, itemPanel: itemPanel };
    } else {
      mount.appendChild(list);
      mount.appendChild(item);
    }
    var scrollY = 0;
    function syncSplit() {
      if (!split) { return; }
      var showingItem = !item.hidden;
      split.listPanel.hidden = false;
      split.itemPanel.hidden = !showingItem;
      list.hidden = false;
      item.hidden = !showingItem;
      split.layout.toggleAttribute("data-detail-open", showingItem);
      split.handle.hidden = !showingItem;
    }
    syncSplit();
    function setViewBack(back, file) {
      viewBack.set(mount, back);
      viewFile.set(mount, file || "");
      if (!mount.hidden) { setBack(back); showFileHead(mount); }
    }
    return {
      list: list, item: item,
      showItem: function (back, file) {
        if (!list.hidden) { scrollY = window.scrollY; }
        list.hidden = true;
        item.hidden = false;
        syncSplit();
        window.scrollTo(0, 0);
        setViewBack(back, file);
      },
      showList: function () {
        item.hidden = true;
        item.textContent = "";
        list.hidden = false;
        syncSplit();
        window.scrollTo(0, scrollY);
        setViewBack(null);
      }
    };
  }

  function chip(text, label) {
    var b = el("button", "chip", text);
    b.type = "button";
    if (label) { b.setAttribute("aria-label", label); }
    return b;
  }

  var videoExtensions = "mp4|m4v|mov|webm|ogv|mpeg|mpg|3gp", audioExtensions = "mp3|m4a|aac|wav|flac|ogg|oga|opus|aiff?";
  var extensionList = "\\.(?:md|markdown|html?|go|js|jsx|ts|tsx|css|scss|json|ya?ml|toml|txt|py|sh|rs|swift|kt|java|rb|php|sql|xml|csv|svg|png|jpe?g|gif|webp|pdf|" + videoExtensions + "|" + audioExtensions + ")";
  var fileExtensions = new RegExp(extensionList + "$", "i");
  // fileTarget is the path that the Mac opens for a link. A whole path ("/…" or
  // "~/…") stays whole: only the Mac knows whether it is in the page's folder.
  function fileTarget(raw, markdownPath) {
    if (typeof raw !== "string") { return ""; }
    try { raw = decodeURIComponent(raw); } catch (e) { return ""; }
    raw = raw.trim().split(/[?#]/)[0];
    if (!raw || raw.indexOf("\\") >= 0 || (raw.charAt(0) === "~" && raw.charAt(1) !== "/") || /^[a-z][a-z0-9+.-]*:/i.test(raw) || raw.slice(0, 2) === "//" || !fileExtensions.test(raw)) { return ""; }
    var whole = (/^~?\//.exec(raw) || [""])[0];
    var parts = whole ? [] : (markdownPath ? markdownPath.split("/").slice(0, -1) : []);
    var escaped = false;
    raw.slice(whole.length).split("/").forEach(function (part) {
      if (!part || part === ".") { return; }
      if (part === "..") { if (parts.length) { parts.pop(); } else { escaped = true; } return; }
      parts.push(part);
    });
    return escaped ? "" : whole + parts.join("/");
  }
  function fileAnchor(text, target) {
    var a = el("a", "file-mention", text);
    a.href = "#";
    a.setAttribute("data-file-path", target);
    a.setAttribute("aria-label", "Open file " + target);
    return a;
  }
  function wireFileMentions(root, markdownPath, openFile) {
    if (!root || root._fileMentionsWired) { return; }
    root._fileMentionsWired = true;
    openFile = openFile || openMentionFile;
    root.querySelectorAll("a[href]").forEach(function (a) {
      var raw = a.getAttribute("href") || "";
      if (!raw || raw.charAt(0) === "#") { return; }
      var target = fileTarget(raw, markdownPath);
      if (target) { a.setAttribute("data-file-path", target); a.classList.add("file-mention"); }
    });
    root.querySelectorAll("code").forEach(function (code) {
      if (code.closest("pre")) { return; }
      var raw = code.textContent.trim();
      if (!fileExtensions.test(raw)) { return; }
      var target = fileTarget(raw, markdownPath);
      if (target) { code.replaceWith(fileAnchor(raw, target)); }
    });
    var fileMention = new RegExp(extensionList + "\\b", "i");
    var walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT), nodes = [], node;
    while ((node = walker.nextNode())) {
      var parent = node.parentElement;
      if (parent && parent.closest("a, code, pre, button, script, style")) { continue; }
      if (fileMention.test(node.nodeValue)) { nodes.push(node); }
    }
    nodes.forEach(function (textNode) {
      var value = textNode.nodeValue, re = new RegExp("(?:~?/|\\.{1,2}/)?[\\w@.-]+(?:/[\\w@.-]+)*" + extensionList + "\\b", "gi");
      var fragment = document.createDocumentFragment(), at = 0, match, changed = false;
      while ((match = re.exec(value))) {
        if (value.charAt(match.index - 1) === "/") { continue; } // a web address
        // In a sentence a bare name can be a product, such as Node.js.
        if (match[0].indexOf("/") < 0 && !fileExtensions.test(value) && !isVideoFile(match[0]) && !isAudioFile(match[0])) { continue; }
        var target = fileTarget(match[0], markdownPath);
        if (!target) { continue; }
        fragment.appendChild(document.createTextNode(value.slice(at, match.index)));
        fragment.appendChild(fileAnchor(match[0], target));
        at = match.index + match[0].length;
        changed = true;
      }
      if (changed) {
        fragment.appendChild(document.createTextNode(value.slice(at)));
        textNode.parentNode.replaceChild(fragment, textNode);
      }
    });
    root.addEventListener("click", function (ev) {
      var a = ev.target.closest && ev.target.closest("a[data-file-path]");
      if (!a || !root.contains(a)) { return; }
      ev.preventDefault();
      ev.stopPropagation();
      openFile(a.getAttribute("data-file-path"));
    });
  }
  function safeWebURL(raw) {
    if (typeof raw !== "string" || !/^https?:\/\//i.test(raw.trim())) { return ""; }
    var u;
    try { u = new URL(raw.trim()); } catch (e) { return ""; }
    if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.hostname || u.username || u.password) { return ""; }
    return u.href;
  }
  function wireSafeWebLinks(root) {
    if (!root || root._safeWebLinksWired) { return; }
    root._safeWebLinksWired = true;
    root.addEventListener("click", function (ev) {
      var a = ev.target.closest && ev.target.closest("a[href]");
      if (!a || !root.contains(a)) { return; }
      var href = a.getAttribute("href") || "";
      if (!/^https?:\/\//i.test(href.trim())) { return; }
      var url = safeWebURL(href);
      ev.preventDefault();
      ev.stopPropagation();
      if (!url) { return; }
      if (tg && typeof tg.openLink === "function") {
        try { tg.openLink(url); return; } catch (e) { /* use the browser fallback */ }
      }
      window.open(url, "_blank", "noopener,noreferrer");
    });
  }
  function isHTMLFile(path) { return /\.html?$/i.test(path); }
  function isVideoFile(path) { return new RegExp("\\.(?:" + videoExtensions + ")$", "i").test(path); }
  function isAudioFile(path) { return new RegExp("\\.(?:" + audioExtensions + ")$", "i").test(path); }
  function playsMedia(path) { return (canOpenExternalVideo && isVideoFile(path)) || (canOpenExternalAudio && isAudioFile(path)); }
  function isPDFFile(path) { return /\.pdf$/i.test(path); }
  function externalFileURL(path) {
    return new URL("/external/file?id=" + encodeURIComponent(id) + "&path=" + encodeURIComponent(path), window.location.href).href;
  }
  function openExternalBookmarksPage() {
    var url = new URL("/external/bookmarks", window.location.href).href;
    if (tg && typeof tg.openLink === "function") {
      try { tg.openLink(url); return; } catch (e) { /* use the browser fallback */ }
    }
    window.open(url, "_blank", "noopener,noreferrer");
  }
  function openExternalAnswerPage() {
    var url = new URL("/external/answer?id=" + encodeURIComponent(id), window.location.href).href;
    if (tg && typeof tg.openLink === "function") {
      try { tg.openLink(url); return; } catch (e) { /* use the browser fallback */ }
    }
    window.open(url, "_blank", "noopener,noreferrer");
  }
  function openExternalFile(path) {
    var url = externalFileURL(path);
    if (tg && typeof tg.openLink === "function") { tg.openLink(url); }
    else { window.open(url, "_blank", "noopener,noreferrer"); }
  }
  function opensInBrowser(path) {
    return (canOpenExternalHTML && isHTMLFile(path)) || playsMedia(path) || (canOpenExternalPDF && isPDFFile(path));
  }
  function addExternalFileButton(box, path) {
    if (!opensInBrowser(path)) { return null; }
    var open = button("Open in browser", "btn small");
    open.addEventListener("click", function () { openExternalFile(path); });
    box.appendChild(open);
    return open;
  }
  // htmlPreview shows an HTML file with its own scripts, in the closed frame of
  // the browser page (external_html.go). Without the login for that, and inside
  // Telegram's web client, the preview without scripts stays.
  function htmlPreview(path) {
    if (!canOpenExternalHTML || !isHTMLFile(path) || externalMode || window.top !== window) { return null; }
    var frame = document.createElement("iframe");
    frame.className = "html-viewer";
    frame.setAttribute("sandbox", "allow-scripts");
    frame.title = path.split("/").pop();
    frame.src = externalFileURL(path) + "&frame=1";
    return frame;
  }
  // An HTML file fills the page down to its end.
  function fitViewers() {
    var h = tg && tg.viewportStableHeight > 0 ? tg.viewportStableHeight : window.innerHeight;
    document.querySelectorAll("#page .html-viewer").forEach(function (frame) {
      if (!frame.offsetParent) { return; }
      var top = frame.getBoundingClientRect().top + window.scrollY;
      frame.style.height = Math.max(320, Math.floor(h - top)) + "px";
    });
  }
  window.addEventListener("resize", fitViewers);
  if (tg && tg.onEvent) { ["viewportChanged", "safeAreaChanged", "contentSafeAreaChanged"].forEach(function (ev) { tg.onEvent(ev, fitViewers); }); }
  // A tap shows a picture in its own size, and the next one in the page's.
  function zoomPictures(box) {
    box.querySelectorAll("img.image").forEach(function (img) {
      var frame = el("div", "picture");
      img.parentNode.insertBefore(frame, img);
      frame.appendChild(img);
      img.tabIndex = 0;
      img.setAttribute("role", "button");
      img.setAttribute("aria-label", "Picture. Press to change its size.");
      function zoom(e) {
        var r = img.getBoundingClientRect(), x = e.clientX ? (e.clientX - r.left) / r.width : 0.5, y = e.clientY ? (e.clientY - r.top) / r.height : 0;
        var on = frame.classList.toggle("full"), now = img.getBoundingClientRect();
        if (on) { frame.scrollLeft = x * now.width - frame.clientWidth / 2; }
        if (e.clientY) { window.scrollBy(0, now.top + y * now.height - e.clientY); }
      }
      img.addEventListener("click", zoom);
      img.addEventListener("keydown", function (e) { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); zoom(e); } });
    });
  }
  function addMediaPreview(box, path) {
    if (!isVideoFile(path) && !isAudioFile(path)) { return; }
    if (!playsMedia(path)) {
      box.appendChild(el("p", "note", "It plays here only when rex-tg knows this device's Tailscale login."));
      return;
    }
    var name = isVideoFile(path) ? "Video" : "Audio";
    var media = el(name.toLowerCase(), name.toLowerCase() + "-preview");
    media.controls = true;
    media.playsInline = true;
    media.preload = "metadata";
    media.setAttribute("aria-label", name + " preview: " + path.split("/").pop());
    media.addEventListener("error", function () {
      if (media.parentNode) { media.parentNode.replaceChild(el("p", "note", name + " preview is unavailable."), media); }
    });
    media.src = externalFileURL(path);
    box.appendChild(media);
  }

  var sheetThread = 0; // the topic of the page, for its Project
  function openMentionFile(path) {
    if (externalAnswerMode) {
      if (opensInBrowser(path)) {
        openExternalFile(path);
      } else {
        toast({ ok: false, message: "Only HTML, video, audio, and PDF files can open in the external browser." });
      }
      return;
    }
    var current = "", history = [];
    sheetUI("File preview", function (box, close) {
      var nav = el("div", "file-preview-nav"), back = button("‹ Back", "btn small"), pathLabel = el("code", "path", ""), dismiss = button("Close", "btn small");
      var body = el("div", "file-preview");
      back.disabled = true;
      back.addEventListener("click", function () { if (history.length) { showFile(history.pop(), false); } });
      dismiss.addEventListener("click", close);
      var folder = button("Show in Project", "btn small");
      folder.hidden = true;
      folder.addEventListener("click", function () { openProjectAt(sheetThread, full || current); });
      var full = "", annotate = button("Annotate", "btn small");
      annotate.addEventListener("click", function () { openProjectAt(sheetThread, full || current, true); });
      nav.appendChild(back); nav.appendChild(pathLabel); nav.appendChild(annotate); nav.appendChild(folder); nav.appendChild(dismiss);
      box.appendChild(nav); box.appendChild(body);
      var externalButton = null;
      function label(path) {
        pathLabel.textContent = path.split("/").pop();
        pathLabel.title = path;
        folder.hidden = !sheetThread || !inFolder(path);
        annotate.hidden = true; // until it shows as text
      }
      function showFile(next, push) {
        if (push && current) { history.push(current); }
        if (externalButton && externalButton.parentNode) { externalButton.parentNode.removeChild(externalButton); }
        externalButton = addExternalFileButton(nav, next);
        if (externalButton) { nav.insertBefore(externalButton, pathLabel); }
        current = next; label(next); back.disabled = history.length === 0; back.hidden = !history.length;
        body.textContent = "";
        body.appendChild(el("p", "note", "Loading…"));
        api("api/files?id=" + encodeURIComponent(id) + "&path=" + encodeURIComponent(next)).then(function (d) {
          body.textContent = "";
          full = d.full || "";
          if (d.path) { next = current = d.path; label(next); } // a whole path becomes one in the folder
          if (d.note) { body.appendChild(el("p", "note", d.note)); }
          addMediaPreview(body, next);
          var frame = htmlPreview(next);
          if (frame) { body.appendChild(frame); }
          else if (d.html) {
            var content = el("div", "content"); content.innerHTML = d.html; zoomPictures(content); scrollTables(content); renderMermaid(content);
            wireFileMentions(content, next, function (target) { showFile(target, true); });
            annotate.hidden = folder.hidden || !content.querySelector("pre.code, .markdown");
            body.appendChild(content);
          }
        }).catch(function (e) {
          body.textContent = ""; body.appendChild(el("p", "note", e.message || "This file could not be loaded."));
        });
      }
      showFile(path, false);
    });
  }

  // --- the file explorer ---

  // notes is the notes of the whole page, which Files and Changes share.
  function fileBrowser(pg, mount, notes) {
    var v = views(mount), rootTitle = pg.title || kindTitle[pg.kind], initialFile = pg.initial_file;
    notes = notes || annotatePage(pg, false, null, true);
    var fileNotes = notes.view();
    if (mount) { viewNotes.set(mount, fileNotes); }
    var open = {}, rootRequest = 0, rootReloading = false;
    var directories = Object.create(null), files = Object.create(null), treeLoads = Object.create(null);
    var bar = el("div", "bar");
    var name = el("span", "status", rootTitle.replace(/^(?:📂|📁)\s*/, ""));
    var chips = el("div", "chips");
    var collapse = chip("Collapse all"), reload = chip("Reload");
    chips.appendChild(notes.chip());
    chips.appendChild(collapse);
    chips.appendChild(reload);
    bar.appendChild(name);
    bar.appendChild(chips);
    var tree = null;
    var treeNote = el("p", "tnote", "");
    treeNote.setAttribute("role", "status");
    treeNote.setAttribute("aria-live", "polite");
    treeNote.hidden = true;
    v.list.appendChild(bar);
    v.list.appendChild(treeNote);

    function placeholder(path, label) {
      var item = el("ui-tree-item", "");
      item.setAttribute("value", "__rex_tg_status__:" + path);
      item.setAttribute("disabled", "");
      item.appendChild(el("ui-tree-item-label", "tree-note", label));
      return item;
    }

    function appendEntry(entry, path, parent) {
      var item = el("ui-tree-item", "");
      item.setAttribute("value", path);
      if (entry.dir) {
        directories[path] = true;
        item.setAttribute("branch", "");
      } else {
        files[path] = true;
      }
      var label = el("ui-tree-item-label", "tree-label");
      if (entry.dir) {
        var indicator = el("ui-tree-item-indicator", "");
        indicator.appendChild(el("span", "chev", "›"));
        label.appendChild(indicator);
      }
      label.appendChild(el("span", "ic" + (entry.dir ? " dir" : ""), ""));
      label.appendChild(el("span", "nm", entry.name));
      if (!entry.dir) { label.appendChild(el("span", "tmeta", size(entry.size))); }
      item.appendChild(label);
      parent.appendChild(item);
      return item;
    }

    function syncFileFold() {
      // The SDK can expand loaded branches, but does not fetch unopened ones.
      collapse.hidden = !tree.querySelector("ui-tree-group");
      collapse.textContent = Object.keys(open).length ? "Collapse all" : "Expand loaded";
    }

    function makeTree() {
      var next = el("ui-tree", "tree");
      next.setAttribute("mode", "none");
      next.setAttribute("aria-label", "Files");
      next.loadChildren = function (path, details) {
        var signal = details.signal, request = rootRequest;
        var pending = api("api/files?id=" + encodeURIComponent(id) + "&path=" + encodeURIComponent(path))
          .then(function (data) {
            if (signal.aborted || request !== rootRequest) { return; }
            var parent = Array.prototype.find.call(next.querySelectorAll("ui-tree-item"), function (item) {
              return item.getAttribute("value") === path;
            });
            if (!parent) { return; }
            var group = el("ui-tree-group", "");
            if (data.note) {
              treeNote.textContent = data.note;
              treeNote.hidden = false;
            }
            (data.entries || []).forEach(function (entry) {
              appendEntry(entry, path + "/" + entry.name, group);
            });
            if (!data.entries || data.entries.length === 0) {
              group.appendChild(placeholder(path, "Empty folder"));
            }
            parent.appendChild(group);
          })
          .catch(function (error) {
            if (!signal.aborted && request === rootRequest) {
              treeNote.textContent = error.message || "This folder could not be loaded.";
              treeNote.hidden = false;
            }
            throw error;
          });
        treeLoads[path] = pending;
        pending.then(function () {
          if (treeLoads[path] === pending) { delete treeLoads[path]; }
        }, function () {
          if (treeLoads[path] === pending) { delete treeLoads[path]; }
        });
        return pending;
      };
      next.addEventListener("expandedchange", function (event) {
        if (next !== tree || rootReloading) { return; }
        open = {};
        (event.detail.value || []).forEach(function (path) { open[path] = true; });
        syncFileFold();
      });
      next.addEventListener("action", function (event) {
        var path = event.detail.value;
        if (files[path]) { event.detail.waitUntil(showFile(path)); }
      });
      return next;
    }
    tree = makeTree();
    v.list.appendChild(tree);

    function restoreOpenPaths(paths, index, request) {
      if (request !== rootRequest) { return Promise.resolve(); }
      if (index >= paths.length) { return Promise.resolve(); }
      var path = paths[index];
      if (!directories[path]) {
        delete open[path];
        return restoreOpenPaths(paths, index + 1, request);
      }
      tree.api.expand(path);
      return Promise.resolve(treeLoads[path]).catch(function () {}).then(function () {
        return restoreOpenPaths(paths, index + 1, request);
      });
    }

    function finishRootRestore(request) {
      if (request !== rootRequest) { return; }
      open = {};
      (tree.expanded || []).forEach(function (path) { open[path] = true; });
      syncFileFold();
      rootReloading = false;
    }

    function loadRoot() {
      var request = ++rootRequest;
      var restore = Object.keys(open).sort(function (a, b) {
        return a.split("/").length - b.split("/").length;
      });
      rootReloading = true;
      collapse.hidden = true;
      treeLoads = Object.create(null);
      directories = Object.create(null);
      files = Object.create(null);
      treeNote.hidden = false;
      treeNote.textContent = "Loading…";
      var previous = tree;
      tree = makeTree();
      previous.parentNode.replaceChild(tree, previous);
      return api("api/files?id=" + encodeURIComponent(id) + "&path=")
        .then(function (data) {
          if (request !== rootRequest) { return; }
          treeNote.hidden = !data.note;
          treeNote.textContent = data.note || "";
          (data.entries || []).forEach(function (entry) {
            appendEntry(entry, entry.name, tree);
          });
          if (!data.entries || data.entries.length === 0) {
            if (!data.note) { tree.appendChild(placeholder("", "Empty folder")); }
          }
          return Promise.resolve().then(function () {
            return restoreOpenPaths(restore, 0, request);
          }).then(function () {
            finishRootRestore(request);
          });
        })
        .catch(function (error) {
          if (request !== rootRequest) { return; }
          tree.textContent = "";
          treeNote.hidden = false;
          treeNote.textContent = error.message || "This folder could not be loaded.";
          rootReloading = false;
        });
    }

    function showTree() {
      fileNotes.hide();
      v.showList();
    }
    // reveal opens the folders above a path in the tree, and shows its row.
    function reveal(path) {
      showTree();
      var parts = path.split("/");
      open = {};
      for (var i = 1; i < parts.length; i++) { open[parts.slice(0, i).join("/")] = true; }
      loadRoot().then(function () {
        var row = Array.prototype.find.call(tree.querySelectorAll("ui-tree-item"), function (item) { return item.getAttribute("value") === path; });
        if (!row) { return; }
        row.classList.add("revealed");
        row.scrollIntoView({ block: "center" });
      });
    }
    viewFolder.set(mount || page, pg.kind === "project" ? reveal : pg.thread ? function (path) { openProjectAt(pg.thread, whole[path] || path); } : reveal);
    var whole = {}; // a file's whole path, by its path in this folder
    function showFile(path) {
      v.showItem(showTree, path);
      if (!inTelegram) { // Telegram has its own Back; the name and the folder are in the page's bar
        var head = el("div", "itembar"), back = chip("‹ Files");
        back.addEventListener("click", showTree);
        head.appendChild(back);
        v.item.appendChild(head);
      }
      var body = el("div", "content", "");
      body.appendChild(el("p", "note", "Loading…"));
      v.item.appendChild(body);
      return api("api/files?id=" + encodeURIComponent(id) + "&path=" + encodeURIComponent(path))
        .then(function (data) {
          body.textContent = "";
          whole[path] = data.full;
          if (data.note) { body.appendChild(el("p", "note", data.note)); }
          if (isPDFFile(path)) { addExternalFileButton(body, path); }
          addMediaPreview(body, path);
          var frame = htmlPreview(path);
          if (frame) {
            body.appendChild(frame);
            fitViewers();
          } else if (data.html) {
            var content = el("div", "content");
            content.innerHTML = data.html;
            zoomPictures(content);
            scrollTables(content);
            wireFileMentions(content, path);
            body.appendChild(content);
            if (content.querySelector(":scope > .markdown, :scope > pre.code") && !v.item.hidden && v.item.contains(body)) {
              fileNotes.show(content, path, data.lines);
            }
            renderMermaid(content);
            fitViewers();
          }
          wrapItem.hidden = v.item.hidden || !content || !content.querySelector("pre");
        })
        .catch(function (error) {
          body.textContent = "";
          body.appendChild(el("p", "note", error.message || "This file could not be loaded."));
        });
    }

    collapse.addEventListener("click", function () {
      if (Object.keys(open).length) {
        open = {};
        tree.api.collapseAll();
      } else {
        tree.api.expandAll();
      }
    });
    reload.addEventListener("click", loadRoot);
    if (pg.kind === "project" && revealAt) {
      var at = revealAt;
      revealAt = "";
      api("api/files?id=" + encodeURIComponent(id) + "&path=" + encodeURIComponent(at)).then(function (d) { // its path in this folder
        if (openAt) { loadRoot(); showFile(d.path); } else { reveal(d.path); }
      }).catch(function () {
        loadRoot();
        toast({ ok: false, message: "This file is not in the topic's project." });
      });
    } else { loadRoot(); }
    if (initialFile) { showFile(initialFile); }
  }

  // --- the changes of a repository ---

  var statusName = {
    modified: "Modified", added: "Added", deleted: "Deleted", untracked: "Untracked",
    type: "Type changed", conflict: "Conflict"
  };

  function badge(status) {
    var label = statusName[status] || status;
    var b = el("span", "badge " + status, label);
    b.title = label;
    return b;
  }

  function counts(added, removed, binary) {
    var m = el("span", "tmeta");
    if (binary) { m.textContent = "binary"; return m; }
    if (added) { m.appendChild(el("span", "plus", "+" + added)); }
    if (added && removed) { m.appendChild(document.createTextNode(" ")); }
    if (removed) { m.appendChild(el("span", "minus", "−" + removed)); }
    return m;
  }

  // buildTree turns the changed paths into folders: a folder that holds
  // only one folder shows as one row ("internal/daemon").
  function buildTree(files) {
    var root = { name: "", path: "", dirs: {}, files: [] };
    files.forEach(function (f) {
      var parts = f.path.split("/"), n = root;
      for (var i = 0; i < parts.length - 1; i++) {
        var p = n.path ? n.path + "/" + parts[i] : parts[i];
        n = n.dirs[parts[i]] || (n.dirs[parts[i]] = { name: parts[i], path: p, dirs: {}, files: [] });
      }
      n.files.push({ name: parts[parts.length - 1], f: f });
    });
    function compact(n) {
      Object.keys(n.dirs).forEach(function (k) {
        var d = n.dirs[k];
        while (d.files.length === 0 && Object.keys(d.dirs).length === 1) {
          var only = d.dirs[Object.keys(d.dirs)[0]];
          d = { name: d.name + "/" + only.name, path: only.path, dirs: only.dirs, files: only.files };
        }
        n.dirs[k] = d;
        compact(d);
      });
    }
    compact(root);
    return root;
  }

  function changesView(pg, mount, notes) {
    var v = views(mount, { split: true });
    notes = notes || annotatePage(pg, false, null, true);
    var diffNotes = notes.view();
    if (mount) { viewNotes.set(mount, diffNotes); }
    var bases = [
      { key: "head", label: "Uncommitted" },
      { key: "branch", label: "This branch" },
      { key: "turn", label: "Last turn" }
    ];
    // base "" lets rex-tg choose: the first of the three that shows changes.
    var base = "", order = [], shut = {}, asked = 0, shown = 0;
    var directoryPaths = Object.create(null), indexByPath = Object.create(null), renderingTree = false;
    var wrapOn = load("rex-tg.wrap") === "1";

    var tabs = el("ui-radio-group", "tabs change-bases");
    tabs.setAttribute("aria-label", "Compare changes against");
    tabs.value = "auto";
    var tabButtons = {};
    bases.forEach(function (b) {
      var label = el("label", "change-tab");
      var radio = el("ui-radio", "");
      radio.setAttribute("value", b.key || "auto");
      radio.appendChild(el("ui-radio-indicator", ""));
      var hint = el("small", "", "");
      label.appendChild(radio);
      label.appendChild(el("span", "", b.label));
      label.appendChild(hint);
      tabButtons[b.key] = { radio: radio, hint: hint };
      tabs.appendChild(label);
    });
    tabs.addEventListener("valuechange", function (event) {
      if (event.detail.reason === "imperative") { return; }
      base = event.detail.value === "auto" ? "" : String(event.detail.value || "");
      refresh();
    });
    var bar = el("div", "bar changes-bar");
    var sum = el("span", "status", "Loading…");
    var chips = el("div", "chips");
    var fold = chip("Collapse all"), reload = chip("Reload");
    chips.appendChild(notes.chip());
    chips.appendChild(fold);
    chips.appendChild(reload);
    bar.appendChild(sum);
    bar.appendChild(chips);
    var tree = el("ui-tree", "tree");
    tree.setAttribute("mode", "none");
    tree.setAttribute("aria-label", "Changed files");
    var treeNote = el("p", "tnote", "");
    treeNote.setAttribute("role", "status");
    treeNote.setAttribute("aria-live", "polite");
    treeNote.hidden = true;
    var emptyNote = el("p", "note empty", "");
    emptyNote.hidden = true;
    v.list.appendChild(tabs);
    v.list.appendChild(bar);
    v.list.appendChild(treeNote);
    v.list.appendChild(emptyNote);
    v.list.appendChild(tree);
    tree.addEventListener("expandedchange", function (event) {
      if (renderingTree) { return; }
      var expanded = Object.create(null);
      (event.detail.value || []).forEach(function (path) { expanded[path] = true; });
      shut = {};
      Object.keys(directoryPaths).forEach(function (path) {
        if (!expanded[path]) { shut[path] = true; }
      });
      syncFold(event.detail.value);
    });
    tree.addEventListener("action", function (event) {
      var at = indexByPath[event.detail.value];
      if (at !== undefined) { event.detail.waitUntil(showChange(at)); }
    });

    function setTabs(l) {
      var hints = {
        head: ["", ""],
        branch: [l.main ? "vs " + l.main : "", "There is no main branch to compare with."],
        turn: [l.turn_at ? "at " + l.turn_at : "", "No turn of the agent was kept yet. rex-tg keeps one when [display] show_changes is on."]
      };
      tabs.value = l.base || "auto";
      bases.forEach(function (b) {
        var item = tabButtons[b.key];
        var avail = b.key === "head" || (b.key === "branch" ? !!l.main : !!l.turn_at);
        item.radio.disabled = !avail;
        item.radio.title = avail ? "" : hints[b.key][1];
        item.hint.textContent = hints[b.key][0] || (b.key === "head" ? "vs last commit" : "—");
      });
    }

    function render(l) {
      setTabs(l);
      var text = (l.branch ? "🌿 " + l.branch + " · " : "");
      if (!l.total) {
        text += "No changes";
      } else {
        text += l.total + (l.total === 1 ? " file" : " files") + " · +" + l.added + " −" + l.removed;
      }
      sum.textContent = text + (l.at ? " · " + l.at : "");
      renderingTree = true;
      tree.textContent = "";
      tree.items = [];
      tree.expanded = [];
      treeNote.textContent = l.note || "";
      treeNote.hidden = !l.note;
      emptyNote.hidden = true;
      order = [];
      order.base = l.base;
      directoryPaths = Object.create(null);
      indexByPath = Object.create(null);
      if (!l.files || !l.files.length) {
        var none = { head: "Nothing is changed since the last commit.", branch: "This branch has no changes of its own.", turn: "The last turn changed no files." };
        emptyNote.textContent = none[l.base] || "No changes.";
        emptyNote.hidden = false;
        renderingTree = false;
        syncFold();
        return;
      }
      function renderNodes(node, parent) {
        var data = [];
        Object.keys(node.dirs).sort().forEach(function (key) {
          var directory = node.dirs[key];
          directoryPaths[directory.path] = true;
          var item = el("ui-tree-item", "");
          item.setAttribute("value", directory.path);
          var label = el("ui-tree-item-label", "tree-label");
          var indicator = el("ui-tree-item-indicator", "");
          indicator.appendChild(el("span", "chev", "›"));
          label.appendChild(indicator);
          label.appendChild(el("span", "ic dir", ""));
          label.appendChild(el("span", "nm", directory.name));
          item.appendChild(label);
          var group = el("ui-tree-group", "");
          var children = renderNodes(directory, group);
          item.appendChild(group);
          parent.appendChild(item);
          data.push({ value: directory.path, label: directory.name, children: children });
        });
        node.files.sort(function (a, b) { return a.name < b.name ? -1 : a.name > b.name ? 1 : 0; }).forEach(function (entry) {
          var file = entry.f;
          var at = order.length;
          order.push(file);
          indexByPath[file.path] = at;
          var item = el("ui-tree-item", "");
          item.setAttribute("value", file.path);
          var label = el("ui-tree-item-label", "tree-label");
          label.appendChild(badge(file.status));
          label.appendChild(el("span", "nm", entry.name));
          if (file.hidden) {
            label.classList.add("hidden");
            label.appendChild(el("span", "tmeta", "🔒"));
          } else {
            label.appendChild(counts(file.added, file.removed, file.binary));
          }
          if (file.status === "deleted") { label.classList.add("gone"); }
          item.appendChild(label);
          parent.appendChild(item);
          data.push({ value: file.path, label: entry.name });
        });
        return data;
      }
      var data = renderNodes(buildTree(l.files), tree);
      tree.items = data;
      tree.expanded = Object.keys(directoryPaths).filter(function (path) { return !shut[path]; });
      renderingTree = false;
      syncFold();
    }

    function syncFold(expanded) {
      // During expandedchange the getter still reports the previous state.
      expanded = expanded || tree.expanded;
      fold.hidden = !Object.keys(directoryPaths).length;
      fold.textContent = expanded && expanded.length ? "Collapse all" : "Expand all";
    }

    function refresh() {
      sum.textContent = "Loading…";
      var mine = ++asked; // only the newest answer is drawn: tabs can be tapped fast
      return api("api/changes?id=" + encodeURIComponent(id) + "&base=" + encodeURIComponent(base))
        .then(function (l) {
          if (mine !== asked) { return; }
          base = l.base; // the view stays on it, also when it loads again
          render(l);
        })
        .catch(function (e) {
          if (mine !== asked) { return; }
          if (base && e.status === 404) { // a base that is gone, such as a branch merged: let rex-tg choose
            base = "";
            return refresh();
          }
          sum.textContent = e.message || "Could not load the changes.";
          renderingTree = true;
          tree.textContent = "";
          tree.items = [];
          tree.expanded = [];
          treeNote.hidden = false;
          treeNote.textContent = sum.textContent;
          emptyNote.hidden = true;
          renderingTree = false;
        });
    }

    function showTree() {
      diffNotes.hide();
      v.showList();
    }
    // showChange opens file at of list (the list shown when the first file
    // was opened: a refresh meanwhile does not move Previous and Next).
    function showChange(at, list) {
      list = list || order;
      var f = list[at], mine = ++shown;
      if (!f) { return; }
      diffNotes.hide(!v.item.hidden); // from file to file, the bar stays
      v.showItem(showTree);
      v.item.textContent = "";
      var head = el("div", "itembar");
      var back = chip("‹ Changes");
      back.addEventListener("click", showTree);
      var nav = el("div", "chips");
      var prev = chip("‹", "Previous file"), next = chip("›", "Next file");
      var wrap = chip("Wrap", "Wrap long lines");
      wrap.classList.toggle("on", wrapOn);
      wrap.setAttribute("aria-pressed", wrapOn ? "true" : "false");
      prev.disabled = at === 0;
      next.disabled = at === list.length - 1;
      prev.addEventListener("click", function () { showChange(at - 1, list); });
      next.addEventListener("click", function () { showChange(at + 1, list); });
      nav.appendChild(wrap);
      nav.appendChild(prev);
      nav.appendChild(el("span", "count", (at + 1) + "/" + list.length));
      nav.appendChild(next);
      head.appendChild(back);
      head.appendChild(nav);
      v.item.appendChild(head);
      var title = el("div", "ftitle");
      title.appendChild(badge(f.status));
      title.appendChild(el("code", "path", f.path));
      if (!f.hidden) { title.appendChild(counts(f.added, f.removed, f.binary)); }
      v.item.appendChild(title);
      var body = el("div", "content");
      body.appendChild(el("p", "note", "Loading…"));
      v.item.appendChild(body);
      wrap.addEventListener("click", function () {
        wrapOn = !wrapOn;
        save("rex-tg.wrap", wrapOn ? "1" : null);
        wrap.classList.toggle("on", wrapOn);
        wrap.setAttribute("aria-pressed", wrapOn ? "true" : "false");
        var d = body.querySelector(".fdiff");
        if (d) { d.classList.toggle("wrap", wrapOn); }
      });
      var url = "api/changes?id=" + encodeURIComponent(id) + "&base=" + encodeURIComponent(list.base) +
        "&path=" + encodeURIComponent(f.path) + (f.status === "untracked" ? "&new=1" : "");
      return api(url)
        .then(function (d) {
          if (mine !== shown || v.item.hidden) { return; } // another file was opened meanwhile
          body.textContent = "";
          if (d.note) { body.appendChild(el("p", "note", d.note)); }
          if (d.html) {
            var c = el("div", "");
            c.innerHTML = d.html; // rendered and escaped by rex-tg
            renderMermaid(c);
            var fd = c.querySelector(".fdiff");
            if (fd) { fd.classList.toggle("wrap", wrapOn); }
            body.appendChild(c);
            if (fd) { diffNotes.show(c, f.path + "\n" + list.base, d.lines); }
          }
          if (!body.querySelector(".fdiff")) { diffNotes.hide(); }
        })
        .catch(function (e) {
          if (mine !== shown) { return; }
          diffNotes.hide();
          body.textContent = "";
          body.appendChild(el("p", "note", e.message || "This change could not be loaded."));
        });
    }

    fold.addEventListener("click", function () {
      if (tree.expanded && tree.expanded.length) {
        shut = {};
        Object.keys(directoryPaths).forEach(function (path) { shut[path] = true; });
        tree.api.collapseAll();
      } else {
        shut = {};
        tree.api.expandAll();
      }
      syncFold();
    });
    reload.addEventListener("click", refresh);
    document.addEventListener("visibilitychange", function () {
      if (!document.hidden && !v.list.hidden) { refresh(); }
    });
    refresh();
  }

  // --- global bookmarks ---

  function bookmarksView() {
    document.body.classList.remove("fill", "annot");
    document.body.classList.add("bookmark-body");
    var v = views();
    page.className = "bookmarks";
    var filter = uiSelect("bookmark-select", "", "All topics", [{ value: "", label: "All topics" }]);
    var filterLabel = uiField("Source topic", filter, "bookmark-filter");
    var topicOptions = [{ value: "", label: "All topics" }];
    if (canOpenExternalBookmarks && !externalBookmarksMode) { menuItem(openIcon, "Open in browser", openExternalBookmarksPage); }
    var status = el("p", "note bookmark-status", "Loading bookmarks…");
    status.setAttribute("role", "status");
    status.setAttribute("aria-live", "polite");
    var empty = el("p", "note empty bookmark-empty", "No saved messages.");
    empty.hidden = true;
    var rows = el("div", "bookmark-list");
    var retry = button("Try again", "btn small");
    retry.hidden = true;
    var moreButton = button("Load older bookmarks", "btn wide");
    moreButton.hidden = true;
    v.list.appendChild(filterLabel);
    v.list.appendChild(status);
    v.list.appendChild(empty);
    v.list.appendChild(rows);
    v.list.appendChild(retry);
    v.list.appendChild(moreButton);

    var selectedTopic = "", items = [], more = false, requestID = 0, retryReset = true;
    function bookmarkDate(at) {
      if (!at) { return ""; }
      var date = new Date(at);
      return isNaN(date.getTime()) ? "" : date.toLocaleString();
    }
    function focusFilter() {
      var y = window.scrollY;
      if (filter.focus) {
        try { filter.focus({ preventScroll: true }); } catch (e) { filter.focus(); }
      }
      window.scrollTo(0, y);
    }
    function showTopic() {
      var chosen = topicOptions.find(function (item) { return item.value === selectedTopic; });
      setSubtitle(chosen ? chosen.label : "All topics");
    }
    showTopic();
    function setTopics(topics) {
      var keep = selectedTopic;
      var keepOption = topicOptions.find(function (item) { return item.value === keep; });
      topicOptions = [{ value: "", label: "All topics" }].concat((topics || []).map(function (topic) {
        return { value: String(topic.id), label: topic.name };
      }));
      if (keep && !topicOptions.some(function (item) { return item.value === keep; }) && keepOption) { topicOptions.push(keepOption); }
      setUISelectItems(filter, topicOptions);
      if (topicOptions.some(function (item) { return item.value === keep; })) { filter.value = keep; }
      else { selectedTopic = ""; filter.value = ""; }
      showTopic();
    }
    function drawItems() {
      rows.textContent = "";
      items.forEach(function (item) {
        var row = el("button", "bookmark-row");
        row.type = "button";
        row.appendChild(el("span", "bookmark-title", item.title || "Saved message"));
        var meta = [item.topic || "Main chat", bookmarkDate(item.at)].filter(Boolean).join(" · ");
        row.appendChild(el("span", "bookmark-meta", meta));
        if (item.preview) { row.appendChild(el("span", "bookmark-preview", item.preview)); }
        row.addEventListener("click", function () { showBookmark(item.id); });
        rows.appendChild(row);
      });
    }
    function fetchList(reset, loadingMessage, successMessage) {
      var mine = ++requestID;
      retryReset = reset;
      var before = reset || !items.length ? 0 : Number(items[items.length - 1].id);
      if (reset) { items = []; drawItems(); }
      status.hidden = false;
      status.setAttribute("role", "status");
      status.textContent = loadingMessage || (reset ? "Loading bookmarks…" : "Loading older bookmarks…");
      empty.hidden = true;
      retry.hidden = true;
      moreButton.hidden = true;
      moreButton.disabled = true;
      v.list.setAttribute("aria-busy", "true");
      var url = "api/bookmarks?id=" + encodeURIComponent(id);
      if (selectedTopic !== "") { url += "&topic=" + encodeURIComponent(selectedTopic); }
      if (before > 0) { url += "&before=" + encodeURIComponent(String(before)); }
      api(url).then(function (result) {
        if (mine !== requestID) { return; }
        setTopics(result.topics);
        var seen = {};
        items.forEach(function (item) { seen[String(item.id)] = true; });
        (result.items || []).forEach(function (item) {
          if (!seen[String(item.id)]) { items.push(item); seen[String(item.id)] = true; }
        });
        more = result.more === true;
        drawItems();
        status.hidden = !successMessage;
        if (successMessage) { status.textContent = successMessage; }
        empty.hidden = items.length !== 0;
        if (!items.length) { empty.textContent = selectedTopic === "" ? "No saved messages." : "No saved messages in this topic."; }
        moreButton.hidden = !more || !items.length;
        moreButton.disabled = false;
      }).catch(function (e) {
        if (mine !== requestID) { return; }
        status.hidden = false;
        status.textContent = e.message || "Could not load bookmarks.";
        status.setAttribute("role", "alert");
        retry.hidden = false;
      }).finally(function () {
        if (mine === requestID) { v.list.setAttribute("aria-busy", "false"); }
      });
    }
    function backToList() {
      updateBookmarkURL("");
      v.showList();
    }
    function showBookmark(bookmarkID) {
      updateBookmarkURL(bookmarkID);
      v.showItem(backToList);
      v.item.textContent = "";
      v.item.className = "view bookmark-detail";
      v.item.setAttribute("aria-busy", "true");
      var head = el("div", "itembar");
      var back = button("‹ Back to bookmarks", "backlink");
      back.addEventListener("click", backToList);
      head.appendChild(back);
      v.item.appendChild(head);
      var body = el("div", "bookmark-reading");
      body.appendChild(el("p", "note", "Loading saved message…"));
      v.item.appendChild(body);
      function loadDetail() {
        body.textContent = "";
        body.appendChild(el("p", "note", "Loading saved message…"));
        api("api/bookmark?id=" + encodeURIComponent(id) + "&bookmark=" + encodeURIComponent(String(bookmarkID)))
          .then(function (detail) {
            if (v.item.hidden || !v.item.contains(body)) { return; }
            body.textContent = "";
            var title = detail.title || "Saved message";
            var source = detail.topic || "Main chat";
            var meta = [source, bookmarkDate(detail.at)].filter(Boolean).join(" · ");
            if (meta) { body.appendChild(el("p", "bookmark-meta", meta)); }
            var content = el("div", "content bookmark-answer");
            content.innerHTML = detail.html || ""; // rendered safely on the server
            renderMermaid(content);
            var first = content.firstElementChild;
            var firstText = first ? first.textContent.trim() : "";
            var titlePrefix = title.trim().replace(/…$/, "").trim();
            if (!firstText || !titlePrefix || firstText.indexOf(titlePrefix) !== 0) {
              body.insertBefore(el("h2", "bookmark-detail-title", title), body.firstChild);
            }
            scrollTables(content);
            wireSafeWebLinks(content);
            body.appendChild(content);
            var actionStatus = el("p", "note bookmark-status", "");
            actionStatus.setAttribute("role", "status");
            actionStatus.setAttribute("aria-live", "polite");
            actionStatus.hidden = true;
            body.appendChild(actionStatus);
            var remove = button("Delete bookmark", "btn danger wide", "Delete bookmark: " + title);
            remove.addEventListener("click", function () {
              confirmAsk({
                title: "Delete this bookmark?",
                message: "Remove “" + title + "” from " + source + "? Only the saved copy will be removed; the original Telegram message will not be deleted.",
                ok: "Delete bookmark", danger: true,
              }, deleteBookmark);
            });
            body.appendChild(remove);
            v.item.setAttribute("aria-busy", "false");

            function deleteBookmark() {
              if (v.item.hidden || !v.item.contains(body)) { return; }
              remove.disabled = true;
              remove.textContent = "Removing…";
              actionStatus.hidden = false;
              actionStatus.setAttribute("role", "status");
              actionStatus.textContent = "Removing bookmark…";
              v.item.setAttribute("aria-busy", "true");
              api("api/bookmark?id=" + encodeURIComponent(id) + "&bookmark=" + encodeURIComponent(String(bookmarkID)), { op: "delete" })
                .then(function () {
                  if (v.item.hidden || !v.item.contains(body)) { fetchList(true); return; }
                  backToList();
                  focusFilter();
                  fetchList(true, "Bookmark deleted. Refreshing the list…", "Bookmark deleted.");
                })
                .catch(function (e) {
                  if (v.item.hidden || !v.item.contains(body)) { return; }
                  remove.disabled = false;
                  remove.textContent = "Delete bookmark";
                  actionStatus.setAttribute("role", "alert");
                  actionStatus.textContent = e.message || "Could not delete bookmark. Try again.";
                  v.item.setAttribute("aria-busy", "false");
                });
            }
          })
          .catch(function (e) {
            if (v.item.hidden || !v.item.contains(body)) { return; }
            if (e.status === 404 && e.message === "This bookmark is no longer available.") {
              backToList();
              focusFilter();
              fetchList(true, "This bookmark was removed elsewhere. Refreshing the list…", "This bookmark was removed elsewhere.");
              return;
            }
            body.textContent = "";
            var error = el("p", "note", e.message || "This saved message could not be loaded.");
            error.setAttribute("role", "alert");
            body.appendChild(error);
            var again = button("Try again", "btn small");
            again.addEventListener("click", loadDetail);
            body.appendChild(again);
            v.item.setAttribute("aria-busy", "false");
          });
      }
      loadDetail();
    }
    filter.addEventListener("valuechange", function (event) {
      if (event.detail.reason === "imperative") { return; }
      selectedTopic = String(event.detail.value || "");
      showTopic();
      status.setAttribute("role", "status");
      fetchList(true);
    });
    retry.addEventListener("click", function () {
      status.setAttribute("role", "status");
      fetchList(retryReset);
    });
    moreButton.addEventListener("click", function () { fetchList(false); });
    fetchList(true);
    var initialBookmark = params.get("bookmark");
    if (initialBookmark && /^[1-9]\d*$/.test(initialBookmark)) { showBookmark(initialBookmark); }
    else if (initialBookmark) { updateBookmarkURL(""); }
  }

  // --- the combined project view ---

  function projectView(pg) {
    page.className = "";
    page.textContent = "";
    var tabs = el("ui-tabs", "project-tabs");
    var list = el("ui-tabs-list", "tabs");
    var content = el("div", "project-content");
    var active = "files", mounted = {}, panels = {}, notes = annotatePage(pg, false, null, true);
    function tabNotes(which) { return mounted[which] && viewNotes.get(mounted[which]); }
    function show(which) {
      if (which !== active && tabNotes(active)) { tabNotes(active).pause(); }
      active = which;
      if (tabs.value !== which) { tabs.value = which; }
      Object.keys(mounted).forEach(function (key) { mounted[key].hidden = key !== which; });
      if (!mounted[which]) {
        var pane = el("div", "view-pane");
        pane.hidden = which !== active;
        mounted[which] = pane;
        panels[which].appendChild(pane);
        if (which === "files") { fileBrowser(pg, pane, notes); }
        else if (which === "changes") { changesView(pg, pane, notes); }
        else { configPage(pane); }
      }
      if (tabNotes(which)) { tabNotes(which).resume(); }
      setBack(viewBack.get(mounted[which]));
      showFileHead(mounted[which]);
    }
    tabs.addEventListener("valuechange", function (event) {
      if (event.detail.value) { show(event.detail.value); }
    });
    [{key:"files",label:"Files"},{key:"changes",label:"Changes"},{key:"config",label:"Config"}].forEach(function (v) {
      var tab = el("ui-tabs-tab", "");
      tab.setAttribute("value", v.key);
      var button = document.createElement("button");
      button.type = "button";
      button.textContent = v.label;
      tab.appendChild(button);
      list.appendChild(tab);
      var panel = el("ui-tabs-panel", "");
      panel.setAttribute("value", v.key);
      panels[v.key] = panel;
      content.appendChild(panel);
    });
    tabs.setAttribute("default-value", "files");
    tabs.appendChild(list);
    tabs.appendChild(content);
    page.appendChild(tabs);
    show("files");
  }

  // --- the control panel ---

  // act makes the id of one tap: 32 random hex digits. The server runs an
  // action at most once per id.
  function act() {
    var b = new Uint8Array(16), s = "";
    crypto.getRandomValues(b);
    for (var i = 0; i < b.length; i++) { s += (b[i] < 16 ? "0" : "") + b[i].toString(16); }
    return s;
  }

  // hap gives a haptic tick: "light" for a tap, or a result kind.
  function hap(kind) {
    try {
      var h = tg && tg.HapticFeedback;
      if (!h) { return; }
      if (kind === "success" || kind === "error" || kind === "warning") { h.notificationOccurred(kind); } else { h.impactOccurred("light"); }
    } catch (e) { /* an older Telegram: no haptics */ }
  }

  // confirmAsk asks in Telegram's popup, or in showConfirm, or in the browser.
  function confirmAsk(o, yes) {
    if (tg && tg.showPopup && (!tg.isVersionAtLeast || tg.isVersionAtLeast("6.2"))) {
      try {
        tg.showPopup({
          title: o.title, message: o.message,
          buttons: [{ id: "ok", type: o.danger ? "destructive" : "default", text: o.ok }, { type: "cancel" }]
        }, function (bid) { if (bid === "ok") { yes(); } });
        return;
      } catch (e) { /* an older Telegram */ }
    }
    if (tg && tg.showConfirm) {
      try { tg.showConfirm(o.message, function (ok) { if (ok) { yes(); } }); return; } catch (e) { /* an older Telegram */ }
    }
    if (typeof window.rexTgConfirm === "function") {
      window.rexTgConfirm({ title: o.title || "Confirm action", description: o.message || "", confirmLabel: o.ok || "Confirm" })
        .then(function (ok) { if (ok) { yes(); } })
        .catch(function () { if (window.confirm(o.message)) { yes(); } });
      return;
    }
    if (window.confirm(o.message)) { yes(); }
  }

  // openLink goes to a topic. Telegram keeps the Mini App open after
  // openTelegramLink, so the topic would open behind the panel and the tap
  // would seem to do nothing: the panel closes right after.
  function openLink(url) {
    if (tg && tg.openTelegramLink) {
      tg.openTelegramLink(url);
      if (tg.close) { setTimeout(function () { tg.close(); }, 60); }
    } else {
      window.open(url, "_blank");
    }
  }

  function openAgentTopic(pane, lock, onFailure) {
    hap("light");
    post({ op: "open", pane: pane }, lock).then(function (r) {
      if (r.ok && r.link) { openLink(r.link); return; }
      toast(r);
      if (onFailure) { onFailure(); }
    });
  }

  function button(text, cls, label) {
    var b = el("button", cls || "btn", text);
    b.type = "button";
    if (label) { b.setAttribute("aria-label", label); }
    return b;
  }

  // acts keeps the act of an action whose outcome is not known (a pending
  // result, or a request that may have reached the server), by the action's
  // key. A tap on the same action sends the same act, so it never runs twice.
  // An entry lives for 10 minutes, and ends when any action on the same
  // target (pane or topic) gets a final result: after that the old act would
  // only make the server return a stale result for an action it never ran.
  var acts = {}, actTTL = 10 * 60 * 1000;
  function actTarget(a) { return a.pane ? "p" + a.pane : a.thread ? "t" + a.thread : a.op; }
  function dropActs(target) {
    Object.keys(acts).forEach(function (k) { if (acts[k].target === target) { delete acts[k]; } });
  }
  function actKey(a) {
    return [a.op, a.pane || "", a.thread || "", a.conv || "", a.done_at || "", a.agent || "", a.path || "", a.name || "", a.kind || "", a.session || "", a.on ? "1" : "0"].join("|");
  }

  // post runs one action. The buttons in lock stay off while it runs.
  function post(a, lock) {
    var key = actKey(a);
    var target = actTarget(a), old = acts[key];
    if (old && Date.now() - old.at > actTTL) { delete acts[key]; old = null; }
    a.act = old ? old.act : act();
    var all = lock ? Array.prototype.slice.call(lock.querySelectorAll("button")) : [];
    var was = all.map(function (b) { return b.disabled; });
    all.forEach(function (b) { b.disabled = true; });
    if (lock) { lock.setAttribute("aria-busy", "true"); }
    return api("api/control/do?id=" + encodeURIComponent(id), a)
      .catch(function (e) {
        var msg = e.message || "The action failed.";
        // no answer from the server, or a server error: it may have run
        if (!e.status || e.status >= 500) {
          return { ok: false, pending: true, message: msg + " The action may still run." };
        }
        if (e.status === 403 && msg.indexOf("/rt") < 0) { msg += " Open the panel again with /rt."; }
        return { ok: false, message: msg };
      })
      .then(function (r) {
        if (lock) { lock.removeAttribute("aria-busy"); }
        all.forEach(function (b, i) { b.disabled = was[i]; });
        if (r.pending) { acts[key] = { act: a.act, at: old ? old.at : Date.now(), target: target }; } else { dropActs(target); delete acts[key]; }
        return r;
      });
  }

  // toast shows a result without blocking the page.
  var toastBox = null;
  function toast(r, extra) {
    if (!toastBox) {
      toastBox = el("div", "toasts");
      document.body.appendChild(toastBox);
    }
    hap(r.pending ? "warning" : r.ok ? "success" : "error");
    var t = el("div", "toast " + (r.pending ? "wait" : r.ok ? "ok" : "bad"));
    t.setAttribute("role", r.ok || r.pending ? "status" : "alert");
    var body = el("div", "tbody");
    body.appendChild(el("div", "", (r.pending ? "⏳ " : r.ok ? "✓ " : "⚠ ") + (r.message || (r.ok ? "Done." : "The action failed."))));
    if (r.pending) { body.appendChild(el("div", "thint", "Tap again to check; it will not run twice.")); }
    if (r.ok && extra) { body.appendChild(el("div", "thint", extra)); }
    t.appendChild(body);
    if (r.link) {
      var go = button("↗ Open", "btn small");
      go.addEventListener("click", function () { openLink(r.link); });
      t.appendChild(go);
    }
    var x = button("✕", "tx", "Dismiss");
    t.appendChild(x);
    function gone() { if (t.parentNode) { t.parentNode.removeChild(t); } }
    x.addEventListener("click", gone);
    toastBox.appendChild(t);
    while (toastBox.children.length > 3) { toastBox.removeChild(toastBox.firstChild); }
    setTimeout(gone, r.ok && !r.link ? 4500 : 9000);
  }

  // goPage opens another Mini App page of the bot; Back returns to the panel.
  function goPage(p) {
    try { if (tg && tg.MainButton) { tg.MainButton.hide(); } } catch (e) { /* none */ }
    location.href = appURL({ p: p, from: "panel" });
  }

  // The kind of a state, for its colour and its filter chip.
  function stateKind(s) {
    s = (s || "").toLowerCase();
    if (s === "waiting for session") { return "other"; }
    if (/^waiting/.test(s)) { return "waiting"; }
    if (/err|fail|stuck|offline|dead|crash/.test(s)) { return "bad"; }
    if (/work|run|busy|think|start/.test(s)) { return "working"; }
    if (/done/.test(s)) { return "done"; }
    if (/idle|ready/.test(s)) { return "idle"; }
    return "other";
  }

  function controlPanel() {
    document.body.classList.remove("fill");
    document.body.classList.add("ctlbody");
    page.className = "ctl";
    page.textContent = "";
    var header = document.querySelector("header.top");
    header.classList.add("stack");
    // The panel draws its own start bar (see .startbar), not Telegram's
    // MainButton: Telegram's bottom bar is see-through on iOS, and the page
    // showed through it dimmed, like a stray dark shape.
    try { if (tg && tg.MainButton) { tg.MainButton.hide(); } } catch (e) { /* none */ }

    // The safe-area values are shared by fixed footers on every page.
    updateSafeArea();

    var state = null, asked = 0, timer = null;
    var tab = params.get("tab") === "board" || params.get("tab") === "automations" ? params.get("tab") : load("rex-tg.panel.tab");
    if (tab !== "new" && tab !== "topics" && tab !== "board" && tab !== "automations") { tab = "agents"; }
    var scrollAt = {}; // the scroll position of each tab
    var filter = "all", query = "";
    var open = {};  // the rows that are expanded, by pane
    var starts = []; // agents being started: { block, label, at }
    var pulse = null; // the pane of a new agent to show
    var cards = {}; // by pane: { sig, el }
    var pinned = Object.create(null);   // the rows on top, by pane
    var sessions = Object.create(null); // by Rex session: { el, panel, name, count }
    var rexTabs = Object.create(null);  // by Rex tab: { el, head, num, name }
    var closed = Object.create(null);   // the sessions that you closed
    String(load("rex-tg.panel.closed") || "").split(" ").forEach(function (k) { if (k) { closed[k] = true; } });
    var sheet = null, newPanel = null;
    var boardFilter = load("rex-tg.panel.board-filter") || "all";
    var boardCards = Object.create(null);
    var boardColumns = Object.create(null), boardEmptyKey = "";
    var boardNoticeText = "", boardCheckingLink = false, refreshError = "";
    var boardRejected = Object.create(null);

    // --- the sticky head: paused banner, tabs, state filters ---
    var panelTabs = el("ui-tabs", "control-tabs");
    panelTabs.setAttribute("default-value", tab);
    var head = el("div", "ctl-head");
    var banner = el("div", "banner", "⏸ Typing is paused. Send /unpause in the chat to allow it again.");
    banner.hidden = true;
    banner.setAttribute("role", "status");
    var seg = el("ui-tabs-list", "segc");
    seg.setAttribute("aria-label", "Panel");
    var tabAgents = document.createElement("button"); tabAgents.type = "button"; tabAgents.textContent = "Agents";
    var tabTopics = document.createElement("button"); tabTopics.type = "button"; tabTopics.textContent = "Topics";
    var tabBoard = document.createElement("button"); tabBoard.type = "button"; tabBoard.textContent = "Board";
    var tabNew = document.createElement("button"); tabNew.type = "button"; tabNew.textContent = "New agent";
    var tabAutomations = document.createElement("button"); tabAutomations.type = "button"; tabAutomations.textContent = "Automations";
    var count = el("span", "cnt", "");
    var tcount = el("span", "cnt", "");
    tabAgents.appendChild(count);
    tabTopics.appendChild(tcount);
    [[tabAgents, "agents"], [tabTopics, "topics"], [tabBoard, "board"], [tabNew, "new"], [tabAutomations, "automations"]].forEach(function (entry) {
      var item = el("ui-tabs-tab", "");
      item.setAttribute("value", entry[1]);
      item.appendChild(entry[0]);
      seg.appendChild(item);
    });
    var chipsRow = el("ui-toggle-group", "schips");
    chipsRow.setAttribute("aria-label", "Filter agents");
    head.appendChild(banner);
    head.appendChild(seg);
    head.appendChild(chipsRow);
    chipsRow.addEventListener("valuechange", function (event) {
      if (event.detail.reason === "imperative") { return; }
      filter = String([].concat(event.detail.value || [])[0] || "all");
      hap("light");
      drawHead();
      drawAgents();
    });
    header.appendChild(head);

    var errBar = el("div", "errbar", "");
    errBar.hidden = true;
    errBar.setAttribute("role", "alert");
    var agentsView = el("div", "view-agents");
    var topicsView = el("div", "view-topics");
    var boardView = el("section", "view-board");
    boardView.hidden = true;
    boardView.setAttribute("aria-label", "Agent Board");
    var newView = el("div", "view-new");
    var automationView = el("section", "view-automations");
    automationView.setAttribute("aria-label", "Automations");
    page.appendChild(errBar);
    var unseen = {};
    [["agents", agentsView], ["topics", topicsView], ["board", boardView], ["new", newView], ["automations", automationView]].forEach(function (entry) {
      var panel = el("ui-tabs-panel", "");
      panel.setAttribute("value", entry[0]);
      unseen[entry[0]] = function () { panel.appendChild(entry[1]); };
      page.appendChild(panel);
    });
    // A tab's content goes into the page when the tab opens for the first time:
    // its components cost time only there.
    function showContent(t) {
      if (unseen[t]) { unseen[t](); delete unseen[t]; }
    }
    showContent(tab);
    var shell = document.getElementById("app-shell");
    shell.insertBefore(panelTabs, header);
    panelTabs.appendChild(header);
    panelTabs.appendChild(page);

    // --- the Automations tab: explicit owner review, no background scripts ---
    var autoHead = el("div", "auto-head");
    autoHead.appendChild(el("h2", "auto-title", "Automations"));
    autoHead.appendChild(el("p", "auto-intro", "Review and manage durable reminders and Pi jobs. Drafts never run until you approve them."));
    var autoFilter = el("ui-toggle-group", "auto-filter");
    autoFilter.setAttribute("aria-label", "Filter automations");
    var autoForm = el("section", "auto-form");
    autoForm.setAttribute("aria-label", "Create or edit an automation");
    var autoFormTitle = el("h3", "auto-form-title", "New draft");
    var autoFormNote = el("p", "auto-form-note", "Only you can enable a draft. Edits return an enabled item to review.");
    var autoName = el("input", "txt");
    autoName.type = "text"; autoName.maxLength = 120; autoName.autocomplete = "off";
    autoName.setAttribute("aria-label", "Automation name");
    var autoAction = uiSelect("sel", "", "Choose an action", [
      { value: "reminder", label: "Reminder (no model call)" },
      { value: "pi", label: "Pi task (text-only, no tools)" }
    ]);
    var autoOrigin = uiSelect("sel", "", "Choose a linked conversation", []);
    var autoTrigger = uiSelect("sel", "", "Choose a trigger", [
      { value: "once", label: "One time" },
      { value: "interval", label: "Every N minutes" },
      { value: "weekdays", label: "Weekdays at a clock time" },
      { value: "event", label: "File ready event" }
    ]);
    autoAction.value = "reminder";
    autoTrigger.value = "once";
    var autoAt = el("input", "txt"); autoAt.type = "datetime-local";
    var autoMinutes = el("input", "txt"); autoMinutes.type = "number"; autoMinutes.min = "1"; autoMinutes.max = "10080"; autoMinutes.value = "60";
    var autoPollMinutes = el("input", "txt"); autoPollMinutes.type = "number"; autoPollMinutes.min = "5"; autoPollMinutes.max = "1440"; autoPollMinutes.value = "5";
    var autoWeekTime = el("input", "txt"); autoWeekTime.type = "time"; autoWeekTime.value = "09:00";
    var autoZone = el("input", "txt"); autoZone.type = "text"; autoZone.autocomplete = "off";
    try { autoZone.value = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"; } catch (e) { autoZone.value = "UTC"; }
    var autoExpires = el("input", "txt"); autoExpires.type = "datetime-local";
    var autoPath = el("input", "txt"); autoPath.type = "text"; autoPath.autocomplete = "off";
    autoPath.placeholder = "Absolute path inside your home folder";
    var autoText = el("textarea", "txt auto-text");
    autoText.maxLength = 4000; autoText.rows = 5;
    autoText.setAttribute("aria-label", "Reminder text or Pi prompt");
    var autoOnceField, autoIntervalField, autoWeekField, autoEventField, autoExpiryField;
    function autoField(label, input) {
      return uiField(label, input, "auto-field");
    }
    autoForm.appendChild(autoFormTitle);
    autoForm.appendChild(autoFormNote);
    autoForm.appendChild(autoField("Name", autoName));
    autoForm.appendChild(autoField("Action", autoAction));
    autoForm.appendChild(autoField("Exact origin", autoOrigin));
    autoForm.appendChild(autoField("Trigger", autoTrigger));
    autoOnceField = autoField("Run at (your local time)", autoAt);
    autoIntervalField = autoField("Interval in minutes", autoMinutes);
    autoWeekField = el("div", "auto-fields");
    autoWeekField.appendChild(autoField("Weekday clock time", autoWeekTime));
    autoWeekField.appendChild(autoField("IANA time zone", autoZone));
    autoEventField = el("div", "auto-fields");
    autoEventField.appendChild(autoField("Ready-record file", autoPath));
    autoEventField.appendChild(autoField("Poll interval (minutes, 5–1440)", autoPollMinutes));
    autoEventField.appendChild(el("p", "auto-form-note", "The file must be inside your home folder and contain JSON like {\"generation\":\"build-42\",\"ready\":true}. Approval records the current value as the baseline."));
    autoExpiryField = autoField("Stop after (required for recurring jobs)", autoExpires);
    [autoOnceField, autoIntervalField, autoWeekField, autoEventField, autoExpiryField].forEach(function (x) { autoForm.appendChild(x); });
    autoForm.appendChild(autoField("Reminder text or Pi prompt", autoText));
    autoForm.appendChild(el("p", "auto-safety", "Pi uses your configured model account. This preset has no tools, extensions, MCP, skills, project files, or saved session. It runs for at most 5 minutes, returns at most 32 KiB, and only one job runs at a time. The reviewed prompt is the task input; Pi's system instructions still apply. Provider charges may apply."));
    var autoFormActions = el("div", "auto-actions");
    var autoSave = button("Save draft for review", "btn");
    var autoCancel = button("Cancel edit", "btn small");
    autoCancel.hidden = true;
    autoFormActions.appendChild(autoSave); autoFormActions.appendChild(autoCancel);
    autoForm.appendChild(autoFormActions);
    var autoList = el("div", "auto-list");
    automationView.appendChild(autoHead);
    automationView.appendChild(autoFilter);
    automationView.appendChild(autoForm);
    automationView.appendChild(autoList);
    var autoEdit = null, autoFilterValue = "all", autoListKey = null;
    var autoAtLabel = autoOnceField.firstChild;
    var autoOriginTopics = [];
    function autoLocalValue(date) {
      var local = new Date(date.getTime() - date.getTimezoneOffset() * 60000);
      return local.toISOString().slice(0, 16);
    }
    function autoDate(value) {
      var d = value ? new Date(value) : null;
      return d && !isNaN(d.getTime()) ? d.toLocaleString() : "not set";
    }
    function autoSetOptions(select, rows, selected, placeholder) {
      select.setAttribute("placeholder", placeholder);
      setUISelectItems(select, rows.map(function (row) { return { value: row.value, label: row.label }; }));
      var exists = rows.some(function (row) { return row.value === selected; });
      select.value = exists ? selected : rows.length ? rows[0].value : null;
    }
    function autoOriginKey(thread, conv, runtime) { return String(thread) + ":" + String(conv) + ":" + runtime; }
    function autoFillOrigins(preferred) {
      var selected = preferred || autoOrigin.value;
      var rows = [];
      autoOriginTopics = [];
      (state && state.topics || []).forEach(function (t) {
        if (!t.thread || !t.conv || !t.runtime) { return; }
        if (autoAction.value === "pi" && t.runtime !== "pi") { return; }
        var key = autoOriginKey(t.thread, t.conv, t.runtime);
        rows.push({ value: key, label: (t.name || t.agent || "Topic") + " · " + t.runtime + " · " + (t.status || "linked") });
        autoOriginTopics.push(t);
      });
      if (autoEdit) {
        var found = rows.some(function (r) { return r.value === autoOriginKey(autoEdit.thread, autoEdit.origin, autoEdit.runtime); });
        if (!found && (autoAction.value !== "pi" || autoEdit.runtime === "pi")) {
          rows.unshift({ value: autoOriginKey(autoEdit.thread, autoEdit.origin, autoEdit.runtime),
            label: "Original conversation " + autoEdit.origin + " · results stay in Panel if its topic changed" });
        }
      }
      autoSetOptions(autoOrigin, rows, selected, "Choose a linked conversation");
    }
    function autoUpdateFields() {
      var kind = autoTrigger.value;
      if (autoAction.value === "reminder" && kind === "event") { autoTrigger.value = "once"; kind = "once"; }
      autoOnceField.hidden = kind !== "once" && kind !== "interval";
      autoIntervalField.hidden = kind !== "interval";
      autoWeekField.hidden = kind !== "weekdays";
      autoEventField.hidden = kind !== "event";
      autoExpiryField.hidden = kind === "once";
      autoMinutes.min = "1"; autoMinutes.max = "10080";
      autoPollMinutes.min = "5"; autoPollMinutes.max = "1440";
      if (kind === "event" && autoAction.value !== "pi") { autoAction.value = "pi"; autoFillOrigins(); }
      autoAtLabel.textContent = kind === "interval" ? "First run (your local time)" : "Run at (your local time)";
    }
    autoAction.addEventListener("valuechange", function (event) {
      if (event.detail.reason === "imperative") { return; }
      autoFillOrigins(); autoUpdateFields();
    });
    autoTrigger.addEventListener("valuechange", function (event) {
      if (event.detail.reason === "imperative") { return; }
      autoUpdateFields();
    });
    autoSave.addEventListener("click", function () {
      var picked = (autoOrigin.value || "").split(":");
      if (picked.length !== 3 || !picked[0] || !picked[1] || !picked[2]) { toast({ ok: false, message: "Choose an exact origin conversation." }); return; }
      var kind = autoTrigger.value, trigger = { kind: kind }, expires = "";
      if (kind === "once" || kind === "interval") {
        var at = new Date(autoAt.value);
        if (isNaN(at.getTime())) { toast({ ok: false, message: "Choose a valid date and time." }); return; }
        trigger.at = at.toISOString();
      }
      if (kind === "interval") { trigger.minutes = Number(autoMinutes.value); }
      if (kind === "event") { trigger.minutes = Number(autoPollMinutes.value); }
      if (kind === "weekdays") {
        var clock = autoWeekTime.value.split(":");
        trigger.zone = autoZone.value.trim(); trigger.hour = Number(clock[0]); trigger.minute = Number(clock[1]);
      }
      if (kind === "event") { trigger.source = "file-ready"; }
      if (kind !== "once") {
        var exp = new Date(autoExpires.value);
        if (isNaN(exp.getTime())) { toast({ ok: false, message: "Choose an expiry for this recurring automation." }); return; }
        expires = exp.toISOString();
      }
      var watchPath = autoPath.value.trim();
      if (watchPath.indexOf("~/") === 0 && state && state.home && state.home.path) { watchPath = state.home.path + watchPath.slice(1); }
      var def = {
        id: autoEdit ? autoEdit.id : "auto-" + act(), revision: autoEdit ? autoEdit.revision : 0,
        thread: Number(picked[0]), origin: Number(picked[1]), runtime: picked[2],
        name: autoName.value.trim(), action: autoAction.value, text: autoText.value,
        trigger: trigger, expires: expires || undefined,
        preset: autoAction.value === "pi" ? "pi-text-v1" : undefined,
        watch_path: kind === "event" ? watchPath : undefined
      };
      post({ op: "automation_save", automation: def }, autoForm).then(function (r) {
        toast(r);
        if (r.ok && !r.pending) { autoClearForm(); refresh(); }
      });
    });
    autoCancel.addEventListener("click", function () { autoClearForm(); });
    function autoClearForm() {
      autoEdit = null;
      autoFormTitle.textContent = "New draft";
      autoFormNote.textContent = "Only you can enable a draft. Edits return an enabled item to review.";
      autoSave.textContent = "Save draft for review";
      autoCancel.hidden = true;
      autoName.value = ""; autoAction.value = "reminder"; autoTrigger.value = "once";
      autoAt.value = autoLocalValue(new Date(Date.now() + 60 * 60 * 1000));
      autoMinutes.value = "60"; autoPollMinutes.value = "5"; autoWeekTime.value = "09:00";
      autoExpires.value = autoLocalValue(new Date(Date.now() + 14 * 24 * 60 * 60 * 1000));
      autoPath.value = ""; autoText.value = "";
      autoFillOrigins(""); autoUpdateFields();
    }
    autoClearForm();
    function autoEditDefinition(def) {
      autoEdit = def;
      autoFormTitle.textContent = "Edit draft";
      autoFormNote.textContent = "Saving changes stops future triggers and returns this item to review. A run already in progress may finish.";
      autoSave.textContent = "Save changes for review";
      autoCancel.hidden = false;
      autoName.value = def.name || "";
      autoAction.value = def.action || "reminder";
      autoTrigger.value = def.trigger.kind || "once";
      autoAt.value = def.trigger.at ? autoLocalValue(new Date(def.trigger.at)) : autoLocalValue(new Date(Date.now() + 60 * 60 * 1000));
      if (def.trigger.kind === "event") { autoPollMinutes.value = String(def.trigger.minutes || 5); }
      else { autoMinutes.value = String(def.trigger.minutes || 60); }
      autoWeekTime.value = String(def.trigger.hour || 0).padStart(2, "0") + ":" + String(def.trigger.minute || 0).padStart(2, "0");
      autoZone.value = def.trigger.zone || autoZone.value;
      autoExpires.value = def.expires ? autoLocalValue(new Date(def.expires)) : autoLocalValue(new Date(Date.now() + 14 * 24 * 60 * 60 * 1000));
      autoPath.value = def.watch_path || ""; autoText.value = def.text || "";
      autoFillOrigins(autoOriginKey(def.thread, def.origin, def.runtime)); autoUpdateFields();
      automationView.scrollIntoView({ behavior: "smooth", block: "start" });
      autoName.focus();
    }
    function autoTriggerSummary(def) {
      var t = def.trigger || {};
      if (t.kind === "once") { return "Once · " + autoDate(t.at); }
      if (t.kind === "interval") { return "Every " + t.minutes + " min · first " + autoDate(t.at); }
      if (t.kind === "weekdays") { return "Weekdays " + String(t.hour).padStart(2, "0") + ":" + String(t.minute).padStart(2, "0") + " · " + t.zone; }
      if (t.kind === "event") { return "File ready · poll " + t.minutes + " min · " + (def.watch_path || ""); }
      return "Unknown trigger";
    }
    function autoStatus(stateName) {
      return ({ draft: "Needs review", active: "Active", paused: "Paused", finished: "Finished", deleted: "Deleted", resolved: "Reviewed · no retry" })[stateName] || stateName || "Unknown";
    }
    function autoFilterList() {
      autoFilter.textContent = "";
      [["all", "All"], ["draft", "Needs review"], ["active", "Active"], ["paused", "Paused"], ["finished", "Finished"]].forEach(function (x) {
        var toggle = el("ui-toggle", "");
        toggle.setAttribute("value", x[0]);
        var b = document.createElement("button");
        b.type = "button";
        b.className = "chip";
        b.textContent = x[1];
        toggle.appendChild(b);
        autoFilter.appendChild(toggle);
      });
      autoFilter.value = [autoFilterValue];
    }
    autoFilter.addEventListener("valuechange", function (event) {
      if (event.detail.reason === "imperative") { return; }
      autoFilterValue = event.detail.value && event.detail.value.length ? event.detail.value[0] : "all";
      drawAutomations();
    });
    autoFilterList();
    function drawAutomations() {
      if (!automationView || automationView.hidden) { return; }
      autoFillOrigins();
      if (!state) {
        autoListKey = null;
        autoList.textContent = "";
        autoList.appendChild(el("p", "empty", "Loading automations…"));
        return;
      }
      var items = (state.automations || []).filter(function (x) {
        return autoFilterValue === "all" || x.definition.state === autoFilterValue;
      });
      // Polling must not close an unchanged review or steal Timeline focus.
      var listKey = JSON.stringify([autoFilterValue, items]);
      if (listKey === autoListKey) { return; }
      autoListKey = listKey;
      autoList.textContent = "";
      if (!items.length) {
        autoList.appendChild(el("p", "empty", autoFilterValue === "all" ? "No automations yet. Create a draft above." : "No automations in this group."));
        return;
      }
      items.forEach(function (item) {
        var def = item.definition, row = el("article", "auto-card");
        var title = el("div", "auto-card-head");
        title.appendChild(el("h3", "auto-card-title", def.name));
        title.appendChild(el("span", "auto-state", autoStatus(def.state)));
        row.appendChild(title);
        row.appendChild(el("p", "auto-meta", (def.action === "pi" ? "Pi · text-only, no tools" : "Reminder · no model call") + " · " + autoTriggerSummary(def)));
        row.appendChild(el("p", "auto-meta", "Origin conversation " + def.origin + " · topic " + def.thread + " · expires " + (def.expires ? autoDate(def.expires) : "after this run")));
        var review = el("details", "auto-details");
        review.appendChild(el("summary", "", "Review exact prompt and delivery"));
        review.appendChild(el("p", "auto-prompt", def.text));
        review.appendChild(el("p", "auto-safety", def.action === "pi" ? "This prompt is the task input; Pi's system instructions still apply. No workspace files or tools are available. Results are stored for the exact origin; a relinked topic does not receive them." : "This reminder is stored and posted only to the exact originating conversation. It does not start an agent turn."));
        var runRecords = [];
        if (item.lastRun) {
          var unknownOutcome = item.lastRun.state === "unknown";
          runRecords.push({
            run: item.lastRun,
            title: unknownOutcome ? "Unresolved unknown outcome" : "Latest recorded outcome: " + autoStatus(item.lastRun.state),
            description: unknownOutcome ? "This occurrence may already have run. It will not be retried automatically." : item.lastRun.result || "No result text was stored."
          });
        }
        if (item.unknownRun && (!item.lastRun || item.unknownRun.id !== item.lastRun.id)) {
          runRecords.push({ run: item.unknownRun, title: "Unresolved unknown outcome", description: "This occurrence may already have run. It will not be retried automatically." });
        }
        if (runRecords.length) {
          runRecords.sort(function (a, b) { return new Date(a.run.started).getTime() - new Date(b.run.started).getTime(); });
          review.appendChild(el("p", "auto-run-records-label", "Available run records · not a full history."));
          var timeline = el("ui-timeline", "auto-run-timeline");
          timeline.setAttribute("aria-label", "Available automation run records, not a full history");
          runRecords.forEach(function (record, index) {
            var run = record.run, event = el("ui-timeline-item", "");
            event.setAttribute("value", String(run.id || "run-" + index));
            event.appendChild(el("ui-timeline-marker", ""));
            event.appendChild(el("ui-timeline-connector", ""));
            event.appendChild(el("ui-timeline-title", "", record.title));
            var time = el("ui-timeline-time", ""), date = el("time", "", autoDate(run.started));
            var started = new Date(run.started);
            if (!isNaN(started.getTime())) { date.setAttribute("datetime", started.toISOString()); }
            time.appendChild(date);
            event.appendChild(time);
            event.appendChild(el("ui-timeline-description", "", record.description));
            timeline.appendChild(event);
          });
          review.appendChild(timeline);
        } else { review.appendChild(el("p", "auto-run", "No runs yet.")); }
        var actions = el("div", "auto-actions");
        if (def.state === "draft" || def.state === "paused") {
          var enable = button(def.state === "paused" ? "Resume" : "Approve & enable", "btn small");
          enable.addEventListener("click", function () {
            confirmAsk({ title: def.state === "paused" ? "Resume automation?" : "Approve this automation?",
              message: autoTriggerSummary(def) + "\nOrigin conversation " + def.origin + ".\n" +
                (def.action === "pi" ? "Pi has no tools; this prompt is its task input. Pi's system instructions still apply. Your configured model account may incur provider charges.\n\nPrompt: " : "Reminder text: ") + def.text,
              ok: def.state === "paused" ? "Resume" : "Approve" }, function () {
              post({ op: "automation_enable", automation_id: def.id, revision: def.revision }, row).then(function (r) { toast(r); refresh(); });
            });
          });
          actions.appendChild(enable);
        }
        if (item.unknownRun) {
          var resolveUnknown = button("Acknowledge unknown (no retry)", "btn small");
          resolveUnknown.addEventListener("click", function () {
            confirmAsk({ title: "Acknowledge unknown outcome?", message: "This occurrence may already have run. This action will not retry it. Later occurrences may run after you acknowledge the uncertainty.", ok: "Acknowledge" }, function () {
              post({ op: "automation_resolve", automation_id: def.id, revision: def.revision, run_id: item.unknownRun.id }, row).then(function (r) { toast(r); refresh(); });
            });
          });
          actions.appendChild(resolveUnknown);
        }
        if (def.state === "active") {
          var pause = button("Pause", "btn small");
          pause.addEventListener("click", function () {
            post({ op: "automation_pause", automation_id: def.id, revision: def.revision }, row).then(function (r) { toast(r); refresh(); });
          });
          actions.appendChild(pause);
        }
        if (def.state !== "deleted") {
          var edit = button("Edit", "btn small");
          edit.addEventListener("click", function () { autoEditDefinition(def); });
          actions.appendChild(edit);
          var del = button("Delete", "btn small danger");
          del.addEventListener("click", function () {
            confirmAsk({ title: "Delete automation?", message: "Future triggers stop. A run already in progress may finish; its external effects cannot be undone.", ok: "Delete", danger: true }, function () {
              post({ op: "automation_delete", automation_id: def.id, revision: def.revision }, row).then(function (r) { toast(r); refresh(); });
            });
          });
          actions.appendChild(del);
        }
        review.appendChild(actions);
        row.appendChild(review);
        autoList.appendChild(row);
      });
    }

    // --- the Agents tab: tools, then the list ---
    var tools = el("div", "tools2");
    var search = el("input", "txt");
    search.type = "search";
    search.placeholder = "Search title, folder, tab or session";
    search.setAttribute("aria-label", "Search agents");
    search.autocomplete = "off";
    tools.appendChild(search);
    var agentsRefresh = menuItem(refreshIcon, "Refresh", function () { hap("light"); refresh(); });
    var cardsBox = el("div", "cards");
    var foot = el("div", "foot", "");
    agentsView.appendChild(tools);
    agentsView.appendChild(cardsBox);
    agentsView.appendChild(foot);
    // the first look: grey blocks until the state arrives
    for (var i = 0; i < 3; i++) { cardsBox.appendChild(el("div", "skel card-skel")); }

    search.addEventListener("input", function () { query = search.value.trim().toLowerCase(); drawAgents(); });

    // --- the Board tab: one linked session in one Rex-state column ---
    var boardHead = el("div", "board-head");
    var boardHeading = el("div", "board-heading");
    var boardTitleHeading = el("h2", "board-title", "Agent Board");
    boardTitleHeading.tabIndex = -1;
    boardHeading.appendChild(boardTitleHeading);
    var boardBrowser = menuItem(openIcon, "Open in browser", function () {
      if (!tg || !keyMode) { return; }
      // Use the same keyed Panel, without copying any Telegram URL fragment.
      var url = new URL(location.origin);
      url.pathname = location.pathname;
      url.searchParams.set("p", id);
      url.searchParams.set("tab", "board");
      url.searchParams.set("k", key);
      if (typeof tg.openLink === "function") {
        try { tg.openLink(url.href); return; } catch (e) { /* use the browser fallback */ }
      }
      window.open(url.href, "_blank", "noopener,noreferrer");
    });
    boardHead.appendChild(boardHeading);
    boardHead.appendChild(el("p", "board-subtitle", "Open a linked conversation or send a prompt. Waiting needs your input. Done moves to Idle when you open Annotate."));
    var boardFilterField = el("ui-field", "board-filter-field");
    var boardFilterLabel = el("ui-field-label", "board-filter-label", "Filter by status");
    var boardFilterRoot = el("ui-radio-group", "board-filter");
    boardFilterField.appendChild(boardFilterLabel);
    boardFilterField.appendChild(boardFilterRoot);
    var boardNotice = el("div", "board-message", "");
    boardNotice.hidden = true;
    boardNotice.setAttribute("role", "alert");
    boardNotice.setAttribute("aria-live", "assertive");
    var boardUpdate = el("div", "board-update");
    var boardUpdateText = el("span", "board-update-text", "Loading Board…");
    boardUpdateText.setAttribute("role", "status");
    var boardProgress = el("ui-progress", "board-progress");
    boardProgress.setAttribute("aria-label", "Refreshing Board");
    boardProgress.appendChild(el("ui-progress-track", ""));
    boardProgress.firstChild.appendChild(el("ui-progress-indicator", ""));
    boardProgress.hidden = true;
    var boardRetry = button("Try again", "btn small");
    boardRetry.hidden = true;
    boardRetry.addEventListener("click", function () {
      if (boardRetry.getAttribute("aria-disabled") !== "true") { refresh(true); }
    });
    boardUpdate.appendChild(boardUpdateText);
    boardUpdate.appendChild(boardProgress);
    boardUpdate.appendChild(boardRetry);
    var boardGrid = el("div", "board-grid");
    var boardEmpty = el("div", "empty");
    boardEmpty.hidden = true;
    var boardFoot = el("div", "foot", "");
    boardView.appendChild(boardHead);
    boardView.appendChild(boardFilterField);
    boardView.appendChild(boardNotice);
    boardView.appendChild(boardUpdate);
    boardView.appendChild(boardGrid);
    boardView.appendChild(boardEmpty);
    boardView.appendChild(boardFoot);

    var commandDialog = el("ui-dialog", "command-dialog-root");
    var commandTrigger = el("ui-dialog-trigger", "");
    commandTrigger.setAttribute("shortcut", "mod+k");
    var commandButton = document.createElement("button");
    commandButton.type = "button";
    commandButton.className = "command-launcher";
    commandButton.setAttribute("aria-label", "Search agents, topics and views");
    commandButton.appendChild(document.createTextNode("Search"));
    var commandShortcut = el("ui-dialog-shortcut", "command-shortcut");
    commandButton.appendChild(commandShortcut);
    commandTrigger.appendChild(commandButton);
    var commandBackdrop = el("ui-dialog-backdrop", "command-dialog-backdrop");
    commandBackdrop.hidden = true;
    var commandContent = el("ui-dialog-content", "command-dialog-content");
    commandContent.setAttribute("initial-focus", "#panel-command-input");
    commandContent.setAttribute("keep-mounted", "");
    commandContent.hidden = true;
    commandContent.appendChild(el("ui-dialog-title", "command-dialog-title", "Find an agent or view"));
    commandContent.appendChild(el("ui-dialog-description", "command-dialog-description", "Navigation only. Selecting a session focuses its card; it does not open, reconnect or send."));
    var commandRoot = el("ui-command", "command-root");
    var commandInputWrap = el("ui-command-input", "command-input");
    var commandInput = document.createElement("input");
    commandInput.id = "panel-command-input";
    commandInput.type = "search";
    commandInput.setAttribute("aria-label", "Search agents, topics and views");
    commandInput.placeholder = "Search agents, topics or views…";
    commandInputWrap.appendChild(commandInput);
    var commandEmpty = el("ui-command-empty", "command-empty", "No matching agents or views.");
    var commandList = el("ui-command-list", "command-list");
    var commandNavigation = el("ui-command-group", "");
    commandNavigation.appendChild(el("ui-command-group-label", "", "Views"));
    var commandSessions = el("ui-command-group", "");
    commandSessions.appendChild(el("ui-command-group-label", "", "Agents and linked sessions"));
    commandList.appendChild(commandNavigation);
    commandList.appendChild(el("ui-command-separator", ""));
    commandList.appendChild(commandSessions);
    commandRoot.appendChild(commandInputWrap);
    commandRoot.appendChild(commandEmpty);
    commandRoot.appendChild(commandList);
    commandContent.appendChild(commandRoot);
    commandDialog.appendChild(commandTrigger);
    commandDialog.appendChild(commandBackdrop);
    commandDialog.appendChild(commandContent);
    header.insertBefore(commandDialog, header.querySelector(".tools"));

    var boardPromptDialog = el("ui-dialog", "board-prompt-dialog");
    boardPromptDialog.setAttribute("presentation", "auto");
    var boardPromptBackdrop = el("ui-dialog-backdrop", "board-prompt-backdrop");
    boardPromptBackdrop.hidden = true;
    var boardPromptContent = el("ui-dialog-content", "board-prompt-content");
    boardPromptContent.setAttribute("initial-focus", "#board-prompt-text");
    boardPromptContent.setAttribute("keep-mounted", "");
    boardPromptContent.hidden = true;
    boardPromptContent.appendChild(el("ui-dialog-title", "board-prompt-title", "Send a prompt"));
    boardPromptContent.appendChild(el("ui-dialog-description", "board-prompt-description", "This message goes to the exact topic and conversation linked to this session."));
    var boardPromptTarget = el("p", "board-prompt-target", "");
    boardPromptContent.appendChild(boardPromptTarget);
    var boardPromptForm = el("form", "board-prompt-form");
    var boardPromptField = el("ui-field", "board-prompt-field");
    boardPromptField.appendChild(el("ui-field-label", "", "Prompt"));
    var boardPromptControl = el("ui-textarea", "board-prompt-control");
    boardPromptControl.setAttribute("auto-resize", "");
    boardPromptControl.setAttribute("submit-shortcut", "mod+enter");
    var boardPromptText = el("textarea", "board-prompt-text");
    controlElement(boardPromptText).id = "board-prompt-text";
    boardPromptText.rows = 6;
    boardPromptText.maxLength = 16000;
    boardPromptText.placeholder = "What should the agent do?";
    boardPromptText.setAttribute("autocapitalize", "sentences");
    boardPromptControl.appendChild(boardPromptText);
    boardPromptField.appendChild(boardPromptControl);
    boardPromptField.appendChild(el("ui-field-description", "", "Up to 16,000 bytes. Press Command+Enter or Control+Enter to send."));
    boardPromptForm.appendChild(boardPromptField);
    var boardPromptStatus = el("p", "board-prompt-status", "");
    boardPromptStatus.setAttribute("role", "status");
    boardPromptStatus.setAttribute("aria-live", "polite");
    boardPromptForm.appendChild(boardPromptStatus);
    var boardPromptActions = el("div", "board-prompt-actions");
    var boardPromptSend = button("Send prompt", "btn primary");
    boardPromptSend.setAttribute("data-agent-confirm", "Sends this prompt to the exact linked session.");
    boardPromptSend.type = "submit";
    var boardPromptClose = el("ui-dialog-close", "board-prompt-close");
    var boardPromptCancel = button("Cancel", "btn");
    boardPromptCancel.type = "button";
    boardPromptClose.appendChild(boardPromptCancel);
    boardPromptActions.appendChild(boardPromptClose);
    boardPromptActions.appendChild(boardPromptSend);
    boardPromptForm.appendChild(boardPromptActions);
    boardPromptContent.appendChild(boardPromptForm);
    boardPromptDialog.appendChild(boardPromptBackdrop);
    boardPromptDialog.appendChild(boardPromptContent);
    boardView.appendChild(boardPromptDialog);

    var boardFilterOptions = [
      { value: "all", label: "All" },
      { value: "working", label: "Working" },
      { value: "waiting", label: "Waiting" },
      { value: "idle", label: "Idle" },
      { value: "done", label: "Done" },
      { value: "attention", label: "Needs attention" }
    ];
    if (!boardFilterOptions.some(function (option) { return option.value === boardFilter; })) { boardFilter = "all"; }
    boardFilterRoot.setAttribute("default-value", boardFilter);
    boardFilterRoot.setAttribute("name", "board-status");
    boardFilterOptions.forEach(function (option) {
      var label = el("label", "board-filter-item");
      var radio = el("ui-radio", "");
      radio.setAttribute("value", option.value);
      radio.appendChild(el("ui-radio-indicator", ""));
      label.appendChild(radio);
      label.appendChild(document.createTextNode(option.label));
      boardFilterRoot.appendChild(label);
    });
    if (boardFilterRoot.api && boardFilterRoot.api.setValue) { boardFilterRoot.api.setValue(boardFilter); }
    boardFilterRoot.addEventListener("valuechange", function (event) {
      var value = event.detail.value;
      if (boardFilterOptions.some(function (option) { return option.value === value; })) {
        boardFilter = value;
        save("rex-tg.panel.board-filter", value === "all" ? null : value);
        drawBoard();
      }
    });
    var boardGroupOrder = ["working", "waiting", "idle", "done", "attention"];
    var boardGroupLabel = {
      working: "Working", waiting: "Waiting", idle: "Idle", done: "Done", attention: "Needs attention"
    };
    var boardStateValues = ["working", "blocked", "idle", "done"];
    function setBoardNotice(message) {
      boardNoticeText = message || "";
      boardNotice.textContent = boardNoticeText;
      boardNotice.hidden = !boardNoticeText;
    }
    function exactBoardID(value) {
      if (typeof value === "string") { return /^[1-9][0-9]*$/.test(value) ? value : ""; }
      if (typeof value === "number" && isFinite(value) && Math.floor(value) === value && value > 0 && value <= 9007199254740991) {
        return String(value);
      }
      return "";
    }
    function boardPair(agent) {
      var topic = agent && agent.topic;
      if (!topic) { return null; }
      var thread = exactBoardID(topic.thread), conv = exactBoardID(topic.conv);
      return thread && conv ? { key: thread + ":" + conv, thread: thread, conv: conv } : null;
    }
    function boardAgents() {
      var found = [], seen = Object.create(null);
      (state && state.agents || []).forEach(function (agent) {
        var pair = boardPair(agent);
        if (!pair || seen[pair.key]) { return; }
        seen[pair.key] = true;
        found.push(agent);
      });
      return found;
    }
    function commandItem(parent, value, label) {
      var item = el("ui-command-item", "");
      item.setAttribute("value", value);
      item.textContent = label;
      parent.appendChild(item);
      return item;
    }
    function rebuildCommands() {
      commandNavigation.textContent = "";
      commandNavigation.appendChild(el("ui-command-group-label", "", "Views"));
      commandItem(commandNavigation, "tab:agents", "Agents");
      commandItem(commandNavigation, "tab:topics", "Topics");
      commandItem(commandNavigation, "tab:board", "Agent Board");
      commandSessions.textContent = "";
      commandSessions.appendChild(el("ui-command-group-label", "", "Agents and linked sessions"));
      (state && state.agents || []).forEach(function (agent) {
        if (!agent.pane) { return; }
        var name = agent.name || ("Pane " + agent.pane);
        commandItem(commandSessions, "agent:" + String(agent.pane), name + " · " + (agent.agent || "agent") + " · " + placeText(agent));
      });
      boardAgents().forEach(function (agent) {
        var pair = boardPair(agent);
        commandItem(commandSessions, "session:" + pair.key,
          boardTitle(agent) + " · " + (agent.agent || "agent") + " · topic " + pair.thread + "/" + pair.conv);
      });
    }
    commandDialog.addEventListener("openchange", function (event) {
      if (event.detail.value) {
        commandInput.value = "";
        rebuildCommands();
      }
    });
    commandRoot.addEventListener("action", function (event) {
      var value = String(event.detail.value || "");
      commandDialog.open = false;
      if (value.indexOf("tab:") === 0) {
        setTab(value.slice(4));
        return;
      }
      if (value.indexOf("agent:") === 0) {
        var pane = value.slice(6), agent = (state && state.agents || []).filter(function (row) { return String(row.pane) === pane; })[0];
        if (!agent) { toast({ ok: false, message: "This agent is no longer in the loaded list. Refresh and search again." }); return; }
        showAll();
        reveal(agent);
        setTab("agents");
        drawHead();
        drawAgents();
        window.requestAnimationFrame(function () {
          var card = cards[pane] && cards[pane].el;
          if (card && card.isConnected) { card.scrollIntoView({ block: "center" }); var trigger = card.querySelector(".rowmain"); if (trigger) { trigger.focus({ preventScroll: true }); } }
        });
        return;
      }
      if (value.indexOf("session:") === 0) {
        var key = value.slice(8);
        refresh(true).then(function () {
          var stillLinked = !refreshError && boardAgents().some(function (agent) { var pair = boardPair(agent); return pair && pair.key === key; });
          if (!stillLinked) {
            setTab("board");
            setBoardNotice("This session link changed or could not be verified. Refresh the Board and choose the current card.");
            return;
          }
          boardFilter = "all";
          save("rex-tg.panel.board-filter", null);
          boardFilterRoot.value = "all";
          setBoardNotice("");
          setTab("board");
          drawBoard();
          window.requestAnimationFrame(function () {
            var entry = boardCards[key];
            if (!entry || !boardGrid.contains(entry.el)) { return; }
            entry.el.scrollIntoView({ block: "center" });
            entry.el.focus({ preventScroll: true });
          });
        });
      }
    });
    function boardStatus(agent) {
      var raw = typeof agent.rexState === "string" ? agent.rexState : "";
      if (raw === "blocked") { return "waiting"; }
      if (raw === "done" && agent.doneSeen === true) { return "idle"; }
      return boardStateValues.indexOf(raw) >= 0 ? raw : "attention";
    }
    function boardStatusText(agent) {
      var raw = typeof agent.rexState === "string" ? agent.rexState : "";
      if (raw === "blocked") { return "Waiting"; }
      if (raw === "done" && agent.doneSeen === true) { return "Idle"; }
      if (raw === "") { return "State unavailable"; }
      if (raw === "unknown") { return "Unknown"; }
      if (raw === "error") { return "Error"; }
      if (boardStateValues.indexOf(raw) >= 0) { return raw.charAt(0).toUpperCase() + raw.slice(1); }
      return "Unrecognized: " + raw;
    }
    function boardTitle(agent) {
      return (agent.topic && agent.topic.name) || agent.title || "Topic " + exactBoardID(agent.topic.thread);
    }
    function pendingBoardReturn() {
      try { return JSON.parse(sessionStorage.getItem("rex-tg.panel.board-return") || "null"); } catch (e) { return null; }
    }
    function boardCard(agent, pair) {
      var status = boardStatus(agent), titleText = boardTitle(agent);
      var signature = JSON.stringify([pair.thread, pair.conv, titleText, agent.title, agent.agent, agent.folder, agent.pane, agent.label, agent.block, agent.rexState, status, agent.doneAt, agent.doneSeen]);
      var entry = boardCards[pair.key];
      if (entry && entry.el.getAttribute("aria-busy") === "true") {
        if (!pendingBoardReturn()) { return entry.el; }
        entry.el.removeAttribute("aria-busy");
      }
      if (!entry) {
        var card = el("div", "board-card");
        card.id = "board-session-" + pair.thread + "-" + pair.conv;
        card.tabIndex = -1;
        card.setAttribute("role", "group");
        card.setAttribute("data-board-pair", pair.key);
        var name = el("span", "board-card-name");
        var title = el("span", "board-card-title");
        var rex = el("span", "board-card-rex");
        var meta = el("span", "board-card-meta");
        var runtime = el("span", "board-card-agent");
        var folder = el("span", "board-card-folder");
        var stateLabel = el("span", "board-card-state");
        var actions = el("div", "board-card-actions");
        var peek = button("👁 Peek", "btn small");
        peek.type = "button";
        peek.setAttribute("data-board-action", "peek");
        var annotate = button("Annotate", "btn small");
        annotate.type = "button";
        annotate.setAttribute("data-board-action", "annotate");
        var prompt = button("Prompt", "btn small primary");
        prompt.type = "button";
        prompt.setAttribute("data-board-action", "prompt");
        entry = { signature: "", el: card, name: name, title: title, rex: rex, runtime: runtime, folder: folder, state: stateLabel, peek: peek, annotate: annotate, prompt: prompt, agent: agent, pair: pair };
        peek.addEventListener("click", function () {
          var current = entry.agent, currentPair = entry.pair;
          peekSheet(boardTitle(current), topicIdentity(current),
            current.agent, boardStatusText(current), { thread: currentPair.thread, conv: currentPair.conv, link: current.topic && current.topic.link });
        });
        annotate.addEventListener("click", function () { launchBoardCard(entry.agent, entry.pair, card); });
        prompt.addEventListener("click", function () { openBoardPrompt(entry.agent, entry.pair); });
        meta.appendChild(runtime);
        actions.appendChild(peek);
        actions.appendChild(annotate);
        actions.appendChild(prompt);
        card.appendChild(name);
        card.appendChild(title);
        card.appendChild(rex);
        card.appendChild(meta);
        card.appendChild(folder);
        card.appendChild(stateLabel);
        card.appendChild(actions);
        boardCards[pair.key] = entry;
      }
      entry.agent = agent;
      entry.pair = pair;
      // Busy and rejected states can change without a new display signature.
      entry.peek.disabled = !!boardRejected[pair.key];
      entry.annotate.disabled = !!boardRejected[pair.key];
      entry.prompt.disabled = !!boardRejected[pair.key];
      if (entry.signature === signature) { return entry.el; }
      entry.el.className = "board-card board-tone-" + status;
      entry.el.id = "board-session-" + pair.thread + "-" + pair.conv;
      entry.el.setAttribute("data-board-thread", pair.thread);
      entry.el.setAttribute("data-board-conv", pair.conv);
      entry.el.setAttribute("data-board-status", status);
      var rexText = topicIdentity(agent);
      entry.el.setAttribute("aria-label", titleText + "; " + rexText + "; " + (agent.agent || "agent unavailable") + "; " + (agent.folder || "folder unavailable") + "; " + boardStatusText(agent));
      entry.name.textContent = titleText;
      entry.title.textContent = agent.title || "";
      entry.title.hidden = !agent.title || agent.title === titleText;
      entry.rex.textContent = rexText;
      entry.peek.setAttribute("data-board-pair", pair.key);
      entry.peek.setAttribute("aria-label", "Peek conversation for " + titleText);
      entry.runtime.textContent = agent.agent || "Agent unavailable";
      entry.folder.textContent = agent.folder || "Folder unavailable";
      entry.state.textContent = boardStatusText(agent);
      entry.annotate.setAttribute("data-board-pair", pair.key);
      entry.annotate.setAttribute("aria-label", "Open Annotate for " + titleText);
      entry.prompt.setAttribute("data-board-pair", pair.key);
      entry.prompt.setAttribute("aria-label", "Send a prompt to " + titleText);
      entry.signature = signature;
      return entry.el;
    }
    function drawBoard() {
      if (!state) { return; }
      var focused = null, active = document.activeElement;
      if (boardView.contains(active)) {
        var focusedCard = active.closest(".board-card[data-board-pair]");
        if (focusedCard) {
          var focusedAction = active.closest("[data-board-action]");
          focused = { pair: focusedCard.getAttribute("data-board-pair"), action: focusedAction && focusedAction.getAttribute("data-board-action"), card: focusedCard };
        }
      }
      var linked = boardAgents();
      var seen = Object.create(null), groups = Object.create(null), neededColumns = Object.create(null), neededCards = Object.create(null);
      boardGroupOrder.forEach(function (key) { groups[key] = []; });
      linked.forEach(function (agent) {
        var pair = boardPair(agent), status = boardStatus(agent);
        seen[pair.key] = true;
        if (boardFilter === "all" || boardFilter === status) { groups[status].push({ agent: agent, pair: pair }); }
      });
      Object.keys(boardCards).forEach(function (key) { if (!seen[key]) { delete boardCards[key]; } });
      Object.keys(boardRejected).forEach(function (key) { if (!seen[key]) { delete boardRejected[key]; } });

      var visible = 0;
      boardGroupOrder.forEach(function (key) {
        var rows = groups[key];
        if (!rows.length) { return; }
        visible += rows.length;
        neededColumns[key] = true;
        if (!boardColumns[key]) {
          var column = el("section", "board-column");
          var head = el("div", "board-column-head board-tone-" + key);
          var dot = el("i", "board-tone-dot", "");
          dot.setAttribute("aria-hidden", "true");
          var title = el("h3", "board-column-title", boardGroupLabel[key]);
          var count = el("span", "board-column-count", "");
          var cards = el("div", "board-cards");
          column.appendChild(head);
          head.appendChild(dot);
          head.appendChild(title);
          head.appendChild(count);
          column.appendChild(cards);
          boardColumns[key] = { el: column, title: title, count: count, cards: cards };
          column.setAttribute("data-board-column", key);
        }
        var entry = boardColumns[key];
        entry.el.setAttribute("aria-label", boardGroupLabel[key] + ", " + rows.length + " sessions");
        if (entry.count.textContent !== String(rows.length)) { entry.count.textContent = String(rows.length); }
        rows.forEach(function (row) {
          var card = boardCard(row.agent, row.pair);
          neededCards[row.pair.key] = key;
          row.el = card;
        });
      });

      // Remove obsolete columns before ordering, so retained columns stay mounted.
      boardGroupOrder.forEach(function (key) {
        if (boardColumns[key] && !neededColumns[key]) { boardColumns[key].el.remove(); }
      });
      var nextColumn = boardGrid.firstElementChild;
      boardGroupOrder.forEach(function (key) {
        if (!neededColumns[key]) { return; }
        var column = boardColumns[key].el;
        if (column !== nextColumn) { boardGrid.insertBefore(column, nextColumn); }
        nextColumn = column.nextElementSibling;
      });
      boardGroupOrder.forEach(function (key) {
        var cards = boardColumns[key] && boardColumns[key].cards;
        if (!cards) { return; }
        Array.from(cards.children).forEach(function (card) {
          if (neededCards[card.getAttribute("data-board-pair")] !== key) { card.remove(); }
        });
      });
      boardGroupOrder.forEach(function (key) {
        var rows = groups[key];
        if (!rows.length) { return; }
        var cards = boardColumns[key].cards, nextCard = cards.firstElementChild;
        rows.forEach(function (row) {
          if (row.el !== nextCard) { cards.insertBefore(row.el, nextCard); }
          nextCard = row.el.nextElementSibling;
        });
      });

      var emptyKey = !linked.length ? "unlinked" : !visible ? "filtered" : "";
      if (boardEmptyKey !== emptyKey) {
        boardEmptyKey = emptyKey;
        boardEmpty.textContent = "";
        if (emptyKey === "unlinked") {
          boardEmpty.appendChild(el("div", "eico", "◌"));
          boardEmpty.appendChild(el("div", "etitle", "No linked sessions"));
          boardEmpty.appendChild(el("div", "ehint", "A session appears here when its Telegram topic is linked."));
        } else if (emptyKey === "filtered") {
          boardEmpty.appendChild(el("div", "etitle", "No sessions match this status."));
          boardEmpty.appendChild(el("div", "ehint", "Choose All to show every linked session."));
        }
      }
      boardEmpty.hidden = !emptyKey;
      boardGrid.hidden = visible === 0;
      var foot = "Updated " + (state.at || "") + " · " + linked.length + " linked sessions";
      if (boardFoot.textContent !== foot) { boardFoot.textContent = foot; }
      if (focused) {
        var current = boardCards[focused.pair], target = current && (focused.action ? current.el.querySelector('[data-board-action="' + focused.action + '"]') : current.el);
        if (target && boardGrid.contains(current.el) && !target.disabled) {
          if (document.activeElement !== target) { try { target.focus({ preventScroll: true }); } catch (e) { /* focus is unavailable */ } }
        } else if (!document.activeElement || document.activeElement === document.body || !boardView.contains(document.activeElement)) {
          try { boardTitleHeading.focus({ preventScroll: true }); } catch (e2) { /* focus is unavailable */ }
        }
      }
    }
    function boardReturnURL() {
      var query = new URLSearchParams();
      if (id) { query.set("p", id); }
      query.set("tab", "board");
      if (params.get("from") === "kb") { query.set("from", "kb"); }
      if (localBrowserMode) { query.set("local", "1"); }
      return location.pathname + "?" + query.toString() + (localBrowserMode ? "" : location.hash);
    }
    function saveBoardReturn(pair, notice) {
      try {
        sessionStorage.setItem("rex-tg.panel.board-return", JSON.stringify({
          thread: pair.thread, conv: pair.conv, pair: pair.key, scrollY: window.scrollY, url: boardReturnURL(), notice: notice || ""
        }));
      } catch (e) { /* browser history still returns to the Board */ }
    }
    function restoreBoardReturn() {
      if (tab !== "board") { return; }
      var record = pendingBoardReturn();
      if (!record) { return; }
      try { sessionStorage.removeItem("rex-tg.panel.board-return"); } catch (e2) { /* restored on this render only */ }
      if (record.notice) { setBoardNotice(record.notice); }
      var pair = boardPair({ topic: { thread: record.thread, conv: record.conv } });
      var y = typeof record.scrollY === "number" && isFinite(record.scrollY) ? Math.max(0, record.scrollY) : 0;
      window.requestAnimationFrame(function () {
        window.scrollTo(0, y);
        var target = pair && boardCards[pair.key] && boardCards[pair.key].el;
        if (target && boardGrid.contains(target)) {
          target.removeAttribute("aria-busy");
          if (!boardRejected[pair.key]) { target.removeAttribute("aria-disabled"); }
          try { target.focus({ preventScroll: true }); } catch (e3) { /* focus is best-effort */ }
        }
      });
    }
    function launchBoardCard(agent, pair, card) {
      if (boardRejected[pair.key] || card.getAttribute("aria-busy") === "true") { return; }
      card.setAttribute("aria-busy", "true");
      Array.prototype.forEach.call(card.querySelectorAll("button"), function (b) { b.disabled = true; });
      var boardSeenNotice = "";
      api("api/launch?go=annotate&t=" + encodeURIComponent(pair.thread) + "&conv=" + encodeURIComponent(pair.conv))
        .then(function (result) {
          if (!result.page) { throw new Error("No Annotate page was returned."); }
          if (agent.rexState !== "done" || agent.doneSeen === true || !agent.doneAt) { return result; }
          return post({ op: "board_seen", thread: Number(pair.thread), conv: Number(pair.conv), done_at: agent.doneAt }, card)
            .then(function (marked) {
              if (!marked.ok) { boardSeenNotice = "Annotate opened, but rex-tg could not mark this Done item as opened. Refresh the Board if it still appears under Done."; }
              return result;
            });
        })
        .then(function (result) {
          setBoardNotice("");
          saveBoardReturn(pair, boardSeenNotice);
          location.href = appURL({ p: result.page, from: "board" });
        })
        .catch(function (e) {
          card.removeAttribute("aria-busy");
          Array.prototype.forEach.call(card.querySelectorAll("button"), function (b) { b.disabled = !!boardRejected[pair.key]; });
          if (e && e.status === 409) {
            boardRejected[pair.key] = true;
            Array.prototype.forEach.call(card.querySelectorAll("button"), function (b) { b.disabled = true; });
            boardCheckingLink = true;
            setBoardNotice("This card is out of date. Its session link changed, so Annotate was not opened.");
            refresh(true);
            return;
          }
          setBoardNotice("Annotate could not be opened. Refresh the Board and try again.");
        });
    }

    var boardPromptPair = null, boardPromptAgent = null, boardPromptBusy = false, boardPromptStatusText = "";
    var boardPromptPendingTTL = 10 * 60 * 1000;
    function boardPromptPendingKey(pair) {
      return "rex-tg.board.pending." + pair.thread + "." + pair.conv;
    }
    function readBoardPromptPending(pair) {
      try {
        var pending = JSON.parse(load(boardPromptPendingKey(pair)) || "null");
        if (pending && /^[0-9a-f]{32}$/.test(pending.act || "") && typeof pending.text === "string" && isFinite(pending.at)) {
          return pending;
        }
      } catch (e) { /* no usable pending send */ }
      return null;
    }
    function writeBoardPromptPending(pair, pending) {
      try {
        if (pending) { localStorage.setItem(boardPromptPendingKey(pair), JSON.stringify(pending)); }
        else { localStorage.removeItem(boardPromptPendingKey(pair)); }
        return true;
      } catch (e) { return false; }
    }
    function boardPromptPermissionText() {
      if (keyMode) { return "Sending from a browser needs your verified Tailscale login. Turn on Tailscale, or use the Board inside Telegram."; }
      if (localBrowserMode) { return "Local Board access expired. Run rex-tg open again."; }
      return "Open the Board from Telegram to send a prompt.";
    }
    function syncBoardPrompt() {
      var text = boardPromptText.value;
      var tooLong = utf8Length(text) > 16000;
      var allowed = !!(state && state.can_send_prompts === true);
      boardPromptSend.disabled = boardPromptBusy || !allowed || !text.trim() || tooLong;
      boardPromptSend.textContent = boardPromptBusy ? "Sending…" : "Send prompt";
      boardPromptSend.setAttribute("aria-busy", boardPromptBusy ? "true" : "false");
      if (boardPromptBusy) {
        boardPromptDialog.setAttribute("dismissible", "false");
      } else {
        boardPromptDialog.removeAttribute("dismissible");
      }
      var message = boardPromptStatusText;
      if (!message && tooLong) { message = "This prompt is over 16,000 bytes. Shorten it before sending."; }
      if (!message && !allowed) { message = boardPromptPermissionText(); }
      boardPromptStatus.textContent = message;
    }
    function openBoardPrompt(agent, pair) {
      if (boardRejected[pair.key]) { return; }
      boardPromptPair = pair;
      boardPromptAgent = agent;
      var pending = readBoardPromptPending(pair);
      var target = (agent.agent || "Agent") + " · " + boardTitle(agent) + " · session " + pair.conv + " · " + (agent.folder || "folder unavailable");
      boardPromptTarget.textContent = target;
      boardPromptText.value = pending ? pending.text : "";
      boardPromptStatusText = pending
        ? "A prompt with a saved send ID may still arrive. Retrying the same text checks that action; a different or older prompt asks before sending again."
        : "";
      syncBoardPrompt();
      boardPromptDialog.open = true;
    }
    // localStorage preserves an uncertain send, but it cannot claim one atomically across tabs.
    // Hold a same-origin Web Lock through the outcome; without one, sending fails closed.
    function withBoardPromptLock(pair, action) {
      var locks = window.navigator && window.navigator.locks;
      if (!locks || typeof locks.request !== "function") {
        boardPromptStatusText = "This browser can't safely coordinate prompts across Board tabs. Update it before sending.";
        syncBoardPrompt();
        return;
      }
      return locks.request("rex-tg-board-prompt:" + pair.key, { ifAvailable: true }, function (lock) {
        if (!lock) {
          boardPromptStatusText = "Another Board tab may be sending a prompt to this session. Check the topic before trying again.";
          syncBoardPrompt();
          return;
        }
        return action();
      }).catch(function () {
        boardPromptStatusText = "Could not safely coordinate prompt sending. Check the topic before trying again.";
        syncBoardPrompt();
      });
    }
    function sendBoardPrompt(pair, text, confirmedNew) {
      if (!pair || !boardPromptPair || boardPromptPair.key !== pair.key || boardPromptText.value !== text) {
        boardPromptStatusText = "The prompt changed before it could be sent. Check the text and try again.";
        syncBoardPrompt();
        return;
      }
      return withBoardPromptLock(pair, function () {
        var previous = readBoardPromptPending(pair);
        if (previous) {
          if (previous.text === text && Date.now() - previous.at < boardPromptPendingTTL) {
            return startBoardPromptSend(previous, pair, text);
          }
          if (!confirmedNew) {
            boardPromptStatusText = "An earlier prompt may still arrive. Check the topic before trying again.";
            syncBoardPrompt();
            return;
          }
        }
        return startBoardPromptSend(null, pair, text);
      });
    }
    function submitBoardPrompt() {
      if (boardPromptBusy || !boardPromptPair || !boardPromptAgent) { return; }
      var text = boardPromptText.value, pair = boardPromptPair;
      if (!text.trim()) { return; }
      if (utf8Length(text) > 16000) {
        boardPromptStatusText = "This prompt is over 16,000 bytes. Shorten it before sending.";
        syncBoardPrompt();
        return;
      }
      if (!state || state.can_send_prompts !== true) {
        boardPromptStatusText = boardPromptPermissionText();
        syncBoardPrompt();
        return;
      }
      var previous = readBoardPromptPending(pair);
      if (previous && !(previous.text === text && Date.now() - previous.at < boardPromptPendingTTL)) {
        confirmAsk({
          title: Date.now() - previous.at < boardPromptPendingTTL ? "Send another prompt?" : "Check before sending again",
          message: "The earlier prompt may still reach this agent. Check the topic first, then confirm if you want to send this prompt as a second message.",
          ok: "Send again"
        }, function () { sendBoardPrompt(pair, text, true); });
        return;
      }
      sendBoardPrompt(pair, text, false);
    }
    function startBoardPromptSend(reuse, pair, text) {
      if (boardPromptBusy || !pair || !boardPromptPair || boardPromptPair.key !== pair.key || boardPromptText.value !== text) { return; }
      var pending;
      try { pending = reuse || { act: act(), text: text, at: Date.now() }; }
      catch (e) {
        boardPromptStatusText = "Could not create a safe send ID. The prompt was not sent.";
        syncBoardPrompt();
        return;
      }
      if (pending.text !== text) {
        boardPromptStatusText = "The saved prompt differs. Check the text and try again.";
        syncBoardPrompt();
        return;
      }
      if (!writeBoardPromptPending(pair, pending)) {
        boardPromptStatusText = "Could not save a safe send ID on this device. The prompt was not sent.";
        syncBoardPrompt();
        return;
      }
      boardPromptBusy = true;
      boardPromptStatusText = "Checking the exact linked session…";
      syncBoardPrompt();
      var tries = 0, sendStarted = false;
      function attempt(pageID) {
        return api("api/annotate/send?id=" + encodeURIComponent(pageID), { act: pending.act, text: pending.text })
          .then(function (result) {
            if (result.pending && tries < 4) {
              tries++;
              return new Promise(function (resolve) { setTimeout(resolve, 1500); }).then(function () { return attempt(pageID); });
            }
            return result;
          })
          .catch(function (error) {
            var message = error.message || "The prompt was not sent.";
            if (!error.status || error.status >= 500) {
              if (tries < 4) {
                tries++;
                return new Promise(function (resolve) { setTimeout(resolve, 1500); }).then(function () { return attempt(pageID); });
              }
              return { ok: false, pending: true, message: message + " The prompt may still arrive." };
            }
            return tries > 0
              ? { ok: false, pending: true, message: message + " An earlier attempt may have queued it; retry the same send ID or check the topic." }
              : { ok: false, pending: false, message: message };
          });
      }
      return api("api/launch?go=annotate&t=" + encodeURIComponent(pair.thread) + "&conv=" + encodeURIComponent(pair.conv))
        .then(function (result) {
          if (!result.page) { throw new Error("No Annotate page was returned."); }
          sendStarted = true;
          boardPromptStatusText = "Sending to the exact linked session…";
          syncBoardPrompt();
          return attempt(result.page);
        })
        .then(function (result) {
          boardPromptBusy = false;
          if (result.pending) {
            boardPromptStatusText = result.message || "The prompt may still arrive. The same send ID is saved; check the topic before sending again.";
            syncBoardPrompt();
            return;
          }
          if (result.ok) {
            writeBoardPromptPending(pair, null);
            boardPromptText.value = "";
            boardPromptStatusText = "";
            boardPromptDialog.open = false;
            setBoardNotice("Prompt sent to " + (boardPromptAgent.agent || "the linked agent") + ".");
            syncBoardPrompt();
            return;
          }
          writeBoardPromptPending(pair, null);
          boardPromptStatusText = result.message || "The prompt was not sent.";
          syncBoardPrompt();
        })
        .catch(function (error) {
          boardPromptBusy = false;
          if (!sendStarted) { writeBoardPromptPending(pair, null); }
          boardPromptStatusText = sendStarted
            ? (error.message || "The prompt may still arrive. Check the topic before trying again.")
            : (error.message || "Annotate could not be opened. No prompt was sent.");
          syncBoardPrompt();
        });
    }
    boardPromptText.addEventListener("input", function () {
      boardPromptStatusText = "";
      syncBoardPrompt();
    });
    boardPromptForm.addEventListener("submit", function (event) {
      event.preventDefault();
      submitBoardPrompt();
    });

    // --- tabs and the Telegram buttons ---
    var tabBtns = [[tabAgents, "agents"], [tabTopics, "topics"], [tabBoard, "board"], [tabNew, "new"], [tabAutomations, "automations"]];
    function setTab(t, fromTabs) {
      if (t !== tab) { scrollAt[tab] = window.scrollY; }
      var changed = t !== tab;
      tab = t;
      showContent(t);
      if (!fromTabs && panelTabs.value !== t) { panelTabs.value = t; }
      save("rex-tg.panel.tab", t === "agents" ? null : t);
      agentsView.hidden = t !== "agents";
      topicsView.hidden = t !== "topics";
      boardView.hidden = t !== "board";
      errBar.hidden = t === "board" || !refreshError;
      newView.hidden = t !== "new";
      automationView.hidden = t !== "automations";
      chipsRow.hidden = t !== "agents" || !state || !state.agents.length;
      boardBrowser.hidden = t !== "board" || !tg || !keyMode;
      agentsRefresh.hidden = t !== "agents";
      if (t === "new" && newPanel) { newPanel.shown(); newPanel.update(); }
      if (state && changed) { drawHead(); drawActiveTab(); }
      document.body.classList.toggle("on-new", t === "new");
      syncBack();
      if (changed) { window.scrollTo(0, scrollAt[t] || 0); }
    }
    panelTabs.addEventListener("valuechange", function (event) {
      var value = event.detail.value;
      if (value && value !== tab) { hap("light"); setTab(value, true); }
    });
    window.addEventListener("pageshow", function (e) { if (e.persisted) { boardRetryDelay = 5000; refresh(true); } });

    // Back closes a sheet, goes up a folder, or returns to the Agents tab.
    function syncBack() {
      var f = null;
      if (sheet) { f = function () { sheet.close(); }; }
      else if (tab === "new") { f = newPanel && newPanel.canUp() ? newPanel.up : function () { setTab("agents"); }; }
      else if (tab === "topics" || tab === "board" || tab === "automations") { f = function () { setTab("agents"); }; }
      setBack(f);
    }

    // --- sheets ---
    function openSheet(label, build, onClose) {
      if (sheet) { sheet.close(); }
      var shell = uiDialogShell(label, "sheet");
      var dialog = shell.dialog, box = shell.content;
      var closing = false, closed = false;
      function finish() {
        if (closed) { return; }
        closed = true;
        if (dialog.parentNode) { dialog.parentNode.removeChild(dialog); }
        document.removeEventListener("keydown", onKey);
        if (sheet === s) { sheet = null; }
        syncBack();
        if (onClose) { onClose(); }
      }
      function onKey(e) {
        if (e.key !== "Tab" || !shortcut) { return; }
        if (shortcut(e)) { e.preventDefault(); }
      }
      var shortcut = null;
      var s = {
        el: box,
        close: function () {
          if (closing || closed) { return; }
          closing = true;
          dialog.open = false;
        }
      };
      dialog.addEventListener("openchange", function (event) { if (!event.detail.value) { finish(); } });
      document.addEventListener("keydown", onKey);
      build(box, s.close);
      document.body.appendChild(dialog);
      sheet = s;
      dialog.open = true;
      syncBack();
      var first = box.querySelector("input") || box.querySelector("button");
      if (first) { first.focus(); }
    }

    function renameSheet(a) {
      openSheet("Rename " + (a.name || "agent"), function (box, close) {
        box.appendChild(el("p", "shint", "Renames the topic, the Rex pane and its tab." + (a.topic && a.topic.custom ? " Named by you." : "")));
        var input = el("input", "txt big");
        input.type = "text";
        input.maxLength = 100;
        input.value = (a.topic && a.topic.name) || (a.name === noTitle ? "" : a.name) || "";
        input.setAttribute("aria-label", "New name");
        input.autocapitalize = "off";
        input.autocomplete = "off";
        box.appendChild(input);
        var row = el("div", "srow");
        var save = button("Save", "btn primary");
        var auto = button("Auto name", "btn", "Name it after the session again");
        var cancel = button("Cancel", "btn");
        row.appendChild(save);
        row.appendChild(auto);
        row.appendChild(cancel);
        box.appendChild(row);
        box.appendChild(el("p", "shint", "Auto name names it after the session again."));
        var prefill = input.value.trim();
        function changed() { save.disabled = !input.value.trim() || input.value.trim() === prefill; }
        changed();
        input.addEventListener("input", changed);
        function submit(name) {
          name = name.trim();
          if (!name || (name !== "auto" && name === prefill)) { input.focus(); return; }
          hap("light");
          post({ op: "rename", pane: a.pane, name: name }, box).then(function (r) {
            toast(r);
            if (r.ok) { close(); }
            refresh();
          });
        }
        save.addEventListener("click", function () { submit(input.value); });
        auto.addEventListener("click", function () { submit("auto"); });
        cancel.addEventListener("click", close);
        input.addEventListener("keydown", function (e) { if (e.key === "Enter") { e.preventDefault(); if (!save.disabled) { submit(input.value); } } });
        setTimeout(function () { input.select(); }, 0);
      });
    }

    // --- the head: banner, count, state chips ---
    function drawHead() {
      banner.hidden = !state.paused;
      count.textContent = String(state.agents.length);
      var nt = (state.topics || []).length;
      tcount.textContent = String(nt);
      tcount.hidden = !nt;
      tabTopics.setAttribute("aria-label", "Topics, " + nt);
      count.hidden = !state.agents.length;
      tabAgents.setAttribute("aria-label", "Agents, " + state.agents.length);
      var n = { all: state.agents.length, off: 0, waiting: 0, working: 0 };
      state.agents.forEach(function (a) {
        var k = stateKind(a.state);
        if (!a.topic) { n.off++; }
        if (k === "waiting" || k === "working") { n[k]++; }
      });
      setSubtitle(n.all + (n.all === 1 ? " agent" : " agents") + (n.waiting ? " · " + n.waiting + " waiting" : ""));
      if (!n[filter]) { filter = "all"; }
      chipsRow.hidden = tab !== "agents" || !n.all;
      if (tab !== "agents") { return; }
      var sig = JSON.stringify([n, filter]);
      if (chipsRow.sig === sig) { return; }
      chipsRow.sig = sig;
      var focused = chipsRow.contains(document.activeElement) ? document.activeElement.parentNode.getAttribute("value") : null;
      chipsRow.textContent = "";
      [["all", "All"], ["off", "Not connected"], ["waiting", "Waiting"], ["working", "Working"]].forEach(function (f) {
        if (!n[f[0]]) { return; }
        var toggle = el("ui-toggle", "");
        toggle.setAttribute("value", f[0]);
        toggle.appendChild(button(f[1] + " " + n[f[0]], "sc"));
        chipsRow.appendChild(toggle);
      });
      chipsRow.value = [filter];
      if (focused) {
        var again = chipsRow.querySelector('ui-toggle[value="' + focused + '"] button');
        if (again) { again.focus({ preventScroll: true }); }
      }
    }

    // --- the agent rows ---
    var noTitle = "No title yet";
    function match(a) {
      if (filter === "off" ? a.topic : filter !== "all" && stateKind(a.state) !== filter) { return false; }
      if (query) {
        var hay = [a.name, a.folder, a.agent, a.title, a.session, a.tabName, a.topic && a.topic.name].join(" ").toLowerCase();
        if (hay.indexOf(query) < 0) { return false; }
      }
      return true;
    }
    function visible() { return state ? state.agents.filter(match) : []; }

    function tabText(a) { return (a.tabPos ? a.tabPos + " " : "") + (a.tabName || "unnamed tab"); }
    function placeText(a) { return (a.session || "unnamed session") + " › " + tabText(a); }
    function sessionKey(a) { return a.rexId || a.session || "-"; }
    function showAll() { filter = "all"; query = ""; search.value = ""; }
    function setClosed(k, on) {
      if (on) { closed[k] = true; } else { delete closed[k]; }
      save("rex-tg.panel.closed", Object.keys(closed).join(" ") || null);
    }
    // reveal opens the row of an agent, and its session.
    function reveal(a) {
      open[a.pane] = true;
      if (closed[sessionKey(a)]) { setClosed(sessionKey(a), false); }
    }
    function iconSpan(icon, cls) {
      var x = el("span", cls);
      x.innerHTML = icon; // constant icons
      return x;
    }

    function rexMap(session, tabName, paneLabel, name, title) {
      var parts = [];
      var shown = [paneLabel, name, title];
      if (session && !shown.includes(session)) { parts.push("Session: " + session); }
      if (tabName && tabName !== session && !shown.includes(tabName)) { parts.push("Tab: " + tabName); }
      return parts.join(" · ");
    }
    function topicPaneLabel(topic) { return topic.paneLabel || topic.pane_label || ""; }
    function paneIdentityText(runtime, pane, label) {
      var primary = (runtime || "Unknown runtime") + " · " + (pane ? "pane #" + pane : "pane unavailable");
      return label && label !== runtime ? primary + " · " + label : primary;
    }
    function paneIdentity(runtime, pane, label) {
      var line = el("span", "cpane");
      var primary = el("span", "cpane-primary", (runtime || "Unknown runtime") + " · " + (pane ? "pane #" + pane : "pane unavailable"));
      line.appendChild(primary);
      if (label && label !== runtime) { line.appendChild(el("span", "cpane-label", " · " + label)); }
      line.title = paneIdentityText(runtime, pane, label);
      return line;
    }
    function tag(text, cls) { return el("span", "tag" + (cls ? " " + cls : ""), text); }

    function peekSheet(name, rex, runtime, stateLabel, scope) {
      var closed = false, loading = false, first = true, interval = null;
      var list = null, status = null;
      function loadMessages() {
        if (closed || loading) { return; }
        loading = true;
        status.textContent = first ? "Loading conversation…" : "Checking for new messages…";
        var query = "?id=" + encodeURIComponent(id) + "&conv=" + encodeURIComponent(scope.conv);
        query += scope.thread
          ? "&thread=" + encodeURIComponent(scope.thread)
          : "&pane=" + encodeURIComponent(scope.pane);
        api("api/control/peek" + query, undefined, 10000).then(function (result) {
          if (closed) { return; }
          var follow = first || list.scrollTop + list.clientHeight >= list.scrollHeight - 24;
          list.textContent = "";
          var messages = Array.isArray(result.messages) ? result.messages : [];
          if (!messages.length) {
            list.appendChild(el("div", "peek-empty", "No conversation messages are available yet."));
          } else {
            messages.forEach(function (message) {
              var item = el("article", "peek-message " + (message.role === "user" ? "user" : "assistant"));
              var who = el("div", "peek-who", message.role === "user" ? "You" : (runtime || "Assistant"));
              if (message.at) {
                var time = new Date(message.at);
                if (!isNaN(time.getTime())) { who.appendChild(el("time", "peek-time", time.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }))); }
              }
              item.appendChild(who);
              item.appendChild(el("div", "peek-copy", message.text || ""));
              list.appendChild(item);
            });
          }
          status.textContent = "Read-only preview · latest " + messages.length + " messages";
          if (follow) { list.scrollTop = list.scrollHeight; }
          first = false;
        }).catch(function (error) {
          if (!closed) { status.textContent = error.message || "Conversation history is unavailable."; }
        }).then(function () { loading = false; });
      }
      openSheet("Peek conversation", function (box) {
        box.appendChild(el("div", "peek-name", name || "Agent conversation"));
        if (rex) { box.appendChild(el("div", "peek-rex", rex)); }
        var meta = [runtime, stateLabel].filter(Boolean).join(" · ");
        if (meta) { box.appendChild(el("div", "peek-meta", meta)); }
        status = el("p", "peek-status", "Loading conversation…");
        status.setAttribute("aria-live", "polite");
        box.appendChild(status);
        list = el("div", "peek-list");
        list.setAttribute("role", "region");
        list.setAttribute("aria-label", "Conversation messages");
        list.tabIndex = 0;
        box.appendChild(list);
        var actions = el("div", "srow peek-actions");
        var refreshButton = button("↻ Refresh", "btn", "Refresh conversation preview");
        refreshButton.addEventListener("click", loadMessages);
        actions.appendChild(refreshButton);
        var closeButton = button("Close", "btn");
        closeButton.addEventListener("click", function () { if (sheet) { sheet.close(); } });
        actions.appendChild(closeButton);
        if (scope.link) {
          var topicButton = button("Open topic", "btn primary");
          topicButton.addEventListener("click", function () { hap("light"); openLink(scope.link); });
          actions.appendChild(topicButton);
        }
        box.appendChild(actions);
        loadMessages();
      }, function () {
        closed = true;
        if (interval) { clearInterval(interval); }
      });
      interval = setInterval(loadMessages, 5000);
    }

    function applyOpen(c, pane) {
      var disclosure = c.querySelector("ui-collapsible");
      if (!disclosure) { return; }
      var on = !!open[pane];
      disclosure.open = on;
      c.classList.toggle("open", on);
    }

    function stateLine(a) { return (a.state || "") + (a.since ? " · " + a.since : ""); }

    // topicButton is the icon at the right of a row: open the topic, or
    // connect the agent in a new one.
    function topicIcon(a, lock) {
      var nm = a.name || "Agent";
      var b = button("", "rgo", a.topic ? "Open or reconnect the topic of " + nm : "Connect " + nm + " to Telegram in a new topic");
      b.innerHTML = a.topic ? arrowIcon : plusIcon; // constant icons
      b.addEventListener("click", function () { openAgentTopic(a.pane, lock, refresh); });
      return b;
    }

    // rowText is the name of an agent and one line about it.
    function rowText(a, after) {
      var x = el("span", "cmid");
      x.appendChild(el("span", "cname" + (a.name === noTitle ? " none" : ""), a.name || "Agent"));
      var m = el("span", "rmeta");
      m.appendChild(el("b", "cstate", stateLine(a)));
      m.appendChild(document.createTextNode((a.state ? " · " : "") + after));
      x.appendChild(m);
      return x;
    }

    // pinnedRow repeats an agent that waits for you at the top of the list.
    function pinnedRow(a) {
      var c = el("article", "pin k-waiting");
      var go = button("", "pinmain", "Show " + (a.name || "Agent") + " in the list");
      go.removeAttribute("aria-label");
      go.appendChild(rowText(a, placeText(a)));
      go.addEventListener("click", function () { hap("light"); reveal(a); pulse = a.pane; drawAgents(); });
      c.appendChild(go);
      if (a.topic || a.ready) { c.appendChild(topicIcon(a, c)); }
      return c;
    }

    function card(a) {
      var c = el("article", "arow k-" + stateKind(a.state));
      var nm = a.name || "Agent";
      var details = el("ui-collapsible", "agent-details");
      var top = el("div", "ctop");
      var detailTrigger = el("ui-collapsible-trigger", "");
      var rowBtn = button("", "rowmain");
      rowBtn.appendChild(iconSpan(chevronIcon, "chev"));
      rowBtn.appendChild(rowText(a, (a.agent || "agent") + (a.mac ? " · 💻 on the Mac" : "")));
      detailTrigger.appendChild(rowBtn);
      top.appendChild(detailTrigger);
      if (a.topic || a.ready) { top.appendChild(topicIcon(a, c)); }
      details.appendChild(top);

      var det = el("ui-collapsible-panel", "cdetail");
      det.id = "d" + a.pane;
      det.setAttribute("keep-mounted", "");
      var topic = a.topic ? "Topic: " + a.topic.name + (a.topic.status === "offline" ? " (offline)" : "") : "Not connected to Telegram";
      det.appendChild(el("p", "cmeta", [a.folder, topic].filter(Boolean).join(" · ")));
      var title = String(a.title || "").trim();
      if (title && title !== nm.trim()) { det.appendChild(el("p", "cmeta", "Session title: " + title)); }

      var acts2 = el("div", "cact");
      function act(text, label, cls, run) {
        var b = button(text, "btn small" + cls, label);
        b.addEventListener("click", run);
        acts2.appendChild(b);
      }
      function page(text, kindKey) {
        act(text, text + " of " + nm, "", function () {
          hap("light");
          post({ op: "page", pane: a.pane, kind: kindKey }, c).then(function (r) {
            if (r.page) { goPage(r.page); return; }
            toast(r);
            refresh();
          });
        });
      }
      if (a.topic) {
        act("Open topic", "Open topic of " + nm, " primary", function () { openAgentTopic(a.pane, c, refresh); });
      } else if (a.ready) {
        act("Connect", "Connect " + nm, " primary", function () { openAgentTopic(a.pane, c, refresh); });
      } else {
        acts2.appendChild(el("span", "waiting", "Waiting for the session…"));
      }
      if (a.ready && a.conv) {
        act("Peek", "Peek conversation with " + nm, "", function () {
          peekSheet(nm, placeText(a), a.agent, stateLine(a),
            { thread: a.topic && a.topic.thread, pane: a.pane, conv: a.conv, link: a.topic && a.topic.link });
        });
      }
      if (a.topic) {
        act("Terminal", "Terminal of " + nm, "", function () { // the address is enough: no question to the Mac first
          hap("light");
          location.href = appURL({ go: "screen", t: a.topic.thread, from: "panel" });
        });
        if (state.files) { page("Files", "files"); }
        if (state.changes) { page("Changes", "changes"); }
      }
      act("Rename", "Rename " + nm, "", function () { hap("light"); renameSheet(a); });
      if (a.topic) {
        act("Unlink", "Unlink " + nm, " danger", function () {
          hap("light");
          confirmAsk({ title: "Unlink this session?", message: "rex-tg stops mirroring this session; the topic stays as history.", ok: "Unlink", danger: true }, function () {
            post({ op: "unlink", thread: a.topic.thread }, c).then(function (r) { toast(r); refresh(); });
          });
        });
      }
      det.appendChild(acts2);
      details.appendChild(det);
      c.appendChild(details);

      rowBtn.addEventListener("click", function () { hap("light"); });
      details.addEventListener("openchange", function (event) {
        if (event.detail.value) { open[a.pane] = true; } else { delete open[a.pane]; }
        c.classList.toggle("open", !!event.detail.value);
      });
      applyOpen(c, a.pane);
      return c;
    }

    // sessionBox is a Rex session: a heading that closes its tabs.
    function sessionBox(k) {
      var box = el("ui-collapsible", "rsession"), trigger = el("ui-collapsible-trigger", "");
      var h = el("h2", "rshead"), b = button("", "rsbtn"), name = el("span", "rsname"), n = el("span", "rscount");
      b.appendChild(iconSpan(chevronIcon, "chev"));
      b.appendChild(name);
      b.appendChild(n);
      trigger.appendChild(b);
      h.appendChild(trigger);
      box.appendChild(h);
      var panel = el("ui-collapsible-panel", "rspanel");
      panel.setAttribute("keep-mounted", "");
      box.appendChild(panel);
      box.addEventListener("openchange", function (event) {
        if (event.target !== box || event.detail.reason === "imperative") { return; }
        hap("light");
        setClosed(k, !event.detail.value);
      });
      return { el: box, panel: panel, name: name, count: n };
    }

    // rexTabBox is a Rex tab: its number and name over the agents in it.
    function rexTabBox() {
      var box = el("section", "rtab"), h = el("h3", "rthead"), num = el("span", "rtnum"), name = el("span", "rtname");
      h.appendChild(num);
      h.appendChild(name);
      box.appendChild(h);
      return { el: box, head: h, num: num, name: name };
    }

    // place puts nodes into parent in this order and moves only what changed.
    function place(parent, nodes) {
      var cursor = parent.firstElementChild;
      nodes.forEach(function (node) {
        if (node !== cursor) { parent.insertBefore(node, cursor); }
        cursor = node.nextElementSibling;
      });
      while (cursor) {
        var next = cursor.nextElementSibling;
        cursor.remove();
        cursor = next;
      }
    }

    // startRow is the temporary row of an agent that is being started.
    function startRow(sx) {
      var lost = Date.now() - sx.at > 120000;
      var c = el("div", "card starting" + (lost ? " lost" : ""));
      c.setAttribute("role", "status");
      var t = el("div", "stext");
      t.appendChild(el("div", "cname", lost ? "Not seen yet — check the main chat" : "⏳ Starting " + sx.label + "…"));
      if (lost) { t.appendChild(el("div", "cstate", sx.label)); }
      c.appendChild(t);
      if (lost) {
        var x = button("✕", "ibtn small", "Dismiss: " + sx.label);
        x.addEventListener("click", function () { starts = starts.filter(function (o) { return o !== sx; }); drawAgents(); });
        c.appendChild(x);
      }
      return c;
    }

    // matchStarts ends the starting row of an agent that now shows in the list.
    function matchStarts() {
      starts = starts.filter(function (sx) {
        var found = state.agents.filter(function (a) { return a.block && a.block === sx.block; })[0];
        if (!found) { return true; }
        if (!match(found)) { showAll(); drawHead(); }
        reveal(found);
        pulse = found.pane;
        return false;
      });
    }

    // showNew scrolls to the new agent, opens it and pulses it for a moment.
    function showNew() {
      if (pulse === null || tab !== "agents") { return; }
      var cd = cards[pulse], pane = pulse;
      if (!cd) { return; }
      pulse = null;
      applyOpen(cd.el, pane);
      var calm = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
      try { cd.el.scrollIntoView({ block: "center", behavior: calm ? "auto" : "smooth" }); } catch (e) { cd.el.scrollIntoView(); }
      cd.el.classList.add("pulse");
      setTimeout(function () { cd.el.classList.remove("pulse"); }, 4500);
    }

    function afterStart(r, label) {
      if (!r.ok) { return; }
      showAll();
      if (r.block && !starts.some(function (o) { return o.block === r.block; })) { starts.push({ block: r.block, label: label, at: Date.now() }); }
      setTab("agents");
      drawHead();
      drawAgents();
      window.scrollTo(0, 0);
    }

    // rowFor keeps the row of an agent while nothing but its age changed, and
    // while one of its actions runs.
    function rowFor(cache, make, a) {
      var calm = {};
      Object.keys(a).forEach(function (k) { if (k !== "since") { calm[k] = a[k]; } });
      var sig = JSON.stringify([calm, state.files, state.changes]);
      var row = cache[a.pane];
      var busy = row && row.el.getAttribute("aria-busy") === "true";
      if (!row || (row.sig !== sig && !busy)) {
        row = cache[a.pane] = { sig: sig, el: make(a) };
      } else if (!busy) {
        var st = row.el.querySelector(".cstate"), text = stateLine(a);
        if (st.textContent !== text) { st.textContent = text; }
      }
      return row.el;
    }

    function drawAgents() {
      var list = visible(), seen = {};
      state.agents.forEach(function (a) { seen[a.pane] = true; });
      Object.keys(cards).forEach(function (k) { if (!seen[k]) { delete cards[k]; delete open[k]; delete pinned[k]; } });
      var keep = document.activeElement && cardsBox.contains(document.activeElement) ? document.activeElement : null;
      var wanted = starts.map(startRow);
      if (!state.agents.length && !starts.length) {
        var e = el("div", "empty");
        e.appendChild(el("div", "eico", "🛰"));
        e.appendChild(el("div", "etitle", "No agents are running in Rex panes."));
        e.appendChild(el("div", "ehint", "Start one from the New agent tab."));
        var go = button("New agent", "btn primary");
        go.addEventListener("click", function () { setTab("new"); });
        e.appendChild(go);
        wanted.push(e);
      } else if (!list.length && state.agents.length) {
        var e2 = el("div", "empty");
        e2.appendChild(el("div", "etitle", "No agent matches."));
        var clear = button("Show all", "btn");
        clear.addEventListener("click", function () { showAll(); drawHead(); drawAgents(); });
        e2.appendChild(clear);
        wanted.push(e2);
      }
      list.forEach(function (a) { if (stateKind(a.state) === "waiting") { wanted.push(rowFor(pinned, pinnedRow, a)); } });
      // The agents come in Rex's order: session, tab, pane.
      var groups = [], bySession = Object.create(null);
      list.forEach(function (a) {
        var sk = sessionKey(a), tk = sk + " " + (a.tabId || "p" + a.pane), g = bySession[sk];
        if (!g) { g = bySession[sk] = { key: sk, name: a.session, n: 0, tabs: [], byTab: Object.create(null) }; groups.push(g); }
        g.n++;
        var t = g.byTab[tk];
        if (!t) { t = g.byTab[tk] = { key: tk, pos: a.tabPos, name: a.tabName, rows: [] }; g.tabs.push(t); }
        t.rows.push(rowFor(cards, card, a));
      });
      groups.forEach(function (g) {
        var sb = sessions[g.key] || (sessions[g.key] = sessionBox(g.key));
        sb.name.textContent = g.name || "unnamed session";
        sb.count.textContent = String(g.n);
        // A search looks into closed sessions too.
        var on = !closed[g.key] || !!query;
        if (sb.on !== on || sb.el.open !== on) { sb.on = on; sb.el.open = on; }
        place(sb.panel, g.tabs.map(function (t) {
          var tb = rexTabs[t.key] || (rexTabs[t.key] = rexTabBox());
          tb.num.textContent = t.pos ? String(t.pos) : "";
          tb.num.hidden = !t.pos;
          tb.name.textContent = t.name || "unnamed tab";
          tb.name.classList.toggle("none", !t.name);
          place(tb.el, [tb.head].concat(t.rows));
          return tb.el;
        }));
        wanted.push(sb.el);
      });
      place(cardsBox, wanted);
      if (keep && keep.isConnected && document.activeElement !== keep) { try { keep.focus({ preventScroll: true }); } catch (e3) { /* focus is unavailable */ } }
      showNew();
      foot.textContent = "Updated " + (state.at || "") + (list.length < state.agents.length ? " · " + list.length + " of " + state.agents.length + " shown" : "");
    }

    // --- the Topics tab: every topic, with the Rex session, tab and pane of its agent ---
    var tfilters = {}, tquery = "", topen = {}, tcards = {};
    var ttools = el("div", "tools2");
    var tsearch = el("input", "txt");
    tsearch.type = "search";
    tsearch.placeholder = "Search topic, folder or agent";
    tsearch.setAttribute("aria-label", "Search topics");
    tsearch.autocomplete = "off";
    var treload = button("Refresh", "btn small", "Refresh now");
    var trow1 = el("div", "trow2");
    trow1.appendChild(tsearch);
    trow1.appendChild(treload);
    var tchips = el("div", "schips wrapchips");
    tchips.setAttribute("role", "group");
    tchips.setAttribute("aria-label", "Filter topics");
    var cleanBtn = button("", "btn small danger");
    cleanBtn.hidden = true;
    var trow2 = el("div", "trow2");
    trow2.appendChild(tchips);
    ttools.appendChild(trow1);
    ttools.appendChild(trow2);
    var tbox = el("div", "cards");
    var tfoot = el("div", "foot", "");
    topicsView.appendChild(ttools);
    topicsView.appendChild(cleanBtn);
    topicsView.appendChild(tbox);
    topicsView.appendChild(tfoot);
    tsearch.addEventListener("input", function () { tquery = tsearch.value.trim().toLowerCase(); drawTopics(); });
    treload.addEventListener("click", function () { hap("light"); refresh(); });
    cleanBtn.addEventListener("click", function () {
      var n = (state.topics || []).filter(function (t) { return t.status !== "live"; }).length;
      confirmAsk({ title: "Clean up stopped topics?", message: "Unlink the " + n + " stopped topic" + (n === 1 ? "" : "s") + "? Each topic stays in Telegram as history.", ok: "Clean up", danger: true }, function () {
        hap("light");
        post({ op: "clean_topics" }, topicsView).then(function (r) { toast(r); refresh(); });
      });
    });

    function topicKind(t) { return t.status === "live" ? "live" : "stopped"; }
    function topicMap(t) {
      var map = rexMap(t.session, t.tab, topicPaneLabel(t), t.name);
      return map ? "Rex: " + map : "";
    }
    function topicIdentity(t) {
      // Board and Peek show the runtime separately.
      var label = topicPaneLabel(t) || t.label;
      var number = t.pane ? "pane #" + t.pane : "pane unavailable";
      return "Rex: " + (label && label !== t.name ? label + " · " : "") + number;
    }
    function topicMatch(t) {
      if (Object.keys(tfilters).length && !tfilters[topicKind(t)]) { return false; }
      if (tquery) {
        var hay = [t.name, t.folder, t.agent, t.session, t.tab, t.pane_label, t.pane_block, t.pane].join(" ").toLowerCase();
        if (hay.indexOf(tquery) < 0) { return false; }
      }
      return true;
    }

    function topicCard(t) {
      var live = t.status === "live";
      var c = el("article", "card " + (live ? "k-working" : "k-idle"));
      var nm = t.name || "Unnamed topic";
      var did = "t" + t.thread;
      var top = el("div", "ctop");
      var rowBtn = el("button", "rowmain");
      rowBtn.type = "button";
      rowBtn.setAttribute("aria-controls", did);
      rowBtn.setAttribute("aria-expanded", "false");
      rowBtn.appendChild(el("span", "cemoji", live ? "🟢" : "⚫"));
      var mid = el("span", "cmid");
      mid.appendChild(el("span", "cname", nm));
      mid.appendChild(paneIdentity(t.runtime || t.agent, t.pane, topicPaneLabel(t) === nm ? "" : topicPaneLabel(t)));
      rowBtn.appendChild(mid);
      rowBtn.appendChild(el("span", "pill " + (live ? "live" : "stopped"), live ? "live" : "stopped"));
      rowBtn.appendChild(el("span", "chev", "›"));
      top.appendChild(rowBtn);
      c.appendChild(top);

      var det = el("div", "cdetail");
      det.id = did;
      det.setAttribute("role", "region");
      det.setAttribute("aria-label", "Details of topic " + nm);
      det.hidden = true;
      if (t.folder) { det.appendChild(el("div", "cmeta", "Folder: " + t.folder)); }
      var map = topicMap(t);
      if (map) { det.appendChild(el("div", "cmap", map)); }
      var tags = el("div", "tags");
      if (t.custom) { tags.appendChild(tag("named by you")); }
      if (t.since) { tags.appendChild(tag("active " + t.since + " ago")); }
      if (tags.children.length) { det.appendChild(tags); }
      var ac = el("div", "cact");
      if (t.conv) {
        var peek = button("👁 Peek", "btn", "Peek conversation in " + nm);
        peek.addEventListener("click", function () {
          peekSheet(nm, topicIdentity(t), t.agent, t.status === "live" ? "live" : "stopped",
            { thread: t.thread, conv: t.conv, link: t.link });
        });
        ac.appendChild(peek);
      }
      var op = button(t.pane ? "↗ Open / reconnect" : "↗ Open topic", "btn primary", t.pane ? "Open or reconnect the topic " + nm : "Open the topic " + nm);
      op.addEventListener("click", function () {
        if (t.pane) { openAgentTopic(t.pane, c, refresh); }
        else { hap("light"); openLink(t.link); }
      });
      ac.appendChild(op);
      var rn = button("✏️ Rename", "btn", "Rename " + nm);
      if (!t.pane) { rn.disabled = true; rn.title = "Rename is off: the agent stopped."; }
      rn.addEventListener("click", function () { hap("light"); renameSheet({ pane: t.pane, name: t.name, topic: { name: t.name, custom: t.custom } }); });
      ac.appendChild(rn);
      var ul = button("🔌 Unlink", "btn danger", "Unlink " + nm);
      ul.addEventListener("click", function () {
        hap("light");
        confirmAsk({ title: "Unlink this topic?", message: "rex-tg stops mirroring this session; the topic stays as history.", ok: "Unlink", danger: true }, function () {
          post({ op: "unlink", thread: t.thread }, c).then(function (r) { toast(r); refresh(); });
        });
      });
      ac.appendChild(ul);
      det.appendChild(ac);
      if (!t.pane) { det.appendChild(el("div", "hint", "Rename is off: the agent stopped.")); }
      c.appendChild(det);
      function applyT() {
        var on = !!topen[t.thread];
        rowBtn.setAttribute("aria-expanded", on ? "true" : "false");
        det.hidden = !on;
        c.classList.toggle("open", on);
      }
      rowBtn.addEventListener("click", function () {
        hap("light");
        if (topen[t.thread]) { delete topen[t.thread]; } else { topen[t.thread] = true; }
        applyT();
      });
      applyT();
      return c;
    }

    function drawTopics() {
      var all = state.topics || [];
      var n = { live: 0, stopped: 0 };
      all.forEach(function (t) { n[topicKind(t)]++; });
      Object.keys(tfilters).forEach(function (k) { if (!n[k]) { delete tfilters[k]; } });
      tchips.textContent = "";
      ["live", "stopped"].forEach(function (k) {
        if (!n[k]) { return; }
        var on = !!tfilters[k];
        var b = button("", "sc k-" + (k === "live" ? "working" : "idle") + (on ? " on" : ""));
        b.appendChild(el("i", "dot", ""));
        b.appendChild(document.createTextNode(n[k] + " " + k));
        b.setAttribute("aria-pressed", on ? "true" : "false");
        b.addEventListener("click", function () { hap("light"); if (tfilters[k]) { delete tfilters[k]; } else { tfilters[k] = true; } drawTopics(); });
        tchips.appendChild(b);
      });
      tchips.hidden = !all.length;
      cleanBtn.hidden = !n.stopped;
      cleanBtn.textContent = "🧹 Clean up stopped (" + n.stopped + ")";
      var list = all.filter(topicMatch);
      var seen = {};
      all.forEach(function (t) { seen[t.thread] = true; });
      Object.keys(tcards).forEach(function (k) { if (!seen[k]) { delete tcards[k]; delete topen[k]; } });
      var keep = document.activeElement && tbox.contains(document.activeElement) ? document.activeElement : null;
      tbox.textContent = "";
      if (!all.length) {
        var e = el("div", "empty");
        e.appendChild(el("div", "eico", "💬"));
        e.appendChild(el("div", "etitle", "No topics yet."));
        e.appendChild(el("div", "ehint", "A topic appears when an agent's session is linked to the chat."));
        tbox.appendChild(e);
      } else if (!list.length) {
        var e2 = el("div", "empty");
        e2.appendChild(el("div", "etitle", "No topic matches."));
        var clear = button("Clear filters", "btn");
        clear.addEventListener("click", function () { tfilters = {}; tquery = ""; tsearch.value = ""; drawTopics(); });
        e2.appendChild(clear);
        tbox.appendChild(e2);
      } else {
        list.forEach(function (t) {
          var sig = JSON.stringify(t);
          var cd = tcards[t.thread];
          var busy = cd && cd.el.getAttribute("aria-busy") === "true";
          if (!cd || (cd.sig !== sig && !busy)) { cd = tcards[t.thread] = { sig: sig, el: topicCard(t) }; }
          tbox.appendChild(cd.el);
        });
      }
      if (keep && keep.isConnected) { try { keep.focus({ preventScroll: true }); } catch (e3) { /* gone */ } }
      tfoot.textContent = "Updated " + (state.at || "") + " · " + list.length + " of " + all.length + " shown";
    }

    // --- the New agent tab ---
    function buildNew() {
      var agent = null, rexSession = null, folder = null, hidden = false, list = null, loading = 0, fq = "", busy = false, sig = "", loaded = false;
      var inner = el("div", "newinner");
      newView.appendChild(inner);

      inner.appendChild(el("h2", "sect", "Agent"));
      var pickAgent = el("ui-radio-group", "acards");
      pickAgent.setAttribute("aria-label", "Agent");
      inner.appendChild(pickAgent);

      inner.appendChild(el("h2", "sect", "Rex session"));
      var pickSession = el("ui-radio-group", "acards");
      pickSession.setAttribute("aria-label", "Rex session");
      inner.appendChild(pickSession);
      inner.appendChild(el("p", "hint", "The agent opens in a new tab at the end of this session."));

      inner.appendChild(el("h2", "sect", "Folder"));
      var recent = el("div", "recent");
      var rhead = el("div", "rhead");
      rhead.appendChild(el("span", "rlabel", "Pinned and recent"));
      var cleanF = button("Clean up", "chip", "Remove all recent folders from the list");
      rhead.appendChild(cleanF);
      var rlist = el("div", "rlist");
      rlist.setAttribute("role", "list");
      rlist.setAttribute("aria-label", "Pinned and recent folders");
      var rmore = button("", "chip rmore");
      recent.appendChild(rhead);
      recent.appendChild(rlist);
      recent.appendChild(rmore);
      inner.appendChild(recent);
      var showAllF = false;

      var expl = el("div", "explorer");
      var crumbs = el("nav", "crumbs");
      crumbs.setAttribute("aria-label", "Folder path");
      var etools = el("div", "etools");
      var fin = el("input", "txt");
      fin.type = "search";
      fin.placeholder = "Filter folders here";
      fin.setAttribute("aria-label", "Filter the folders here");
      fin.autocomplete = "off";
      var hidToggle = el("ui-toggle", "");
      var hid = document.createElement("button");
      hid.type = "button";
      hid.className = "chip";
      hid.textContent = "Hidden";
      hid.setAttribute("aria-label", "Show hidden folders");
      hidToggle.appendChild(hid);
      etools.appendChild(fin);
      etools.appendChild(hidToggle);
      var rowsBox = el("div", "frows");
      rowsBox.setAttribute("aria-live", "polite");
      var useBtn = button("Use this folder", "btn wide");
      expl.appendChild(crumbs);
      expl.appendChild(etools);
      expl.appendChild(useBtn);
      expl.appendChild(rowsBox);
      inner.appendChild(expl);

      var summary = el("div", "summary");
      var why = el("div", "hint");
      var startBar = el("div", "startbar");
      var startBtn = button("", "btn primary");
      startBtn.setAttribute("data-agent-confirm", "Starts a new agent in Rex.");
      startBar.appendChild(startBtn);
      inner.appendChild(summary);
      inner.appendChild(why);
      newView.appendChild(startBar); // hidden with the tab

      function starters() { return (state && state.starters) || []; }
      function chosenStarter() { return starters().filter(function (x) { return x.key === agent; })[0]; }

      function rexSessions() { return (state && state.sessions) || []; }
      function chosenSession() {
        var all = rexSessions();
        return all.filter(function (x) { return x.id === rexSession; })[0] || all.filter(function (x) { return x.default; })[0] || null;
      }

      function updateStart() {
        var s = chosenStarter(), rs = chosenSession();
        var paused = !!(state && state.paused);
        var ready = !!(s && folder && !paused && !busy);
        var text = busy ? "Starting…" : (s && folder ? "Start " + s.name + " in " + folder.shown : "Start an agent");
        summary.textContent = "";
        if (s && folder) {
          summary.appendChild(document.createTextNode("Start "));
          summary.appendChild(el("b", "", s.name));
          summary.appendChild(document.createTextNode(" in "));
          summary.appendChild(el("code", "", folder.shown));
          if (rs) {
            summary.appendChild(document.createTextNode(", in the Rex session "));
            summary.appendChild(el("b", "", rs.name));
          }
        } else {
          summary.appendChild(el("span", "muted", "Pick an agent and a folder."));
        }
        why.textContent = paused ? "⏸ Typing is paused, so a new agent cannot start. Send /unpause in the chat." : (!s ? "Pick an agent." : (!folder ? "Pick a folder." : ""));
        startBtn.textContent = text;
        startBtn.disabled = !ready;
      }

      function start() {
        var s = chosenStarter();
        if (!s || !folder || busy || (state && state.paused)) { return; }
        busy = true;
        updateStart();
        hap("light");
        var rs = chosenSession(), action = { op: "new", agent: s.key, path: folder.path };
        if (rs && !rs.default) { action.session = rs.id; }
        post(action, newView).then(function (r) {
          busy = false;
          toast(r, "Progress continues in the main chat.");
          afterStart(r, s.name + " in " + folder.shown);
          updateStart();
          refresh();
        });
      }
      startBtn.addEventListener("click", start);

      function drawAgentPick() {
        pickAgent.textContent = "";
        starters().forEach(function (s) {
          var label = el("label", "acard");
          var radio = el("ui-radio", "");
          radio.setAttribute("value", s.key);
          radio.appendChild(el("ui-radio-indicator", ""));
          label.appendChild(radio);
          label.appendChild(el("span", "an", s.name));
          pickAgent.appendChild(label);
        });
        if (!starters().length) { pickAgent.appendChild(el("div", "muted", "No agents can be started.")); }
        pickAgent.value = agent || null;
      }
      // The value of the default session is "default": rex-tg finds or makes it.
      function sessionValue(x) { return x.default ? "default" : x.id; }
      function drawSessionPick() {
        pickSession.textContent = "";
        rexSessions().forEach(function (x) {
          var label = el("label", "acard"), radio = el("ui-radio", "");
          radio.setAttribute("value", sessionValue(x));
          radio.appendChild(el("ui-radio-indicator", ""));
          label.appendChild(radio);
          label.appendChild(el("span", "an", x.name));
          if (x.default) { label.appendChild(el("span", "adef", x.id ? "default" : "default, new")); }
          pickSession.appendChild(label);
        });
        var rs = chosenSession();
        pickSession.value = rs ? sessionValue(rs) : null;
      }
      pickSession.addEventListener("valuechange", function (event) {
        if (event.detail.reason === "imperative") { return; }
        hap("light");
        var v = String(event.detail.value || "");
        rexSession = v === "default" ? null : v;
        updateStart();
      });
      pickAgent.addEventListener("valuechange", function (event) {
        if (event.detail.reason === "imperative") { return; }
        hap("light");
        agent = String(event.detail.value || "");
        updateStart();
      });
      function pick(f) {
        folder = { path: f.path, shown: f.shown };
        hap("light");
        drawChips();
        drawUse();
        updateStart();
      }
      function splitPath(sh) {
        var i = sh.lastIndexOf("/");
        return i < 0 || i === sh.length - 1 ? ["", sh] : [sh.slice(0, i + 1), sh.slice(i + 1)];
      }
      function drawChips() {
        rlist.textContent = "";
        var fs = (state && state.folders) || [];
        var limit = 6, cut = !showAllF && fs.length > limit;
        (cut ? fs.slice(0, limit) : fs).forEach(function (f) {
          var on = !!(folder && folder.path === f.path);
          var row = el("div", "fitem" + (on ? " on" : ""));
          row.setAttribute("role", "listitem");
          var m = button("", "fmain", (f.pinned ? "Pinned folder " : "Recent folder ") + f.shown);
          m.setAttribute("aria-pressed", on ? "true" : "false");
          m.appendChild(el("span", "ic", f.pinned ? "📌" : "📁"));
          var sp = splitPath(f.shown), p = el("span", "fpath");
          if (sp[0]) { p.appendChild(el("span", "fhead", sp[0])); }
          p.appendChild(el("span", "ftail", sp[1]));
          m.appendChild(p);
          m.addEventListener("click", function () { pick(f); load(f.path); });
          row.appendChild(m);
          if (!f.pinned) {
            var x = button("✕", "fx", "Remove " + f.shown + " from recent folders");
            x.addEventListener("click", function () {
              hap("light");
              post({ op: "forget_folder", path: f.path }, row).then(function (r) { toast(r); refresh(); });
            });
            row.appendChild(x);
          }
          rlist.appendChild(row);
        });
        if (!fs.length) {
          var emptyFolders = el("div", "tnote", "No recent folders yet. Pick one below.");
          emptyFolders.setAttribute("role", "listitem");
          rlist.appendChild(emptyFolders);
        }
        rmore.hidden = fs.length <= 6;
        rmore.textContent = showAllF ? "Show fewer" : "Show all (" + fs.length + ")";
        rmore.setAttribute("aria-expanded", showAllF ? "true" : "false");
        cleanF.hidden = !fs.some(function (f) { return !f.pinned; });
      }
      rmore.addEventListener("click", function () { showAllF = !showAllF; drawChips(); });
      cleanF.addEventListener("click", function () {
        hap("light");
        confirmAsk({ title: "Clean up recent folders?", message: "Remove all recent folders from the list? Pinned folders stay. A folder comes back when an agent runs there again.", ok: "Remove", danger: true }, function () {
          post({ op: "forget_folders" }, recent).then(function (r) { toast(r); refresh(); });
        });
      });
      function drawUse() {
        var cur = list;
        useBtn.hidden = !cur;
        if (!cur) { return; }
        var sel = !!(folder && folder.path === cur.path);
        useBtn.textContent = sel ? "✓ This folder is selected" : "Use this folder";
        useBtn.className = sel ? "btn wide" : "btn primary wide";
        useBtn.setAttribute("aria-label", (sel ? "Selected: " : "Use folder ") + cur.shown);
      }

      function gitBadge() { var g = el("span", "gitb", "git"); g.setAttribute("aria-label", "git repository"); return g; }

      function drawCrumbs(l) {
        crumbs.textContent = "";
        var home = (state && state.home && state.home.path) || "";
        var segs = [{ shown: (state && state.home && state.home.shown) || "~", path: home }];
        if (l.path !== home) {
          if (home && l.path.indexOf(home + "/") === 0) {
            var p = home;
            l.path.slice(home.length + 1).split("/").forEach(function (cpart) { p += "/" + cpart; segs.push({ shown: cpart, path: p }); });
          } else { segs = [{ shown: l.shown, path: l.path }]; }
        }
        segs.forEach(function (sg, i) {
          if (i) { var sp = el("span", "sep", "›"); sp.setAttribute("aria-hidden", "true"); crumbs.appendChild(sp); }
          var last = i === segs.length - 1;
          var b = button(sg.shown, "crumb" + (last ? " last" : ""), "Go to " + sg.shown);
          if (last) { b.setAttribute("aria-current", "location"); }
          b.addEventListener("click", function () { if (!last) { hap("light"); load(sg.path); } });
          crumbs.appendChild(b);
        });
        if (l.git) { crumbs.appendChild(gitBadge()); }
        crumbs.scrollLeft = crumbs.scrollWidth;
      }

      // drawRows shows the folder l, or err: why the folder at path did
      // not open, with a way to try it again and a way back to l.
      function drawRows(l, err, path) {
        rowsBox.textContent = "";
        if (err) {
          rowsBox.appendChild(el("div", "etitle", err));
          var rt = button("Try again", "btn small");
          rt.addEventListener("click", function () { hap("light"); load(path); });
          rowsBox.appendChild(rt);
          if (l) {
            var back = button("Back to " + l.shown, "btn small");
            back.addEventListener("click", function () { hap("light"); drawRows(l); });
            rowsBox.appendChild(back);
          }
          return;
        }
        if (l.parent) {
          var up = button("↑ Up", "frow up", "Up to the folder above");
          up.addEventListener("click", function () { hap("light"); load(l.parent); });
          rowsBox.appendChild(up);
        }
        var q = fq.toLowerCase();
        var dirs = l.dirs.filter(function (d) { return !q || d.shown.toLowerCase().indexOf(q) >= 0; });
        dirs.forEach(function (d) {
          var r = button("", "frow", "Open folder " + d.shown + (d.git ? ", git repository" : ""));
          r.appendChild(el("span", "ic", "📁"));
          r.appendChild(el("span", "nm", d.shown));
          if (d.git) { r.appendChild(gitBadge()); }
          r.appendChild(el("span", "chev", "›"));
          r.addEventListener("click", function () { hap("light"); load(d.path); });
          rowsBox.appendChild(r);
        });
        if (!dirs.length) { rowsBox.appendChild(el("div", "tnote", fq ? "No folder here matches “" + fq + "”." : "No folders here.")); }
        if (l.more) { rowsBox.appendChild(el("div", "tnote", "… more folders not shown")); }
      }

      // shownPath shows a path inside home with "~", as the server does.
      function shownPath(p) {
        var home = (state && state.home && state.home.path) || "";
        if (!p || p === home) { return "~"; }
        return home && p.indexOf(home + "/") === 0 ? "~" + p.slice(home.length) : p;
      }

      function load(path, keepFilter) {
        var mine = ++loading;
        path = path || (state && state.home && state.home.path) || "";
        if (!keepFilter) { fq = ""; fin.value = ""; }
        expl.setAttribute("aria-busy", "true");
        rowsBox.textContent = "";
        // The crumbs still show the folder before; this line names the one
        // that opens.
        rowsBox.appendChild(el("div", "tnote", "Opening " + shownPath(path) + "…"));
        for (var i = 0; i < 4; i++) { rowsBox.appendChild(el("div", "skel row-skel")); }
        // The Mac answers within 8 seconds (it says when macOS keeps a
        // folder closed); a longer wait is the connection.
        api("api/control/folders?id=" + encodeURIComponent(id) + "&path=" + encodeURIComponent(path) + (hidden ? "&hidden=1" : ""), undefined, 20000)
          .then(function (l) {
            if (mine !== loading) { return; }
            list = l;
            drawCrumbs(l);
            drawRows(l);
            drawUse();
          })
          .catch(function (e) {
            if (mine !== loading) { return; }
            drawRows(list, e.message || "This folder could not be loaded.", path);
          })
          .then(function () {
            if (mine !== loading) { return; }
            expl.removeAttribute("aria-busy");
            syncBack();
          });
      }

      fin.addEventListener("input", function () { fq = fin.value.trim(); if (list) { drawRows(list); } });
      hidToggle.addEventListener("pressedchange", function (event) {
        if (event.detail.reason === "imperative") { return; }
        hap("light");
        hidden = !!event.detail.value;
        load(list ? list.path : (state && state.home && state.home.path), true);
      });
      useBtn.addEventListener("click", function () { if (list) { pick(list); } });

      return {
        canUp: function () { return !!(list && list.parent); },
        up: function () { if (list && list.parent) { load(list.parent); } },
        shown: function () {
          if (!loaded && state && state.home && state.home.path) { loaded = true; load(state.home.path); }
          updateStart();
        },
        // update takes a new state: it redraws only what changed, so the form stays as it is
        update: function () {
          if (tab !== "new") { return; }
          var s = JSON.stringify([state.starters, state.folders, state.sessions]);
          if (!agent || !starters().some(function (x) { return x.key === agent; })) { agent = starters().length ? starters()[0].key : null; }
          if (s !== sig) { sig = s; drawAgentPick(); drawSessionPick(); drawChips(); }
          if (tab === "new" && !loaded && state && state.home && state.home.path) { loaded = true; load(state.home.path); }
          updateStart();
        }
      };
    }

    function drawActiveTab() {
      if (!state) { return; }
      if (tab === "agents") { drawAgents(); }
      else if (tab === "topics") { drawTopics(); }
      else if (tab === "board") { drawBoard(); }
      else if (tab === "automations") { drawAutomations(); }
    }

    function render() {
      matchStarts();
      drawHead();
      drawActiveTab();
      if (!newPanel) { newPanel = buildNew(); setTab(tab); }
      newPanel.update();
    }

    function boardRefreshStatus(message, failed, loading) {
      var hideRetry = !failed && (!loading || boardRetry.hidden);
      // Do not drop keyboard focus when a successful refresh removes Retry.
      if (hideRetry && document.activeElement === controlElement(boardRetry)) { boardTitleHeading.focus({ preventScroll: true }); }
      boardUpdateText.textContent = message;
      boardProgress.hidden = !loading;
      boardUpdate.hidden = !message && !loading;
      boardUpdate.classList.toggle("failed", failed);
      boardRetry.hidden = hideRetry;
      if (loading) { boardRetry.setAttribute("aria-disabled", "true"); }
      else { boardRetry.removeAttribute("aria-disabled"); }
    }

    var boardRetryDelay = 5000;
    function refresh(manual) {
      clearTimeout(timer);
      var mine = ++asked;
      if (manual === true || !state) {
        boardRetryDelay = 5000;
        boardRefreshStatus(state ? "Refreshing Board…" : "Loading Board…", false, true);
      }
      return api("api/control?id=" + encodeURIComponent(id), undefined, 12000)
        .then(function (s) {
          if (mine !== asked) { return; }
          state = s;
          state.agents = s.agents || [];
          state.topics = s.topics || [];
          state.automations = s.automations || [];
          refreshError = "";
          boardRetryDelay = 5000;
          errBar.hidden = true;
          render();
          boardRefreshStatus(boardCheckingLink ? "Board refreshed. Choose an available session card." : "", false, false);
          boardCheckingLink = false;
          if (!stale) { restoreBoardReturn(); } // it moves the focus, once
        })
        .catch(function (e) {
          if (mine !== asked) { return; }
          boardRetryDelay = Math.min(boardRetryDelay * 2, 30000);
          var retryIn = Math.ceil(boardRetryDelay / 1000);
          refreshError = (e.message || "Could not read the agents.") + " Trying again in " + retryIn + " seconds.";
          errBar.textContent = refreshError;
          errBar.hidden = tab === "board";
          var last = state && state.at ? " Last successful update: " + state.at + "." : "";
          boardRefreshStatus((state ? "Could not refresh. Showing older data." : "Could not load the Board.") + " Retrying in " + retryIn + " seconds." + last, true, false);
        })
        .then(function () { if (mine === asked) { schedule(); } });
    }
    function schedule() {
      clearTimeout(timer);
      if (document.hidden) { return; }
      timer = setTimeout(function () { refresh(); }, boardRetryDelay);
    }
    document.addEventListener("visibilitychange", function () {
      if (document.hidden) { clearTimeout(timer); }
      else { boardRetryDelay = 5000; refresh(true); }
    });
    window.addEventListener("online", function () { boardRetryDelay = 5000; refresh(true); });
    setTab(tab);
    refresh();
    onFresh = function () { refresh(); };
  }

  // --- the keyboard's buttons: launch ---

  var viewName = { panel: "Panel", screen: "Terminal", files: "Files", changes: "Changes", config: "Config", annotate: "Annotate", templates: "Templates", bookmarks: "Bookmarks" };

  function skeletons(n, cls) {
    page.className = "";
    page.textContent = "";
    for (var i = 0; i < n; i++) { page.appendChild(el("div", "skel " + (cls || "card-skel"))); }
    page.style.display = "flex";
    page.style.flexDirection = "column";
    page.style.gap = "8px";
  }

  // launch opens the page of a keyboard button: the server makes (or finds)
  // the page, or asks which topic.
  function launch(go, thread) {
    document.body.classList.remove("fill");
    setBack(null);
    setTitle(viewName[go] || "rex-tg");
    setSubtitle("");
    if (go === "screen") {
      document.body.classList.add("terminal-soon");
      warmTerminal();
    }
    openPage("go=" + encodeURIComponent(go) + (thread ? "&t=" + encodeURIComponent(thread) : ""), thread || go === "panel" ? go + ":" + thread : "", function (r) {
      page.removeAttribute("style");
      page.className = "";
      page.textContent = "";
      takeWarm();
      loadUI();
      if (r.pick) { picker(go, r.pick); return; }
      launchError(r.error || "This page could not be opened.");
    });
  }

  function launchError(msg) {
    takeWarm();
    loadUI();
    page.className = "";
    page.textContent = "";
    var box = el("div", "empty");
    box.appendChild(el("div", "etitle", msg));
    var back = button("Back to the panel", "btn primary");
    back.addEventListener("click", function () { location.href = appURL({ go: "panel" }); });
    box.appendChild(back);
    page.appendChild(box);
  }

  function picker(go, topics) {
    setTitle("Pick a topic");
    var list = topics.slice().sort(function (a, b) { return (b.live ? 1 : 0) - (a.live ? 1 : 0); });
    page.className = "";
    page.textContent = "";
    page.appendChild(el("p", "shint", (viewName[go] || "This page") + " of which topic?"));
    if (!list.length) {
      var e = el("div", "empty");
      e.appendChild(el("div", "etitle", "No topics yet."));
      e.appendChild(el("div", "ehint", "A topic appears when an agent's session is linked to the chat."));
      page.appendChild(e);
      return;
    }
    var box = el("div", "pick");
    list.forEach(function (t) {
      var b = button("", "prow", (t.live ? "Live topic " : "Topic ") + t.name);
      var dot = el("span", "pdot" + (t.live ? " live" : ""));
      dot.setAttribute("aria-hidden", "true");
      b.appendChild(dot);
      b.appendChild(el("span", "pname", t.name));
      b.appendChild(el("span", "chev", "›"));
      b.addEventListener("click", function () { hap("light"); launch(go, t.thread); });
      box.appendChild(b);
    });
    page.appendChild(box);
  }

  // --- the Annotate page ---

  // sheetUI shows a bottom sheet. build(box, close) fills it; Back closes it.
  function sheetUI(label, build, onClose) {
    var shell = uiDrawerShell(label, "sheet drawer-sheet");
    var drawer = shell.drawer, box = shell.scroll;
    var shortcut = null, closed = false, closing = false, quietClose = false, backBefore = backAction;
    function onKey(e) {
      if (!shortcut || e.defaultPrevented || e.isComposing || !(e.metaKey || e.ctrlKey) || e.altKey || e.shiftKey) { return; }
      // Portaled dialogs must not invoke the sheet's send shortcuts.
      var path = typeof e.composedPath === "function" ? e.composedPath() : null;
      if (path ? path.indexOf(drawer) < 0 : !drawer.contains(e.target)) { return; }
      if (shortcut(e)) { e.preventDefault(); }
    }
    function finish() {
      if (closed) { return; }
      closed = true;
      if (drawer.parentNode) { drawer.parentNode.removeChild(drawer); }
      document.removeEventListener("keydown", onKey);
      setBack(backBefore);
      if (!quietClose && onClose) { onClose(); }
    }
    function close(quiet) {
      if (closing || closed) { return; }
      closing = true;
      quietClose = quiet === true;
      drawer.open = false;
      finish(); // openchange does not fire for a change made by code
    }
    drawer.addEventListener("openchange", function (event) { if (!event.detail.value) { finish(); } });
    document.addEventListener("keydown", onKey);
    build(box, close, function (handle) { shortcut = handle; });
    document.body.appendChild(drawer);
    drawer.open = true;
    setBack(close);
    return close;
  }

  // annotatePage shows the Annotate page (the answers of a topic, loaded
  // here); with whole set, it makes the one answer already in page
  // annotatable (the "Whole answer" page), except in read-only external mode.
  // With files set, the notes are on the files and the changes of a repository.
  // Their views show and hide them through the returned object. pg is the page's
  // own data.
  function annotatePage(pg, whole, initial, files) {
    document.body.classList.remove("fill");
    if (!files) { document.body.classList.add("annot"); }
    if (!whole && !files) {
      page.className = "annot-page";
      if (!initial) { page.textContent = ""; }
    }

    // --- the saved notes of this page (kept on this phone) ---
    var storeKey = (externalAnnotateMode ? "rex-tg.browser-annotate." : "rex-tg.annotate.") + id;
    // Older builds kept successfully sent notes in a "Bring back" backup.
    // Drop those copies: a sent note should not appear as a pending note.
    if (!externalAnswerMode) { save(storeKey + ".sent", null); }
    var notes = [], msg = "", pend = null;
    // pend keeps the action id while a direct send's result is unknown, so a
    // retry cannot send the same notes twice. After ten minutes, ask before
    // starting a new action; the owner must check the topic first.
    var pendTTL = 10 * 60 * 1000;
    if (!externalAnswerMode) {
      try {
        var saved = JSON.parse(load(storeKey) || "null");
        if (saved && saved.notes instanceof Array) { notes = saved.notes.filter(function (n) { return n && n.id && n.note; }); }
        if (saved && typeof saved.msg === "string") { msg = saved.msg; }
        if (saved && saved.pend && typeof saved.pend.act === "string" && typeof saved.pend.text === "string" && isFinite(saved.pend.at)) { pend = saved.pend; }
      } catch (e) { /* no usable draft */ }
    }
    function persist() {
      if (externalAnswerMode) { return; }
      var keep = notes.length || msg || pend;
      save(storeKey, keep ? JSON.stringify({ notes: notes, msg: msg, pend: pend || undefined }) : null);
    }
    // The item of a note is its answer's number, or its file's path; for a change,
    // the path, a line break, and what the file was compared with.
    var comparedWith = { head: "uncommitted", branch: "this branch", turn: "last turn" };
    function isChange(item) { return item.indexOf("\n") >= 0; }
    function itemName(item) {
      var parts = item.split("\n");
      return parts[0] + (parts.length > 1 ? " (" + (comparedWith[parts[1]] || parts[1]) + ")" : "");
    }
    function order(a, b) {
      return (files ? (a.item < b.item ? -1 : a.item > b.item ? 1 : 0) : a.item - b.item) || (a.ord - b.ord) || ((a.ts || 0) - (b.ts || 0));
    }
    function sorted() { return notes.slice().sort(order); }
    function find(nid) {
      for (var i = 0; i < notes.length; i++) { if (notes[i].id === nid) { return notes[i]; } }
      return null;
    }
    function noteKind(n) {
      var value = String(n.note || "").trim().toLowerCase();
      return value === "yes" ? "yes" : value === "no" ? "no" : "comment";
    }

    // --- the text to send ---
    // cut keeps 500 characters (code points: a pair is never split).
    function cut(q) {
      q = q.replace(/\s+$/, "");
      if (q.length <= 500) { return q; }
      var cps = Array.from ? Array.from(q) : q.split("");
      return cps.length > 500 ? cps.slice(0, 500).join("") + "…" : q;
    }
    // A note on several lines keeps them apart, and cuts each one alone.
    function cutLines(n) { return n.parts ? n.parts.map(cut).join("\n") : cut(n.quote); }
    // scrub turns a half of a surrogate pair into U+FFFD, so the text can be encoded.
    function scrub(t) {
      var out = "";
      for (var i = 0; i < t.length; i++) {
        var c = t.charCodeAt(i);
        if (c >= 0xd800 && c <= 0xdbff) {
          var d = t.charCodeAt(i + 1);
          if (d >= 0xdc00 && d <= 0xdfff) { out += t.charAt(i) + t.charAt(i + 1); i++; } else { out += "\ufffd"; }
        } else if (c >= 0xdc00 && c <= 0xdfff) { out += "\ufffd"; } else { out += t.charAt(i); }
      }
      return out;
    }
    function compose() {
      var parts = [];
      if (msg.trim()) { parts.push(msg.trim()); }
      var cur = null;
      sorted().forEach(function (n) {
        if (cur !== n.item) {
          cur = n.item;
          parts.push(files ? (isChange(n.item) ? "Notes on the changes in " : "Notes on the file ") + itemName(n.item) + ":" : n.at ? "Notes on your answer from " + n.at + ":" : "Notes on your answer:");
        }
        if (n.where) { parts.push(n.where + ":"); }
        parts.push(cutLines(n).split("\n").map(function (l) { return "> " + l; }).join("\n"));
        parts.push(n.note.trim());
      });
      return scrub(parts.join("\n\n"));
    }

    // --- the layout ---
    var list = initial ? initial.list : el("div", "alist");
    var foot = el("div", "afoot");
    var sentinel = el("div", "asent");
    if (!whole && !files) {
      if (!initial) { page.appendChild(list); }
      page.appendChild(foot);
      page.appendChild(sentinel);
    }

    if (!whole && !files && pg.can_open_external_annotate) {
      menuItem(openIcon, "Open in browser", function () {
        var url = new URL("/app?p=" + encodeURIComponent(id) + "&from=external-annotate", window.location.href).href;
        if (tg && typeof tg.openLink === "function") {
          try { tg.openLink(url); return; } catch (e) { /* use the browser fallback */ }
        }
        window.open(url, "_blank", "noopener,noreferrer");
      });
    }

    var bar = el("div", "abar");
    bar.setAttribute("role", "region");
    bar.setAttribute("aria-label", "Annotate controls");
    bar.hidden = externalAnswerMode;
    if (files) { bar.hidden = true; } // until a file is open
    var count = el("span", "acount", "");
    count.setAttribute("aria-live", "polite");
    var navHint = el("span", "anavhint", "J / K move · Enter/Space note");
    var review = button("Review", "btn primary");
    var reviewKeys = el("kbd", "review-keys", "⇧⌘↵");
    reviewKeys.setAttribute("aria-hidden", "true");
    review.appendChild(reviewKeys);
    var help = button("", "ahelp", "How to annotate");
    help.innerHTML = iconStart + '<circle cx="12" cy="12" r="9"/><path d="M9.4 9.4a2.7 2.7 0 1 1 3.9 2.4c-.8.4-1.3 1-1.3 1.9M12 16.7v.1"/></svg>'; // constant icon
    help.title = "How to annotate";
    help.addEventListener("click", helpSheet);
    bar.appendChild(count);
    bar.appendChild(help);
    bar.appendChild(navHint);
    bar.appendChild(review);
    document.body.appendChild(bar);
    var pill = button("✍️ Note on selection", "selpill");
    pill.hidden = true;
    document.body.appendChild(pill);

    // the menu of the picked lines
    var pop = el("ui-toolbar", "pickpop"), popCount = el("span", "pickcount");
    pop.setAttribute("aria-label", "Selected lines");
    pop.hidden = true;
    popCount.setAttribute("aria-live", "polite");
    pop.appendChild(popCount);
    function popButton(path, text, run) {
      var wrap = el("ui-toolbar-button", ""), b = document.createElement("button"); // not a ui-button: the toolbar has its own
      b.type = "button";
      b.innerHTML = iconStart + path + "</svg>"; // constant icons
      b.appendChild(el("span", "", text));
      b.addEventListener("click", run);
      wrap.appendChild(b);
      pop.appendChild(wrap);
    }
    popButton('<path d="M20 15a2 2 0 0 1-2 2H8l-4 4V6a2 2 0 0 1 2-2h12a2 2 0 0 1 2 2zM12 7.5v6M9 10.5h6"/>', "Note", function () { notePicked(); });
    popButton('<path d="M5 12.5l4.5 4.5L19 7.5"/>', "Yes", function () { quickPicked("Yes"); });
    popButton('<circle cx="12" cy="12" r="8.5"/><path d="M6 6l12 12"/>', "No", function () { quickPicked("No"); });
    popButton('<rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5 15H4V5a1 1 0 0 1 1-1h10v1"/>', "Copy", function () {
      var text = pickedNote().quote;
      stopPicking();
      copyText(text, "Copied.");
    });
    popButton('<path d="M6 6l12 12M18 6L6 18"/>', "Cancel", function () { stopPicking(); });
    document.body.appendChild(pop);

    var blocks = {};   // by note id: the elements of the loaded answers
    var countWatch = []; // files: told how many notes there are
    var initialFocusPending = true, initialFocusAfterSheet = null;
    if (files) { initialFocusPending = false; }
    // A Mini App may open with body focused. Focus the first answer after it is rendered.
    // After a sheet closes, defer only while its opener remains focused.
    function focusInitialBlock(afterSheet) {
      if (stale) { return; } // onFresh does it
      if (!initialFocusPending) { return; }
      if (hasOpenSheet()) { return; }
      var active = document.activeElement;
      var target = page.querySelector(".ans [data-bk]");
      if (afterSheet && !target) { initialFocusAfterSheet = active; return; }
      var returnedFromSheet = initialFocusAfterSheet && active === initialFocusAfterSheet;
      if (initialFocusAfterSheet && !returnedFromSheet) { initialFocusAfterSheet = null; }
      if (!afterSheet && !returnedFromSheet && active && active !== document.body && active !== page) { return; }
      if (!target) { return; }
      initialFocusPending = false;
      initialFocusAfterSheet = null;
      try { target.focus({ preventScroll: true }); } catch (e) {
        try { target.focus(); } catch (e2) { /* focus is unavailable */ }
      }
    }
    var oldest = 0, more = true, loading = false, failed = "", firstLoad = true;
    // picked is null, or the picked lines: all from index from to index to.
    var picked = null; // { lines, from, to, drag }

    function syncBar() {
      var n = notes.length;
      count.textContent = busy ? "Sending…" : n + (n === 1 ? " note" : " notes");
      review.disabled = false;
      countWatch.forEach(function (f) { f(n); });
    }

    // A table row cannot hold a badge: its first cell does. In a diff, the line
    // numbers do, because they stay when it scrolls.
    function badgeHost(b) { return b.classList.contains("dl") ? b.querySelector(".g") : b.tagName === "TR" && b.firstElementChild ? b.firstElementChild : b; }

    // refreshBadges marks the blocks that have a note, and numbers them as Review does.
    function refreshBadges() {
      Object.keys(blocks).forEach(function (k) {
        blocks[k].forEach(function (b) {
          b.classList.remove("noted", "noted-yes", "noted-no", "noted-comment");
          var host = badgeHost(b);
          Array.prototype.slice.call(host.children).forEach(function (c) {
            if (c.classList.contains("nbadge")) { host.removeChild(c); }
          });
        });
      });
      sorted().forEach(function (n, i) {
        (n.ids || [n.id]).forEach(function (bid) {
          (blocks[bid] || []).forEach(function (b) {
            var kind = noteKind(n);
            b.classList.remove("noted-yes", "noted-no", "noted-comment");
            b.classList.add("noted", "noted-" + kind);
            badgeHost(b).appendChild(el("span", "nbadge " + kind, String(i + 1)));
          });
        });
      });
      syncBar();
    }

    function setNote(n) {
      var old = find(n.id);
      if (files) { n.near = old && old.near !== undefined ? old.near : nearOf(n); }
      if (old) { notes[notes.indexOf(old)] = n; } else { notes.push(n); }
      persist();
      refreshBadges();
    }
    function dropNote(nid) {
      notes = notes.filter(function (n) { return n.id !== nid; });
      persist();
      refreshBadges();
    }

    // --- the note sheet ---
    // o: { id, item, at, ord, quote }, and for a note on several lines ids and
    // parts (their blocks and texts); again and done run after the sheet closes.
    // sheetHead puts icons on both sides of a sheet's title. They stay above the
    // text, where the phone's keyboard cannot cover them.
    function sheetHead(box, close, closeLabel) {
      var head = el("div", "nhead"), actions = el("div", "nacts"), content = box.parentNode;
      function icon(parent, path, label, cls, run) {
        var b = button("", "nbtn " + cls, label);
        b.innerHTML = iconStart + path + "</svg>";
        b.title = label;
        b.addEventListener("click", run);
        parent.appendChild(b);
        return b;
      }
      content.classList.add("nsheet");
      icon(head, '<path d="M7 7l10 10M17 7 7 17"/>', closeLabel, "ncancel", function () { close(); });
      head.appendChild(content.querySelector("ui-drawer-title"));
      head.appendChild(actions);
      content.insertBefore(head, box);
      return { actions: actions, icon: function (path, label, cls, run) { return icon(actions, path, label, cls, run); } };
    }

    // enterRuns makes Enter press the sheet's button. With a hardware keyboard,
    // Shift+Enter starts a new line. A phone turns Shift on by itself after a
    // sentence, so it does not count there.
    function enterRuns(field, hint, run) {
      var native = controlElement(field), newLine = false;
      native.setAttribute("enterkeyhint", hint);
      native.addEventListener("keydown", function (e) {
        newLine = e.key === "Enter" && e.shiftKey && !touchOnly;
        if (e.key !== "Enter" || newLine || e.isComposing || e.keyCode === 229) { return; }
        e.preventDefault();
        if (!e.repeat) { run(); } // the Enter that opened the sheet can still be down
      });
      // Some Android keyboards do not name the key: they only add the line.
      native.addEventListener("beforeinput", function (e) {
        if (newLine || e.isComposing || (e.inputType !== "insertLineBreak" && e.inputType !== "insertParagraph")) { return; }
        e.preventDefault();
        run();
      });
    }

    // dictation adds a microphone to a sheet's icons. One tap starts it, and
    // the next one stops it; the Mac's text then goes into the field, at the
    // cursor. It never saves or sends anything. The microphone is off as soon
    // as the recording stops, the page is hidden, or the sheet closes. Until the
    // text is there, a press outside does not close the sheet.
    var micIcon = '<rect x="9" y="3.5" width="6" height="11" rx="3"/><path d="M5.5 11.5a6.5 6.5 0 0 0 13 0M12 18v2.5"/>', stopIcon = '<rect x="7" y="7" width="10" height="10" rx="2" fill="currentColor"/>';
    var maxRecordingSeconds = 120;
    function dictation(box, head, field) {
      var none = { busy: function () { return false; }, stop: function () {}, cancel: function () {} };
      if (!pg || !pg.can_dictate || !window.MediaRecorder || !navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) { return none; }
      var state = "idle", recorder = null, stream = null, clock = null, over = false, drawer = box.closest("ui-drawer");
      var row = el("div", "nrecrow"), wave = el("div", "nwave"), time = el("span", "nrectime", ""), line = el("span", "nrecline", "");
      line.setAttribute("role", "status");
      wave.setAttribute("aria-hidden", "true");
      time.setAttribute("aria-hidden", "true");
      for (var i = 0; i < 24; i++) { wave.appendChild(el("i", "")); }
      [wave, time, line].forEach(function (e) { row.appendChild(e); });
      box.parentNode.insertBefore(row, box);
      var mic = head.icon("", "Record", "nrec", function () {});
      // Both icons are there all the time: a touch on an icon that is taken away is lost.
      mic.innerHTML = iconStart.replace("<svg", '<svg class="imic"') + micIcon + "</svg>" + iconStart.replace("<svg", '<svg class="istop"') + stopIcon + "</svg>";
      tapKeepsKeyboard(mic, function () { return controlElement(field); }, function () {
        if (state === "idle") { start(); } else if (state === "recording") { stop(); }
      });
      function show(next, text) {
        state = next;
        var on = next === "recording";
        mic.setAttribute("aria-label", on ? "Stop recording" : "Record");
        mic.title = on ? "Stop recording" : "Record";
        mic.classList.toggle("on", on);
        row.className = "nrecrow " + next;
        mic.disabled = next === "asking" || next === "working";
        line.textContent = text || "";
        time.textContent = "";
        if (drawer) { if (next === "idle") { drawer.removeAttribute("dismissible"); } else { drawer.setAttribute("dismissible", "false"); } }
      }
      show("idle", "");
      // The bars and the ring of the button follow the loudness, so the user
      // sees that the phone hears them.
      var sound = null, frame = 0, still = window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
      function openSound() { // inside the tap: iOS starts sound only there
        var Sound = window.AudioContext || window.webkitAudioContext;
        if (still || !Sound) { return; }
        try { sound = new Sound(); if (sound.resume) { sound.resume(); } } catch (e) { sound = null; }
      }
      function showSound() {
        if (!sound || !stream) { return; }
        var ear, data, level = 0, last = 0, bars = wave.children;
        try {
          ear = sound.createAnalyser();
          ear.fftSize = 512;
          sound.createMediaStreamSource(stream).connect(ear);
        } catch (e) { return; } // the recording works without it
        data = new Uint8Array(ear.fftSize);
        row.classList.add("heard");
        (function draw(now) {
          frame = requestAnimationFrame(draw);
          ear.getByteTimeDomainData(data);
          var sum = 0;
          for (var i = 0; i < data.length; i++) { sum += (data[i] - 128) * (data[i] - 128); }
          var loud = Math.min(1, Math.sqrt(Math.sqrt(sum / data.length) / 48));
          level = Math.max(loud, level * 0.88);
          mic.style.setProperty("--level", level.toFixed(3));
          if (now - last < 70) { return; }
          last = now;
          for (i = 0; i < bars.length - 1; i++) { bars[i].style.transform = bars[i + 1].style.transform; }
          bars[bars.length - 1].style.transform = "scaleY(" + Math.max(0.1, level).toFixed(3) + ")";
        })(0);
      }
      function closeSound() {
        cancelAnimationFrame(frame);
        if (sound && sound.close) { try { sound.close().catch(function () {}); } catch (e) { /* closed already */ } }
        sound = null;
        mic.style.removeProperty("--level");
        [].forEach.call(wave.children, function (b) { b.style.transform = ""; });
      }
      function release() {
        clearInterval(clock);
        closeSound();
        document.removeEventListener("visibilitychange", hidden);
        if (stream) { stream.getTracks().forEach(function (t) { t.stop(); }); }
        stream = null;
      }
      function hidden() { if (document.hidden) { stop(); } }
      function stop() { if (recorder && recorder.state !== "inactive") { recorder.stop(); } }
      function start() {
        hap("light");
        show("asking", "Allow the microphone…");
        openSound();
        navigator.mediaDevices.getUserMedia({ audio: true }).then(function (got) {
          stream = got;
          if (over) { release(); return; }
          var chunks = [], type = ["audio/webm;codecs=opus", "audio/mp4", "audio/ogg;codecs=opus"].filter(function (t) { return MediaRecorder.isTypeSupported(t); })[0];
          recorder = new MediaRecorder(got, type ? { mimeType: type, audioBitsPerSecond: 32000 } : { audioBitsPerSecond: 32000 });
          recorder.addEventListener("dataavailable", function (e) { if (e.data && e.data.size) { chunks.push(e.data); } });
          recorder.addEventListener("stop", function () {
            release();
            if (!over) { send(new Blob(chunks, { type: recorder.mimeType || type || "audio/webm" })); }
          });
          recorder.start(1000);
          var from = Date.now();
          function tick() {
            var s = Math.floor((Date.now() - from) / 1000);
            if (s >= maxRecordingSeconds) { stop(); return; }
            time.textContent = Math.floor(s / 60) + ":" + ("0" + s % 60).slice(-2);
          }
          show("recording", "Listening…");
          tick();
          showSound();
          clock = setInterval(tick, 500);
          document.addEventListener("visibilitychange", hidden);
        }).catch(function (e) {
          release();
          if (over) { return; }
          show("idle", e && e.name === "NotAllowedError" ? "The microphone is not allowed. Allow it for Telegram in the phone's settings." : "The microphone does not work here.");
        });
      }
      function send(audio) {
        if (!audio.size) { show("idle", "Nothing was recorded."); return; }
        show("working", "Turning it into text…");
        api("api/dictate?id=" + encodeURIComponent(id), audio).then(function (r) {
          if (over) { return; }
          if (r.text) { insert(r.text); }
          show("idle", r.text ? "" : "No speech was heard.");
        }, function (e) {
          if (!over) { show("idle", (e && e.message) || "The recording was not sent."); }
        });
      }
      function insert(text) {
        var native = controlElement(field), at = native.selectionStart, before = native.value.slice(0, at), after = native.value.slice(native.selectionEnd);
        text = (before && !/\s$/.test(before) ? " " : "") + text + (after && !/^\s/.test(after) ? " " : "");
        native.setRangeText(text, at, native.selectionEnd, "end");
        native.dispatchEvent(new Event("input", { bubbles: true }));
        hap("success");
      }
      return {
        busy: function () { return state !== "idle"; },
        stop: stop,
        cancel: function () { over = true; stop(); release(); }
      };
    }

    function noteSheet(o, again, done) {
      var existing = find(o.id);
      function noteWith(text) {
        var n = { id: o.id, item: o.item, at: o.at, ord: o.ord, quote: o.quote, note: text, ts: existing ? existing.ts : Date.now() };
        if (o.ids) { n.ids = o.ids; n.parts = o.parts; }
        if (o.where) { n.where = o.where; }
        if (o.end !== undefined) { n.end = o.end; }
        return n;
      }
      var scrollRoot = document.scrollingElement || document.documentElement;
      var pagePosition = { x: window.pageXOffset || scrollRoot.scrollLeft || 0, y: window.pageYOffset || scrollRoot.scrollTop || 0 };
      function restorePagePosition() {
        function restore() {
          if (hasOpenSheet()) { return; }
          var current = window.pageYOffset || scrollRoot.scrollTop || 0;
          if (Math.abs(current - pagePosition.y) > 1) {
            window.scrollTo(pagePosition.x, pagePosition.y);
            scrollRoot.scrollTop = pagePosition.y;
          }
        }
        (window.requestAnimationFrame || function (f) { return setTimeout(f, 0); })(restore);
        // iOS can move the webview again after the note keyboard closes.
        setTimeout(restore, 300);
      }
      hap("light");
      var field = null, voice = null;
      sheetUI(existing ? "Edit note" : "Add a note", function (box, close, setShortcut) {
        var q = el("button", "aquote", o.quote);
        q.type = "button";
        q.setAttribute("aria-expanded", "false");
        q.setAttribute("aria-label", "Quoted text. Tap to show all of it.");
        q.addEventListener("click", function () {
          var on = q.classList.toggle("open");
          q.setAttribute("aria-expanded", on ? "true" : "false");
        });
        box.appendChild(q);
        if (o.line && !existing) {
          // A screen reader cannot press and hold a line, so it gets a button.
          var pickMore = button("Pick more lines", "sr-only");
          pickMore.tabIndex = -1; // the keyboard has Shift+Enter
          pickMore.addEventListener("click", function () { close(); startPicking(o.line); });
          box.appendChild(pickMore);
        }
        var ta = el("textarea", "atxt");
        var lab = uiField("Your note", ta, "nfield");
        ta.placeholder = "Write a note…";
        ta.rows = 4;
        ta.value = existing ? existing.note : "";
        controlElement(ta).setAttribute("autocapitalize", "sentences");
        box.appendChild(lab);
        var head = sheetHead(box, close, "Cancel");
        voice = dictation(box, head, ta);
        function save() {
          if (voice.busy()) { voice.stop(); return; } // read the text first
          var text = ta.value.trim();
          if (!text) { return; }
          setNote(noteWith(text));
          hap("success");
          close();
        }
        if (existing) {
          head.icon('<path d="M4 6.5h16M9 6.5V5a1.5 1.5 0 0 1 1.5-1.5h3A1.5 1.5 0 0 1 15 5v1.5M18.2 6.5l-.8 12a2 2 0 0 1-2 1.9H8.6a2 2 0 0 1-2-1.9l-.8-12M10 11v5M14 11v5"/>', "Delete note", "ndelete", function () {
            hap("light");
            confirmAsk({ title: "Delete this note?", message: "The note is removed from the list.", ok: "Delete", danger: true }, function () { dropNote(o.id); close(); });
          });
        }
        var sv = head.icon('<path d="m6 12.5 4 4 8-9"/>', "Save note", "nsave", save);
        function ok() { sv.disabled = !ta.value.trim(); }
        ok();
        ta.addEventListener("input", ok);
        enterRuns(ta, "done", save);
        setShortcut(function (e) {
          if (e.key !== "Enter") { return false; }
          save();
          return true;
        });
        field = ta;
        var content = box.parentNode;
        controlElement(ta).id = "note-text";
        content.setAttribute("initial-focus", "#note-text"); // the drawer must not take the focus away
      }, function () {
        voice.cancel();
        if (!again) { restorePagePosition(); focusInitialBlock(true); }
        if (done) { done(); }
        if (again) { again(); }
      });
      // iOS shows the keyboard only for a focus inside the tap itself.
      try { field.focus({ preventScroll: true }); } catch (e) { /* none */ }
      setTimeout(function () { try { if (document.activeElement !== controlElement(field)) { field.focus(); } } catch (e) { /* none */ } }, 30);
    }

    // --- the help sheet ---
    function helpSheet() {
      stopPicking();
      hap("light");
      sheetUI("How to annotate", function (box, close) {
        sheetHead(box, close, "Close");
        var rows = [
          ["Add a note", (touchOnly ? "Tap" : "Click") + " a paragraph, a list item, a table row, or a line of code."],
          ["Pick several lines", touchOnly ? "Press and hold a line, then drag. Or lift your finger and tap the last line." : "Shift+click the first line, then click the last one."],
          ["Answer fast", "Pick lines, then choose Yes or No in the menu next to them."],
          ["Change or delete a note", (touchOnly ? "Tap" : "Click") + " a numbered line, or open Review."]
        ];
        if (pg && pg.can_dictate) { rows.splice(1, 0, ["Speak a note", "In a note or in Review, tap the microphone, speak, and tap it again. The text goes into the field."]); }
        if (!touchOnly) { rows.splice(1, 0, ["Note on a few words", "Select the text, then click Note on selection."]); }
        rows.push(externalAnnotateMode
          ? ["Copy your notes", "Open Review and copy them. Sending works in Telegram."]
          : ["Send your notes", "Open Review, then tap the paper plane or press Return. Or press and hold Review to send at once."]);
        if (!touchOnly) { rows.push(["Keyboard", "J and K move, Enter opens a note, Shift+Enter picks lines, Esc cancels."]); }
        var list = el("dl", "ahelp-list");
        rows.forEach(function (r) {
          list.appendChild(el("dt", "", r[0]));
          list.appendChild(el("dd", "", r[1]));
        });
        box.appendChild(list);
        if (files) { box.appendChild(el("p", "shint", "Notes do not change the file. The agent reads them and can edit it.")); }
      }, function () { focusInitialBlock(true); });
    }

    // --- sending the notes, from the review sheet or without it ---
    var busy = false, reviewUI = null; // the open review sheet: { sync, close }
    function syncSend() {
      syncBar();
      if (reviewUI) { reviewUI.sync(); }
    }
    // sendDirect sends through the server (signed init data or a key
    // authenticated by the owner's Tailscale login). A retry keeps its act.
    function sendDirect(text) {
      var live = pend && Date.now() - pend.at < pendTTL ? pend : null;
      if (pend && (!live || live.text !== text)) {
        confirmAsk({
          title: live ? "Send these notes too?" : "Check before sending again",
          message: live ? "The earlier send may still reach the agent. Send these notes too?" : "The earlier send may still reach the agent. Check the topic first, then confirm if you still want to send again.",
          ok: live ? "Send" : "Send again"
        }, function () {
          pend = null;
          run(text);
        });
        return;
      }
      run(text);
    }
    function run(text) {
      var live = pend && Date.now() - pend.at < pendTTL && pend.text === text ? pend : null;
      var mine = live ? live.act : act(), tries = 0;
      pend = { act: mine, text: text, at: live ? live.at : Date.now() };
      // what this send holds: notes added or changed later stay when it succeeds
      var sent = notes.slice();
      var sentMsg = msg;
      persist();
      busy = true;
      syncSend();
      function finish(r) {
        busy = false;
        if (r.pending) {
          toast(r);
        } else {
          pend = null;
          if (r.ok) {
            notes = notes.filter(function (n) { return sent.indexOf(n) < 0; });
            if (msg === sentMsg) { msg = ""; }
            persist();
            refreshBadges();
            toast(r);
            if (reviewUI) { reviewUI.close(); }
            if (notes.length || msg || hasOpenSheet()) { return; } // the user goes on here
            if (tg && tg.close) { setTimeout(function () { tg.close(); }, 60); }
            return;
          }
          persist();
        }
        if (!r.pending) { toast(r); }
        syncSend();
      }
      function attempt() {
        api("api/annotate/send?id=" + encodeURIComponent(id), { act: mine, text: text, conv: pg.conv || undefined })
          .then(function (r) {
            if (r.pending && tries < 4) { tries++; setTimeout(attempt, 1500); return; }
            finish(r);
          })
          .catch(function (e) {
            var m = e.message || "The notes were not sent.";
            if (!e.status || e.status >= 500) {
              if (tries < 4) { tries++; setTimeout(attempt, 1500); return; }
              finish({ ok: false, pending: true, message: m + " The notes may still arrive." });
              return;
            }
            finish(tries > 0 || live // a refusal says nothing about the earlier attempt
              ? { ok: false, pending: true, message: m + " The earlier attempt may still have queued the notes; retry the same ID or check the topic." }
              : { ok: false, message: m });
          });
      }
      attempt();
    }
    function sendNow(text) {
      if (busy) { return; }
      if (sendPath() !== "direct") {
        toast({ ok: false, message: noSendText() });
        return;
      }
      if (utf8Length(text) > 16000) {
        toast({ ok: false, message: "These notes are too long to send (16000 bytes at most). Remove a note, or use Copy." });
        return;
      }
      sendDirect(text);
    }

    // --- the review sheet ---
    function reviewSheet() {
      var voice = null;
      stopPicking();
      hap("light");
      sheetUI("Review", function (box, close, setShortcut) {
        var listBox = el("div", "rlistn");
        function draw() {
          listBox.textContent = "";
          var all = sorted();
          if (!all.length) { listBox.appendChild(el("p", "shint", "No notes yet. Tap a paragraph in " + (files ? "a file" : "an answer") + " to add one.")); }
          all.forEach(function (n, i) {
            var row = el("div", "rnote " + noteKind(n));
            var main = el("button", "rmainn");
            main.type = "button";
            main.setAttribute("aria-label", "Edit note " + (i + 1));
            main.appendChild(el("span", "nbadge flat " + noteKind(n), String(i + 1)));
            var t = el("span", "rtext");
            t.appendChild(el("span", "rquote", n.quote));
            t.appendChild(el("span", "rbody", n.note));
            t.appendChild(el("span", "rat", files ? itemName(n.item) + (n.where ? " · " + n.where : "") : n.at));
            main.appendChild(t);
            main.addEventListener("click", function () {
              close(true);
              reviewUI = null;
              noteSheet({ id: n.id, item: n.item, at: n.at, ord: n.ord, quote: n.quote, ids: n.ids, parts: n.parts, where: n.where, end: n.end }, reviewSheet);
            });
            var x = button("✕", "fx", "Delete note " + (i + 1));
            x.addEventListener("click", function () {
              hap("light");
              confirmAsk({ title: "Delete this note?", message: "The note is removed from the list.", ok: "Delete", danger: true }, function () {
                dropNote(n.id);
                draw();
                sync();
              });
            });
            row.appendChild(main);
            row.appendChild(x);
            listBox.appendChild(row);
          });
        }
        box.appendChild(listBox);

        var mta = el("textarea", "atxt");
        mta.rows = 3;
        mta.value = msg;
        var mlab = uiField("Message to the agent (optional)", mta, "nfield");
        mta.placeholder = "Message to the agent (optional)";
        box.appendChild(mlab);

        var head = sheetHead(box, close, "Close"), sd = null;
        voice = dictation(box, head, mta);
        head.icon('<rect x="8.5" y="8.5" width="11.5" height="11.5" rx="2.5"/><path d="M5.5 15.5A1.5 1.5 0 0 1 4 14V6.5A2.5 2.5 0 0 1 6.5 4H14a1.5 1.5 0 0 1 1.5 1.5"/>', "Copy notes", "ncopy", function () {
          var text = taken();
          if (text) { copyText(text); }
        });
        if (!externalAnnotateMode) {
          sd = head.icon('<path d="M20.5 3.5 10.5 13.5M20.5 3.5l-6 17-4-7-7-4z"/>', "Send to agent", "nsave", submit);
          enterRuns(mta, "send", submit);
          sd.setAttribute("data-agent-confirm", "Sends these notes to the exact linked conversation.");
        }
        var hint = el("p", "shint", "");
        hint.setAttribute("role", "status");
        box.parentNode.insertBefore(hint, box); // always in sight, below the icons that it explains
        reviewUI = { sync: sync, close: close };

        function submit() {
          if (voice.busy()) { voice.stop(); return; } // read the text first
          var text = taken();
          if (text) { sendNow(text); }
        }
        // taken keeps the message and returns the whole text to send or copy.
        function taken() {
          msg = mta.value;
          persist();
          return compose();
        }
        function sync() {
          var empty = !sorted().length && !mta.value.trim();
          head.actions.querySelector(".ncopy").disabled = empty;
          if (sd) { sd.disabled = busy || empty || !sendPath(); }
          hint.textContent = busy ? "Sending…" : sd && !sendPath() ? noSendText() : sd && pg.notes_to ? "To: " + pg.notes_to : "";
        }
        mta.addEventListener("input", function () { msg = mta.value; persist(); sync(); });

        draw();
        sync();
        setShortcut(function (e) {
          var key = e.key.toLowerCase();
          if (key !== "enter" && key !== "y") { return false; }
          if (key === "enter") { submit(); return true; }
          var text = taken();
          if (text) { copyText(text); }
          return true;
        });
        setTimeout(function () { try { mta.focus(); } catch (e) { /* none */ } }, 30);
      }, function () { voice.cancel(); reviewUI = null; focusInitialBlock(true); });
    }
    whenUI(function () {
      var shortcutAPI = window.rexTgShortcuts;
      if (!shortcutAPI) { review.setAttribute("aria-keyshortcuts", "Meta+Shift+Enter Control+Shift+Enter"); return; }
      reviewKeys.textContent = shortcutAPI.formatShortcut("mod+shift+enter");
      review.setAttribute("aria-keyshortcuts", shortcutAPI.ariaKeyshortcuts("mod+shift+enter"));
    });
    // Press and hold sends at once, without the sheet. A shorter press opens it.
    var sendHold = null, sentByHold = false, sendHoldTime = 600;
    function endSendHold() {
      if (!sendHold) { return; }
      clearTimeout(sendHold.timer);
      sendHold = null;
      review.classList.remove("holding");
    }
    review.addEventListener("pointerdown", function (e) {
      endSendHold();
      if (externalAnnotateMode || e.button !== 0 || !e.isPrimary || !(sorted().length || msg.trim())) { return; }
      sendHold = { x: e.clientX, y: e.clientY, timer: setTimeout(function () {
        endSendHold();
        sentByHold = true;
        hap("medium");
        stopPicking();
        sendNow(compose());
      }, sendHoldTime) };
      review.classList.add("holding");
    });
    review.addEventListener("pointermove", function (e) {
      if (sendHold && (Math.abs(e.clientX - sendHold.x) > 12 || Math.abs(e.clientY - sendHold.y) > 12)) { endSendHold(); }
    });
    ["pointerup", "pointercancel", "pointerleave"].forEach(function (n) { review.addEventListener(n, endSendHold); });
    review.addEventListener("contextmenu", function (e) { e.preventDefault(); });
    review.addEventListener("click", function () { reviewSheet(); });
    // The click at the end of the hold must press nothing: not Review, and
    // nothing in a question that opened under the finger.
    window.addEventListener("click", function (e) {
      if (!sentByHold) { return; }
      sentByHold = false;
      e.preventDefault();
      e.stopImmediatePropagation();
    }, true);
    ["pointerdown", "keydown"].forEach(function (n) { window.addEventListener(n, function () { sentByHold = false; }, true); });
    // iOS can end a long press without a click.
    ["pointerup", "pointercancel"].forEach(function (n) { window.addEventListener(n, function () { setTimeout(function () { sentByHold = false; }, 400); }, true); });
    review.setAttribute("aria-description", externalAnnotateMode ? "" : "Press and hold to send the notes at once.");
    function openReviewShortcut() { if (!picked) { review.click(); } }
    whenUI(function () {
      var shortcutAPI = window.rexTgShortcuts;
      if (shortcutAPI && shortcutAPI.registerShortcut) {
        var stopReviewShortcut = shortcutAPI.registerShortcut("mod+shift+enter", openReviewShortcut, {
          allowInInput: false, description: "Review notes", when: function () { return !bar.hidden && !hasOpenSheet(); }
        });
        window.addEventListener("pagehide", stopReviewShortcut, { once: true });
      } else {
        document.addEventListener("keydown", function (ev) {
          if (bar.hidden || ev.defaultPrevented || ev.isComposing || ev.key !== "Enter" || !ev.shiftKey || !(ev.metaKey || ev.ctrlKey) || ev.altKey) { return; }
          if (hasOpenSheet()) { return; }
          var target = ev.target;
          if (target.closest && target.closest("input,textarea,select,[contenteditable]:not([contenteditable='false'])")) { return; }
          ev.preventDefault();
          openReviewShortcut();
        });
      }
    });

    // The server advertises direct sending only when this page has a current
    // signed identity or a key paired with the owner's Tailscale login.
    function sendPath() {
      if (pg && pg.can_send_notes && pg.thread) { return "direct"; }
      return "";
    }
    function noSendText() {
      if (pg && pg.kind === "changes" && !(pg.thread && pg.conv)) { return "The topic of this page is closed or has no agent session. Use Copy."; }
      if (files && !(pg.thread && pg.conv)) { return "The topic of this page is closed or has no agent session. Use Copy."; }
      if (pg && pg.kind === "answer" && !pg.thread) { return "This answer is from before Annotate; use Copy."; }
      if (keyMode && pg && pg.thread) { return "Sending notes needs your verified Tailscale login. Turn on Tailscale and reopen this page, or use Copy."; }
      if (!keyMode && initData && pg && pg.thread) { return "This page cannot send notes now. Close it and reopen it from Telegram, or use Copy."; }
      return "Send to agent works when Annotate is opened from its button under the message box. Use Copy instead.";
    }
    function copyText(text, message) {
      function done() { toast({ ok: true, message: message || "Copied. Paste it in the topic." }); }
      // The hidden textarea copies inside the tap (iOS needs that); the
      // clipboard API is the second try.
      var ta = el("textarea", "");
      ta.value = text;
      ta.readOnly = true;
      ta.setAttribute("aria-hidden", "true");
      ta.style.cssText = "position:fixed;top:0;left:0;width:1px;height:1px;opacity:0;";
      document.body.appendChild(ta);
      ta.select();
      try { ta.setSelectionRange(0, text.length); } catch (e) { /* older browser */ }
      var ok = false;
      try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
      document.body.removeChild(ta);
      if (ok) { done(); return; }
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(done, function () { byHand(text); });
      } else {
        byHand(text);
      }
    }
    function byHand(text) {
      toast({ ok: false, message: "Could not copy. Select the text and copy it." });
      sheetUI("Copy by hand", function (box, close) {
        box.appendChild(el("p", "shint", "Select the text and copy it."));
        var ta = el("textarea", "atxt");
        ta.readOnly = true;
        ta.rows = 10;
        ta.value = text;
        box.appendChild(ta);
        var row = el("div", "srow");
        var ok = button("Close", "btn primary big");
        ok.addEventListener("click", function () { close(); });
        row.appendChild(ok);
        box.appendChild(row);
        setTimeout(function () { try { ta.focus(); ta.select(); } catch (e) { /* none */ } }, 30);
      });
    }

    // --- the answers ---
    // ownText is the text of an element without its nested blocks.
    var nested = { UL: 1, OL: 1, P: 1, BLOCKQUOTE: 1, PRE: 1, TABLE: 1, DIV: 1 };
    function ownText(e) {
      var s = "";
      for (var n = e.firstChild; n; n = n.nextSibling) {
        if (n.nodeType === 1 && nested[n.tagName]) { continue; }
        if (n.nodeType === 1 && n.classList.contains("nbadge")) { continue; }
        s += n.textContent;
      }
      return s;
    }
    function oneLine(s) { return s.replace(/\s+/g, " ").trim(); }

    // markBlocks makes the paragraphs, items, headings, quotes, table rows,
    // and code lines of one answer tappable.
    function markBlocks(body, it) {
      var pres = body.querySelectorAll("pre");
      for (var i = 0; i < pres.length; i++) {
        var code = pres[i].querySelector("code") || pres[i];
        if (code.classList.contains("language-mermaid")) { continue; } // keep source line breaks for the diagram renderer
        if (code.children.length) { continue; } // text with markup: the whole block stays one
        var lines = code.textContent.replace(/\n$/, "").split("\n");
        code.textContent = "";
        lines.forEach(function (l, at) {
          var sp = el("span", "cl", l);
          if (it.lines) { sp._line = at + 1; }
          code.appendChild(sp);
        });
      }
      var cand = body.querySelectorAll("p, li, h1, h2, h3, h4, h5, h6, blockquote, tr, .cl, pre, .dl");
      var ord = 0;
      for (var j = 0; j < cand.length; j++) {
        var e = cand[j], tag = e.tagName, q;
        if (tag === "PRE") { if (e.querySelector(".cl")) { continue; } q = e.textContent.replace(/\s+$/, ""); }
        else if (e.classList.contains("dl")) {
          var text = e.querySelector(".t").textContent.replace(/\s+$/, ""), nums = e.querySelectorAll(".g i");
          if (!nums.length || !text) { continue; } // a hunk's head, or an empty line
          q = e.querySelector(".s").textContent + text;
          if (it.lines) { e._old = +nums[0].textContent; e._line = +nums[1].textContent; }
        }
        else if (tag === "TR") {
          q = Array.prototype.map.call(e.children, function (c) { return oneLine(c.textContent); }).join(" | ");
        }
        else if (tag === "LI" || tag === "BLOCKQUOTE") { q = oneLine(ownText(e)); }
        else if (e.classList.contains("cl")) { q = e.textContent.replace(/\s+$/, ""); if (!q.trim()) { continue; } }
        else { q = oneLine(e.textContent); }
        if (!q.trim()) { continue; }
        var nid = it.id + ":" + ord;
        e.setAttribute("data-bk", nid);
        e.setAttribute("tabindex", "0");
        e.setAttribute("aria-keyshortcuts", "j k Enter Space");
        e._bk = { id: nid, item: it.id, at: it.at, ord: ord, quote: q, line: e._line, old: e._old };
        e._bkRegistry = blocks;
        (blocks[nid] = blocks[nid] || []).push(e);
        detachOldNotes(nid, q);
        ord++;
      }
    }

    // An older version can have numbered the lines of an answer differently. A
    // saved note whose quote is not this line's text stays in Review, but
    // marks no line. Its new id leaves the old one to a new note there.
    function detachOldNotes(nid, quote) {
      notes.forEach(function (n) {
        if (n.id === nid && n.quote !== quote) { n.id = nid + ":old" + (n.ts || ""); }
        var at = n.ids && n.parts ? n.ids.indexOf(nid) : -1;
        if (at >= 0 && n.parts[at] !== quote) { n.ids = []; n.id += ":old" + (n.ts || ""); }
      });
    }

    // whereIs names the lines of some blocks of a text file or a diff. In a diff,
    // only removed lines have no new number: then the old numbers count.
    function whereIs(bs) {
      var key = bs.some(function (b) { return b && b.line; }) ? "line" : "old";
      var ns = bs.map(function (b) { return b && b[key]; }).filter(Boolean);
      if (!ns.length) { return ""; }
      var a = ns[0], b = ns[ns.length - 1], what = key === "old" ? "Old line" : "Line";
      return a === b ? what + " " + a : what + "s " + a + "–" + b;
    }
    function at(bid) { return blocks[bid] && blocks[bid][0]._bk; }
    // nearOf is the text right before and after the lines of a note. It tells
    // equal lines, such as "}", apart.
    function nearOf(n) {
      var ids = n.ids || [n.id], a = at(ids[0]), b = at(ids[ids.length - 1]);
      if (!a || !b) { return undefined; }
      return [a.ord - 1, b.ord + 1].map(function (ord) { return (at(n.item + ":" + ord) || { quote: "" }).quote; }).join("\n");
    }
    function repeated(quote) {
      return Object.keys(blocks).filter(function (bid) { return at(bid).quote === quote; }).length > 1;
    }
    // A file can change while its notes wait: name their lines again.
    function renumber(path) {
      var change = isChange(path);
      function has(b, line) { // a selected part of a line of a diff has the sign too
        return change ? b.quote.charAt(0) === line.charAt(0) && b.quote.indexOf(line.slice(1).trim()) >= 0 : b.quote.indexOf(line.trim()) >= 0;
      }
      notes.forEach(function (n) {
        if (n.item !== path) { return; }
        if (n.ord % 1) { // a selection: its first and last line
          var ls = n.quote.split("\n"), a = at(path + ":" + Math.floor(n.ord)), b = at(path + ":" + n.end);
          var same = a && b && has(a, ls[0]) && has(b, ls[ls.length - 1]);
          n.where = same ? whereIs([a, b]) : "";
          return;
        }
        var ids = n.ids || [n.id], near = nearOf(n);
        if (near !== undefined && n.near !== undefined && near !== n.near && ids.every(function (bid) { return at(bid) && repeated(at(bid).quote); })) {
          // It may be another one of the equal lines.
          n.id += ":old" + (n.ts || "");
          if (n.ids) { n.ids = []; }
          n.where = "";
          return;
        }
        if (near !== undefined) { n.near = near; }
        n.where = ids.every(at) ? whereIs(ids.map(at)) : "";
      });
      persist();
    }

    function blockOf(node, body) {
      var e = node && node.nodeType === 1 ? node : node && node.parentNode;
      while (e && e !== body) {
        if (e._bk) { return e; }
        e = e.parentNode;
      }
      return null;
    }

    function answerBlockShortcutEnabled() {
      var active = document.activeElement;
      return document.body.classList.contains("annot") && !hasOpenSheet() &&
        !(active && active.closest && active.closest("a,button,input,textarea,select,[contenteditable]:not([contenteditable='false'])"));
    }
    function moveAnswerBlock(direction) {
      if (!answerBlockShortcutEnabled()) { return; }
      var active = document.activeElement;
      var current = blockOf(active, page);
      var targets = page.querySelectorAll(".ans [data-bk]");
      if (files) { targets = Array.prototype.filter.call(targets, function (e) { return e.offsetParent; }); } // not those of the other tab
      if (!targets.length) { return; }
      var index = current ? Array.prototype.indexOf.call(targets, current) : -1;
      if (index < 0) { index = direction > 0 ? -1 : targets.length; }
      var next = targets[index + direction];
      if (next) { next.focus(); }
    }
    whenUI(function () {
      var shortcutAPI = window.rexTgShortcuts;
      if (shortcutAPI && shortcutAPI.registerShortcut) {
        var stopNextBlock = shortcutAPI.registerShortcut("j", function () { moveAnswerBlock(1); }, { repeat: true, allowInInput: false, description: "Next answer block", when: answerBlockShortcutEnabled });
        var stopPreviousBlock = shortcutAPI.registerShortcut("k", function () { moveAnswerBlock(-1); }, { repeat: true, allowInInput: false, description: "Previous answer block", when: answerBlockShortcutEnabled });
        window.addEventListener("pagehide", function () { stopNextBlock(); stopPreviousBlock(); }, { once: true });
      } else {
        document.addEventListener("keydown", function (ev) {
          if (ev.defaultPrevented || ev.isComposing || ev.metaKey || ev.ctrlKey || ev.altKey) { return; }
          var key = ev.key.toLowerCase(), direction = key === "j" ? 1 : key === "k" ? -1 : 0;
          if (!direction || hasOpenSheet()) { return; }
          if (ev.target.closest && ev.target.closest("a,button,input,textarea,select,[contenteditable]:not([contenteditable='false'])")) { return; }
          moveAnswerBlock(direction);
          if (document.activeElement !== ev.target) { ev.preventDefault(); }
        });
      }
    });

    function openBlock(e) {
      var b = e._bk;
      if (!find(b.id)) {
        // The line is part of a note on several lines: edit that note.
        var many = notes.filter(function (n) { return n.ids && n.ids.indexOf(b.id) >= 0; })[0];
        if (many) { noteSheet(many); return; }
      }
      noteSheet({ id: b.id, item: b.item, at: b.at, ord: b.ord, quote: b.quote, where: whereIs([b]), line: e });
    }

    // --- one note on several lines of an answer ---
    function pickedLines() { return picked.lines.slice(picked.from, picked.to + 1); }
    function paintPicked() {
      picked.lines.forEach(function (e, i) { e.classList.toggle("picked", i >= picked.from && i <= picked.to); });
      var n = picked.to - picked.from + 1;
      popCount.textContent = n + (n === 1 ? " line" : " lines");
    }
    // placePop puts the menu below the picked lines, or above them, always on
    // the screen. It scrolls with the text.
    function placePop() {
      pop.hidden = !picked || picked.drag || hasOpenSheet();
      if (pop.hidden) { return; }
      var ls = pickedLines(), h = pop.offsetHeight, w = pop.offsetWidth;
      var first = ls[0].getBoundingClientRect(), last = ls[ls.length - 1].getBoundingClientRect();
      var head = document.querySelector(".top").getBoundingClientRect().bottom + 6;
      var low = bar.getBoundingClientRect().top - 6 - h;
      var y = last.bottom + 8;
      if (y > low && first.top - h - 8 >= head) { y = first.top - h - 8; }
      pop.style.top = Math.max(head, Math.min(y, low)) + window.pageYOffset + "px";
      pop.style.left = Math.max(8, (document.documentElement.clientWidth - w) / 2) + "px";
    }
    function startPicking(e, drag) {
      stopPicking();
      var lines = Array.prototype.slice.call(e.closest(".ans").querySelectorAll("[data-bk]")), i = lines.indexOf(e);
      picked = { lines: lines, from: i, to: i, drag: !!drag };
      paintPicked();
      placePop();
      try { e.focus({ preventScroll: true }); } catch (err) { /* focus is unavailable */ }
    }
    function stopPicking() {
      if (!picked) { return; }
      picked.lines.forEach(function (e) { e.classList.remove("picked"); });
      picked = null;
      placePop();
    }
    // pickTo extends the nearest side to a line outside the picked ones; a line
    // inside them becomes the last one.
    function pickTo(e) {
      var i = picked.lines.indexOf(e);
      if (i < 0) {
        toast({ ok: false, message: "Pick lines of the same " + (files ? "file." : "answer.") });
        return;
      }
      if (i < picked.from) { picked.from = i; } else { picked.to = i; }
      hap("light");
      paintPicked();
      placePop();
    }
    function pickedNote() {
      var bs = pickedLines().map(function (e) { return e._bk; }), b = bs[0];
      if (bs.length === 1) { return { id: b.id, item: b.item, at: b.at, ord: b.ord, quote: b.quote, where: whereIs([b]) }; }
      return {
        id: b.item + ":m" + bs.map(function (x) { return x.ord; }).join("-"), item: b.item, at: b.at, ord: b.ord,
        quote: bs.map(function (x) { return x.quote; }).join("\n"),
        ids: bs.map(function (x) { return x.id; }), parts: bs.map(function (x) { return x.quote; }),
        where: whereIs(bs)
      };
    }
    function notePicked() {
      var o = pickedNote(), before = find(o.id);
      noteSheet(o, null, function () {
        if (find(o.id) !== before) { stopPicking(); return; }
        setTimeout(placePop, 320); // after the page is back at its position
      });
      placePop();
    }
    function quickPicked(text) {
      var o = pickedNote(), old = find(o.id);
      if (old && noteKind(old) === "comment") { notePicked(); return; } // do not replace a written note unseen
      o.note = text;
      o.ts = old ? old.ts : Date.now();
      var n = picked.to - picked.from + 1;
      setNote(o);
      stopPicking();
      toast({ ok: true, message: text + " saved on " + n + (n === 1 ? " line." : " lines.") });
    }
    document.addEventListener("keydown", function (ev) {
      if (picked && ev.key === "Escape" && !ev.defaultPrevented && !hasOpenSheet()) { ev.preventDefault(); stopPicking(); }
    });
    var popTimer = null;
    function placePopSoon() { clearTimeout(popTimer); popTimer = setTimeout(placePop, 150); }
    window.addEventListener("scroll", placePopSoon, { passive: true, capture: true }); // also of a panel
    window.addEventListener("resize", placePopSoon);

    // --- press and hold, then drag ---
    var holdTime = 400, holdSlop = 10;
    var hold = null, heldAt = 0; // hold: { line, x, y, start, last, on, timer, frame }
    function lineAt(y) {
      var best = null, least = Infinity;
      picked.lines.forEach(function (e) {
        var r = e.getBoundingClientRect(), d = y < r.top ? r.top - y : y > r.bottom ? y - r.bottom : 0;
        if (d <= least) { least = d; best = e; } // the later of two is the inner one
      });
      return best;
    }
    function dragTo(y) {
      hold.y = y;
      var i = picked.lines.indexOf(lineAt(y));
      if (i === hold.last) { return; }
      hold.last = i;
      picked.from = Math.min(hold.start, i);
      picked.to = Math.max(hold.start, i);
      hap("light");
      paintPicked();
    }
    // Near the top or the bottom, the page scrolls under the finger.
    function dragScroll() {
      if (!hold || !hold.on) { return; }
      var top = document.querySelector(".top").getBoundingClientRect().bottom + 40, low = bar.getBoundingClientRect().top - 40;
      var by = hold.y < top ? (hold.y - top) / 6 : hold.y > low ? (hold.y - low) / 6 : 0;
      if (by) {
        var box = hold.line.parentNode; // the wide layout of Changes scrolls in a panel
        while (box && box !== document.body && !(box.scrollHeight > box.clientHeight + 1 && /auto|scroll/.test(getComputedStyle(box).overflowY))) { box = box.parentNode; }
        (box && box !== document.body ? box : window).scrollBy(0, Math.max(-14, Math.min(14, by)));
        dragTo(hold.y);
      }
      hold.frame = window.requestAnimationFrame(dragScroll);
    }
    function endHold() {
      if (!hold) { return false; }
      var on = hold.on;
      clearTimeout(hold.timer);
      window.cancelAnimationFrame(hold.frame);
      hold.line.classList.remove("pressed");
      hold = null;
      if (on && picked) { picked.drag = false; placePop(); }
      return on;
    }
    function holdToPick(body) {
      body.addEventListener("touchstart", function (ev) {
        endHold();
        if (outsideTap) { return; } // it closes a menu
        var b = ev.touches.length === 1 && !(ev.target.closest && ev.target.closest("a,button")) && blockOf(ev.target, body);
        if (!b) { return; }
        var t = ev.touches[0];
        hold = { line: b, x: t.clientX, y: t.clientY };
        b.classList.add("pressed");
        hold.timer = setTimeout(function () {
          b.classList.remove("pressed");
          hold.on = true;
          startPicking(b, true);
          hold.start = hold.last = picked.from;
          hap("light");
          hold.frame = window.requestAnimationFrame(dragScroll);
        }, holdTime);
      }, { passive: true });
      body.addEventListener("touchmove", function (ev) {
        if (!hold) { return; }
        var t = ev.touches[0];
        if (hold.on) {
          if (ev.cancelable) { ev.preventDefault(); }
          dragTo(t.clientY);
        } else if (Math.abs(t.clientX - hold.x) > holdSlop || Math.abs(t.clientY - hold.y) > holdSlop) { endHold(); } // a scroll
      }, { passive: false });
      body.addEventListener("touchend", function (ev) {
        if (!endHold()) { return; }
        if (ev.cancelable) { ev.preventDefault(); }
        heldAt = Date.now();
      });
      body.addEventListener("touchcancel", endHold);
      body.addEventListener("contextmenu", function (ev) { if (hold) { ev.preventDefault(); } });
    }

    var bookmarkIcon = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6.75 3.75h10.5A1.75 1.75 0 0 1 19 5.5V21l-7-4.25L5 21V5.5a1.75 1.75 0 0 1 1.75-1.75Z"/></svg>';
    var savedBookmarkIcon = '<svg viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M6.75 3.75h10.5A1.75 1.75 0 0 1 19 5.5V21l-7-4.25L5 21V5.5a1.75 1.75 0 0 1 1.75-1.75Z"/></svg>';

    function setBookmarkButton(item, control, saving) {
      control.innerHTML = item.bookmarked ? savedBookmarkIcon : bookmarkIcon;
      control.classList.toggle("saved", !!item.bookmarked);
      control.classList.toggle("pending", !!saving);
      control.disabled = !!item.bookmarked || !!saving;
      var label = saving ? "Saving answer to Bookmarks" : item.bookmarked ? "Answer saved to Bookmarks" : "Save full answer to Bookmarks";
      control.setAttribute("aria-label", label);
      control.title = label;
      if (saving) { control.setAttribute("aria-busy", "true"); }
      else { control.removeAttribute("aria-busy"); }
    }

    function saveAnswerBookmark(item, control) {
      if (control.disabled || !item.bookmarkable) { return; }
      setBookmarkButton(item, control, true);
      api("api/annotate/bookmark?id=" + encodeURIComponent(id), { answer: item.id })
        .then(function (r) {
          if (!r.bookmarked) { throw new Error("This answer is no longer available to save."); }
          item.bookmarked = true;
          setBookmarkButton(item, control, false);
          toast({ ok: true, message: r.created ? "Answer saved to Bookmarks." : "This answer is already in Bookmarks." });
        })
        .catch(function (e) {
          setBookmarkButton(item, control, false);
          toast({ ok: false, message: e.message || "Could not save this answer. Try again." });
        });
    }

    function card(it) {
      var c = el("article", "ans-card");
      var h = el("div", "ans-head");
      h.appendChild(el("span", "ans-at", it.at));
      if (!externalAnnotateMode && !externalAnswerMode && pg && pg.kind === "annotate" && it.bookmarkable) {
        var saveAnswer = button("", "ibtn ans-bookmark");
        setBookmarkButton(it, saveAnswer, false);
        saveAnswer.addEventListener("click", function () { saveAnswerBookmark(it, saveAnswer); });
        h.appendChild(saveAnswer);
      }
      c.appendChild(h);
      var body = el("div", "ans content");
      body.innerHTML = it.html; // rendered and escaped by rex-tg
      scrollTables(body);
      wireFileMentions(body, "");
      markBlocks(body, it);
      renderMermaid(body);
      c.appendChild(body);
      wire(body, it);
      return c;
    }

    // wire makes the blocks of body tappable.
    function wire(body, it) {
      holdToPick(body);
      body.addEventListener("click", function (ev) {
        if (Date.now() - heldAt < 350) { return; } // the end of a hold, not a tap
        if (ev.target.closest && ev.target.closest("a")) { return; }
        var s = window.getSelection && window.getSelection();
        if (!ev.shiftKey && s && !s.isCollapsed && String(s).trim()) { return; } // the reader is selecting
        var b = blockOf(ev.target, body);
        if (!b) { return; }
        if (ev.shiftKey && s) { s.removeAllRanges(); } // Shift+click also selects text
        if (picked) { pickTo(b); return; }
        if (ev.shiftKey) { startPicking(b); return; }
        openBlock(b);
      });
      body.addEventListener("keydown", function (ev) {
        if (ev.metaKey || ev.ctrlKey || ev.altKey) { return; }
        if (ev.key !== "Enter" && ev.key !== " ") { return; }
        if (!ev.target._bk) { return; }
        ev.preventDefault();
        if (ev.repeat) { return; } // such as the Enter that saved a note
        if (picked && ev.key === "Enter" && !ev.shiftKey) { notePicked(); return; }
        if (picked) { pickTo(ev.target); return; }
        if (ev.shiftKey) { startPicking(ev.target); return; }
        openBlock(ev.target);
      });
      body._item = it;
    }

    function drawFoot() {
      foot.textContent = "";
      foot.className = "afoot";
      if (loading) {
        for (var i = 0; i < 2; i++) { foot.appendChild(el("div", "skel ans-skel")); }
        return;
      }
      if (failed) {
        foot.className = "afoot err";
        foot.appendChild(el("div", "tnote", failed));
        var again = button("Try again", "btn");
        again.addEventListener("click", function () { loadMore(); });
        foot.appendChild(again);
        return;
      }
      if (more) {
        var lm = button("Load older", "btn");
        lm.addEventListener("click", function () { loadMore(); });
        foot.appendChild(lm);
      } else if (oldest) {
        foot.appendChild(el("div", "tnote", "No older answers"));
      } else {
        var e = el("div", "empty");
        e.appendChild(el("div", "eico", "💬"));
        e.appendChild(el("div", "etitle", "No answers yet in this topic."));
        foot.appendChild(e);
      }
    }

    var firstItems = "";
    if (!whole && !initial && !files) {
      // The kept answers give way to the Mac's, when these are different.
      onFresh = function () {
        var path = "api/annotate?id=" + encodeURIComponent(id);
        if (ready[path] && JSON.stringify(ready[path]) === firstItems) {
          delete ready[path];
          focusInitialBlock();
          watch(); // older answers did not load while the page was stale
          return;
        }
        stopPicking();
        list.textContent = "";
        oldest = 0;
        more = firstLoad = true;
        failed = "";
        loadMore();
      };
    }
    function loadMore() {
      if (loading || (!more && !failed) || (stale && !firstLoad)) { return; }
      loading = true;
      failed = "";
      drawFoot();
      api("api/annotate?id=" + encodeURIComponent(id) + (oldest ? "&before=" + encodeURIComponent(oldest) : ""))
        .then(function (r) {
          if (r.title && firstLoad) { pageHead("annotate", r.title); }
          if (firstLoad) { firstItems = JSON.stringify(r); }
          firstLoad = false;
          (r.items || []).forEach(function (it) {
            list.appendChild(card(it));
            oldest = it.id;
          });
          more = !!r.more && !!(r.items && r.items.length);
          refreshBadges();
          focusInitialBlock();
        })
        .catch(function (e) { failed = e.message || "The answers could not be loaded."; })
        .then(function () {
          loading = false;
          drawFoot();
          watch();
        });
    }

    // Near the bottom, the next older answers load by themselves.
    var seen = null;
    if (window.IntersectionObserver) {
      seen = new IntersectionObserver(function (es) {
        if (es.some(function (x) { return x.isIntersecting; }) && !loading && more && !failed) { loadMore(); }
      }, { rootMargin: "400px 0px" });
    }
    function watch() {
      if (!seen) { return; }
      seen.unobserve(sentinel); // observing again reports the sentinel once more
      seen.observe(sentinel);
    }

    // --- a note on a selection ---
    // selectedBlocks returns the first and the last block with selected text: a
    // selection can end before the first character of the next line.
    function selectedBlocks(range, body) {
      var first = blockOf(range.startContainer, body), last = blockOf(range.endContainer, body);
      if (!first || !last || first === last) { return [first, last]; }
      var all = Array.prototype.slice.call(body.querySelectorAll("[data-bk]")), i = all.indexOf(first), j = all.indexOf(last);
      function empty(e) {
        var r = document.createRange(), t = e.classList.contains("dl") ? e.querySelector(".t") : e; // not the numbers of a diff
        r.selectNodeContents(t);
        if (e === first && t.contains(range.startContainer)) { r.setStart(range.startContainer, range.startOffset); }
        if (e === last) {
          if (t.contains(range.endContainer)) { r.setEnd(range.endContainer, range.endOffset); }
          else { r.collapse(true); }
        }
        return !r.toString().trim();
      }
      while (i < j && empty(all[i])) { i++; }
      while (j > i && empty(all[j])) { j--; }
      return [all[i], all[j]];
    }
    // selectedChange is the selected text of a diff, with the sign of each line.
    function selectedChange(range, first, last) {
      var out = [];
      for (var e = first; e; e = e === last ? null : e.nextElementSibling) {
        var t = e.querySelector(".t"), s = e.querySelector(".s"), r = document.createRange();
        if (!s) { continue; } // a hunk's head
        r.selectNodeContents(t);
        if (t.contains(range.startContainer)) { r.setStart(range.startContainer, range.startOffset); }
        if (t.contains(range.endContainer)) { r.setEnd(range.endContainer, range.endOffset); }
        out.push((s.textContent + r.toString()).replace(/\s+$/, ""));
      }
      return out.join("\n");
    }
    var sel = null, hideTimer = null;
    function hidePill() { pill.hidden = true; sel = null; }
    if (!externalAnswerMode && !touchOnly) {
      document.addEventListener("selectionchange", function () {
        clearTimeout(hideTimer);
        hideTimer = setTimeout(function () {
          var s = window.getSelection && window.getSelection();
          if (!s || s.isCollapsed || !s.rangeCount) { hidePill(); return; }
          var text = s.toString().replace(/\s+$/, "").replace(/^\s+/, "");
          var a = s.anchorNode && (s.anchorNode.nodeType === 1 ? s.anchorNode : s.anchorNode.parentNode);
          var f = s.focusNode && (s.focusNode.nodeType === 1 ? s.focusNode : s.focusNode.parentNode);
          var ba = a && a.closest ? a.closest(".ans") : null, bf = f && f.closest ? f.closest(".ans") : null;
          if (!text || !ba || ba !== bf || !ba._item) { hidePill(); return; }
          var ends = selectedBlocks(s.getRangeAt(0), ba), blk = ends[0], last = ends[1];
          if (blk && last && blk.classList.contains("dl")) { text = selectedChange(s.getRangeAt(0), blk, last); }
          sel = { item: ba._item.id, at: ba._item.at, ord: (blk ? blk._bk.ord : 0) + 0.5, quote: text };
          if (files && blk && last) { sel.where = whereIs([blk._bk, last._bk]); sel.end = last._bk.ord; }
          pill.hidden = false;
        }, 200);
      });
      pill.addEventListener("pointerdown", function (e) { e.preventDefault(); });
      pill.addEventListener("click", function () {
        if (!sel) { return; }
        var o = sel;
        hidePill();
        try { window.getSelection().removeAllRanges(); } catch (e) { /* none */ }
        noteSheet({ id: o.item + ":s" + Date.now(), item: o.item, at: o.at, ord: o.ord, quote: o.quote, where: o.where, end: o.end });
      });
    }

    if (files) {
      return {
        // chip opens Review from a list of files. It hides without notes.
        chip: function () {
          var c = chip("");
          c.addEventListener("click", function () { reviewSheet(); });
          countWatch.push(function (n) {
            c.hidden = !n;
            c.textContent = "Review " + n + (n === 1 ? " note" : " notes");
          });
          syncBar();
          return c;
        },
        // view is one place that shows a file or a change. Project has two, in
        // tabs: the one that is not in sight is paused, and keeps its blocks.
        view: function () {
          var open = null, paused = false;
          function leave() {
            stopPicking();
            endHold();
            hidePill();
          }
          function bars(on) {
            document.body.classList.toggle("annot", on);
            bar.hidden = !on;
          }
          function enter() {
            blocks = open;
            bars(true);
            refreshBadges();
          }
          return {
            show: function (body, item, lines) {
              var it = { id: item, at: "", lines: lines }, before = blocks;
              blocks = open = {};
              body.classList.add("ans");
              markBlocks(body, it);
              renumber(item);
              wire(body, it);
              if (paused) { blocks = before; } else { enter(); }
            },
            hide: function (keepBar) {
              open = null;
              if (paused) { return; }
              leave();
              blocks = {};
              if (!keepBar) { bars(false); }
            },
            pause: function () {
              paused = true;
              leave();
              bars(false);
            },
            resume: function () {
              if (!paused) { return; }
              paused = false;
              if (open) { enter(); }
            }
          };
        }
      };
    }
    if (whole) {
      var one = { id: 1, at: (pg && pg.at) || "" };
      page.className = "ans";
      hideRepeatedSubtitle(pg && pg.title, page.textContent);
      if (canOpenExternalAnswer && !externalAnswerMode) {
        menuItem(openIcon, "Open in browser", openExternalAnswerPage);
      }
      wireFileMentions(page, "");
      if (!externalAnswerMode) {
        markBlocks(page, one);
        wire(page, one);
        refreshBadges();
        focusInitialBlock();
      }
    } else if (initial) {
      initial.data.items.forEach(function (it, index) {
        var body = list.children[index].querySelector(".ans");
        markBlocks(body, it);
        scrollTables(body);
        wire(body, it);
        renderMermaid(body);
        oldest = it.id;
      });
      firstLoad = false;
      more = !!initial.data.more && !!oldest;
      refreshBadges();
      focusInitialBlock();
      drawFoot();
      watch();
    } else {
      syncBar();
      loadMore();
    }
  }

  // --- reusable message templates ---

  function templatesPage(pg) {
    document.body.classList.remove("fill", "annot");
    page.className = "templates";
    page.textContent = "";
    var toolbar = el("div", "template-toolbar");
    var intro = el("p", "template-intro", "Create reusable messages. Shared templates and their order sync across your devices.");
    var add = button("", "btn primary template-add", "New template");
    add.title = "New template";
    add.innerHTML = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" aria-hidden="true"><path d="M12 5v14M5 12h14"/></svg>';
    toolbar.appendChild(intro);
    toolbar.appendChild(add);
    var batch = el("div", "template-batch");
    var sendSelected = button("Send selected (0)", "btn primary");
    sendSelected.setAttribute("data-agent-confirm", "Sends the selected templates to the exact linked conversation.");
    var uncheckAll = button("Uncheck all", "btn");
    batch.appendChild(sendSelected);
    batch.appendChild(uncheckAll);
    batch.hidden = true;
    var list = el("div", "template-list");
    var hint = el("p", "hint", "");
    var pendingBox = el("div", "template-pending");
    page.appendChild(toolbar);
    page.appendChild(batch);
    page.appendChild(hint);
    page.appendChild(pendingBox);
    page.appendChild(list);

    var templatesKey = "rex-tg.templates.v1";
    var pendingKey = "rex-tg.templates.pending." + id;
    var maxTemplates = 50, pendingTTL = 10 * 60 * 1000, sending = false, reordering = false, pending = null;
    var canSend = !!(pg && pg.can_send_templates && pg.thread && pg.conv);
    var canEdit = !!(pg && pg.can_manage_templates), templatesReady = false, migrationWarning = "", migrationBlocked = false, migrationError = "";

    function readTemplates() {
      try {
        var raw = JSON.parse(load(templatesKey) || "[]");
        if (!(raw instanceof Array)) { return []; }
        return raw.filter(function (t) {
          return t && /^[0-9a-f]{32}$/.test(t.id || "") && typeof t.name === "string" &&
            t.name.trim().length > 0 && t.name.length <= 80 && typeof t.text === "string" &&
            t.text.trim().length > 0 && utf8Length(t.text) <= 16000;
        }).slice(0, maxTemplates).sort(function (a, b) { return (b.updated || 0) - (a.updated || 0); });
      } catch (e) { return []; }
    }
    function readPending() {
      try {
        var p = JSON.parse(load(pendingKey) || "null");
        if (p && /^[0-9a-f]{32}$/.test(p.act || "") && typeof p.text === "string" && isFinite(p.at)) { return p; }
      } catch (e) { /* no usable action */ }
      return null;
    }
    function writePending(p) {
      try {
        if (p) { localStorage.setItem(pendingKey, JSON.stringify(p)); }
        else { localStorage.removeItem(pendingKey); }
        return true;
      } catch (e) { return false; }
    }
    var items = [], legacyItems = readTemplates(), selectedIDs = [];
    pending = readPending();

    function selectedTemplates() {
      var byID = {};
      items.forEach(function (t) { byID[t.id] = t; });
      return selectedIDs.map(function (selectedID) { return byID[selectedID]; }).filter(Boolean);
    }
    function selectionRank(templateID) { return selectedIDs.indexOf(templateID) + 1; }
    function toggleTemplateSelection(template) {
      if (sending || reordering || !templatesReady) { return; }
      var index = selectedIDs.indexOf(template.id);
      if (index < 0) { selectedIDs.push(template.id); }
      else { selectedIDs.splice(index, 1); }
      hap("light");
      draw();
      var next = list.querySelector('[data-template-select="' + template.id + '"] button');
      if (next) { next.focus(); }
    }
    function clearTemplateSelection() {
      if (!selectedIDs.length || sending || reordering) { return; }
      selectedIDs = [];
      draw();
      var first = list.querySelector(".template-select");
      if (first) { first.focus(); }
    }

    function setTemplates(remote, deleted) {
      var saved = remote || [], ids = {};
      (deleted || []).forEach(function (id) {
        legacyItems = legacyItems.filter(function (t) { return t.id !== id; });
      });
      saved.forEach(function (t) { ids[t.id] = true; });
      legacyItems = legacyItems.filter(function (t) { return !ids[t.id]; });
      save(templatesKey, legacyItems.length ? JSON.stringify(legacyItems) : null);
      items = saved.concat(legacyItems);
      var available = {};
      items.forEach(function (t) { available[t.id] = true; });
      selectedIDs = selectedIDs.filter(function (selectedID) { return available[selectedID]; });
      migrationWarning = legacyItems.length
        ? "Some templates saved on this device are not synced yet. They remain available here."
        : "";
    }

    function moveTemplate(index, direction) {
      var shared = Math.max(0, items.length - legacyItems.length), target = index + direction;
      if (!canEdit || sending || reordering || index < 0 || index >= shared || target < 0 || target >= shared) { return; }
      var expected = items.slice(0, shared).map(function (t) { return t.id; });
      var ids = expected.slice();
      var moved = ids.splice(index, 1)[0];
      ids.splice(target, 0, moved);
      reordering = true;
      draw();
      api("api/templates?id=" + encodeURIComponent(id), { op: "reorder", expected: expected, ids: ids }).then(function (r) {
        setTemplates(r.templates, r.deleted);
        toast({ ok: true, message: "Template order saved across your devices." });
      }).catch(function (e) {
        if (e.status === 409) {
          toast({ ok: false, message: "The shared list changed. Loading its latest order." });
          return api("api/templates?id=" + encodeURIComponent(id)).then(function (r) {
            setTemplates(r.templates, r.deleted);
          }).catch(function () {
            toast({ ok: false, message: "Could not refresh the shared template list. Close and reopen Templates." });
          });
        }
        toast({ ok: false, message: e.message || "Could not save the template order." });
      }).finally(function () {
        reordering = false;
        draw();
      });
    }

    function editTemplate(existing) {
      hap("light");
      sheetUI(existing ? "Edit template" : "New template", function (box, close) {
        var name = el("input", "template-name");
        name.type = "text";
        name.maxLength = 80;
        name.autocomplete = "off";
        name.value = existing ? existing.name : "";
        var nameField = uiField("Name", name, "alabel");
        var text = el("textarea", "atxt");
        text.rows = 7;
        text.maxLength = 16000;
        text.value = existing ? existing.text : "";
        var textField = uiField("Message", text, "alabel");
        var message = el("p", "shint", "This exact text is sent to the agent. Maximum 16,000 bytes.");
        var row = el("div", "srow");
        var saveButton = button("Save template", "btn primary big");
        var cancel = button("Cancel", "btn big");
        row.appendChild(saveButton);
        row.appendChild(cancel);
        box.appendChild(nameField);
        box.appendChild(textField);
        box.appendChild(message);
        box.appendChild(row);
        if (existing) {
          var remove = button("Delete template", "btn danger wide");
          box.appendChild(remove);
          remove.addEventListener("click", function () {
            confirmAsk({ title: "Delete this template?", message: "This removes it from all your devices.", ok: "Delete", danger: true }, function () {
              remove.disabled = true;
              api("api/templates?id=" + encodeURIComponent(id), { op: "delete", id: existing.id }).then(function (r) {
                legacyItems = legacyItems.filter(function (t) { return t.id !== existing.id; });
                setTemplates(r.templates);
                close();
                draw();
                toast({ ok: true, message: "Template deleted from your devices." });
              }).catch(function (e) {
                remove.disabled = false;
                message.textContent = e.message || "Could not delete the template. Try again.";
              });
            });
          });
        }
        var saving = false, templateID = existing ? existing.id : act();
        function syncSave() {
          var n = name.value.trim(), body = text.value;
          var tooLong = utf8Length(body) > 16000;
          saveButton.disabled = !canEdit || saving || !n || n.length > 80 || !body.trim() || tooLong;
          message.textContent = tooLong ? "This message is over 16,000 bytes. Shorten it before saving." : "This exact text is sent to the agent. Maximum 16,000 bytes.";
        }
        name.addEventListener("input", syncSave);
        text.addEventListener("input", syncSave);
        saveButton.addEventListener("click", function () {
          var n = name.value.trim(), body = text.value;
          if (!n || !body.trim() || utf8Length(body) > 16000) { syncSave(); return; }
          if (!existing && items.length >= maxTemplates) { message.textContent = "You can save up to 50 templates."; return; }
          saving = true;
          syncSave();
          api("api/templates?id=" + encodeURIComponent(id), {
            op: "save", id: templateID, name: n, text: body
          }).then(function (r) {
            setTemplates(r.templates);
            close();
            draw();
            toast({ ok: true, message: "Template saved and synced." });
          }).catch(function (e) {
            saving = false;
            syncSave();
            message.textContent = e.message || "Could not save the template. Try again.";
          });
        });
        cancel.addEventListener("click", function () { close(); });
        syncSave();
        setTimeout(function () { try { name.focus(); } catch (e) { /* none */ } }, 30);
      });
    }

    function sendTemplate(item) {
      if (!canSend || sending) { return; }
      var live = pending && Date.now() - pending.at < pendingTTL ? pending : null;
      if (pending && (!live || live.text !== item.text)) {
        confirmAsk({
          title: live ? "Send this template too?" : "Check before sending again",
          message: live ? "The earlier message may still reach the agent. Send this template too?" : "The earlier message may still reach the agent. Check the topic first, then confirm if you still want to send it again.",
          ok: live ? "Send" : "Send again"
        }, function () {
          pending = null;
          if (!writePending(null)) { toast({ ok: false, message: "Could not update the saved send state on this device. No new send started." }); return; }
          run(item, null);
        });
        return;
      }
      run(item, live);
    }

    function sendSelectedTemplates() {
      if (!canSend || sending || reordering || !templatesReady) { return; }
      var chosen = selectedTemplates();
      var text = chosen.map(function (t) { return t.text; }).join("\n\n");
      if (!text.trim()) { return; }
      if (utf8Length(text) > 16000) {
        toast({ ok: false, message: "Selected templates exceed 16,000 bytes. Uncheck some templates and try again." });
        return;
      }
      sendTemplate({ text: text });
    }

    function run(item, live) {
      var action = live || { act: act(), at: Date.now(), text: item.text };
      if (!live) { action.text = item.text; }
      pending = action;
      if (!writePending(pending)) {
        pending = null;
        toast({ ok: false, message: "Could not save a safe send ID on this device. The template was not sent." });
        return;
      }
      sending = true;
      draw();
      var tries = 0;
      function finish(r) {
        sending = false;
        if (!r.pending) {
          if (r.ok) {
            pending = null;
            writePending(null);
            toast(r);
            if (tg && tg.close) { setTimeout(function () { tg.close(); }, 60); }
            return;
          }
          pending = null;
          writePending(null);
        }
        toast(r);
        draw();
      }
      function attempt() {
        api("api/templates/send?id=" + encodeURIComponent(id), { act: action.act, text: action.text })
          .then(function (r) {
            if (r.pending && tries < 4) { tries++; setTimeout(attempt, 1500); return; }
            finish(r);
          })
          .catch(function (e) {
            var message = e.message || "The template was not sent.";
            if (!e.status || e.status >= 500) {
              if (tries < 4) { tries++; setTimeout(attempt, 1500); return; }
              finish({ ok: false, pending: true, message: message + " The message may still reach the agent." });
              return;
            }
            finish(tries > 0
              ? { ok: false, pending: true, message: message + " The earlier attempt may still have queued this template; retry the same ID or check the topic." }
              : { ok: false, message: message });
          });
      }
      attempt();
    }

    function draw() {
      list.textContent = "";
      var sharedCount = Math.max(0, items.length - legacyItems.length);
      var chosen = selectedTemplates();
      var selectedText = chosen.map(function (t) { return t.text; }).join("\n\n");
      var selectionTooLong = utf8Length(selectedText) > 16000;
      add.disabled = !canEdit || sending || reordering || !templatesReady || items.length >= maxTemplates;
      batch.hidden = !chosen.length;
      sendSelected.textContent = "Send selected (" + chosen.length + ")";
      sendSelected.disabled = !canSend || sending || reordering || !templatesReady || selectionTooLong;
      sendSelected.title = selectionTooLong ? "The combined message exceeds 16,000 bytes." : "";
      uncheckAll.disabled = sending || reordering || !templatesReady;
      hint.textContent = reordering ? "Saving template order…" : (selectionTooLong
        ? "Selected templates exceed 16,000 bytes. Uncheck some templates to send them together."
        : chosen.length ? "Selected templates send as one message in the order checked."
        : migrationWarning || (!canEdit
          ? "Saving needs fresh Telegram data, or a verified owner Tailscale login for keyboard launches. Reopen Templates to refresh."
          : (!canSend ? "Sending needs fresh Telegram data, or a verified owner Tailscale login for keyboard launches. Reopen Templates to refresh." : "Use the arrows to reorder shared templates.")));
      pendingBox.textContent = "";
      if (pending) {
        pendingBox.appendChild(el("p", "template-pending-text", "A previous send may still reach the agent. Retry the same send ID, or check the topic before sending again."));
        var retry = button("Check same send", "btn");
        retry.disabled = !canSend || sending;
        retry.addEventListener("click", function () { sendTemplate({ text: pending.text }); });
        pendingBox.appendChild(retry);
      }
      if (!templatesReady) {
        list.appendChild(el("div", "empty", "Loading shared templates…"));
        return;
      }
      if (!items.length) {
        var empty = el("div", "empty");
        empty.appendChild(el("div", "etitle", "No templates yet"));
        empty.appendChild(el("div", "ehint", "Save a message once, then send it to the agent from this topic."));
        list.appendChild(empty);
        return;
      }
      items.forEach(function (t, index) {
        var card = el("article", "template-card");
        var heading = el("div", "template-heading");
        var title = el("h2", "template-title", t.name);
        heading.appendChild(title);
        var order = el("div", "template-order");
        var rank = selectionRank(t.id);
        var selectLabel = "Select template " + t.name;
        var selectToggle = el("ui-toggle", "");
        selectToggle.setAttribute("data-template-select", t.id);
        selectToggle.pressed = !!rank;
        selectToggle.disabled = sending || reordering || !templatesReady;
        var select = document.createElement("button");
        select.type = "button";
        select.className = "btn template-select";
        select.title = rank ? selectLabel + " (selection order " + rank + ")" : selectLabel;
        select.setAttribute("aria-label", selectLabel);
        select.innerHTML = (rank
          ? '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m5 12 4 4L19 6"/></svg>'
          : '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="4" y="4" width="16" height="16" rx="3"/></svg>') + (rank ? "<span>" + rank + "</span>" : "");
        selectToggle.appendChild(select);
        selectToggle.addEventListener("pressedchange", function (event) {
          if (event.detail.reason !== "imperative") { toggleTemplateSelection(t); }
        });
        order.appendChild(selectToggle);
        if (index < sharedCount) {
          [-1, 1].forEach(function (direction) {
            var up = direction < 0;
            var move = button("", "btn template-move", "Move template " + (up ? "up" : "down"));
            move.title = "Move template " + (up ? "up" : "down");
            move.innerHTML = up
              ? '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m7 14 5-5 5 5"/></svg>'
              : '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m7 10 5 5 5-5"/></svg>';
            move.disabled = !canEdit || sending || reordering || !templatesReady || index + direction < 0 || index + direction >= sharedCount;
            move.addEventListener("click", function () { moveTemplate(index, direction); });
            order.appendChild(move);
          });
        }
        heading.appendChild(order);
        var body = el("p", "template-body", t.text);
        var actions = el("div", "template-actions");
        var sendLabel = sending && pending && pending.text === t.text ? "Sending…" : pending && pending.text === t.text ? "Check send" : "Send to agent";
        var send = button(sendLabel, "btn primary");
        send.setAttribute("data-agent-confirm", "Sends this template to the exact linked conversation.");
        send.disabled = !canSend || sending || reordering;
        if (!canSend) { send.title = "Sending needs your verified Tailscale login."; }
        send.addEventListener("click", function () { sendTemplate(t); });
        var edit = button("Edit", "btn");
        edit.disabled = !canEdit || sending || reordering;
        edit.addEventListener("click", function () { editTemplate(t); });
        actions.appendChild(send);
        actions.appendChild(edit);
        card.appendChild(heading);
        card.appendChild(body);
        card.appendChild(actions);
        list.appendChild(card);
      });
    }

    add.addEventListener("click", function () { editTemplate(null); });
    sendSelected.addEventListener("click", sendSelectedTemplates);
    uncheckAll.addEventListener("click", clearTemplateSelection);
    draw();
    api("api/templates?id=" + encodeURIComponent(id)).then(function (r) {
      if (!legacyItems.length) { return r; }
      if (!canEdit) {
        migrationBlocked = true;
        return r;
      }
      return api("api/templates?id=" + encodeURIComponent(id), { op: "import", templates: legacyItems }).then(function (r) {
        setTemplates(r.templates, r.deleted);
        return r;
      }).catch(function (e) {
        migrationError = e.message || "Could not sync templates saved on this device.";
        return r;
      });
    }).then(function (r) {
      setTemplates(r.templates);
      if (migrationError) { migrationWarning = migrationError; }
      else if (migrationBlocked && legacyItems.length) { migrationWarning = "Templates saved on this device need fresh Telegram data, or a verified owner Tailscale login for keyboard launches, to sync."; }
      templatesReady = true;
      draw();
    }).catch(function (e) {
      items = legacyItems.slice();
      migrationWarning = (e.message || "Could not load shared templates.") + " Any templates saved on this device are shown below.";
      templatesReady = true;
      draw();
    });
  }

  // --- session-scoped agent settings ---

  function configPage(container) {
    var host = container || page;
    if (!container) {
      document.body.classList.remove("fill", "annot");
      page.className = "config-page";
      page.textContent = "";
    } else {
      host.classList.add("config-page");
      host.textContent = "";
    }
    var hint = el("p", "config-hint", "Choose a value and tap Save. It changes only this agent session, not the default for new ones.");
    var content = el("div", "config-list");
    host.appendChild(hint);
    host.appendChild(content);
    var pendingKey = "rex-tg.config.pending." + id;
    var pending = null, submitting = false, refreshing = false, latest = null, selectedValues = {}, submittedValues = {}, selectionsReady = false;
    var modelRetryTimer = null, modelRetryCount = 0, modelRetryDelays = [1000, 2000, 4000];
    try { pending = JSON.parse(load(pendingKey) || "null"); } catch (e) { pending = null; }
    if (pending && !pending.changes && pending.name && pending.value) {
      pending.changes = [{ name: pending.name, value: pending.value }];
      delete pending.name;
      delete pending.value;
    }

    function clearPending() {
      pending = null;
      save(pendingKey, null);
    }
    function clearModelRetry() {
      if (modelRetryTimer) { clearTimeout(modelRetryTimer); }
      modelRetryTimer = null;
      modelRetryCount = 0;
    }
    function scheduleModelRetry(state) {
      var model = null;
      (state.controls || []).some(function (item) {
        if (item.name === "model") { model = item; return true; }
        return false;
      });
      if (!model || (model.choices || []).length) { clearModelRetry(); return; }
      if (modelRetryTimer || modelRetryCount >= modelRetryDelays.length) { return; }
      modelRetryTimer = setTimeout(function () {
        modelRetryTimer = null;
        if (document.visibilityState === "hidden") { return; }
        modelRetryCount++;
        refresh();
      }, modelRetryDelays[modelRetryCount]);
    }
    function shown(item, value) { return item.labels && item.labels[value] || value; }
    // effortChoices are the levels that the chosen model takes.
    function effortChoices(item) {
      var fits = item.by_model && item.by_model[selectedValues.model];
      return (item.choices || []).filter(function (value) { return !fits || fits.indexOf(value) >= 0; });
    }
    function dirtyChanges(state) {
      return (state && state.controls || []).filter(function (item) {
        var value = selectedValues[item.name];
        if (item.name === "effort" && effortChoices(item).indexOf(value) < 0) { return false; }
        return value && value !== (item.next || item.value || "") && value !== submittedValues[item.name];
      }).map(function (item) { return { name: item.name, value: selectedValues[item.name] }; });
    }
    function syncSaveButton() {
      if (saveButton) { saveButton.disabled = !!pending || dirtyChanges(latest).length === 0; }
    }
    var saveButton = null, drawEfforts = null, nextTimer = null;
    // While a change waits for the agent, look again until it is confirmed.
    function followNext(state) {
      clearTimeout(nextTimer);
      if (!(state.controls || []).some(function (item) { return item.next; })) { return; }
      nextTimer = setTimeout(function () {
        if (!host.isConnected) { return; }
        if (document.visibilityState === "hidden" || hasOpenSheet() || dirtyChanges(latest).length) { followNext(latest); return; }
        refresh(true);
      }, 3000);
    }
    function draw(state) {
      latest = state;
      (state.controls || []).forEach(function (item) {
        if (submittedValues[item.name] && item.value === submittedValues[item.name]) { delete submittedValues[item.name]; }
      });
      if (!selectionsReady) {
        selectedValues = {};
        (state.controls || []).forEach(function (item) { selectedValues[item.name] = item.next || item.value || ""; });
        if (pending && pending.changes) { pending.changes.forEach(function (change) { selectedValues[change.name] = change.value; }); }
        selectionsReady = true;
      }
      content.textContent = "";
      saveButton = null;
      drawEfforts = null;
      if (pending) {
        var alert = el("div", "config-pending");
        alert.appendChild(el("p", "", "A setting change may still be queued. Check its status before choosing another value."));
        var retry = button(submitting ? "Checking…" : "Check the same change", "btn");
        retry.disabled = submitting;
        retry.addEventListener("click", function () { submit(true); });
        alert.appendChild(retry);
        content.appendChild(alert);
      }
      (state.controls || []).forEach(function (item) {
        var card = el("section", "config-item");
        card.appendChild(el("h2", "config-name", item.title));
        card.appendChild(el("p", "config-current", item.value ? "Current: " + shown(item, item.value) : "Current value not seen yet"));
        if (item.next) {
          var next = el("p", "config-next", (item.next_state === "waiting" ? "Waiting for the agent: " : "Typed, not confirmed yet: ") + shown(item, item.next));
          next.setAttribute("role", "status");
          card.appendChild(next);
        }
        var options = el("div", item.name === "model" ? "config-options config-model-options" : "config-options");
        var selected = selectedValues[item.name] || "";
        if (item.name === "model") {
          var models = item.choices || [];
          if (!models.length) {
            options.appendChild(el("p", "note", "No model list is available for this session yet."));
            var reload = button(refreshing ? "Refreshing…" : "Refresh model list", "btn small");
            reload.disabled = !!pending || refreshing;
            reload.addEventListener("click", function () { clearModelRetry(); refresh(); });
            options.appendChild(reload);
          } else {
            var search = el("input", "config-input");
            search.type = "search";
            search.placeholder = "Filter models";
            search.setAttribute("aria-label", "Filter models");
            search.disabled = !!pending;
            var select = uiSelect("config-input", "Model", "Choose a model", []);
            select.disabled = !!pending;
            function filter() {
              var query = search.value.trim().toLowerCase();
              var visible = models.filter(function (model) { return (model + " " + shown(item, model)).toLowerCase().includes(query); });
              setUISelectItems(select, visible.map(function (model) {
                return { value: model, label: shown(item, model) };
              }));
              select.value = visible.indexOf(selected) < 0 ? "" : selected;
            }
            search.addEventListener("input", filter);
            select.addEventListener("valuechange", function (event) {
              if (event.detail.reason === "imperative") { return; }
              selected = String(event.detail.value || "");
              selectedValues[item.name] = selected;
              if (drawEfforts) { drawEfforts(); }
              syncSaveButton();
            });
            filter();
            options.appendChild(search);
            options.appendChild(select);
          }
        } else {
          var choiceGroup = el("ui-radio-group", "config-options");
          choiceGroup.setAttribute("aria-label", item.title);
          choiceGroup.disabled = !!pending;
          var noChoice = el("p", "note", "This model has no effort levels.");
          var fill = function () {
            var values = item.name === "effort" ? effortChoices(item) : item.choices || [];
            choiceGroup.textContent = "";
            values.forEach(function (value) {
              var label = el("label", "btn");
              var radio = el("ui-radio", "");
              radio.setAttribute("value", value);
              radio.appendChild(el("ui-radio-indicator", ""));
              label.appendChild(radio);
              label.appendChild(document.createTextNode(shown(item, value)));
              choiceGroup.appendChild(label);
            });
            noChoice.hidden = values.length > 0;
            choiceGroup.value = values.indexOf(selectedValues[item.name]) < 0 ? null : selectedValues[item.name];
          };
          if (item.name === "effort") { drawEfforts = fill; }
          fill();
          options.appendChild(noChoice);
          choiceGroup.addEventListener("valuechange", function (event) {
            if (event.detail.reason === "imperative") { return; }
            if (pending) { event.preventDefault(); return; }
            selected = String(event.detail.value || "");
            selectedValues[item.name] = selected;
            syncSaveButton();
          });
          options.appendChild(choiceGroup);
        }
        if (item.free && item.name !== "model") {
          var input = el("input", "config-input");
          input.type = "text";
          input.autocomplete = "off";
          input.placeholder = "Enter a value";
          input.value = selected;
          input.disabled = !!pending;
          input.addEventListener("input", function () {
            selectedValues[item.name] = input.value.trim();
            syncSaveButton();
          });
          options.appendChild(input);
        }
        card.appendChild(options);
        content.appendChild(card);
      });
      if (!state.controls || !state.controls.length) {
        content.appendChild(el("p", "", "This agent has no model or effort settings."));
      } else {
        saveButton = button("Save", "btn primary wide");
        saveButton.setAttribute("data-agent-confirm", "Changes the agent's model or effort settings.");
        saveButton.disabled = !!pending || dirtyChanges(state).length === 0;
        saveButton.addEventListener("click", function () { submit(false); });
        content.appendChild(saveButton);
      }
    }
    function submit(retry) {
      if (submitting || (pending && !retry)) { return; }
      var changes = retry ? pending.changes : dirtyChanges(latest);
      if (!changes || !changes.length) { return; }
      if (!pending) {
        pending = { act: act(), changes: changes };
        save(pendingKey, JSON.stringify(pending));
      }
      submitting = true;
      draw(latest);
      api("api/config/do?id=" + encodeURIComponent(id), pending).then(function (r) {
        if (r.pending) {
          hint.textContent = r.message || "The change is still being checked. Retry the same action to check again.";
          return;
        }
        if (r.ok) {
          pending.changes.forEach(function (change) { submittedValues[change.name] = change.value; });
        }
        clearPending();
        hint.textContent = r.message || (r.ok ? "Settings queued." : "The settings were not changed.");
        if (r.ok && tg && tg.close) { setTimeout(function () { tg.close(); }, 60); }
      }).catch(function (e) {
        hint.textContent = e.message || "Could not check this change. Retry the same action.";
      }).finally(function () {
        submitting = false;
        draw(latest);
        if (!pending) { refresh(); }
      });
    }
    function refresh(quiet) {
      if (refreshing) { return; }
      refreshing = true;
      if (latest && !quiet) { draw(latest); }
      api("api/config?id=" + encodeURIComponent(id)).then(function (state) {
        refreshing = false;
        // A sent change that no longer waits has ended; it can be sent again.
        (state.controls || []).forEach(function (item) { if (!item.next) { delete submittedValues[item.name]; } });
        // Redrawing takes the focus and the filter text away.
        if (!quiet || JSON.stringify(state) !== JSON.stringify(latest)) { draw(state); }
        scheduleModelRetry(state);
        followNext(state);
      }).catch(function (e) {
        refreshing = false;
        if (quiet && !e.status) { followNext(latest); return; } // no connection: look again
        clearModelRetry();
        content.textContent = "";
        content.appendChild(el("p", "", e.message || "This Config page is no longer current. Open it again from the topic."));
      });
    }
    refresh();
  }

  // --- the page ---

  var fromKb = params.get("from") === "kb";
  if (externalAnnotateMode) {
    var initialList = page.querySelector("[data-initial-annotate]");
    var initialData = JSON.parse(initialList.getAttribute("data-initial-annotate"));
    initialList.removeAttribute("data-initial-annotate");
    pageHead("annotate", initialData.title);
    annotatePage({kind: "annotate"}, false, {list: initialList, data: initialData});
    return;
  }
  if (!id && goView) {
    launch(goView, params.get("t") || "");
    return;
  }
  openPage("id=" + encodeURIComponent(id), id, null);

  // openPage shows what this phone kept of the page, if anything, and then what
  // the Mac answers. noPage gets the answer of a button that opens no page.
  function openPage(query, name, noPage) {
    var key = name ? snapPrefix + name : "", kept = key ? snapRead(key) : null, address = location.href;
    if (kept) {
      stale = true;
      use(kept.open);
      page.inert = true;
      page.setAttribute("aria-busy", "true");
    } else if (noPage) { skeletons(3); }
    ask();

    // Without the kept page, and at the address that was opened: a kept page of
    // a keyboard button has put its own there.
    function startOver() {
      save(key, null);
      try { history.replaceState(history.state, "", address); } catch (e) { /* the kept page's address */ }
      location.reload();
    }
    // A page in a browser outside Telegram may read only itself.
    function read() {
      if (!externalMode) { return api("api/open?" + query + (window.rexTerminalHint ? window.rexTerminalHint() : ""), undefined, 12000); }
      return api("api/page?" + query, undefined, 12000).then(function (p) { return { id: id, page: p }; });
    }

    function ask() {
      read().then(function (r) {
        freshAt = Math.round(performance.now());
        if (!r.page) {
          if (kept) { startOver(); return; }
          noPage(r.launch || {});
          return;
        }
        if (!kept) { use(r); }
        else if (!refreshKept(r)) { startOver(); return; }
        if (key) { snapKeep(key, r); }
      }).catch(function (e) {
        if (kept && (!e.status || e.status >= 500)) { waiting(true); loadUI(); setTimeout(ask, 5000); return; }
        if (kept) { startOver(); return; }
        page.removeAttribute("style");
        if (noPage) { launchError(e.message || "This page could not be opened."); }
        else { note(e.message || "This page could not be loaded."); }
      });
    }
    // A page of another session or kind is not an update of the kept one.
    function refreshKept(r) {
      var a = kept.open.page, b = r.page;
      if (r.id !== kept.open.id || a.kind !== b.kind || a.thread !== b.thread || a.conv !== b.conv || !onFresh) { return false; }
      stale = false;
      waiting(false);
      page.inert = false;
      page.removeAttribute("aria-busy");
      Object.keys(b).forEach(function (k) { a[k] = b[k]; }); // the view holds this object
      setLinks(b);
      if (r.data) { ready[r.path] = r.data; }
      onFresh();
      loadUISoon();
      return true;
    }
    function waiting(on) {
      var line = document.getElementById("kept-note");
      if (!on) { if (line) { line.remove(); } return; }
      if (line) { return; }
      line = el("p", "kept-note", "The Mac does not answer. These are the last known data.");
      line.id = "kept-note";
      line.setAttribute("role", "status");
      page.parentNode.insertBefore(line, page);
    }
  }

  function setLinks(p) {
    canOpenExternalHTML = p.can_open_external_html === true;
    canOpenExternalVideo = p.can_open_external_video === true;
    canOpenExternalAudio = p.can_open_external_audio === true;
    canOpenExternalPDF = p.can_open_external_pdf === true;
    canOpenExternalBookmarks = p.can_open_external_bookmarks === true;
    canOpenExternalAnswer = p.can_open_external_answer === true;
  }

  function use(r) {
    if (r.id !== id) { // from a keyboard button: a reload opens the page itself
      id = r.id;
      var from = params.get("from") === "panel" ? "panel" : "kb";
      fromKb = from === "kb";
      try { history.replaceState(history.state, "", appURL({ p: id, from: from })); } catch (e) { /* the address stays */ }
      params = new URLSearchParams(location.search);
      page.removeAttribute("style");
    }
    page.className = "";
    page.textContent = "";
    if (r.data) { ready[r.path] = r.data; }
    showPage(r.page);
  }

  function showPage(p) {
    viewKind = p.kind;
    sheetThread = p.thread || 0;
    if (p.kind === "annotate") { if (!stale) { loadUISoon(); } } // kept answers cannot be used yet
    else if (p.kind !== "screen") { loadUI(); }
    pageHead(p.kind, p.title);
    setLinks(p);
    var from = params.get("from");
    if (p.kind !== "control" && from === "board") {
      rootBack = backToBoard;
    } else if (p.kind !== "control" && from === "panel") {
      rootBack = backToPanel;
    } else if (fromKb && inTelegram) {
      rootBack = closeMiniApp;
    }
    setBack(null);
    if (p.kind === "screen") { liveScreen(); return; }
    if (p.kind === "files") { fileBrowser(p, null); return; }
    if (p.kind === "changes") { changesView(p, null); return; }
    if (p.kind === "project") { projectView(p); return; }
    if (p.kind === "config") { configPage(); return; }
    if (p.kind === "control") { controlPanel(); return; }
    if (p.kind === "annotate") { annotatePage(p, false); return; }
    if (p.kind === "templates") { templatesPage(p); return; }
    if (p.kind === "bookmarks") { bookmarksView(); return; }
    page.className = "";
    page.innerHTML = p.html; // rendered and escaped by rex-tg
    scrollTables(page);
    if (p.kind === "answer") { annotatePage(p, true); }
    renderMermaid(page);
    shownSoon();
  }
})();
