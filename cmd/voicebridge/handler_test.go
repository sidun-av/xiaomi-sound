package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/stt"
	"github.com/sidun-av/xiaomi-sound/internal/tts"
	"github.com/sidun-av/xiaomi-sound/internal/wyoming"
)

type fakeSTT struct {
	configured bool
	res        stt.Result
	err        error
	block      bool // wait for ctx cancellation instead of answering

	mu       sync.Mutex
	gotPCM   []byte
	gotAudio stt.Audio
	ctxErr   chan error
	warmed   chan struct{}
}

func newFakeSTT() *fakeSTT {
	return &fakeSTT{configured: true, ctxErr: make(chan error, 1), warmed: make(chan struct{}, 4)}
}

func (f *fakeSTT) Configured() bool { return f.configured }
func (f *fakeSTT) Warm(context.Context) {
	select {
	case f.warmed <- struct{}{}:
	default:
	}
}
func (f *fakeSTT) Transcribe(ctx context.Context, pcm []byte, a stt.Audio) (stt.Result, error) {
	f.mu.Lock()
	f.gotPCM, f.gotAudio = append([]byte(nil), pcm...), a
	f.mu.Unlock()
	if f.block {
		<-ctx.Done()
		f.ctxErr <- ctx.Err()
		return stt.Result{}, ctx.Err()
	}
	return f.res, f.err
}

type fakeTTS struct {
	fn func(ctx context.Context, text, voice string, emit func([]byte) error) error

	mu         sync.Mutex
	calls      []string // "voice|text"
	lastVoices []string
}

func (f *fakeTTS) Format() (tts.Format, error) {
	return tts.Format{Rate: 24000, Width: 2, Channels: 1}, nil
}
func (f *fakeTTS) Synthesize(ctx context.Context, text string, voices []string, emit func([]byte) error) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, voices[0]+"|"+text)
	f.lastVoices = voices
	f.mu.Unlock()
	return voices[0], f.fn(ctx, text, voices[0], emit)
}

// speakBytes emits text as 2 chunks of fixed bytes so tests can identify the sentence.
func speak(ctx context.Context, text, _ string, emit func([]byte) error) error {
	b := []byte(text)
	if len(b)%2 == 1 {
		b = append(b, ' ')
	}
	h := len(b) / 2
	if err := emit(b[:h]); err != nil {
		return err
	}
	return emit(b[h:])
}

type client struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
}

func (c *client) send(typ string, v any) {
	c.t.Helper()
	e, err := wyoming.NewEvent(typ, v)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := wyoming.WriteEvent(c.conn, e); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) sendPCM(pcm []byte) {
	c.t.Helper()
	e, _ := wyoming.NewEvent(wyoming.TypeAudioChunk, wyoming.AudioFormat{Rate: 16000, Width: 2, Channels: 1})
	e.Payload = pcm
	if err := wyoming.WriteEvent(c.conn, e); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) recv() wyoming.Event {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	e, err := wyoming.ReadEvent(c.r)
	if err != nil {
		c.t.Fatalf("read event: %v", err)
	}
	return e
}

func (c *client) expectNone(d time.Duration) {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(d))
	if e, err := wyoming.ReadEvent(c.r); err == nil {
		c.t.Fatalf("unexpected event %s", e.Type)
	}
}

type env struct {
	h    *Handler
	st   *fakeSTT
	sy   *fakeTTS
	srv  *wyoming.Server
	addr string
}

