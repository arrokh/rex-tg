// Synthetic touches for TestTerminalTouchScroll.
window.__cell = function () { return window.rexTerminal._core._renderService.dimensions.css.cell.height; };
window.__sleep = function (ms) { return new Promise(function (r) { setTimeout(r, ms); }); };
// __touch drags a finger down by `lines` line heights, starting on a span of the
// text and removing that span at once, as a redraw does.
window.__touch = async function (lines, rest) {
  var target = document.querySelector(".xterm-rows span");
  var box = document.querySelector(".terminal-box").getBoundingClientRect();
  var x = box.left + 40, y = box.top + 20;
  function send(type, y) {
    var t = new Touch({ identifier: 1, target: target, clientX: x, clientY: y, pageX: x, pageY: y });
    var e = new TouchEvent(type, { touches: type === "touchend" ? [] : [t], changedTouches: [t], bubbles: true, cancelable: true });
    target.dispatchEvent(e);
    return e.defaultPrevented;
  }
  send("touchstart", y);
  target.remove();
  if (lines) {
    for (var i = 1; i <= 4; i++) {
      await __sleep(16);
      send("touchmove", y + (lines * __cell() + 1) * i / 4);
    }
  }
  if (rest) { await __sleep(150); }
  return send("touchend", y + (lines ? lines * __cell() + 1 : 0));
};
// __second moves a second finger that lands beside the text during a drag.
window.__second = async function () {
  var beside = document.querySelector(".xterm-viewport"), screen = document.querySelector(".xterm-screen");
  function send(type, target, id, y) {
    var t = new Touch({ identifier: id, target: target, clientX: 40, clientY: y, pageX: 40, pageY: y });
    var all = [new Touch({ identifier: 1, target: screen, clientX: 40, clientY: 200, pageX: 40, pageY: 200 }), t];
    target.dispatchEvent(new TouchEvent(type, { touches: id === 1 ? [t] : all, changedTouches: [t], bubbles: true, cancelable: true }));
  }
  send("touchstart", screen, 1, 200);
  send("touchstart", beside, 2, 200);
  send("touchmove", beside, 2, 300);
  await __sleep(100);
  return true;
};
