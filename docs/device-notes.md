# Device notes: Xiaomi Smart Speaker Pro (OH2P) as seen by spkd

Facts measured on the real speaker (firmware 1.62.41, armhf, 247 MB RAM, 4 cores,
read-only rootfs, writable UBIFS `/data`, tmpfs `/tmp`). Everything here was checked on the device
unless it says "untested".

## What runs where

| Piece | Location on the speaker | Source in the repo |
|---|---|---|
| spkd (Go, static armv7, about 8 MB binary, 5-6 MB RSS) | `/data/spkd/spkd` | `cmd/spkd`, `internal/device/...` |
| ALSA chain | `/data/spkd/asound.conf`, `/data/spkd/alsa-spkd.conf` | `device/spkd/` |
| boot glue | `/data/init.sh` (called from `/etc/rc.local`), `/data/spkd/prep-audio.sh`, `/data/spkd/run-spkd.sh` | `device/init.sh`, `device/spkd/` |
| AirPlay 2 (shairport-sync + nqptp) | `/data/airplay/` | `device/airplay/` (spkd edition of the start script, config, duck.sh) |
| state / token / log | `/data/spkd/state.json`, `token`, `spkd.log` (+`.1`), `master.ctl` | written by spkd |

Backups of every stock file that was replaced: `/data/init.sh.orig`, `/data/airplay/asound.conf.orig`,
`/data/airplay/bin/start-shairport.sh.orig`, `/data/airplay/bin/duck.sh.orig`,
`/data/airplay/etc/shairport-sync.conf.orig`, `/data/eq/eq.bin.orig`.

Rollback if a boot misbehaves: `rm /data/init.sh; reboot` (the stock rootfs boots without it).

Flash wear: `/data` is NAND. spkd writes `state.json` at most once per 2 s after a change (button
auto-repeat is coalesced), `master.ctl` on volume changes, and the log (rotated at 1 MB, one
generation kept). Nothing is written periodically.

## Single switch for the vendor voice stack ("XiaoAI")

`XIAOAI=off` at the top of `/data/init.sh` (default) stops `voip`, `mico_ai_crontab`,
`mibrain_service`, `mico_aivs_lab`, `pns`, `pns_ubus_helper` (about 17 MB of RAM, and the microphone
is free for spkd). To get them back without editing anything: `touch /data/spkd/xiaoai-on` and
reboot (or edit the variable). Kept alive and checked: Bluetooth (`mibt`), `ir_agent`,
`mediaplayer`, `misound_service`, `miio`, AirPlay. With XiaoAI on, spkd still takes over the LEDs,
buttons and volume (the vendor `ledd`/`touchpad` are stopped while spkd runs and started again when
spkd exits on SIGTERM).

Microphone mute is a software mute of the `pns` service on the stock firmware
(`ubus call microphone mute` restarts `pns`!). spkd never calls it: mute just stops the mic stream
and lights the two middle LEDs red.

## Time zone

The device clock runs in CST (UTC+8) and has no zoneinfo. spkd embeds `time/tzdata` and
evaluates the night-mode window in the zone set by `tz` in `state.json` (default `UTC`). Shell scripts on
the device log in CST; spkd's own log uses the device local time.

## Buttons

`/dev/input/event0` = `gpio_keypad` (the `touchpad` service reads it too, hence it is stopped).
Device-tree key table (`/proc/device-tree/gpio_keypad`):

| Top button | key_name | evdev code | spkd key |
|---|---|---|---|
| mute (mic) | `mute` | 0x66 | `mic` |
| volume + | `vol+` | 0x8b | `vol_up` |
| play | `play` | 0x72 | `play` |
| volume - | `vol-` | 0x73 | `vol_down` |

The kernel's own names for these codes (KEY_HOME, KEY_MENU, ...) are arbitrary vendor choices.
`/dev/input/event1` is the USB port ("Xiaomi mico usb port"), not a button. A 32-bit process on this
64-bit kernel reads the compat `input_event` layout (16 bytes). spkd emits `press` / `long`
(held 800 ms) / `release` to the hub; `vol_up`/`vol_down` repeat locally (+/-5 per step, throttled
to about 8/s), `mic` toggles the mic mute, `play` toggles AirPlay (DACP) or the Bluetooth source.
*Untested on hardware:* the buttons were not physically pressed during development; only the
parser and the open of event0 are verified.

## LEDs

