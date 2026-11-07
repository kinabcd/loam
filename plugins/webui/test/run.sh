#!/usr/bin/env bash
# Build the loam binary, then run the webui browser test (test.js) inside the
# Playwright container with host networking.
set -euo pipefail
cd "$(dirname "$0")"

ROOT="$(cd ../../.. && pwd)"
ARCH="$(uname -m)"
case "$ARCH" in
  x86_64) BIN=loam-linux-amd64 ;;
  aarch64) BIN=loam-linux-arm64 ;;
  *) echo "unsupported arch: $ARCH" >&2; exit 1 ;;
esac

echo "==> building $BIN"
(cd "$ROOT" && go tool make)
cp "$ROOT/out/$BIN" .

if [ ! -d node_modules ]; then
  echo "==> installing node deps"
  npm ci
fi

echo "==> running browser test"
rm -rf .loam debug-*.png
podman run --rm --network host -v "$PWD":/work -w /work \
  mcr.microsoft.com/playwright:v1.64.1-noble node test.js
