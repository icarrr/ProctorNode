#!/bin/sh
# Copies the shared Obsidian brand assets from the console's landing page into
# the static site, so there is one source of truth. Run from site/ (Vercel runs
# it as the build command with Root Directory = site).
set -eu
cd "$(dirname "$0")"
SRC=../internal/server/landing
rm -rf public/brand
mkdir -p public/brand
cp -R "$SRC/fonts" public/brand/
for f in obsidian-tokens.css fonts.css landing.css icons.svg logo.svg theme.js theme-toggle.js landing.js; do
	cp "$SRC/$f" public/brand/
done
echo "copied brand assets into site/public/brand"