func startEnv(t *testing.T, streaming bool, sy *fakeTTS) *env {
	t.Helper()
	cfg, err := LoadConfig(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.TTSStreaming = streaming
	st := newFakeSTT()
	h, err := NewHandler(cfg, slog.New(slog.DiscardHandler), st, sy, "test")
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &wyoming.Server{Handler: h, Log: slog.New(slog.DiscardHandler)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx, l); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return &env{h: h, st: st, sy: sy, srv: srv, addr: l.Addr().String()}
}

func (e *env) dial(t *testing.T) *client {
	t.Helper()
	conn, err := net.Dial("tcp", e.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &client{t: t, conn: conn, r: bufio.NewReader(conn)}
}

func TestDescribe(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		e := startEnv(t, streaming, &fakeTTS{fn: speak})
		c := e.dial(t)
		c.send(wyoming.TypeDescribe, nil)
		ev := c.recv()
		if ev.Type != wyoming.TypeInfo {
			t.Fatalf("got %s", ev.Type)
		}
		var raw map[string][]json.RawMessage
		if err := ev.Decode(&raw); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"asr", "tts", "handle", "intent", "wake", "mic", "snd"} {
			if _, ok := raw[k]; !ok {
				t.Errorf("info lacks %q", k)
			}
		}
		var info struct {
			Asr []struct {
				Name   string `json:"name"`
				Models []struct {
					Languages []string `json:"languages"`
				} `json:"models"`
				RequiresExternalVAD bool `json:"requires_external_vad"`
			} `json:"asr"`
			Tts []struct {
				Name      string `json:"name"`
				Streaming bool   `json:"supports_synthesize_streaming"`
				Voices    []struct {
					Name        string   `json:"name"`
					Description string   `json:"description"`
					Languages   []string `json:"languages"`
				} `json:"voices"`
			} `json:"tts"`
		}
		if err := ev.Decode(&info); err != nil {
			t.Fatal(err)
		}
		if len(info.Asr) != 1 || len(info.Tts) != 1 {
			t.Fatalf("asr=%d tts=%d programs", len(info.Asr), len(info.Tts))
		}
		if got := info.Asr[0].Models[0].Languages; strings.Join(got, ",") != "ru,en" {
			t.Errorf("asr languages %v", got)
		}
		if !info.Asr[0].RequiresExternalVAD {
			t.Error("HA must do the VAD")
		}
		if info.Tts[0].Streaming != streaming {
			t.Errorf("supports_synthesize_streaming = %v, want %v", info.Tts[0].Streaming, streaming)
		}
		// HA picks voices[language][0] after sorting by description: "auto" must sort first for ru and en.
		for _, lang := range []string{"ru", "ru-RU", "en", "en-US"} {
			first, firstDesc := "", ""
			for _, v := range info.Tts[0].Voices {
				for _, l := range v.Languages {
					if l == lang && (first == "" || v.Description < firstDesc) {
						first, firstDesc = v.Name, v.Description
					}
				}
			}
			if first != tts.AutoVoice {
				t.Errorf("language %s: first voice after HA's sort is %q, want auto", lang, first)
			}
		}
	}
}

func TestPing(t *testing.T) {
	e := startEnv(t, true, &fakeTTS{fn: speak})
	c := e.dial(t)
	c.send(wyoming.TypePing, wyoming.Ping{Text: "x"})
	ev := c.recv()
	var p wyoming.Ping
	_ = ev.Decode(&p)
	if ev.Type != wyoming.TypePong || p.Text != "x" {
		t.Fatalf("%s %+v", ev.Type, p)
	}
}

