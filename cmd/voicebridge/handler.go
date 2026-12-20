package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/stt"
	"github.com/sidun-av/xiaomi-sound/internal/tts"
	"github.com/sidun-av/xiaomi-sound/internal/wyoming"
)

// Transcriber is the speech-to-text backend (Groq in production).
type Transcriber interface {
	Configured() bool
	Warm(ctx context.Context)
	Transcribe(ctx context.Context, pcm []byte, a stt.Audio) (stt.Result, error)
}

// Synthesizer is the text-to-speech backend (Edge in production).
type Synthesizer interface {
	Format() (tts.Format, error)
	// Synthesize speaks text with the first working voice of voices and returns
	// the voice that actually spoke.
	Synthesize(ctx context.Context, text string, voices []string, emit func(pcm []byte) error) (string, error)
}

// Handler implements the Wyoming ASR + TTS services over the two backends.
type Handler struct {
	cfg     Config
	log     *slog.Logger
	stt     Transcriber
	tts     Synthesizer
	voices  tts.Voices
	info    wyoming.Event
	version string

	sttStats opStats
	ttsStats opStats
}

// NewHandler wires the backends into a Wyoming handler.
func NewHandler(cfg Config, log *slog.Logger, st Transcriber, sy Synthesizer, version string) (*Handler, error) {
	info, err := wyoming.NewEvent(wyoming.TypeInfo, buildInfo(cfg, version))
	if err != nil {
		return nil, err
	}
	voices := tts.NewVoices(cfg.VoiceRU, cfg.VoiceEN)
	voices.FallbackRU, voices.FallbackEN = cfg.FallbackRU, cfg.FallbackEN
	return &Handler{cfg: cfg, log: log, stt: st, tts: sy, version: version, info: info, voices: voices}, nil
}

// session is the per-connection state.
type session struct {
	h   *Handler
	c   *wyoming.Conn
	log *slog.Logger

	// ASR
	lang    string // language requested by HA (informational; Whisper auto-detects)
	inAudio bool
	audio   wyoming.AudioFormat
	pcm     []byte
	tooLong bool
	t0      time.Time // audio-start, for logging

	// TTS streaming
	stream *ttsStream
}

// Serve implements wyoming.Handler.
func (h *Handler) Serve(c *wyoming.Conn) {
	s := &session{h: h, c: c, log: h.log.With("remote", c.Remote)}
	s.log.Debug("connection opened")
	defer func() {
		if s.stream != nil {
			s.stream.abort()
		}
		s.log.Debug("connection closed", "read_err", c.ReadErr())
	}()
	for ev := range c.Events() {
		s.handle(ev)
	}
}

func (s *session) handle(ev wyoming.Event) {
	switch ev.Type {
	case wyoming.TypeDescribe:
		_ = s.c.Write(s.h.info)
	case wyoming.TypePing:
		var p wyoming.Ping
		_ = ev.Decode(&p)
		_ = s.c.Send(wyoming.TypePong, p)
	case wyoming.TypeSelectProgram:
		// One ASR and one TTS program: the default selection is the only one.
	case wyoming.TypeTranscribe:
		var t wyoming.Transcribe
		_ = ev.Decode(&t)
		s.lang = t.Language
	case wyoming.TypeAudioStart:
		s.audioStart(ev)
	case wyoming.TypeAudioChunk:
		s.audioChunk(ev)
	case wyoming.TypeAudioStop:
		s.audioStop()
	case wyoming.TypeSynthesize:
		s.synthesize(ev)
	case wyoming.TypeSynthStart:
		s.synthStart(ev)
	case wyoming.TypeSynthChunk:
		s.synthChunk(ev)
	case wyoming.TypeSynthStop:
		s.synthStop()
	default:
		s.log.Debug("ignoring event", "type", ev.Type)
	}
}

func (s *session) sendError(text, code string) {
	if err := s.c.Send(wyoming.TypeError, wyoming.Error{Text: text, Code: code}); err != nil {
		s.log.Debug("could not send error event", "err", err)
	}
}

// --- ASR --------------------------------------------------------------------

