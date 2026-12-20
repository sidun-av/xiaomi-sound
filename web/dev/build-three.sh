#!/bin/sh
# Rebuild web/vendor/three/three.bundle.min.js from a pinned three.js release.
# Dev-only (needs node/npx); the output is committed, nothing runs at deploy.
# On the shared Mac run it under: lockf /tmp/xiaomi-sound-heavy.lock web/dev/build-three.sh
set -eu
THREE_VERSION=0.187.0
here=$(cd "$(dirname "$0")" && pwd)
out="$here/../vendor/three"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
npm init -y >/dev/null
npm install --silent --no-audit --no-fund "three@$THREE_VERSION" esbuild@0.25 >/dev/null
cp "$here/three-entry.js" entry.js
npx esbuild entry.js --bundle --format=esm --minify --legal-comments=none \
  --target=es2020 --outfile="$out/three.bundle.min.js"
cp node_modules/three/LICENSE "$out/LICENSE"
echo "three.js $THREE_VERSION -> $out/three.bundle.min.js"
