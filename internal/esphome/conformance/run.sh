#!/bin/sh
# Build the hub, run it against the fake speaker and drive it like Home Assistant does.
# Usage: internal/esphome/conformance/run.sh   (from the repo root)
set -eu
root=$(cd "$(dirname "$0")/../../.." && pwd)
tmp=$(mktemp -d)
trap 'kill $pid 2>/dev/null || true; wait $pid 2>/dev/null || true; rm -rf "$tmp"' EXIT INT TERM
go -C "$root" build -o "$tmp/hub" ./cmd/hub
HTTP_ADDR=127.0.0.1:${HTTP_PORT:-18790} ESPHOME_ADDR=127.0.0.1:${API_PORT:-16053} LOG_LEVEL=${LOG_LEVEL:-info} \
	"$tmp/hub" -fake >"$tmp/hub.log" 2>&1 &
pid=$!
sleep 1
rc=0
uv run --quiet --with aioesphomeapi python -I "$root/internal/esphome/conformance/ha_conformance.py" \
	--api 127.0.0.1:${API_PORT:-16053} --http http://127.0.0.1:${HTTP_PORT:-18790} || rc=$?
if [ $rc -ne 0 ]; then echo "--- hub log"; tail -50 "$tmp/hub.log"; fi
exit $rc
