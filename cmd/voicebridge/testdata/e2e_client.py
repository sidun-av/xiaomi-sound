"""Independent Wyoming client (reference python `wyoming` lib) driving voicebridge the way HA does.

Run against a live server (real Groq/Edge backends):

    uv run --with wyoming python e2e_client.py HOST PORT OUTDIR WAVDIR

WAVDIR holds 16 kHz mono 16-bit WAV files ru1.wav, en1.wav, en2.wav (speech to
transcribe). The event order mirrors homeassistant/components/wyoming/{stt,tts}.py.
Never plays audio: synthesized WAVs are only written to OUTDIR.
"""
import asyncio
import io
import sys
import time
import wave

from wyoming.asr import Transcribe, Transcript
from wyoming.audio import AudioChunk, AudioStart, AudioStop
from wyoming.client import AsyncTcpClient
from wyoming.error import Error
from wyoming.info import Describe, Info
from wyoming.tts import (
    Synthesize,
    SynthesizeChunk,
    SynthesizeStart,
    SynthesizeStop,
    SynthesizeStopped,
    SynthesizeVoice,
)

HOST, PORT, OUT, WAVDIR = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4]


async def describe():
    async with AsyncTcpClient(HOST, PORT) as c:
        await c.write_event(Describe().event())
        ev = await asyncio.wait_for(c.read_event(), 5)
        assert Info.is_type(ev.type), ev.type
        info = Info.from_event(ev)
        asr = info.asr[0]
        print(f"[info] asr={asr.name} models={[(m.name, m.languages) for m in asr.models]} "
              f"external_vad={asr.requires_external_vad}")
        t = info.tts[0]
        print(f"[info] tts={t.name} streaming={t.supports_synthesize_streaming} voices={len(t.voices)} "
              f"first={[ (v.name, v.description) for v in t.voices[:3]]}")
        return info


async def transcribe(path, language):
    with wave.open(path) as w:
        assert (w.getframerate(), w.getsampwidth(), w.getnchannels()) == (16000, 2, 1)
        pcm = w.readframes(w.getnframes())
    async with AsyncTcpClient(HOST, PORT) as c:
        # exactly the order of homeassistant/components/wyoming/stt.py
        await c.write_event(Transcribe(language=language).event())
        await c.write_event(AudioStart(rate=16000, width=2, channels=1).event())
        step = 2 * 1024
        for i in range(0, len(pcm), step):
            await c.write_event(AudioChunk(rate=16000, width=2, channels=1, audio=pcm[i:i + step]).event())
        t0 = time.perf_counter()
        await c.write_event(AudioStop().event())
        while True:
            ev = await asyncio.wait_for(c.read_event(), 20)
            if ev is None:
                raise RuntimeError("connection lost")
            if Error.is_type(ev.type):
                raise RuntimeError(Error.from_event(ev))
            if Transcript.is_type(ev.type):
                lat = time.perf_counter() - t0
                tr = Transcript.from_event(ev)
                return tr.text, tr.language, lat, len(pcm) / 32000


async def synth_oneshot(text, voice, tag):
    async with AsyncTcpClient(HOST, PORT) as c:
        t0 = time.perf_counter()
        sv = SynthesizeVoice(name=voice) if voice else None
        await c.write_event(Synthesize(text=text, voice=sv).event())
        first = None
        buf = io.BytesIO()
        wf = None
        while True:
            ev = await asyncio.wait_for(c.read_event(), 20)
            if ev is None:
                raise RuntimeError("connection lost")
            if Error.is_type(ev.type):
                raise RuntimeError(Error.from_event(ev))
            if AudioStop.is_type(ev.type):
                break
            if AudioStart.is_type(ev.type):
                st = AudioStart.from_event(ev)
            if AudioChunk.is_type(ev.type):
                ch = AudioChunk.from_event(ev)
                if first is None:
                    first = time.perf_counter() - t0
                    wf = wave.open(buf, "wb")
                    wf.setframerate(ch.rate)
                    wf.setsampwidth(ch.width)
                    wf.setnchannels(ch.channels)
                wf.writeframes(ch.audio)
        total = time.perf_counter() - t0
        wf.close()
        data = buf.getvalue()
        with open(f"{OUT}/{tag}.wav", "wb") as f:
            f.write(data)
        with wave.open(io.BytesIO(data)) as w:
            dur = w.getnframes() / w.getframerate()
        return first, total, dur, (st.rate, st.width, st.channels)


