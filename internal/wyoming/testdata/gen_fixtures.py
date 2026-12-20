"""Generate Wyoming wire fixtures with the reference Python library.

Writes (into argv[1]):
  stream.bin    all events concatenated, exactly as wyoming.event.write_event emits them
  events.json   what each event in stream.bin means (type, data, payload as base64)
  info.bin      one Info event built from the wyoming info dataclasses (as a server would send)
"""
import base64
import io
import json
import sys

from wyoming import __version__
from wyoming.asr import Transcribe, Transcript
from wyoming.audio import AudioChunk, AudioStart, AudioStop
from wyoming.error import Error
from wyoming.event import Event, write_event
from wyoming.info import (
    AsrModel,
    AsrProgram,
    Attribution,
    Describe,
    Info,
    TtsProgram,
    TtsVoice,
)
from wyoming.ping import Ping
from wyoming.tts import (
    Synthesize,
    SynthesizeChunk,
    SynthesizeStart,
    SynthesizeStop,
    SynthesizeVoice,
)

out = sys.argv[1]
pcm = bytes(range(256)) * 4  # 1024 bytes, includes 0x0a and 0x7b so framing must be length based

events = [
    Describe().event(),
    Transcribe(language="ru").event(),
    AudioStart(rate=16000, width=2, channels=1).event(),
    AudioChunk(rate=16000, width=2, channels=1, audio=pcm, timestamp=0).event(),
    AudioChunk(rate=16000, width=2, channels=1, audio=pcm[:100]).event(),
    AudioStop().event(),
    Transcript(text="Привет, мир \"quoted\" <b>&</b>\nline2", language="ru").event(),
    Synthesize(text="Включи свет", voice=SynthesizeVoice(name="auto", speaker="x")).event(),
    SynthesizeStart(voice=SynthesizeVoice(name="ru-RU-SvetlanaNeural")).event(),
    SynthesizeChunk(text="Привет. ").event(),
    SynthesizeStop().event(),
    Error(text="boom", code="stt-failed").event(),
    Ping(text="hello").event(),
    Event(type="no-data"),
]

info = Info(
    asr=[
        AsrProgram(
            name="groq-whisper",
            description="d",
            attribution=Attribution(name="Groq", url="https://groq.com"),
            installed=True,
            version="1",
            models=[
                AsrModel(
                    name="m",
                    description="md",
                    attribution=Attribution(name="x", url="y"),
                    installed=True,
                    version="1.0",
                    languages=["ru", "en"],
                )
            ],
        )
    ],
    tts=[
        TtsProgram(
            name="edge-tts",
            description="d",
            attribution=Attribution(name="Microsoft", url="u"),
            installed=True,
            version="1",
            voices=[
                TtsVoice(
                    name="auto",
                    description="Auto",
                    attribution=Attribution(name="a", url="b"),
                    installed=True,
                    version="2.0",
                    languages=["ru-RU", "en-US"],
                )
            ],
            supports_synthesize_streaming=True,
        )
    ],
).event()

stream = io.BytesIO()
meta = []
for ev in events:
    write_event(ev, stream)
    meta.append(
        {
            "type": ev.type,
            "data": ev.data,
            "payload_b64": base64.b64encode(ev.payload).decode() if ev.payload else None,
        }
    )
with open(f"{out}/stream.bin", "wb") as f:
    f.write(stream.getvalue())
with open(f"{out}/events.json", "w") as f:
    json.dump({"wyoming_version": __version__, "events": meta}, f, ensure_ascii=False, indent=1)
buf = io.BytesIO()
write_event(info, buf)
with open(f"{out}/info.bin", "wb") as f:
    f.write(buf.getvalue())
print("wyoming", __version__, "events", len(events), "bytes", len(stream.getvalue()))