func TestSTTFlow(t *testing.T) {
	e := startEnv(t, true, &fakeTTS{fn: speak})
	e.st.res = stt.Result{Text: "turn on the light", Language: "en"}
	c := e.dial(t)
	// Exactly what HA's stt.py sends: transcribe(language), audio-start, chunks, audio-stop.
	c.send(wyoming.TypeTranscribe, wyoming.Transcribe{Language: "ru"})
	c.send(wyoming.TypeAudioStart, wyoming.AudioFormat{Rate: 16000, Width: 2, Channels: 1})
	c.sendPCM([]byte{1, 2, 3, 4})
	c.sendPCM([]byte{5, 6})
	c.sendPCM([]byte{7, 8})
	select {
	case <-e.st.warmed:
	case <-time.After(time.Second):
		t.Error("backend connection was not pre-warmed on audio-start")
	}
	c.send(wyoming.TypeAudioStop, nil)
	ev := c.recv()
	var tr wyoming.Transcript
	if err := ev.Decode(&tr); err != nil || ev.Type != wyoming.TypeTranscript {
		t.Fatalf("%s %v", ev.Type, err)
	}
	if tr.Text != "turn on the light" || tr.Language != "en" {
		t.Errorf("transcript %+v", tr)
	}
	if !bytes.Equal(e.st.gotPCM, []byte{1, 2, 3, 4, 5, 6, 7, 8}) || e.st.gotAudio != (stt.Audio{Rate: 16000, Width: 2, Channels: 1}) {
		t.Errorf("backend got %v / %+v", e.st.gotPCM, e.st.gotAudio)
	}

	// The connection is reusable for a second utterance.
	e.st.res = stt.Result{Text: "включи свет", Language: "ru"}
	c.send(wyoming.TypeAudioStart, wyoming.AudioFormat{Rate: 16000, Width: 2, Channels: 1})
	c.sendPCM([]byte{9, 9})
	c.send(wyoming.TypeAudioStop, nil)
	ev = c.recv()
	_ = ev.Decode(&tr)
	if tr.Text != "включи свет" || !bytes.Equal(e.st.gotPCM, []byte{9, 9}) {
		t.Errorf("second utterance: %+v pcm=%v", tr, e.st.gotPCM)
	}
}

func TestSTTError(t *testing.T) {
	e := startEnv(t, true, &fakeTTS{fn: speak})
	e.st.err = errors.New("groq http 401: invalid api key")
	c := e.dial(t)
	c.send(wyoming.TypeAudioStart, wyoming.AudioFormat{Rate: 16000, Width: 2, Channels: 1})
	c.sendPCM([]byte{1, 2})
	c.send(wyoming.TypeAudioStop, nil)
	ev := c.recv()
	var we wyoming.Error
	_ = ev.Decode(&we)
	if ev.Type != wyoming.TypeError || we.Code != "stt-failed" || !strings.Contains(we.Text, "invalid api key") {
		t.Fatalf("%s %+v", ev.Type, we)
	}
	if !e.h.sttStats.failing() {
		t.Error("healthz must report the failure")
	}
}