func (s *session) audioStart(ev wyoming.Event) {
	var a wyoming.AudioStart
	if err := ev.Decode(&a); err != nil || a.AudioFormat.Validate() != nil {
		s.sendError("invalid audio-start", "bad-request")
		return
	}
	s.inAudio, s.audio, s.pcm, s.tooLong, s.t0 = true, a.AudioFormat, s.pcm[:0], false, time.Now()
	if s.h.stt.Configured() {
		// Open the TLS connection to Groq while the user is still speaking.
		go s.h.stt.Warm(s.c.Context())
	}
}

func (s *session) audioChunk(ev wyoming.Event) {
	if !s.inAudio {
		// Tolerate peers that skip audio-start: take the format from the chunk.
		var a wyoming.AudioChunk
		if err := ev.Decode(&a); err != nil || a.AudioFormat.Validate() != nil {
			return
		}
		s.inAudio, s.audio, s.pcm, s.tooLong, s.t0 = true, a.AudioFormat, s.pcm[:0], false, time.Now()
	}
	if s.tooLong {
		return
	}
	limit := int(s.h.cfg.STTMaxAudio.Seconds()) * s.audio.Rate * s.audio.Width * s.audio.Channels
	if len(s.pcm)+len(ev.Payload) > limit {
		s.tooLong = true
		s.pcm = nil
		return
	}
	s.pcm = append(s.pcm, ev.Payload...)
}

func (s *session) audioStop() {
	if !s.inAudio {
		return
	}
	pcm, a, tooLong := s.pcm, s.audio, s.tooLong
	s.inAudio, s.pcm = false, nil
	spoken := s.lang
	s.lang = ""

	if tooLong {
		s.h.sttStats.record(0, 0, errors.New("audio too long"))
		s.sendError("audio longer than "+s.h.cfg.STTMaxAudio.String(), "audio-too-long")
		return
	}
	dur := time.Duration(float64(len(pcm)) / float64(a.Rate*a.Width*a.Channels) * float64(time.Second))
	start := time.Now()
	res, err := s.h.stt.Transcribe(s.c.Context(), pcm, stt.Audio{Rate: a.Rate, Width: a.Width, Channels: a.Channels})
	took := time.Since(start)
	if s.c.Context().Err() != nil {
		s.log.Info("stt abandoned: client disconnected", "audio_s", dur.Seconds())
		return
	}
	s.h.sttStats.record(took, took, err)
	if err != nil {
		s.log.Error("stt failed", "err", err, "audio_s", dur.Seconds(), "latency_ms", took.Milliseconds())
		s.sendError("speech recognition failed: "+err.Error(), "stt-failed")
		return
	}
	attrs := []any{"audio_s", round2(dur.Seconds()), "latency_ms", took.Milliseconds(), "lang", res.Language, "requested_lang", spoken, "chars", len([]rune(res.Text))}
	if s.h.cfg.LogText {
		attrs = append(attrs, "text", res.Text)
	}
	s.log.Info("stt ok", attrs...)
	if err := s.c.Send(wyoming.TypeTranscript, wyoming.Transcript{Text: res.Text, Language: res.Language}); err != nil {
		s.log.Debug("could not send transcript", "err", err)
	}
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }

// --- TTS --------------------------------------------------------------------

func voiceFields(v *wyoming.SynthesizeVoice) (name, lang string) {
	if v == nil {
		return "", ""
	}
	return v.Name, v.Language
}

// audioStartEvent / audioChunkEvent pre-encode the data blocks for one format.
type pcmWriter struct {
	c       *wyoming.Conn
	format  tts.Format
	fmtData json.RawMessage
	started bool
	first   time.Time
	bytes   int
}

func newPCMWriter(c *wyoming.Conn, f tts.Format) *pcmWriter {
	data, _ := json.Marshal(wyoming.AudioFormat{Rate: f.Rate, Width: f.Width, Channels: f.Channels})
	return &pcmWriter{c: c, format: f, fmtData: data}
}

func (w *pcmWriter) start() error {
	if w.started {
		return nil
	}
	w.started = true
	return w.c.Write(wyoming.Event{Type: wyoming.TypeAudioStart, Data: w.fmtData})
}

