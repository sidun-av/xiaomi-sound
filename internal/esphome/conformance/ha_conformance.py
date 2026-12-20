"""Conformance test: talk to the hub exactly like Home Assistant's esphome integration does
(aioesphomeapi APIClient + the call sequence of homeassistant/components/esphome/
manager.py and assist_satellite.py).

Run (the script starts nothing itself; see run.sh):
    uv run --with aioesphomeapi python ha_conformance.py --api 127.0.0.1:16053 --http http://127.0.0.1:18790

--real: the hub talks to the real speaker; skips checks that need the fake's tone.
"""

from __future__ import annotations

import argparse
import asyncio
import http.server
import importlib.metadata
import io
import json
import math
import struct
import threading
import time
import urllib.request
import wave

import aioesphomeapi
from aioesphomeapi import (
    APIClient,
    BinarySensorInfo,
    ButtonInfo,
    LightInfo,
    MediaPlayerCommand,
    MediaPlayerInfo,
    NumberInfo,
    SelectInfo,
    SensorInfo,
    SwitchInfo,
    TextSensorInfo,
    VoiceAssistantEventType as Ev,
    VoiceAssistantTimerEventType as TimerEv,
)
from aioesphomeapi.model import VoiceAssistantFeature, MediaPlayerEntityFeature

USE_VAD, USE_WAKE_WORD = 1, 2
RESULTS: list[tuple[str, bool, str]] = []


def check(name: str, ok: bool, detail: str = "") -> None:
    RESULTS.append((name, ok, detail))
    print(("PASS " if ok else "FAIL ") + name + (f" — {detail}" if detail else ""), flush=True)


