#!/usr/bin/env bash
# Regenerates the desktop app icons from the brand logo (run on macOS; needs
# rsvg-convert and ImageMagick from Homebrew). The outputs are committed, so
# builds and CI don't need these tools.
set -euo pipefail
SRC=internal/server/landing/logo.svg
OUT=cmd/desktop/icon
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT

# macOS icons get ~10% transparent margin (Big Sur grid); Windows uses the full square.
for s in 16 32 64 128 256 512 1024; do
	rsvg-convert -w $((s * 82 / 100)) -h $((s * 82 / 100)) "$SRC" -o "$tmp/m.png"
	magick "$tmp/m.png" -background none -gravity center -extent ${s}x${s} "$tmp/mac-$s.png"
	rsvg-convert -w $s -h $s "$SRC" -o "$tmp/win-$s.png"
done

set=$tmp/ProctorNode.iconset; mkdir "$set"
for s in 16 32 128 256 512; do
	cp "$tmp/mac-$s.png" "$set/icon_${s}x${s}.png"
	cp "$tmp/mac-$((s * 2)).png" "$set/icon_${s}x${s}@2x.png"
done
iconutil -c icns "$set" -o "$OUT/ProctorNode.icns"

magick "$tmp"/win-{16,32,64,128,256}.png "$OUT/ProctorNode.ico"
ls -l "$OUT"