// chunk sends PCM as one audio-chunk (the write copies the bytes).
func (w *pcmWriter) chunk(pcm []byte) error {
	if err := w.start(); err != nil {
		return err
	}
	if w.first.IsZero() {
		w.first = time.Now()
	}
	w.bytes += len(pcm)
	return w.c.Write(wyoming.Event{Type: wyoming.TypeAudioChunk, Data: w.fmtData, Payload: pcm})
}

func (w *pcmWriter) stop() error {
	if err := w.start(); err != nil {
		return err
	}
	return w.c.Write(wyoming.Event{Type: wyoming.TypeAudioStop})
}

// synthesize handles a plain `synthesize` request: one text in, one audio
// stream out. If a streaming session is open (HA also sends the complete text
// as `synthesize` inside synthesize-start..stop) the chunks already carry the
// text, so it is ignored unless no chunk arrived.
func (s *session) synthesize(ev wyoming.Event) {
	var req wyoming.Synthesize
	if err := ev.Decode(&req); err != nil {
		s.sendError("invalid synthesize event", "bad-request")
		return
	}
	if s.stream != nil {
		s.stream.fullText(req.Text)
		return
	}
	name, lang := voiceFields(req.Voice)
	s.synthesizeOnce(req.Text, name, lang)
}

func (s *session) synthesizeOnce(text, voiceName, lang string) {
	format, err := s.h.tts.Format()
	if err != nil {
		s.sendError(err.Error(), "tts-failed")
		return
	}
	voices := s.h.voices.Candidates(voiceName, lang, text)
	w := newPCMWriter(s.c, format)
	start := time.Now()
	voice, err := s.h.tts.Synthesize(s.c.Context(), text, voices, w.chunk)
	if err == nil {
		err = w.stop()
	}
	total := time.Since(start)
	if s.c.Context().Err() != nil {
		s.log.Info("tts abandoned: client disconnected")
		return
	}
	var first time.Duration
	if !w.first.IsZero() {
		first = w.first.Sub(start)
	}
	s.h.ttsStats.record(first, total, err)
	attrs := []any{"voice", voice, "chars", len([]rune(text)), "first_audio_ms", first.Milliseconds(), "total_ms", total.Milliseconds(), "audio_s", audioSeconds(w.bytes, format)}
	if s.h.cfg.LogText {
		attrs = append(attrs, "text", text)
	}
	if err != nil {
		s.log.Error("tts failed", append(attrs, "err", err)...)
		s.sendError("speech synthesis failed: "+err.Error(), "tts-failed")
		return
	}
	s.log.Info("tts ok", attrs...)
}

func audioSeconds(n int, f tts.Format) float64 {
	return round2(float64(n) / float64(f.Rate*f.FrameSize()))
}

// --- streaming TTS ----------------------------------------------------------

func (s *session) synthStart(ev wyoming.Event) {
	if s.stream != nil {
		s.stream.abort()
	}
	var req wyoming.SynthesizeStart
	_ = ev.Decode(&req)
	format, err := s.h.tts.Format()
	if err != nil {
		s.sendError(err.Error(), "tts-failed")
		return
	}
	name, lang := voiceFields(req.Voice)
	s.stream = newTTSStream(s, format, name, lang)
}

func (s *session) synthChunk(ev wyoming.Event) {
	if s.stream == nil {
		return
	}
	var ch wyoming.SynthesizeChunk
	if err := ev.Decode(&ch); err != nil {
		return
	}
	s.stream.push(ch.Text)
}

func (s *session) synthStop() {
	st := s.stream
	if st == nil {
		return
	}
	s.stream = nil
	st.finish()
}

// ttsJob is one sentence being synthesized; its PCM is consumed in order.
type ttsJob struct {
	text   string
	voices []string
	pcm    chan []byte
	err    error // valid once pcm is closed
}

// ttsStream turns streamed text into one continuous audio stream. Sentences
// are synthesized concurrently (up to maxParallel) but their audio is written
// strictly in order, so the next sentence is usually ready when the previous
// one ends and there is no audible gap.
type ttsStream struct {
	s      *session
	format tts.Format
	voice  string
	lang   string

	ctx    context.Context
	cancel context.CancelFunc

	split     tts.Splitter
	gotText   bool
	closeOnce sync.Once
	aborted   atomic.Bool
	jobs      chan *ttsJob
	sem       chan struct{}
	done      chan struct{}

	start time.Time
	text  int // runes received, for logging
}