AW21036 driver at `/sys/devices/i2c-2/2-0034/`: `led_rgb` takes `"<idx 0-11> 0xBBGGRR"` (the usage text
says bits 0-7 red, 8-15 green, 16-23 blue), `led_gcc` is the global current 0x00-0xff, `led_position`
reads 11. 12 LEDs. While spkd runs the vendor `ledd` is stopped (its ubus object `led` disappears).
Each `led_rgb` write is one I2C transfer, about 1 ms of kernel time: spkd writes only changed LEDs and
skips sub-visible steps while an effect moves (`writeEpsilon`), flushing exact values when the picture
settles. Measured CPU of spkd: idle 0.5 %, slow `breathe` at brightness 50 about 13 % of one core,
`rainbow` at brightness 100 about 18 %, `rainbow` at brightness 255 about 35 %.

**Physical order (2026-12-19):** the volume bar was seen to fill right→left with identity mapping, so channel 0 is the right end and `led.Layout` is now reversed (logical 0 = left = channel 11). Earlier note: Nothing in the driver or `ledd` reveals which index sits where
(`led_position` is 11, the ring has 12 LEDs; `ledd` only logs `show %d, pos %d`). The working
assumption is identity: logical position i (0..11, increasing around the ring, the order used by
`led.set` pixels, effects and the `led.frame` event) = channel i. The mapping table is
`led.Layout` in `internal/device/led/engine.go`; when you have looked at the ring (run
`spkctl led pixels` with one coloured pixel) only that table needs editing.

## Amplifier presets (ACM8625P)

`/sys/bus/i2c/devices/4-002c/dsp_config_index` reads `current bin mode:N`; firmware files
`/lib/firmware/pasound{0,1,2}.bin`. Meaning (from the comment in `/data/etc/sound.cfg`, confirmed
by the vendor `sound_effect` service): 0 = powerful bass, 1 = balanced / full range (factory
default), 2 = clear and pure (vocals). spkd exposes them as `State.AmpPresets` (Russian display
names) and switches with `ubus call sound_effect set_effect_status '{"effect":N}'`, which also
persists the choice in `/data/etc/sound.cfg`. To keep the DSP reload from popping, spkd fades the
master volume to zero, switches, and fades back (about 0.3 s). Verified 1 -> 0 -> 1 with read-back.

## ALSA chain

The stock `/etc/asound.conf` has `default` -> `vis` -> `Playback` (softvol `mysoftvol`) -> `dmixer`
(hw:0,2, 48 kHz S16). spkd adds one shared chain and routes everything through it:

```
 AirPlay (shairport "airplay") -> plug -> spk_music (softvol spk_duck) -\
 spkd playback ("spk_play") ----> plug ------------------------------------> spk_pre (softvol) -> plug(FLOAT)
 Bluetooth / vendor "Playback", "notify" (stock names, re-pointed) ----------^        |
                                                                                    v
 dmixer (hw:0,2) <- spk_sink (plug S16/48k/2) <- spk_master (softvol) <- plug(S32) <- spk_eq (alsaequal Eq10)
```

Every `plug` in this chain has its slave **pinned** (format, rate, channels), see "Pinned plugs" below.

* `spk_master` (softvol, 0..255): THE master volume. Value 0 = mute, v >= 1 is `v*60/255 - 60` dB.
* `spk_pre` (0..60): EQ headroom, 0 = mute, v >= 1 is `v*0.5 - 30` dB (spkd attenuates by exactly
  the predicted peak boost of the EQ).
* `spk_duck` (0..81, AirPlay only): 0 = mute, v >= 1 is `v*40/81 - 40` dB; "not ducked" = 81.
  Ducking factor 0.3 (-10.5 dB, "about 70 % lower") = 60.
* all three were calibrated by playing a sine through the chain into a file sink
  (`alsa-filesink.conf`, `ALSA_CONFIG_PATH=... aplay -D spk_play ...`): -14.82 dB at 192 vs 255,
  -29.89 at 128, -44.94 at 64 (formula: -14.82, -29.88, -44.94), pre 50 vs 60: -5.0 dB, 1: -29.5 dB,
  duck 41: -19.75 dB, mute at 0.
* New softvol controls are created when a pcm is first opened, **at their maximum (0 dB)**. So
  `prep-audio.sh` creates them at boot and sets `spk_master` (from `master.ctl`; first boot 196 =
  level 60 = about -14 dB) before anything can play; spkd re-asserts it at start-up.
* Master level 0..100 -> dB: `-60 * (1 - L/100)^1.6` (about -19 dB at 52, -6 dB at 76, 0 dB at 100,
  finer steps at the quiet end). Default level 60 = -14 dB, which equals the old AirPlay-only setup
  (`volume_max_db = -14`); shairport now runs with `volume_max_db = 0` so the phone's slider maximum
  corresponds to the master volume.
