# Deploying the hub

The image is copy-only: nothing is compiled or downloaded on the server.

1. On your build machine (Go toolchain required):

   ```sh
   deploy/build.sh        # → deploy/build/{hub,ffmpeg,data/,Dockerfile,compose.yaml}
   ```

   `hub` is `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`; `ffmpeg` is johnvansickle's static
   7.0.2 build, verified by sha256 (pinned in `build.sh`, cached in `~/.cache/xiaomi-sound`).

2. Copy `deploy/build/` to the Docker host and build there:

   ```sh
   docker compose build && docker compose up -d
   ```

   Base image: `gcr.io/distroless/static-debian12:nonroot`.

3. Secrets: `/etc/xiaomi-sound/xiaomi-sound.env`, mode 600 — copy `deploy/example.env` and fill it in.
   `PROXY_SECRET` is mandatory: the hub refuses to start without it (except `-fake`/`DEV_NO_AUTH=1`).

## Ports (host network)

| Port | What | Who connects |
|---|---|---|
| 8790 | HTTP: panel, `/api`, `/healthz` | your reverse proxy, e.g. `hub.example.com` (auth + `X-Proxy-Secret` header) |
| 6053 | ESPHome native API, plaintext | Home Assistant (ESPHome integration, host = the hub host's address, no encryption key) |

The hub dials spkd at `SPEAKER_ADDR` (e.g. `speaker.local:8770`).

## Data

Volume `xiaomi-sound-data` → `/data/settings.json` (EQ preset and custom curve, last light colour,
voice on/off). Losing it resets to the flat preset.

## Health

`/healthz` answers 200 without auth (`ok` or `ok (speaker offline)`); the container healthcheck runs
`/hub healthcheck`. `GET /api/diag` (admins) shows link counters, voice state, AEC ERLE, settings.

## Adding to Home Assistant

Settings → Devices → Add integration → ESPHome → host = the hub host's address, port 6053, no encryption
key. The device announces itself as `xiaomi-sound` with the MAC from `DEVICE_MAC` (use the speaker's MAC
with the locally-administered bit set, so HA's DHCP discovery never re-points the entry at the
speaker's own IP). The Assist satellite needs a pipeline with a wake word engine (openWakeWord):
the hub streams the microphone continuously and HA runs wake word detection.

## Rollback

`docker compose down` stops everything; the speaker keeps working (AirPlay, buttons) without the hub.