const maxParallel = 2

func newTTSStream(s *session, f tts.Format, voice, lang string) *ttsStream {
	ctx, cancel := context.WithCancel(s.c.Context())
	st := &ttsStream{
		s: s, format: f, voice: voice, lang: lang,
		ctx: ctx, cancel: cancel,
		jobs: make(chan *ttsJob, 64),
		sem:  make(chan struct{}, maxParallel),
		done: make(chan struct{}),
	}
	st.start = time.Now()
	go st.run()
	return st
}

// push adds streamed text and starts synthesis of every completed sentence.
func (st *ttsStream) push(text string) {
	if text == "" {
		return
	}
	st.gotText = true
	st.text += len([]rune(text))
	for _, sent := range st.split.Push(text) {
		st.submit(sent)
	}
}

// fullText handles the `synthesize` event HA sends inside a stream: only used
// when no synthesize-chunk carried any text.
func (st *ttsStream) fullText(text string) {
	if !st.gotText {
		st.push(text)
	}
}

func (st *ttsStream) submit(sentence string) {
	job := &ttsJob{
		text:   sentence,
		voices: st.s.h.voices.Candidates(st.voice, st.lang, sentence),
		pcm:    make(chan []byte, 512),
	}
	// Slots are taken in submission order, so the oldest unfinished job always
	// owns one and can drain; this cannot deadlock.
	select {
	case st.sem <- struct{}{}:
	case <-st.ctx.Done():
		return
	}
	select {
	case st.jobs <- job:
	case <-st.ctx.Done():
		<-st.sem
		return
	}
	go func() {
		defer func() { <-st.sem }()
		_, job.err = st.s.h.tts.Synthesize(st.ctx, job.text, job.voices, func(p []byte) error {
			cp := append([]byte(nil), p...)
			select {
			case job.pcm <- cp:
				return nil
			case <-st.ctx.Done():
				return st.ctx.Err()
			}
		})
		close(job.pcm)
	}()
}

// finish flushes the last sentence and waits until all audio has been sent.
func (st *ttsStream) finish() {
	if rest := st.split.Flush(); rest != "" {
		st.submit(rest)
	}
	st.closeJobs()
	<-st.done
}

func (st *ttsStream) closeJobs() { st.closeOnce.Do(func() { close(st.jobs) }) }

// abort cancels everything (client went away or a new stream started).
func (st *ttsStream) abort() {
	st.aborted.Store(true)
	st.cancel()
	st.closeJobs()
	<-st.done
}

// run writes the audio of the jobs in order, then audio-stop + synthesize-stopped.
func (st *ttsStream) run() {
	defer close(st.done)
	defer st.cancel()
	s := st.s
	w := newPCMWriter(s.c, st.format)
	var firstErr error
	for job := range st.jobs {
		for p := range job.pcm {
			if firstErr != nil {
				continue // drain so the producer can finish
			}
			if err := w.chunk(p); err != nil {
				firstErr = err
				st.cancel()
			}
		}
		if job.err != nil && firstErr == nil && st.ctx.Err() == nil {
			firstErr = job.err
			st.cancel()
		}
	}
	total := time.Since(st.start)
	if st.aborted.Load() || s.c.Context().Err() != nil {
		s.log.Info("tts stream abandoned", "client_gone", s.c.Context().Err() != nil)
		return
	}
	var first time.Duration
	if !w.first.IsZero() {
		first = w.first.Sub(st.start)
	}
	s.h.ttsStats.record(first, total, firstErr)
	attrs := []any{"mode", "stream", "chars", st.text, "first_audio_ms", first.Milliseconds(), "total_ms", total.Milliseconds(), "audio_s", audioSeconds(w.bytes, st.format)}
	if firstErr != nil {
		s.log.Error("tts failed", append(attrs, "err", firstErr)...)
		s.sendError("speech synthesis failed: "+firstErr.Error(), "tts-failed")
		return
	}
	s.log.Info("tts ok", attrs...)
	if err := w.stop(); err != nil {
		return
	}
	_ = s.c.Write(wyoming.Event{Type: wyoming.TypeSynthStopped})
}
