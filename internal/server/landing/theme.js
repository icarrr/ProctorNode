// Applies the colour theme before first paint, so a dark choice never
// flashes light. Light is the default; dark is "Obsidian". Loaded without
// defer from <head>; live.js owns the toggle.
(function () {
  "use strict";
  var t = "light";
  try {
    if (localStorage.getItem("theme") === "dark") t = "dark";
  } catch (e) { /* storage blocked: stay light */ }
  document.documentElement.dataset.theme = t;
})();