func TestSTTClientDisconnectCancelsBackend(t *testing.T) {
	e := startEnv(t, true, &fakeTTS{fn: speak})
	e.st.block = true
	c := e.dial(t)
	c.send(wyoming.TypeAudioStart, wyoming.AudioFormat{Rate: 16000, Width: 2, Channels: 1})
	c.sendPCM([]byte{1, 2})
	c.send(wyoming.TypeAudioStop, nil)
	time.Sleep(100 * time.Millisecond)
	c.conn.Close()
	select {
	case err := <-e.st.ctxErr:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("ctx err %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("backend call not cancelled after client disconnect")
	}
}

func collectAudio(t *testing.T, c *client, terminal string) (events []string, pcm []byte, format wyoming.AudioFormat) {
	t.Helper()
	for {
		ev := c.recv()
		events = append(events, ev.Type)
		switch ev.Type {
		case wyoming.TypeAudioStart:
			if err := ev.Decode(&format); err != nil {
				t.Fatal(err)
			}
		case wyoming.TypeAudioChunk:
			var f wyoming.AudioFormat
			if err := ev.Decode(&f); err != nil || f != format {
				t.Fatalf("chunk format %+v (err %v), start format %+v", f, err, format)
			}
			pcm = append(pcm, ev.Payload...)
		case wyoming.TypeError:
			return
		}
		if ev.Type == terminal {
			return
		}
	}
}

func TestSynthesizeOneShot(t *testing.T) {
	e := startEnv(t, true, &fakeTTS{fn: speak})
	c := e.dial(t)
	// As HA sends it: explicit voice "auto" (first voice of the language).
	c.send(wyoming.TypeSynthesize, wyoming.Synthesize{Text: "Привет, мир", Voice: &wyoming.SynthesizeVoice{Name: "auto"}})
	events, pcm, format := collectAudio(t, c, wyoming.TypeAudioStop)
	if events[0] != wyoming.TypeAudioStart || events[len(events)-1] != wyoming.TypeAudioStop {
		t.Errorf("events %v", events)
	}
	if format != (wyoming.AudioFormat{Rate: 24000, Width: 2, Channels: 1}) {
		t.Errorf("format %+v", format)
	}
	if !strings.HasPrefix(string(pcm), "Привет, мир") {
		t.Errorf("pcm %q", pcm)
	}
	// English text through the same "auto" voice goes to the English voice.
	c.send(wyoming.TypeSynthesize, wyoming.Synthesize{Text: "Good morning", Voice: &wyoming.SynthesizeVoice{Name: "auto"}})
	collectAudio(t, c, wyoming.TypeAudioStop)
	// An explicit voice wins.
	c.send(wyoming.TypeSynthesize, wyoming.Synthesize{Text: "Good morning", Voice: &wyoming.SynthesizeVoice{Name: "en-GB-SoniaNeural"}})
	collectAudio(t, c, wyoming.TypeAudioStop)
	e.sy.mu.Lock()
	defer e.sy.mu.Unlock()
	if len(e.sy.lastVoices) < 2 || e.sy.lastVoices[0] != "en-GB-SoniaNeural" {
		t.Errorf("candidates for the last request: %v (want the explicit voice followed by fallbacks)", e.sy.lastVoices)
	}
	want := []string{"ru-RU-SvetlanaNeural|Привет, мир", "en-US-AvaNeural|Good morning", "en-GB-SoniaNeural|Good morning"}
	if strings.Join(e.sy.calls, ";") != strings.Join(want, ";") {
		t.Errorf("backend calls %v, want %v", e.sy.calls, want)
	}
}

func TestSynthesizeErrorBeforeAudio(t *testing.T) {
	e := startEnv(t, true, &fakeTTS{fn: func(context.Context, string, string, func([]byte) error) error {
		return errors.New("edge down")
	}})
	c := e.dial(t)
	c.send(wyoming.TypeSynthesize, wyoming.Synthesize{Text: "hello"})
	ev := c.recv()
	var we wyoming.Error
	_ = ev.Decode(&we)
	if ev.Type != wyoming.TypeError || we.Code != "tts-failed" || !strings.Contains(we.Text, "edge down") {
		t.Fatalf("%s %+v", ev.Type, we)
	}
	c.expectNone(150 * time.Millisecond) // no audio-start / audio-stop after the error
	if !e.h.ttsStats.failing() {
		t.Error("healthz must report the failure")
	}
}

// HA's streaming sequence: synthesize-start, synthesize-chunk*, synthesize (full text), synthesize-stop.
func TestSynthesizeStreaming(t *testing.T) {
	var mu sync.Mutex
	var order []string
	e := startEnv(t, true, &fakeTTS{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		mu.Lock()
		order = append(order, text)
		mu.Unlock()
		// The first sentence is the slowest: output order must still follow text order.
		if strings.HasPrefix(text, "Первое") {
			time.Sleep(150 * time.Millisecond)
		}
		return speak(ctx, voice+":"+text, voice, emit)
	}})
	c := e.dial(t)
	c.send(wyoming.TypeSynthStart, wyoming.SynthesizeStart{Voice: &wyoming.SynthesizeVoice{Name: "auto"}})
	for _, chunk := range []string{"Первое пре", "дложение. Вто", "рое. Third one", " is English. Хвост"} {
		c.send(wyoming.TypeSynthChunk, wyoming.SynthesizeChunk{Text: chunk})
	}
	c.send(wyoming.TypeSynthesize, wyoming.Synthesize{Text: "Первое предложение. Второе. Third one is English. Хвост", Voice: &wyoming.SynthesizeVoice{Name: "auto"}})
	c.send(wyoming.TypeSynthStop, nil)
	events, pcm, format := collectAudio(t, c, wyoming.TypeSynthStopped)

	if events[0] != wyoming.TypeAudioStart || events[len(events)-1] != wyoming.TypeSynthStopped || events[len(events)-2] != wyoming.TypeAudioStop {
		t.Errorf("events %v", events)
	}
	starts := 0
	for _, ev := range events {
		if ev == wyoming.TypeAudioStart {
			starts++
		}
	}
	if starts != 1 {
		t.Errorf("%d audio-start events, want 1", starts)
	}
	if format.Rate != 24000 {
		t.Errorf("format %+v", format)
	}
	// Reassemble: sentences in text order, each tagged with the voice picked for it.
	got := string(pcm)
	want := "ru-RU-SvetlanaNeural:Первое предложение." + "ru-RU-SvetlanaNeural:Второе." + "en-US-AvaNeural:Third one is English." + "ru-RU-SvetlanaNeural:Хвост"
	if strings.ReplaceAll(got, " ", "") != strings.ReplaceAll(want, " ", "") {
		t.Errorf("audio order/voices:\n got  %q\n want %q", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 4 {
		t.Errorf("synthesized %d sentences (%v), want 4; the full-text event must be ignored when chunks arrived", len(order), order)
	}
}

func TestSynthesizeStreamingFullTextOnly(t *testing.T) {
	// Start + full text + stop without chunks still produces audio.
	e := startEnv(t, true, &fakeTTS{fn: speak})
	c := e.dial(t)
	c.send(wyoming.TypeSynthStart, wyoming.SynthesizeStart{})
	c.send(wyoming.TypeSynthesize, wyoming.Synthesize{Text: "Hello there."})
	c.send(wyoming.TypeSynthStop, nil)
	_, pcm, _ := collectAudio(t, c, wyoming.TypeSynthStopped)
	if !strings.HasPrefix(string(pcm), "Hello there.") {
		t.Errorf("pcm %q", pcm)
	}
}

func TestSynthesizeStreamingError(t *testing.T) {
	e := startEnv(t, true, &fakeTTS{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		if strings.Contains(text, "bad") {
			return errors.New("edge refused")
		}
		return speak(ctx, text, voice, emit)
	}})
	c := e.dial(t)
	c.send(wyoming.TypeSynthStart, wyoming.SynthesizeStart{})
	c.send(wyoming.TypeSynthChunk, wyoming.SynthesizeChunk{Text: "All good. This is bad. Never spoken."})
	c.send(wyoming.TypeSynthStop, nil)
	events, _, _ := collectAudio(t, c, wyoming.TypeSynthStopped)
	if events[len(events)-1] != wyoming.TypeError {
		t.Fatalf("events %v, want a final error", events)
	}
	for _, ev := range events {
		if ev == wyoming.TypeSynthStopped {
			t.Error("synthesize-stopped must not follow an error")
		}
	}
}

func TestStreamAbortOnDisconnect(t *testing.T) {
	cancelled := make(chan struct{})
	e := startEnv(t, true, &fakeTTS{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		<-ctx.Done()
		close(cancelled)
		return ctx.Err()
	}})
	c := e.dial(t)
	c.send(wyoming.TypeSynthStart, wyoming.SynthesizeStart{})
	c.send(wyoming.TypeSynthChunk, wyoming.SynthesizeChunk{Text: "Never finishes. "})
	time.Sleep(100 * time.Millisecond)
	c.conn.Close()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("stream synthesis not cancelled after client disconnect")
	}
	deadline := time.Now().Add(2 * time.Second)
	for e.srv.ActiveConns() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("connection not cleaned up")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHealthz(t *testing.T) {
	e := startEnv(t, true, &fakeTTS{fn: speak})
	e.st.err = errors.New("boom")
	c := e.dial(t)
	c.send(wyoming.TypeAudioStart, wyoming.AudioFormat{Rate: 16000, Width: 2, Channels: 1})
	c.sendPCM([]byte{1, 2})
	c.send(wyoming.TypeAudioStop, nil)
	c.recv()
	c.send(wyoming.TypeSynthesize, wyoming.Synthesize{Text: "ok"})
	collectAudio(t, c, wyoming.TypeAudioStop)

	srv := httptest.NewServer(e.h.healthHandler(time.Now(), e.srv.ActiveConns))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var h struct {
		Status string `json:"status"`
		STT    struct {
			Requests  int `json:"requests"`
			Errors    int `json:"errors"`
			LastError struct {
				Message string `json:"message"`
			} `json:"last_error"`
		} `json:"stt"`
		TTS struct {
			Requests int `json:"requests"`
			Errors   int `json:"errors"`
		} `json:"tts"`
	}
	if err := json.Unmarshal(body, &h); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if resp.StatusCode != 200 || h.Status != "degraded" || h.STT.Errors != 1 || h.STT.LastError.Message != "boom" || h.TTS.Requests != 1 || h.TTS.Errors != 0 {
		t.Errorf("status %d body %s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "api") && strings.Contains(string(body), "key=") {
		t.Error("health output must never contain secrets")
	}
}

func TestLoadConfig(t *testing.T) {
	env := map[string]string{
		"GROQ_API_KEY": " k ", "TTS_VOICE_RU": "ru-RU-DmitryNeural", "TTS_STREAMING": "0",
		"STT_TIMEOUT": "7", "STT_PROMPT": "Ava", "TTS_RATE": "+10%",
	}
	cfg, err := LoadConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GroqAPIKey != "k" || cfg.VoiceRU != "ru-RU-DmitryNeural" || cfg.VoiceEN != tts.DefaultVoiceEN || cfg.TTSStreaming ||
		cfg.STTTimeout != 7*time.Second || cfg.Listen != ":10300" || cfg.HealthListen != ":10301" || cfg.Rate != "+10%" || cfg.STTModel != stt.DefaultModel {
		t.Errorf("config %+v", cfg)
	}
	if len(cfg.FallbackRU) == 0 || cfg.FallbackRU[0] != "en-US-AvaMultilingualNeural" || cfg.Hedge != time.Second {
		t.Errorf("fallback defaults: ru=%v hedge=%v", cfg.FallbackRU, cfg.Hedge)
	}
	env2 := map[string]string{"TTS_FALLBACK_RU": "ru-RU-DmitryNeural, en-US-EmmaMultilingualNeural", "TTS_FALLBACK_EN": "none", "TTS_HEDGE": "0"}
	cfg, err = LoadConfig(func(k string) string { return env2[k] })
	if err != nil || len(cfg.FallbackRU) != 2 || cfg.FallbackRU[1] != "en-US-EmmaMultilingualNeural" || cfg.FallbackEN != nil || cfg.Hedge != 0 {
		t.Errorf("fallback override: %+v err=%v", cfg, err)
	}
	for _, bad := range []map[string]string{
		{"TTS_FALLBACK_RU": "kristin"}, {"TTS_HEDGE": "soon"},
		{"TTS_VOICE_EN": "nonsense"}, {"TTS_RATE": "fast"}, {"STT_TIMEOUT": "-1"}, {"TTS_STREAMING": "maybe"},
		{"TTS_OUTPUT_FORMAT": "raw-24khz-16bit-mono-pcm"}, {"LOG_LEVEL": "loud"},
	} {
		if _, err := LoadConfig(func(k string) string { return bad[k] }); err == nil {
			t.Errorf("config %v should be rejected", bad)
		}
	}
}
