#!/bin/sh
# Copy the ProctorNode public site into Remotion's public/site/ so the <iframe> loads it same-origin.
# SITE_DIR: the static site (default ../site/public). Its brand/ folder comes from site/build.sh.
set -e
cd "$(dirname "$0")/.."
SITE_DIR="${SITE_DIR:-../site/public}"
case "$SITE_DIR" in /*) ;; *) SITE_DIR="$(cd "$SITE_DIR" && pwd)" ;; esac
# brand/ (tokens, fonts, logo, icons) is generated from internal/server/landing by site/build.sh
sh "$SITE_DIR/../build.sh"
rm -rf public/site
mkdir -p public/site
find "$SITE_DIR" -mindepth 1 -maxdepth 1 ! -name '.*' -exec cp -R {} public/site/ \;
# The page uses root-absolute paths (/brand/..., /site.css); from public/site/ they must be relative.
# download.js is dropped: it fetches the live release manifest from Vercel Blob, which would make
# the render depend on the network. The static "Latest release / All downloads" markup stays.
perl -0pe 's{(href|src)="/(brand/|site\.css)}{$1="$2}g; s{<script src="/download\.js" defer></script>\n?}{}g' \
  "$SITE_DIR/index.html" >| public/site/index.html
rm -f public/site/download.js
# theme-toggle.js builds its icon URL from an absolute path too.
perl -pi -e 's{"/brand/icons\.svg"}{"brand/icons.svg"}' public/site/brand/theme-toggle.js
echo "synced $SITE_DIR -> public/site/"