def quiet_wav(seconds: float = 1.0, rate: int = 22050) -> bytes:
    """A -50 dBFS 440 Hz tone: a valid file, inaudible on a real speaker."""
    buf = io.BytesIO()
    with wave.open(buf, "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(rate)
        amp = 32767 * 10 ** (-50 / 20)
        w.writeframes(b"".join(struct.pack("<h", int(amp * math.sin(2 * math.pi * 440 * i / rate))) for i in range(int(seconds * rate))))
    return buf.getvalue()


def serve_media() -> tuple[str, http.server.HTTPServer]:
    data = quiet_wav()

    class H(http.server.BaseHTTPRequestHandler):
        def do_GET(self):  # noqa: N802
            self.send_response(200)
            self.send_header("Content-Type", "audio/wav")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def log_message(self, *a):  # silence
            pass

    srv = http.server.HTTPServer(("127.0.0.1", 0), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return f"http://127.0.0.1:{srv.server_address[1]}/tone.wav", srv


def http_json(base: str, path: str, body: dict | None = None) -> dict:
    req = urllib.request.Request(base + path, method="POST" if body is not None else "GET")
    if body is not None:
        req.data = json.dumps(body).encode()
        req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, timeout=5) as r:
        return json.loads(r.read())


async def wait_for(pred, timeout: float = 5.0, step: float = 0.05):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        v = pred()
        if v:
            return v
        await asyncio.sleep(step)
    return pred()


async def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--api", default="127.0.0.1:16053")
    ap.add_argument("--http", default="http://127.0.0.1:18790")
    ap.add_argument("--real", action="store_true")
    args = ap.parse_args()
    host, port = args.api.rsplit(":", 1)
    base = args.http
    print("aioesphomeapi", importlib.metadata.version("aioesphomeapi"))

    cli = APIClient(host, int(port), "", client_info="Home Assistant 2026.12.2 (conformance)")
    await cli.connect(login=True)
    check("connect + hello", cli.api_version is not None, f"api {cli.api_version}")

    # --- manager.py on_connect ---
    info = await cli.device_info()
    check("device_info name", info.name == "xiaomi-sound", info.name)
    check("device_info friendly/manufacturer/model",
          (info.friendly_name, info.manufacturer, info.model) == ("Xiaomi Sound", "Xiaomi", "OH2P"))
    check("device_info mac", info.mac_address.upper() == "02:00:00:58:53:01", info.mac_address)
    flags = info.voice_assistant_feature_flags_compat(cli.api_version)
    want = (VoiceAssistantFeature.VOICE_ASSISTANT | VoiceAssistantFeature.SPEAKER | VoiceAssistantFeature.API_AUDIO
            | VoiceAssistantFeature.TIMERS | VoiceAssistantFeature.ANNOUNCE | VoiceAssistantFeature.START_CONVERSATION)
    check("voice_assistant_feature_flags", flags == want, f"{flags:#x}")
    caps = await cli.device_capabilities_compat(info)
    check("device_capabilities voice flags", caps.voice_assistant.feature_flags == want, f"{caps.voice_assistant.feature_flags:#x}")
    check("no encryption advertised", not info.api_encryption_supported)

    entities, services = await cli.list_entities_services()
    by_type: dict[type, list] = {}
    for e in entities:
        by_type.setdefault(type(e), []).append(e)
    counts = {t.__name__: len(v) for t, v in by_type.items()}
    expect = {MediaPlayerInfo: 1, LightInfo: 1, SelectInfo: 2, NumberInfo: 10, SwitchInfo: 3,
              TextSensorInfo: 1, SensorInfo: 1, BinarySensorInfo: 2, ButtonInfo: 1}
    check("entity counts", all(len(by_type.get(t, [])) == n for t, n in expect.items()), str(counts))
    check("keys unique", len({(type(e), e.key) for e in entities}) == len(entities))
    names = [e.name for e in entities]
    check("names unique (HA unique_id v3 uses names)", len(set(names)) == len(names))
    ent = {e.object_id: e for e in entities}
    light = ent["ring_light"]
    check("light effects", light.effects[:1] == ["None"] and "Радуга" in light.effects, str(light.effects))
    mp = ent["speaker"]
    mpflags = mp.feature_flags_compat(cli.api_version)
    check("media_player features", bool(mpflags & MediaPlayerEntityFeature.MEDIA_ANNOUNCE and mpflags & MediaPlayerEntityFeature.PLAY_MEDIA),
          f"{mpflags:#x}")
    check("media_player formats", any(f.purpose == 1 and f.format == "flac" for f in mp.supported_formats), str(mp.supported_formats))
    eq1k = ent["eq_1000"]
    check("number eq_1000 range", (eq1k.min_value, eq1k.max_value, eq1k.step) == (-12, 12, 0.5))
    check("select eq_preset options", ent["eq_preset"].options == ["Ровно", "Бас", "Голос", "Ночь", "Свой"])

    states: dict[int, object] = {}
    cli.subscribe_states(lambda s: states.__setitem__(s.key, s))
    cli.subscribe_home_assistant_states_and_services(
        on_state=lambda *a: None, on_service_call=lambda *a: None,
        on_state_sub=lambda *a: None, on_state_request=lambda *a: None)
    await wait_for(lambda: len(states) >= 20, 3)
    check("initial states for all stateful entities", len(states) == 21, f"{len(states)} states")

    # --- commands ---
    cli.light_command(light.key, state=True, rgb=(1.0, 0.0, 0.0), color_brightness=1.0, brightness=0.5)
    ok = await wait_for(lambda: (s := states.get(light.key)) and s.state and s.red == 1 and s.green == 0 and abs(s.brightness - 0.5) < 0.01)
    check("light rgb+brightness round-trip", bool(ok))
    cli.light_command(light.key, effect="Радуга")
    ok = await wait_for(lambda: (s := states.get(light.key)) and s.effect == "Радуга")
    check("light effect", bool(ok))
    led = http_json(base, "/api/state")["device"]["led"]
    check("light reached the speaker", led["mode"] == "effect" and led["effect"] == "rainbow", str(led))
    cli.light_command(light.key, state=False)
    ok = await wait_for(lambda: (s := states.get(light.key)) and not s.state)
    check("light off", bool(ok))

    cli.number_command(eq1k.key, 3.5)
    ok = await wait_for(lambda: (s := states.get(eq1k.key)) and abs(s.state - 3.5) < 0.01)
    check("number eq_1000 = 3.5", bool(ok))
    ok = await wait_for(lambda: (s := states.get(ent["eq_preset"].key)) and s.state == "Свой")
    check("eq preset follows custom band", bool(ok))
    cli.select_command(ent["eq_preset"].key, "Голос")
    ok = await wait_for(lambda: (s := states.get(ent["eq_preset"].key)) and s.state == "Голос")
    check("select eq_preset", bool(ok))
    check("preset applied to bands", abs(http_json(base, "/api/state")["device"]["eq"][5] - 3) < 0.01)
    amp = ent["sound_mode"]
    cli.select_command(amp.key, amp.options[1])
    ok = await wait_for(lambda: (s := states.get(amp.key)) and s.state == amp.options[1])
    check("select sound_mode", bool(ok), amp.options[1])
    cli.switch_command(ent["night_mode"].key, True)
    ok = await wait_for(lambda: (s := states.get(ent["night_mode"].key)) and s.state)
    check("switch night_mode", bool(ok))
    cli.switch_command(ent["night_mode"].key, False)
    cli.media_player_command(mp.key, volume=0.42)
    ok = await wait_for(lambda: (s := states.get(mp.key)) and abs(s.volume - 0.42) < 0.011)
    check("media_player volume_set", bool(ok))
    cli.media_player_command(mp.key, command=MediaPlayerCommand.MUTE)
    ok = await wait_for(lambda: (s := states.get(mp.key)) and s.muted)
    check("media_player mute", bool(ok))
    cli.media_player_command(mp.key, command=MediaPlayerCommand.UNMUTE)
    check("text sensor AirPlay", (s := states.get(ent["airplay_now_playing"].key)) is not None, getattr(s, "state", ""))

    # --- media playback through ffmpeg ---
    url, srv = serve_media()
    diag0 = http_json(base, "/api/diag")["play_bytes"]
    cli.media_player_command(mp.key, media_url=url)
    ok = await wait_for(lambda: http_json(base, "/api/state")["media"]["state"] == "playing", 3)
    check("play_media → playing", bool(ok))
    ok = await wait_for(lambda: http_json(base, "/api/state")["media"]["state"] == "idle", 8)
    played = http_json(base, "/api/diag")["play_bytes"] - diag0
    check("play_media finished → idle", bool(ok), f"{played} bytes to spkd (1 s @48k stereo = 192000)")

    # --- voice assistant (assist_satellite.py) ---
    cfg = await cli.get_voice_assistant_configuration(5)
    check("voice configuration answered", cfg.max_active_wake_words == 0, str(cfg))

    starts: asyncio.Queue = asyncio.Queue()
    audio: list[bytes] = []
    stops: list[bool] = []
    announce_done: list = []

    async def handle_start(conversation_id, flags, audio_settings, wake_word_phrase):
        await starts.put((conversation_id, flags, wake_word_phrase))
        return 0  # API audio

    async def handle_stop(abort: bool):
        stops.append(abort)

    async def handle_audio(data: bytes, data2: bytes | None = None):
        audio.append(data)

    async def handle_announcement_finished(msg):
        announce_done.append(msg)

    unsub = cli.subscribe_voice_assistant(handle_start=handle_start, handle_stop=handle_stop,
                                          handle_audio=handle_audio,
                                          handle_announcement_finished=handle_announcement_finished)
    try:
        conv, fl, ww = await asyncio.wait_for(starts.get(), 5)
        check("pipeline start with wake word on HA", fl == USE_WAKE_WORD | USE_VAD and ww is None, f"flags={fl}")
    except TimeoutError:
        check("pipeline start with wake word on HA", False, "no VoiceAssistantRequest")
        return summary()
    t0 = time.monotonic()
    await asyncio.sleep(1.0)
    n, dur = len(audio), time.monotonic() - t0
    total = sum(len(a) for a in audio)
    check("mic audio streams (16 kHz mono S16)", total > 0.8 * 32000 * dur, f"{n} chunks, {total} bytes in {dur:.2f}s")
    if not args.real and audio:
        pcm = b"".join(audio[-10:])
        samples = struct.unpack(f"<{len(pcm)//2}h", pcm)
        rms = math.sqrt(sum(s * s for s in samples) / len(samples))
        check("mic audio is the fake's tone (after AEC)", rms > 50, f"rms {rms:.0f}")
    st = http_json(base, "/api/state")
    check("panel shows voice active", st["voice"]["active"] is True)

    phases: list[str] = []

    def phase_now():
        p = http_json(base, "/api/state")["voice"]["phase"]
        if not phases or phases[-1] != p:
            phases.append(p)
        return p

    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_RUN_START, {})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_WAKE_WORD_START, {})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_WAKE_WORD_END, {})
    await wait_for(lambda: phase_now() == "wake", 2)
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_STT_START, {})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_STT_VAD_START, {})
    await wait_for(lambda: phase_now() == "listening", 2)
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_STT_VAD_END, {})
    await wait_for(lambda: phase_now() == "thinking", 2)
    await asyncio.sleep(0.2)
    before = len(audio)
    await asyncio.sleep(0.5)
    check("mic stops after STT_VAD_END", len(audio) - before <= 1, f"{len(audio) - before} chunks after")
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_STT_END, {"text": "включи свет"})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_INTENT_START, {})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_INTENT_END, {"conversation_id": "conv-1", "continue_conversation": "1", "speech": "Включаю"})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_TTS_START, {"text": "Включаю"})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_TTS_END, {"url": url})
    pb0 = http_json(base, "/api/diag")["play_bytes"]
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_TTS_STREAM_START, {})
    # HA's _stream_tts_audio: 512-sample chunks of 16 kHz mono, paced ~384 ms ahead
    amp = 32767 * 10 ** (-50 / 20)
    chunk = b"".join(struct.pack("<h", int(amp * math.sin(2 * math.pi * 300 * i / 16000))) for i in range(512))
    start = time.monotonic()
    for i in range(int(1.0 * 16000 / 512)):
        cli.send_voice_assistant_audio(chunk)
        sent = (i + 1) * 512 / 16000
        if (wait := sent - 0.384 - (time.monotonic() - start)) > 0:
            await asyncio.sleep(wait)
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_TTS_STREAM_END, {})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_RUN_END, {})
    await wait_for(lambda: phase_now() == "speaking", 2)
    st = http_json(base, "/api/state")
    check("panel last_text/last_reply", st["voice"]["last_text"] == "включи свет" and st["voice"]["last_reply"] == "Включаю")
    try:
        conv, fl, ww = await asyncio.wait_for(starts.get(), 6)
        check("continue_conversation → follow-up run without wake word", fl == USE_VAD and conv == "conv-1", f"flags={fl} conv={conv}")
    except TimeoutError:
        check("continue_conversation → follow-up run without wake word", False, "no new start")
    played = http_json(base, "/api/diag")["play_bytes"] - pb0
    check("TTS stream played (16k mono → 48k stereo)", 0.8 * 192000 <= played <= 1.3 * 192000, f"{played} bytes")
    check("phase sequence", all(p in phases for p in ("wake", "listening", "thinking", "speaking")), "→".join(phases))

    # end the follow-up run without speech: HA errors, then RUN_END → back to wake word
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_RUN_START, {})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_STT_START, {})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_ERROR, {"code": "stt-no-text-recognized", "message": "No text"})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_RUN_END, {})
    await wait_for(lambda: phase_now() == "error", 2)
    try:
        conv, fl, ww = await asyncio.wait_for(starts.get(), 6)
        check("after error → wake-word run again", fl == USE_WAKE_WORD | USE_VAD, f"flags={fl}, stops={stops}")
    except TimeoutError:
        check("after error → wake-word run again", False)

    # wake word timeout-style errors are ignored until RUN_END
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_RUN_START, {})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_ERROR, {"code": "no_wake_word", "message": "x"})
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_RUN_END, {})
    try:
        conv, fl, ww = await asyncio.wait_for(starts.get(), 6)
        check("no_wake_word + RUN_END → restart", fl & USE_WAKE_WORD != 0)
    except TimeoutError:
        check("no_wake_word + RUN_END → restart", False)

    # announcement (assist_satellite.announce)
    cli.send_voice_assistant_event(Ev.VOICE_ASSISTANT_RUN_START, {})
    t = time.monotonic()
    res = await cli.send_voice_assistant_announcement_await_response(url, 30, "Тест", preannounce_media_id=url)
    took = time.monotonic() - t
    check("announcement → AnnounceFinished", res.success and 1.5 < took < 8, f"success={res.success} in {took:.1f}s (2 × 1 s files)")
    try:
        conv, fl, ww = await asyncio.wait_for(starts.get(), 6)
        check("after announcement → wake-word run again", fl & USE_WAKE_WORD != 0)
    except TimeoutError:
        check("after announcement → wake-word run again", False)

    # start_conversation
    res = await cli.send_voice_assistant_announcement_await_response(url, 30, "Вопрос", start_conversation=True)
    try:
        conv, fl, ww = await asyncio.wait_for(starts.get(), 6)
        check("start_conversation → run without wake word", res.success and fl == USE_VAD, f"flags={fl}")
    except TimeoutError:
        check("start_conversation → run without wake word", False)

    # timers
    cli.send_voice_assistant_timer_event(TimerEv.VOICE_ASSISTANT_TIMER_STARTED, "t1", "Чай", 300, 300, True)
    ok = await wait_for(lambda: any(t["name"] == "Чай" for t in http_json(base, "/api/state")["voice"].get("timers", [])), 2)
    check("timer shown on the panel", bool(ok))
    pb0 = http_json(base, "/api/diag")["play_bytes"]
    cli.send_voice_assistant_timer_event(TimerEv.VOICE_ASSISTANT_TIMER_FINISHED, "t1", "Чай", 300, 0, False)
    ok = await wait_for(lambda: http_json(base, "/api/diag")["play_bytes"] - pb0 > 48000, 3)
    check("timer finished → alarm plays", bool(ok))
    cli.media_player_command(mp.key, command=MediaPlayerCommand.STOP)  # stops announcements incl. the alarm
    ok = await wait_for(lambda: http_json(base, "/api/state")["media"]["state"] == "idle", 4)
    check("media STOP silences the alarm", bool(ok))

    unsub()
    await asyncio.sleep(0.5)
    st = http_json(base, "/api/state")
    check("unsubscribe → voice inactive", st["voice"]["active"] is False)
    await cli.disconnect()
    srv.shutdown()
    return summary()


def summary() -> int:
    bad = [r for r in RESULTS if not r[1]]
    print(f"\n{len(RESULTS) - len(bad)}/{len(RESULTS)} checks passed")
    return 1 if bad else 0


if __name__ == "__main__":
    raise SystemExit(asyncio.run(main()))
