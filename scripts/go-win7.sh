#!/usr/bin/env bash
# Fetches the patched Go toolchain that still targets Windows 7 SP1 / 8.1
# (github.com/XTLS/go-win7; official Go dropped them in 1.21) into
# .cache/go-win7-<version>, checks the pinned SHA-256, and prints the path of
# its `go` binary. Used by `make agents` (so by `make` and `make dist`) to build
# the proctornode-agent-windows7-* agents. Bump VERSION and every SUM together, after
# reviewing the fork's changes.
set -euo pipefail

VERSION=1.27.4
case "$(uname -s)-$(uname -m)" in
	Linux-x86_64)   host=linux-amd64;  SUM=057979a62b77ce5104644b1ea413fdf41c1bed5d22523ad99d464fbf03d22f6d ;;
	Linux-aarch64)  host=linux-arm64;  SUM=f8402d8560b47a709ff0851aa0f41ecd0ec4294a86feea863ddafaab1be2663d ;;
	Darwin-x86_64)  host=darwin-amd64; SUM=cdd294072c1668624af044a4967465e1e069ec964a477c773b99700a8aec56cd ;;
	Darwin-arm64)   host=darwin-arm64; SUM=2316ea18ac6dfd9b0d52eca1b6b44742d6d5c75583c07ff45df7a7e23794512c ;;
	*) echo "go-win7: no pinned toolchain for $(uname -s)-$(uname -m)" >&2; exit 1 ;;
esac

root=$(cd "$(dirname "$0")/.." && pwd)
dir=$root/.cache/go-win7-$VERSION
if [ ! -x "$dir/bin/go" ]; then
	url=https://github.com/XTLS/go-win7/releases/download/patched-$VERSION/go-for-win7-$host.zip
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	curl -fsSL -o "$tmp/go.zip" "$url" >&2
	if command -v sha256sum >/dev/null; then got=$(sha256sum "$tmp/go.zip"); else got=$(shasum -a 256 "$tmp/go.zip"); fi
	if [ "${got%% *}" != "$SUM" ]; then
		echo "go-win7: checksum mismatch for $url" >&2
		exit 1
	fi
	unzip -q "$tmp/go.zip" -d "$tmp/x"
	# The zip holds the GOROOT either at its top level or in one folder.
	src=$tmp/x; [ -x "$src/bin/go" ] || src=$(dirname "$(dirname "$(find "$tmp/x" -path '*/bin/go' -type f | head -1)")")
	rm -rf "$dir"
	mkdir -p "$(dirname "$dir")"
	mv "$src" "$dir"
fi
echo "$dir/bin/go"
