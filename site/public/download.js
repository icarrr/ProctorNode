// Fills the download section from the release manifest on Vercel Blob (URL in
// <meta name="release-manifest">) and picks the build for the visitor's computer.
(function () {
  "use strict";

  var LABELS = {
    "windows-amd64": "Windows (x64)", "windows-arm64": "Windows (ARM64)",
    "linux-amd64": "Linux (x64)", "linux-arm64": "Linux (ARM64)",
    "darwin-arm64": "macOS (Apple silicon)", "darwin-amd64": "macOS (Intel)"
  };

  function $(sel) { return document.querySelector(sel); }
  function mb(n) { return (n / 1048576).toFixed(n < 10485760 ? 1 : 0) + " MB"; }

  // Best guess at "os-arch" for this visitor; null when it can't run the console.
  function detect() {
    var ua = navigator.userAgent || "";
    var uad = navigator.userAgentData;
    var platform = (uad && uad.platform) || ua;
    var os = /CrOS|Chrome OS/i.test(platform) ? "chromeos"
      : /Win/i.test(platform) ? "windows"
      : /Mac|iPhone|iPad/i.test(platform) ? "darwin"
      : /Android/i.test(ua) ? "android"
      : /Linux/i.test(platform) ? "linux" : null;
    var guess = { os: os, arch: /arm|aarch64/i.test(ua) ? "arm64" : (os === "darwin" ? "arm64" : "amd64") };
    if (!uad || !uad.getHighEntropyValues) return Promise.resolve(guess);
    return uad.getHighEntropyValues(["architecture"]).then(function (v) {
      if (v.architecture === "arm") guess.arch = "arm64";
      else if (v.architecture === "x86") guess.arch = "amd64";
      return guess;
    }, function () { return guess; });
  }

  function showStatus(text) {
    var s = $("[data-dl-status]");
    s.textContent = text;
    s.hidden = false;
  }

  function render(manifest, who) {
    var byKey = {};
    manifest.files.forEach(function (f) { if (f.os) byKey[f.os + "-" + f.arch] = f; });
    var key = who.os + "-" + who.arch;
    var mine = byKey[key];

    document.querySelectorAll("[data-dl]").forEach(function (a) {
      var f = byKey[a.getAttribute("data-dl")];
      if (!f) return;
      a.href = f.url;
      a.removeAttribute("aria-disabled");
      a.title = f.name + " · SHA-256 " + f.sha256;
      var size = document.createElement("span");
      size.className = "size";
      size.textContent = " · " + mb(f.size);
      a.appendChild(size);
      if (f === mine) a.classList.add("current");
    });

    $("[data-dl-version]").textContent = "Version " + manifest.version;
    var sums = manifest.files.filter(function (f) { return f.checksums; })[0];
    if (sums) { var l = $("[data-dl-sums]"); l.href = sums.url; l.hidden = false; }

    var title = $("[data-dl-title]"), detail = $("[data-dl-detail]");
    var btn = $("[data-dl-button]"), btnLabel = $("[data-dl-button-label]");
    if (mine) {
      title.textContent = "ProctorNode for " + LABELS[key];
      detail.textContent = mine.name + " · " + mb(mine.size) + " · console plus agents for every client";
      var sha = document.createElement("span");
      sha.className = "dl-sha";
      sha.textContent = "SHA-256 " + mine.sha256;
      detail.parentNode.appendChild(sha);
      btn.href = mine.url;
      btnLabel.textContent = "Download (" + mb(mine.size) + ")";
      var hero = $("[data-hero-download]");
      hero.href = mine.url;
      $("[data-hero-label]").textContent = "Download for " + LABELS[key];
      $("[data-hero-meta]").textContent = "Version " + manifest.version + " · " + mb(mine.size) +
        " · other systems below";
    } else if (who.os === "chromeos" || who.os === "android") {
      title.textContent = "Download on the proctor's computer";
      detail.textContent = "The console runs on Windows, Linux or macOS. Chromebooks join it as clients, using the extension included in the download.";
    }
  }

  function init() {
    detect().then(function (who) {
      var meta = $("meta[name=release-manifest]");
      return fetch(meta ? meta.content : "/latest.json", { cache: "no-cache" }).then(function (r) {
        if (!r.ok) throw new Error("HTTP " + r.status);
        return r.json();
      }).then(function (m) {
        if (!m || !Array.isArray(m.files)) throw new Error("bad manifest");
        render(m, who);
      });
    }).catch(function () {
      showStatus("Downloads aren't available right now. Please check back soon.");
    });
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init);
  else init();
})();
