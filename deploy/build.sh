#!/bin/sh
# Prepare the copy-only Docker build context in deploy/build/:
#   hub     — static linux/amd64 binary (cross-compiled here, CGO off)
#   ffmpeg  — static ffmpeg from johnvansickle.com, pinned by sha256
#   data/   — empty, owned by the nonroot user in the image
# Then copy deploy/{Dockerfile,compose.yaml} + deploy/build/* to the host and `docker compose build`.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
out="$here/build"
mkdir -p "$out/data"
: >"$out/data/.keep"

# --- hub
version=$(git -C "$root" describe --always --dirty 2>/dev/null || echo dev)
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go -C "$root" build -trimpath \
	-ldflags "-s -w -X github.com/sidun-av/xiaomi-sound/internal/hub.Version=$version" \
	-o "$out/hub" ./cmd/hub
echo "hub $version → $out/hub"

# --- ffmpeg (static, glibc; DNS is not needed: the hub fetches URLs itself and pipes them in)
FFMPEG_VERSION=7.0.2
FFMPEG_SHA256=${FFMPEG_SHA256:-abda8d77ce8309141f83ab8edf0596834087c52467f6badf376a6a2a4c87cf67} # md5 7fa72b652e19bf84c9461e332ea1cdf3 as published
FFMPEG_URLS="https://johnvansickle.com/ffmpeg/releases/ffmpeg-${FFMPEG_VERSION}-amd64-static.tar.xz
https://johnvansickle.com/ffmpeg/old-releases/ffmpeg-${FFMPEG_VERSION}-amd64-static.tar.xz
https://johnvansickle.com/ffmpeg/releases/ffmpeg-release-amd64-static.tar.xz"
cache="${XDG_CACHE_HOME:-$HOME/.cache}/xiaomi-sound"
tarball="$cache/ffmpeg-${FFMPEG_VERSION}-amd64-static.tar.xz"
mkdir -p "$cache"
sha() {
	if command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1"; else sha256sum "$1"; fi | cut -d' ' -f1
}
if [ ! -f "$tarball" ] || [ "$(sha "$tarball")" != "$FFMPEG_SHA256" ]; then
	rm -f "$tarball"
	for u in $FFMPEG_URLS; do
		echo "fetching $u"
		if curl -fsSL -o "$tarball.part" "$u" && [ "$(sha "$tarball.part")" = "$FFMPEG_SHA256" ]; then
			mv "$tarball.part" "$tarball"
			break
		fi
		rm -f "$tarball.part"
	done
fi
[ -f "$tarball" ] || { echo "ffmpeg $FFMPEG_VERSION with sha256 $FFMPEG_SHA256 not found" >&2; exit 1; }
tar -xJf "$tarball" -C "$out" --strip-components=1 "ffmpeg-${FFMPEG_VERSION}-amd64-static/ffmpeg"
chmod 755 "$out/ffmpeg"
echo "ffmpeg $FFMPEG_VERSION (sha256 $FFMPEG_SHA256) → $out/ffmpeg"
cp "$here/Dockerfile" "$here/compose.yaml" "$out/"
echo "build context ready: $out"
