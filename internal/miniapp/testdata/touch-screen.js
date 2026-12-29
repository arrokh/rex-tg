// Chromium's device emulation in agent-browser does not report a touch screen.
(function () {
  var real = window.matchMedia.bind(window);
  window.matchMedia = function (q) { return q === "(hover: none) and (pointer: coarse)" ? { matches: true, media: q, addEventListener: function () {}, removeEventListener: function () {} } : real(q); };
})();
