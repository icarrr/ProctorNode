// ProctorNode landing page: Copy buttons for the setup commands. Progressive
// enhancement only: the commands are user-select: all and work without JS.
(function () {
  "use strict";
  function init() {
    document.querySelectorAll("[data-copy]").forEach(function (b) {
      var src = document.getElementById(b.getAttribute("data-copy"));
      if (!src || !navigator.clipboard) return;
      var label = b.querySelector(".copy-label");
      b.hidden = false;
      b.addEventListener("click", function () {
        navigator.clipboard.writeText(src.textContent.trim()).then(function () {
          if (label) label.textContent = "Copied";
          b.classList.add("copied");
          setTimeout(function () {
            if (label) label.textContent = "Copy";
            b.classList.remove("copied");
          }, 1500);
        });
      });
    });
  }
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init);
  else init();
})();
