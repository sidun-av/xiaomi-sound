# xiaomi-sound

Open control stack for the **Xiaomi Smart Speaker Pro (OH2P)** after it has been rooted:
a custom on-device agent (`spkd`), a hub that makes the speaker look like an **ESPHome device to Home
Assistant** (media player, light, EQ, Assist voice satellite), a **Wyoming** speech bridge
(`voicebridge`: Groq Whisper STT + Edge TTS), and a web panel with a live 3D model of the speaker.

> **Warning.** Rooting and re-flashing a speaker can **brick it** and voids the warranty. Everything
> here was developed on one unit running firmware 1.62.41; nothing is guaranteed to work on yours.
> Use it at your own risk. This is an independent hobby project, **not affiliated with, endorsed by or
> supported by Xiaomi**, Apple, Nabu Casa/Home Assistant or ESPHome.

## What it does

* Replaces the vendor voice stack ("XiaoAI") with Home Assistant Assist: the hub streams the 4-channel
  microphone (3 mics + playback reference, with a pure-Go echo canceller) to HA and plays HA's replies.
* AirPlay 2 (shairport-sync, installed separately) with metadata, cover art and remote control; Bluetooth
  and AirPlay share one volume/EQ/ducking chain.
* 10-band software equaliser (alsaequal + `caps` Eq10) with a measured compensation matrix, amplifier DSP
  presets, RGB LED ring effects, IR, buttons, night mode.
* ESPHome native-API server (plaintext, port 6053) so Home Assistant adopts the speaker like an ESPHome device.
* Web panel (embedded in the hub) with a procedural three.js model that mirrors the real LEDs and
  buttons; also controls other Home Assistant players (e.g. a HomePod mini via Music Assistant).
* `voicebridge`: Wyoming STT (Groq Whisper API) and TTS (Microsoft Edge read-aloud) services for HA.

## Architecture

```
                           iPhone / Mac ──AirPlay 2──┐
                         Bluetooth source ───────────┤
 ┌──────────────────────── speaker (OH2P, armv7, rooted) ─────────────────────┐
 │ shairport-sync ─┐                                                          │
 │ spkd (Go) ──► ALSA chain: duck → pre-amp → EQ → master volume → amplifier  │
 │   mic/LED/IR/buttons/volume/EQ/AirPlay metadata        ▲                   │
 └──────────────────────┬─────────────────────────────────┴───────────────────┘
                        │ WebSocket :8770 (bearer token), JSON + binary audio
                        ▼
 ┌──────────── hub (Go, any Linux host / Docker) ────────────────┐
 │ link client · AEC · voice phases · ffmpeg playback            │
 │ ESPHome API :6053 ──────────────► Home Assistant ──► Assist   │
 │ HTTP API + web panel :8790  ◄── reverse proxy (X-Proxy-Secret)│      Wyoming :10300
 └───────────────────────────────────────────────────────────────┘ ◄──► voicebridge (STT/TTS)
```

| Path | What |
|---|---|
| `cmd/spkd`, `internal/device/…` | on-device agent (static `GOARCH=arm GOARM=7` binary) |
| `cmd/hub`, `internal/hub/…`, `internal/esphome` | hub, ESPHome server, HTTP API, echo canceller |
| `cmd/voicebridge`, `internal/stt`, `internal/tts`, `internal/wyoming` | Wyoming speech service |
| `cmd/spkctl` | small CLI to talk to `spkd` directly |
| `web/` | embedded panel (three.js bundle in `web/vendor`) |
| `device/` | files that go onto the speaker (`init.sh`, ALSA config, AirPlay glue) |
| `deploy/` | Docker image / compose for the hub and voicebridge, `example.env` |
| `docs/` | design notes and measured device facts (`device-notes.md` is in English; the rest are partly in Russian) |

## Requirements

* A rooted OH2P with SSH access. **Rooting is not covered here.** The root and firmware-patching research
  comes from [idootop/open-xiaoai](https://github.com/idootop/open-xiaoai) (MIT, © Del Wang); AirPlay 2 for
  the OH2P builds on [ZhKagoo/Xiaomi-OH2P-Airplay2](https://github.com/ZhKagoo/Xiaomi-OH2P-Airplay2) (MIT).
  No Xiaomi firmware, patches or vendor binaries are included in this repository.
* Go (see `go.mod`), Docker on a host for the hub, Home Assistant for voice/entities.
* Optional: a Groq API key (speech-to-text) for `voicebridge`.

## Build and run

```sh
go build ./... && go test ./...                 # everything, no hardware needed

# try the panel without any hardware: fake speaker + fake Home Assistant
go run ./cmd/hub -fake                          # panel on http://127.0.0.1:8790, ESPHome API on :6053

# on-device agent
GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o spkd ./cmd/spkd

# hub image (copy-only context in deploy/build/)
deploy/build.sh
```

## Deploy (placeholders: replace `speaker.local`, `hub.example.com`)

1. **Speaker.** Copy `spkd` to `/data/spkd/spkd` and the files from `device/` as described in
   `docs/device-notes.md` ("What runs where"), then make `/data/init.sh` start them. Rollback is
   `rm /data/init.sh && reboot`; keep a full backup of the stock firmware before touching anything.
2. **Hub.** `cp deploy/example.env /etc/xiaomi-sound/xiaomi-sound.env`, set `SPEAKER_ADDR` (e.g.
   `speaker.local:8770`), `SPEAKER_TOKEN` (the token spkd generated in `/data/spkd/token`) and
   `PROXY_SECRET`; then follow `deploy/README.md`. Put a reverse proxy with authentication in front of
   port 8790 (e.g. `https://hub.example.com`) that sends the `X-Proxy-Secret` header. The hub refuses
   to start without `PROXY_SECRET` (except in `-fake` / `DEV_NO_AUTH=1` development mode).
3. **Home Assistant.** Add the *ESPHome* integration → host of the hub, port 6053, no encryption key.
   Create an Assist pipeline with a wake-word engine (openWakeWord); the hub streams the microphone and HA
   does wake-word detection.
4. **Speech (optional).** `deploy/voicebridge/` (Wyoming on port 10300; add it in HA via *Wyoming Protocol*).

Security notes: the hub's ESPHome API is plaintext and unauthenticated by design (LAN only; do not expose
port 6053). Keep `SPEAKER_TOKEN`, `PROXY_SECRET`, `HA_TOKEN` and `GROQ_API_KEY` out of version control.

## Licensing

MIT (`LICENSE`), except `internal/tts/drm.go`, a port of code from edge-tts, which is **LGPL-3.0-or-later**.
See `THIRD_PARTY_NOTICES.md` for all attributions. The Edge text-to-speech endpoint used by `voicebridge` is
unofficial and not covered by any agreement with Microsoft.
