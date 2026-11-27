// Obsidian theme toggle: light (default) <-> dark. theme.js re-applies the
// stored choice before first paint; this only wires the button(s).
// Markup: <button type="button" data-theme-toggle hidden>…</button>
// The button stays hidden without JS, since it could not work anyway.
// Optional inside it: <svg><use href="icons.svg#moon"/></svg> and
// <span class="nav-text">Dark theme</span>; both are kept in sync.
(function () {
  "use strict";

  var SPRITE = "/brand/icons.svg";

  function init() {
    var root = document.documentElement;
    document.querySelectorAll("[data-theme-toggle]").forEach(function (b) {
      function show() {
        var dark = root.dataset.theme === "dark";
        var next = dark ? "light" : "dark";
        b.setAttribute("aria-label", "Switch to " + next + " theme");
        b.title = "Switch to " + next + " theme";
        var use = b.querySelector("use");
        if (use && SPRITE) use.setAttribute("href", SPRITE + "#" + (dark ? "sun" : "moon"));
        var text = b.querySelector(".nav-text");
        if (text) text.textContent = dark ? "Light theme" : "Dark theme";
      }
      b.hidden = false;
      show();
      b.addEventListener("click", function () {
        var next = root.dataset.theme === "dark" ? "light" : "dark";
        root.dataset.theme = next;
        try { localStorage.setItem("theme", next); } catch (e) { /* not persisted; still applies to this page */ }
        show();
      });
    });
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init);
  else init();
})();