async def synth_stream(chunks, voice, tag):
    """Mimic WyomingTtsProvider.async_stream_tts_audio / _write_tts_message / _read_tts_audio."""
    async with AsyncTcpClient(HOST, PORT) as c:
        t0 = time.perf_counter()
        sv = SynthesizeVoice(name=voice) if voice else None
        await c.write_event(SynthesizeStart(voice=sv).event())
        msg = ""
        first = None
        out = bytearray()
        header_sent = False
        rate = width = channels = None

        async def writer():
            nonlocal msg
            for ch in chunks:
                msg += ch
                await c.write_event(SynthesizeChunk(text=ch).event())
                await asyncio.sleep(0.15)  # LLM token cadence
            await c.write_event(Synthesize(text=msg, voice=sv).event())
            await c.write_event(SynthesizeStop().event())

        wtask = asyncio.create_task(writer())
        events = []
        while True:
            ev = await asyncio.wait_for(c.read_event(), 25)
            if ev is None:
                break
            events.append(ev.type)
            if Error.is_type(ev.type):
                raise RuntimeError(Error.from_event(ev))
            if header_sent and AudioChunk.is_type(ev.type):
                if first is None:
                    first = time.perf_counter() - t0
                out += AudioChunk.from_event(ev).audio
            elif (not header_sent) and AudioStart.is_type(ev.type):
                st = AudioStart.from_event(ev)
                rate, width, channels = st.rate, st.width, st.channels
                header_sent = True
            elif SynthesizeStopped.is_type(ev.type):
                break
        await wtask
        total = time.perf_counter() - t0
        with wave.open(f"{OUT}/{tag}.wav", "wb") as w:
            w.setframerate(rate)
            w.setsampwidth(width)
            w.setnchannels(channels)
            w.writeframes(bytes(out))
        return first, total, len(out) / (rate * width * channels), events[-1]


async def main():
    await describe()
    print("\n== STT (language=ru requested, like the HA pipeline) ==")
    for name in ("ru1", "en1", "en2"):
        text, lang, lat, dur = await transcribe(f"{WAVDIR}/{name}.wav", "ru")
        print(f"{name}.wav ({dur:.1f}s audio): {lat*1000:.0f} ms after audio-stop -> lang={lang!r} text={text!r}")
    print("\n== STT repeat (warm connection) ==")
    for name in ("ru1", "en1"):
        text, lang, lat, dur = await transcribe(f"{WAVDIR}/{name}.wav", "ru")
        print(f"{name}.wav: {lat*1000:.0f} ms -> {text!r}")

    print("\n== TTS one-shot (voice=auto, as HA sends the first voice) ==")
    for tag, text in (
        ("ru_ok", "Привет, это проверка синтеза речи."),
        ("ru_bad1", "Привет! Сейчас в гостиной двадцать два градуса, свет включён."),
        ("ru_bad1_again", "Привет! Сейчас в гостиной двадцать два градуса, свет включён."),
        ("ru_bad2", "Какая сейчас погода на улице?"),
        ("en_oneshot", "Good evening. The living room is twenty two degrees and the lights are on."),
    ):
        first, total, dur, fmt = await synth_oneshot(text, "auto", tag)
        print(f"{tag}: first audio chunk {first*1000:.0f} ms, total {total*1000:.0f} ms, audio {dur:.2f}s, format(rate,width,ch)={fmt}")
    first, total, dur, fmt = await synth_oneshot("Hello there.", "en-GB-SoniaNeural", "en_explicit")
    print(f"explicit en-GB-SoniaNeural: first {first*1000:.0f} ms total {total*1000:.0f} ms audio {dur:.2f}s")
    first, total, dur, fmt = await synth_oneshot("Включаю свет в спальне.", None, "ru_novoice")
    print(f"no voice field: first {first*1000:.0f} ms total {total*1000:.0f} ms audio {dur:.2f}s")

    print("\n== TTS streaming (HA's synthesize-start/chunk/stop flow) ==")
    first, total, dur, last = await synth_stream(
        ["Хорошо, ", "сейчас включу свет. ", "В гостиной ", "уже двадцать два градуса. ", "Is that fine? ", "Да."],
        "auto", "ru_stream")
    print(f"ru_stream: first audio chunk {first*1000:.0f} ms, total {total*1000:.0f} ms, audio {dur:.2f}s, last event {last}")


asyncio.run(main())
