#!/usr/bin/env bash
# Packs the `make dist` output into one download per console platform:
#   dist/bundles/proctornode-<version>-<os>-<arch>.{zip|tar.xz}
# Each bundle holds that platform's console plus every agent build and the
# ChromeOS extension, because the console's one-line client setup serves agents
# from its own folder (AgentsDir). Windows gets .zip (opens natively on
# Windows 10); everything else gets .tar.xz, about half the size of .tar.gz.
# UPX is deliberately not used: antivirus flags packed binaries.
set -euo pipefail

VERSION=${1:?usage: bundle.sh <version>}
DIST=dist
OUT=$DIST/bundles
CONSOLE_TARGETS="windows/amd64 windows/arm64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"

shopt -s nullglob
agents=("$DIST"/proctornode-agent-*)
[ ${#agents[@]} -gt 0 ] || { echo "no agent builds in $DIST; run make dist first" >&2; exit 1; }
[ -f "$DIST/proctornode-chromeos-agent.zip" ] || { echo "missing $DIST/proctornode-chromeos-agent.zip" >&2; exit 1; }

sha256() { if command -v sha256sum >/dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }

rm -rf "$OUT"
mkdir -p "$OUT"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

for t in $CONSOLE_TARGETS; do
	os=${t%/*}; arch=${t#*/}
	ext=""; [ "$os" = windows ] && ext=.exe
	name=proctornode-$VERSION-$os-$arch
	dir=$stage/$name
	mkdir -p "$dir"
	cp "$DIST/proctornode-console-$os-$arch$ext" "$dir/proctornode-console$ext"
	cp "${agents[@]}" "$DIST/proctornode-chromeos-agent.zip" "$dir/"
	sed -e "s/@VERSION@/$VERSION/g" -e "s/@EXT@/$ext/g" scripts/bundle-readme.txt > "$dir/README.txt"
	(cd "$dir" && sha256 -- * > SHA256SUMS)
	if [ "$os" = windows ]; then
		(cd "$stage" && zip -q -9 -r "$OLDPWD/$OUT/$name.zip" "$name")
	else
		# -T0 uses every core; -9e trades build time for the smallest download.
		tar -C "$stage" -cf - "$name" | xz -9e -T0 > "$OUT/$name.tar.xz"
	fi
done

(cd "$OUT" && sha256 -- proctornode-* > SHA256SUMS)
ls -lh "$OUT"