* alsa-lib loads the stock `/etc/asound.conf` **after** the file named by `ALSA_CONFIG_PATH`, so the
  node types in our file must not clash with the stock ones (the first attempt died with "pcm is not
  a compound"). `/etc/asound.conf` is bind-mounted over by our file at boot for the vendor
  processes (`mount --bind /data/spkd/asound.conf /etc/asound.conf`).
* Never feed `/dev/zero` into a file sink (it fills the tmpfs `/tmp`).

### Pinned plugs (why every slave is spelled out)

* A `plug` whose slave is not pinned multiplies the cost of every `hw_params` refinement by the
  size of the format/rate/channel space of the next layer. With four nested plugs one `snd_pcm_open`
  + hw_params took about 8 s on this 1 GHz core; with the slaves pinned (`format`, `rate`,
  `channels` on every plug) it takes 0.2-0.3 s for every rate/format combination.
* shairport-sync 5.8.2 probes every rate/format combination at start-up. With the unpinned chain that
  probe took **413 s of CPU**, the speaker stopped answering and dropped off Wi-Fi for about 20 minutes
  (it came back by itself; stock AirPlay was restored through an automated rollback). Test every change
  to the shairport chain by hand, with a device-side kill timer, never by persisting it first.
* `softvol` in alsa-lib 1.1.5 supports only S16/S24/S24_3/S32 (no FLOAT) and the `equal` extplug
  needs FLOAT and accepts only `slave.pcm` (no `format`), hence `spk_eqin` (plug to FLOAT) and
  `spk_eqout` (plug to S32) around the equaliser.
* shairport's bundled alsa-lib 1.1.3 (`/data/airplay/lib`) cannot host the system `equal` plugin
  (assertion `snd_interval_empty` in `pcm_params.c`). `start-shairport.sh` therefore runs it with
  `LD_PRELOAD=/usr/lib/libasound.so.2` (system 1.1.5) and
  `ALSA_CONFIG_PATH=/data/spkd/alsa-spkd.conf`; if `/data/spkd/asound.conf` does not contain
  `spk_master` it falls back to the stock `/data/airplay/asound.conf`.
* Test-bench caveat: shairport fails its first real open with `Unable to set hw parameters for
  device "airplay": Invalid argument` when `spk_sink` is replaced by the **file** or **null** sink
  of the silent test configs, but not on the real chain (`dmixer`). `aplay -D airplay` works on all
  of them. So the silent configs verify levels, EQ and ducking for `aplay` clients, not shairport;
  shairport on the real chain was verified with the master at 0 (muted, no sound): it opens the
  device, `pbeg`/`pend`/`pvol` come through the metadata pipe, `airplay` events reach the hub, no
  errors in `shairport.log`. Its audible level through the new chain is *untested*.
* shairport metadata `pvol` is `airplay_dB,lowest,highest,volume` where the first field is the
  phone slider in dB (-30 .. 0, -144 = mute); `airplay.ParseVolume` uses only that field
  (real sample: `-24.00,-34.20,-60.00,0.00` = slider at 20 %).

Volume with several sources: one number. spkd's `volume.set` moves `spk_master`; hardware buttons
move the same control (and `master.ctl` so the next boot starts there). Bluetooth: the path goes
`default` (one pinned plug) -> `vis` -> `tocopy` -> `spk_bt` (linear S16->S32) -> `spk_music`, so it follows
the master volume (and ducking) too.

**Bluetooth regression 19.12 (fixed):** the first chain re-pointed `Playback` as plug -> plug (unpinned)
behind the vendor `default` plug. btplayer's `snd_pcm_open("default")` then took 19 s (27-47 s in a
file-sink test), so the source's A2DP stream had already gone idle and btplayer closed again:
"connects but no sound". Rule now: exactly one plug on every vendor path. Live open times after the
fix: default 0.42 s, Playback 0.35 s, airplay 0.29 s (stock firmware: 0.08 s). Previous file kept as
`/data/spkd/asound.conf.prev-bt`. **A running process keeps the ALSA config it loaded**: after changing
`asound.conf`, restart the vendor Bluetooth players with `/etc/init.d/bluetooth restart` (bluetoothd stays),
then `ubus call mibt enable '{"btmode":"classic","action":"open"}'` (the restart leaves `enable: false`). The
source may not reconnect by itself; `ubus call mibt connect '{"mac":"<source MAC>","btmode":"classic"}'`
works once mibt is up. Verified 19.12: btplayer opens ALSA in 0.22-0.33 s and decodes the stream; btplayer
reports "max val: N, send stop" when the source sends only silence. Test leftovers: kernel controls `tsk_*` (gone after reboot).

### Test sounds

During development tests used the file sink or the master at 0 (muted). Exceptions that
were audible: a few 0.25 s low-level sine bursts and 1 s of a -20 dBFS sine at master level 20 (-42 dB)
during calibration. `spkctl play` refuses WAVs longer than 3 s.

## Equaliser

`alsaequal` + caps `Eq10` (10 bands: 31, 62, 125, 250, 500, 1k, 2k, 4k, 8k, 16k Hz) with its
controls in a memory-mapped file `/data/eq/eq.bin` (header 24 bytes, 10 records of 72 bytes: u32 band
index, then one float32 dB gain per channel). Writing the floats in place changes the sound live for
every stream (about one period, 10 ms); spkd validates the header before writing.

Eq10 is a **parallel bank of overlapping band-pass filters**, not a graphic equaliser with
independent bands. Measured (white noise through the chain into a file sink, PSD ratio at each
centre, 1/3 octave wide): +6 dB on one band gives only +4.2 dB at its centre, +1.5 dB one band away
and +0.4 dB two bands away; -6 dB gives -3.2 dB at the centre. The response is linear in amplitude:
`|H(f_i)| = 1 + sum_j (g_j - 1) * C[i][j]`, `C[i][i]` about 0.62. `internal/device/eq/compensate.go`
carries the measured matrix and its Tikhonov-regularised inverse, so `eq.set` bands land on the
requested dB at the band centres.

Verified on the speaker (requested -> measured at the ten centres):

| curve | max error |
|---|---|
| bass `6 5 3 1 0 0 0 0 0 0` | 0.39 dB |
| voice `-3 -2 -1 0 2 3 3 1 0 -1` | 0.31 dB |
| loudness `6 4 2 0 -1 -1 0 2 4 6` | 0.45 dB |
| all bands +6 | 0.1 dB |
| single band +8 dB at 1 kHz | 0.1 dB at the band, +1.6 dB leaks into both neighbours |

Limits of the topology: a lone cut cannot go deeper than about -6 dB at its centre (a -10 dB notch at
250 Hz gives -5.8 dB; -12 dB on the three lowest bands gives -10.8/-9.2/-4.6) and a narrow boost leaks
into its neighbours. Raw plugin gains are limited to -24..+15 dB; the user range is -12..+12.

## Microphones

`arecord` on the `Capture` pcm (dsnoop on `hw:0,3`, 4 channels S32_LE at 48 kHz; the fourth channel
is the loudspeaker reference). spkd decimates 3:1 with a Kaiser-windowed 127-tap FIR (flat within
0.5 dB up to 5 kHz, > 60 dB down at 9.5 kHz) after a DC blocker, and sends `[mic, ref]` 16 kHz S16
frames of 20 ms on `ChanMic`: 320 samples x 2 channels x 2 bytes = **1280 bytes per frame** (the SPEC text says 640, which is one channel).
`arecord` exists only between `mic.start` and `mic.stop` (and not while muted). Measured level of an
empty room: mic -60 dBFS rms, peak -32 dBFS; the reference channel is digital silence when nothing
plays.

## Other facts

* Bluetooth volume = master volume (stock behaviour): a Bluetooth source's AVRCP volume goes
  mibt -> mediaplayer, which logs `mi set volume, volume:N, media:a2dp` (0..100). mediaplayer has no
  ubus event, writes `mysoftvol` only while it plays itself, and every ubus poll of it adds 4-7 syslog
  lines, so spkd follows the tmpfs syslog (`agent/btvolume.go`) and sets the master to N. `mysoftvol`
  is NOT on the audio path (it would stack on the master). Levels 99 and 100 map to the same master
  control value (255); test with 90.
  `mibt status` "enable" is the pairing window (closes after 15 min), not Bluetooth on/off.
  Every `ubus call mibt status` writes ~6 syslog lines, so the 2 s link check uses `hcitool con`.
* LEDs like the stock firmware: `show_music` lights the ring to the playback reference (any source,
  floor about -64 dBFS, so a paused sender streaming near-silence stays dark), `show_bt` flashes blue
  on link up/down.
* Bluetooth: `ubus call mibt enable '{"btmode":"classic","action":"open"|"close"}'`; state via
  `ubus call mibt status`. *Untested with a phone.*
* IR: `ubus call ir_agent play` / `learn` / `read` (`ir_agent` stays running).
* Night mode: implemented by spkd (LED dimming, optional volume cap `night_volume_max`), not by
  the vendor `nightmode` object.
* Presence: `ubus ultrasense status` (answers `{ "status": "0" }`), polled only when `presence` is set
  in `state.json`. *Untested with a person in the room.*
* LED engine cost: rainbow at brightness 25 is about 7 % of one core (each `led_rgb` write is about
  1 ms of kernel time, so spkd skips steps smaller than `ceil(2*255/gcc)` while the picture moves).
  The 12 LEDs: channel 0 = right end; `led.Layout` reversed (confirmed visually).
* The hub dials `ws://speaker.local:8770/ws` with the bearer token from `/data/spkd/token`
  (`SPEAKER_TOKEN` in the hub's env file).
* Memory: spkd RSS 4.7 MB idle, 6 MB while streaming the mic; `GOMEMLIMIT` style soft limit of 14 MB.
