package hub

import (
	"context"
	"encoding/binary"
	"sort"
	"sync/atomic"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/esphome"
	"github.com/sidun-av/xiaomi-sound/internal/esphome/pb"
	"github.com/sidun-av/xiaomi-sound/internal/hub/aec"
	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Voice is the Assist satellite, modelled on ESPHome's voice_assistant component in
// continuous "wake word on Home Assistant" mode (esphome/components/voice_assistant/
// voice_assistant.cpp, 2026.12.1) as driven by homeassistant/components/esphome/
// assist_satellite.py (2026.12.2):
//
//	HA subscribes (SubscribeVoiceAssistantRequest, flags API_AUDIO) → mic.start →
//	VoiceAssistantRequest{start, flags USE_WAKE_WORD|USE_VAD} → HA answers
//	VoiceAssistantResponse{port 0} → mic audio as VoiceAssistantAudio →
//	events RUN_START, WAKE_WORD_START, WAKE_WORD_END, STT_START, STT_VAD_START/END,
//	STT_END{text}, INTENT_START, INTENT_END{conversation_id, continue_conversation},
//	TTS_START{text}, TTS_END{url}, TTS_STREAM_START, VoiceAssistantAudio (16 kHz mono),
//	TTS_STREAM_END, RUN_END → start the next wake-word run (or a follow-up run
//	without wake word when continue_conversation=1).
type Voice struct {
	h    *Hub
	acts chan func()

	// owned by the run goroutine
	conn       *esphome.Conn
	apiAudio   bool
	state      vaState
	continuous bool
	runStarted bool
	convID     string
	convAt     time.Time
	contConv   bool
	tts        *streamSource
	ttsURL     string
	ttsTimer   *time.Timer
	timers     map[string]*TimerInfo
	micOn      bool
	pausedTill time.Time // wake word engine missing in HA: retry later
	failures   int
	nextStart  time.Time
	stateAt    time.Time
	errorTill  time.Time
	phase      string
	activeWW   []string

	streamTo atomic.Pointer[esphome.Conn]
	aec      *aec.Canceller
	aecOn    atomic.Bool
	sentFr   atomic.Int64
	runs     atomic.Int64
	erle     atomic.Value // float64
}

type vaState int

const (
	vaIdle       vaState = iota
	vaStarting           // request sent, waiting for VoiceAssistantResponse
	vaStreaming          // mic audio goes to HA
	vaAwaiting           // speech ended, waiting for the answer
	vaResponding         // playing the TTS answer
	vaAnnouncing         // playing an HA announcement
)

var vaNames = map[vaState]string{vaIdle: "idle", vaStarting: "starting", vaStreaming: "streaming",
	vaAwaiting: "awaiting", vaResponding: "responding", vaAnnouncing: "announcing"}

const conversationTimeout = 5 * time.Minute

func newVoice(h *Hub) *Voice {
	v := &Voice{h: h, acts: make(chan func(), 256), timers: map[string]*TimerInfo{}, phase: link.PhaseIdle,
		aec: aec.New(128, 16)}
	v.aecOn.Store(h.cfg.AEC)
	v.erle.Store(0.0)
	return v
}

// do runs fn on the voice goroutine.
func (v *Voice) do(fn func()) {
	select {
	case v.acts <- fn:
	default:
		v.h.log.Warn("voice action queue full")
	}
}

// doWait runs fn on the voice goroutine and waits for it.
func (v *Voice) doWait(fn func()) {
	done := make(chan struct{})
	v.do(func() { fn(); close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

func (v *Voice) run(ctx context.Context) {
	go v.micLoop(ctx)
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case fn := <-v.acts:
			fn()
		case <-t.C:
			v.tick()
		}
	}
}

func (v *Voice) setState(s vaState) {
	if v.state != s {
		v.h.log.Debug("voice state", "from", vaNames[v.state], "to", vaNames[s])
	}
	v.state = s
	v.stateAt = time.Now()
	if s == vaStreaming {
		v.streamTo.Store(v.conn)
	} else {
		v.streamTo.Store(nil)
	}
}

func (v *Voice) setPhase(p string) {
	if p == v.phase {
		return
	}
	v.phase = p
	go func() {
		if err := v.h.call(link.CmdLedVoice, link.VoicePhaseArgs{Phase: p}); err != nil {
			v.h.log.Debug("led.voice", "err", err)
		}
	}()
	v.h.mu.Lock()
	v.h.dev.VoicePhase = p
	v.h.mu.Unlock()
	v.h.setVoice(func(s *VoiceStatus) { s.Phase = p })
}

func (v *Voice) publishActive() {
	active := v.conn != nil && v.continuous && v.micOn
	v.h.setVoice(func(s *VoiceStatus) { s.Active = active })
}

// tick reconciles the mic and the wake-word loop with the desired state.
func (v *Voice) tick() {
	st, _ := v.h.devState()
	enabled := v.h.store.Get().Voice
	want := v.conn != nil && v.apiAudio && enabled && !st.MicMuted && v.h.spk.Connected()
	now := time.Now()

	if !want && (v.state == vaStarting || v.state == vaStreaming) {
		v.signalStop()
		v.setState(vaIdle)
		v.setPhase(link.PhaseIdle)
	}
	if want != v.micOn {
		cmd := link.CmdMicStop
		if want {
			cmd = link.CmdMicStart
		}
		if err := v.h.call(cmd, nil); err == nil || !want {
			v.micOn = want
			v.publishActive()
		} else {
			v.h.log.Warn("mic", "cmd", cmd, "err", err)
		}
	}
	if !v.errorTill.IsZero() && now.After(v.errorTill) {
		v.errorTill = time.Time{}
		// the next wake-word run may already be listening: the error is over either way
		if v.phase == link.PhaseError && (v.state == vaIdle || v.state == vaStarting || v.state == vaStreaming) {
			v.setPhase(link.PhaseIdle)
		}
	}
	switch v.state {
	case vaIdle:
		if want && v.micOn && v.continuous && now.After(v.nextStart) && now.After(v.pausedTill) {
			v.start(true)
		}
	case vaStarting:
		if now.Sub(v.stateAt) > 10*time.Second {
			v.h.log.Warn("voice: no VoiceAssistantResponse, retrying")
			v.fail()
		}
	case vaAwaiting:
		if now.Sub(v.stateAt) > 90*time.Second {
			v.h.log.Warn("voice: no answer from the pipeline")
			v.fail()
		}
	}
}

// fail goes idle with exponential backoff before the next run.
func (v *Voice) fail() {
	v.signalStop()
	v.setState(vaIdle)
	v.failures++
	d := time.Duration(1<<min(v.failures, 6)) * 500 * time.Millisecond
	v.nextStart = time.Now().Add(d)
}

func (v *Voice) start(wakeWord bool) {
	if v.conn == nil {
		return
	}
	flags := uint32(pb.VoiceAssistantRequestFlag_VOICE_ASSISTANT_REQUEST_USE_VAD)
	if wakeWord {
		flags |= uint32(pb.VoiceAssistantRequestFlag_VOICE_ASSISTANT_REQUEST_USE_WAKE_WORD)
	}
	if time.Since(v.convAt) > conversationTimeout {
		v.convID = ""
	}
	req := &pb.VoiceAssistantRequest{Start: true, ConversationId: v.convID, Flags: flags,
		AudioSettings: &pb.VoiceAssistantAudioSettings{VolumeMultiplier: 1}}
	if err := v.conn.Send(req); err != nil {
		v.h.log.Warn("voice start", "err", err)
		v.fail()
		return
	}
	v.runs.Add(1)
	v.runStarted = false
	v.contConv = false
	v.setState(vaStarting)
	v.nextStart = time.Now().Add(300 * time.Millisecond)
	if !wakeWord {
		v.setPhase(link.PhaseListening)
	}
}

func (v *Voice) signalStop() {
	if v.conn != nil && (v.state == vaStarting || v.state == vaStreaming || v.state == vaAwaiting) {
		v.conn.Send(&pb.VoiceAssistantRequest{Start: false})
	}
}

// ---- called from other goroutines ----

func (v *Voice) speakerUp() { v.do(func() { v.micOn = false }) } // spkd restarted: re-send mic.start

func (v *Voice) micMuteChanged(bool) { v.do(v.tick) }

// pushToTalk starts a run at speech-to-text (button).
func (v *Voice) pushToTalk() {
	v.do(func() {
		if v.conn == nil || !v.micOn {
			return
		}
		if v.state == vaResponding || v.state == vaAnnouncing {
			v.h.out.stopAnnouncements()
		}
		v.start(false)
	})
}

// stopResponse stops a TTS answer being played; true if one was.
func (v *Voice) stopResponse() bool {
	var hit bool
	v.doWait(func() {
		if v.state == vaResponding || v.state == vaAnnouncing {
			hit = true
			v.contConv = false
			if v.tts != nil {
				v.tts.stop()
			}
			v.h.out.stopAnnouncements()
		}
	})
	return hit
}

func (v *Voice) diag() map[string]any {
	ch := make(chan map[string]any, 1)
	v.do(func() {
		ch <- map[string]any{"state": vaNames[v.state], "phase": v.phase, "subscribed": v.conn != nil,
			"continuous": v.continuous, "mic_on": v.micOn, "failures": v.failures, "active_wake_words": v.activeWW}
	})
	var d map[string]any
	select {
	case d = <-ch:
	case <-time.After(time.Second):
		d = map[string]any{"state": "busy"}
	}
	d["runs"] = v.runs.Load()
	d["frames_sent"] = v.sentFr.Load()
	d["aec"] = v.aecOn.Load()
	d["aec_erle_db"] = v.erle.Load()
	return d
}

// ---- ESPHome messages (from the connection goroutine) ----

func (v *Voice) onMessage(c *esphome.Conn, m any) {
	switch msg := m.(type) {
	case *pb.SubscribeVoiceAssistantRequest:
		v.do(func() { v.onSubscribe(c, msg) })
	case *pb.VoiceAssistantResponse:
		v.do(func() { v.onResponse(c, msg) })
	case *pb.VoiceAssistantEventResponse:
		v.do(func() { v.onEvent(c, msg) })
	case *pb.VoiceAssistantAudio:
		v.do(func() {
			if c == v.conn && v.tts != nil {
				v.tts.Write(msg.GetData())
			}
		})
	case *pb.VoiceAssistantAnnounceRequest:
		v.do(func() { v.onAnnounce(c, msg) })
	case *pb.VoiceAssistantTimerEventResponse:
		v.do(func() { v.onTimer(msg) })
	case *pb.VoiceAssistantConfigurationRequest:
		// Wake word runs in Home Assistant: no on-device wake word models.
		c.Send(&pb.VoiceAssistantConfigurationResponse{AvailableWakeWords: nil, ActiveWakeWords: v.activeWWCopy(), MaxActiveWakeWords: 0})
	case *pb.VoiceAssistantSetConfiguration:
		ww := append([]string(nil), msg.GetActiveWakeWords()...)
		v.do(func() { v.activeWW = ww })
	}
}

func (v *Voice) activeWWCopy() []string {
	var out []string
	v.doWait(func() { out = append([]string(nil), v.activeWW...) })
	return out
}

func (v *Voice) onClosed(c *esphome.Conn) {
	v.do(func() {
		if c != v.conn {
			return
		}
		v.h.log.Info("voice: HA unsubscribed (connection closed)")
		v.reset()
	})
}

func (v *Voice) reset() {
	v.conn = nil
	v.continuous = false
	v.apiAudio = false
	if v.tts != nil {
		v.tts.Close()
		v.tts = nil
	}
	v.setState(vaIdle)
	v.setPhase(link.PhaseIdle)
	v.publishActive()
}

func (v *Voice) onSubscribe(c *esphome.Conn, m *pb.SubscribeVoiceAssistantRequest) {
	if !m.GetSubscribe() {
		if c == v.conn {
			v.h.log.Info("voice: HA unsubscribed")
			v.reset()
		}
		return
	}
	if v.conn != nil && v.conn != c {
		v.h.log.Warn("voice: another client subscribes; taking it over", "client", c.ClientInfo)
	}
	v.conn = c
	// Like ESPHome (api_connection.cpp), audio always goes over the API: we advertise the
	// API_AUDIO feature, so HA reads VoiceAssistantAudio whatever the subscribe flags say
	// (aioesphomeapi sends 1<<2 for "API audio", the proto enum says 1).
	v.apiAudio = true
	v.continuous = true
	v.failures = 0
	v.nextStart = time.Now().Add(500 * time.Millisecond)
	v.setState(vaIdle)
	v.h.log.Info("voice: HA subscribed", "flags", m.GetFlags())
}

func (v *Voice) onResponse(c *esphome.Conn, m *pb.VoiceAssistantResponse) {
	if c != v.conn {
		return
	}
	if v.state != vaStarting {
		v.signalStop()
		return
	}
	if m.GetError() {
		v.h.log.Warn("voice: HA could not start the pipeline")
		v.fail()
		return
	}
	v.setState(vaStreaming)
}

func eventData(m *pb.VoiceAssistantEventResponse) map[string]string {
	d := map[string]string{}
	for _, kv := range m.GetData() {
		d[kv.GetName()] = kv.GetValue()
	}
	return d
}

func (v *Voice) onEvent(c *esphome.Conn, m *pb.VoiceAssistantEventResponse) {
	if c != v.conn {
		return
	}
	d := eventData(m)
	t := m.GetEventType()
	v.h.log.Debug("voice event", "type", t.String(), "data", d)
	switch t {
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_RUN_START:
		v.runStarted = true
		v.ttsURL = ""
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_WAKE_WORD_START:
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_WAKE_WORD_END:
		v.setPhase(link.PhaseWake)
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_STT_START, pb.VoiceAssistantEvent_VOICE_ASSISTANT_STT_VAD_START:
		v.setPhase(link.PhaseListening)
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_STT_VAD_END:
		if v.state == vaStreaming {
			v.setState(vaAwaiting)
		}
		v.setPhase(link.PhaseThinking)
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_STT_END:
		if v.state == vaStreaming {
			v.setState(vaAwaiting)
		}
		text := d["text"]
		v.h.setVoice(func(s *VoiceStatus) { s.LastText = text; s.LastReply = "" })
		v.setPhase(link.PhaseThinking)
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_INTENT_START, pb.VoiceAssistantEvent_VOICE_ASSISTANT_INTENT_PROGRESS:
		v.setPhase(link.PhaseThinking)
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_INTENT_END:
		if id := d["conversation_id"]; id != "" {
			v.convID = id
			v.convAt = time.Now()
		}
		v.contConv = d["continue_conversation"] == "1"
		if sp := d["speech"]; sp != "" {
			v.h.setVoice(func(s *VoiceStatus) { s.LastReply = sp })
		}
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_TTS_START:
		if text := d["text"]; text != "" {
			v.h.setVoice(func(s *VoiceStatus) { s.LastReply = text })
		}
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_TTS_END:
		if v.state == vaStreaming || v.state == vaAwaiting || v.state == vaStarting {
			v.setState(vaResponding)
		}
		v.ttsURL = d["url"]
		if v.ttsURL != "" && v.tts == nil {
			// HA streams the answer over the API right after TTS_END (SPEAKER feature);
			// if no stream starts, play the URL instead.
			u := v.ttsURL
			if v.ttsTimer != nil {
				v.ttsTimer.Stop()
			}
			v.ttsTimer = time.AfterFunc(1500*time.Millisecond, func() {
				v.do(func() {
					if v.tts == nil && v.state == vaResponding && v.ttsURL == u {
						v.h.log.Info("voice: no TTS stream, playing the URL")
						v.ttsURL = ""
						go v.playResponse(func(ctx context.Context) error {
							return v.h.out.announce(ctx, []string{u}, func() { v.do(func() { v.setPhase(link.PhaseSpeaking) }) })
						})
					}
				})
			})
		} else if v.ttsURL == "" && v.tts == nil {
			v.responseDone()
		}
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_TTS_STREAM_START:
		if v.ttsTimer != nil {
			v.ttsTimer.Stop()
		}
		v.ttsURL = ""
		v.setState(vaResponding)
		s := newStreamSource("tts")
		s.onOpen = func() { v.do(func() { v.setPhase(link.PhaseSpeaking) }) }
		v.tts = s
		go v.playResponse(func(ctx context.Context) error { return v.h.out.addAnnouncement(ctx, s.source) })
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_TTS_STREAM_END:
		if v.tts != nil {
			v.tts.Close()
		}
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_RUN_END:
		if !v.runStarted {
			return // RUN_END of a run we already replaced
		}
		v.runStarted = false
		switch v.state {
		case vaStarting, vaStreaming, vaAwaiting:
			v.setState(vaIdle)
			v.failures = 0
			if v.errorTill.IsZero() {
				v.setPhase(link.PhaseIdle)
			}
		}
	case pb.VoiceAssistantEvent_VOICE_ASSISTANT_ERROR:
		code, msg := d["code"], d["message"]
		switch code {
		case "wake-word-timeout", "wake_word_detection_aborted", "no_wake_word":
			return // RUN_END follows
		case "wake-provider-missing", "wake-engine-missing":
			v.h.log.Warn("voice: HA has no wake word engine; pausing the wake-word loop for 60 s", "code", code)
			v.signalStop()
			v.setState(vaIdle)
			v.pausedTill = time.Now().Add(60 * time.Second)
			return
		}
		v.h.log.Warn("voice: pipeline error", "code", code, "message", msg)
		v.setPhase(link.PhaseError)
		v.errorTill = time.Now().Add(2 * time.Second)
		if v.state != vaIdle && v.state != vaResponding && v.state != vaAnnouncing {
			v.signalStop()
			v.setState(vaIdle)
			// a broken pipeline fails every run: back off up to 32 s instead of retrying each second
			v.failures++
			v.nextStart = time.Now().Add(time.Duration(1<<min(v.failures, 6)) * 500 * time.Millisecond)
		}
	}
}

// playResponse plays the answer and then continues the conversation or goes back to waiting.
func (v *Voice) playResponse(play func(ctx context.Context) error) {
	if err := play(context.Background()); err != nil && err != context.Canceled {
		v.h.log.Warn("voice: response playback", "err", err)
	}
	v.do(v.responseDone)
}

func (v *Voice) responseDone() {
	v.tts = nil
	if v.state != vaResponding {
		return
	}
	v.setState(vaIdle)
	v.setPhase(link.PhaseIdle)
	if v.contConv && v.conn != nil && v.micOn {
		v.start(false)
	}
}

func (v *Voice) onAnnounce(c *esphome.Conn, m *pb.VoiceAssistantAnnounceRequest) {
	if v.state == vaStarting || v.state == vaStreaming {
		// like ESPHome: stop sending mic audio; the next start replaces HA's waiting run
		v.setState(vaAnnouncing)
	} else if v.state == vaIdle {
		v.setState(vaAnnouncing)
	}
	if t := m.GetText(); t != "" {
		v.h.setVoice(func(s *VoiceStatus) { s.LastReply = t })
	}
	urls := []string{}
	if p := m.GetPreannounceMediaId(); p != "" {
		urls = append(urls, p)
	}
	urls = append(urls, m.GetMediaId())
	startConv := m.GetStartConversation()
	go func() {
		err := v.h.out.announce(context.Background(), urls, func() { v.do(func() { v.setPhase(link.PhaseSpeaking) }) })
		if err != nil {
			v.h.log.Warn("announcement", "err", err)
		}
		c.Send(&pb.VoiceAssistantAnnounceFinished{Success: err == nil})
		v.do(func() {
			if v.state == vaAnnouncing {
				v.setState(vaIdle)
			}
			v.setPhase(link.PhaseIdle)
			if startConv && err == nil && v.conn != nil && v.micOn {
				v.start(false)
			}
		})
	}()
}

func (v *Voice) onTimer(m *pb.VoiceAssistantTimerEventResponse) {
	id := m.GetTimerId()
	ti := &TimerInfo{ID: id, Name: m.GetName(), Total: m.GetTotalSeconds(), Left: m.GetSecondsLeft(),
		Active: m.GetIsActive(), UpdatedUnix: time.Now().Unix()}
	switch m.GetEventType() {
	case pb.VoiceAssistantTimerEvent_VOICE_ASSISTANT_TIMER_STARTED, pb.VoiceAssistantTimerEvent_VOICE_ASSISTANT_TIMER_UPDATED:
		v.timers[id] = ti
	case pb.VoiceAssistantTimerEvent_VOICE_ASSISTANT_TIMER_CANCELLED:
		delete(v.timers, id)
	case pb.VoiceAssistantTimerEvent_VOICE_ASSISTANT_TIMER_FINISHED:
		delete(v.timers, id)
		v.h.log.Info("timer finished", "name", ti.Name)
		go v.h.out.addAnnouncement(context.Background(), alarmSource(30*time.Second))
	}
	list := make([]TimerInfo, 0, len(v.timers))
	for _, t := range v.timers {
		list = append(list, *t)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Left < list[j].Left })
	v.h.setVoice(func(s *VoiceStatus) { s.Timers = list })
}

// micLoop runs AEC on every mic frame and forwards the result to HA while streaming.
func (v *Voice) micLoop(ctx context.Context) {
	frames, cancel := v.h.spk.SubscribeMic(64)
	defer cancel()
	mic := make([]int16, 0, 320)
	ref := make([]int16, 0, 320)
	var out []int16
	n := 0
	for {
		var f []byte
		select {
		case <-ctx.Done():
			return
		case f = <-frames:
		}
		mic, ref = mic[:0], ref[:0]
		for i := 0; i+3 < len(f); i += 4 {
			mic = append(mic, int16(binary.LittleEndian.Uint16(f[i:])))
			ref = append(ref, int16(binary.LittleEndian.Uint16(f[i+2:])))
		}
		res := mic
		if v.aecOn.Load() {
			if cap(out) < len(mic) {
				out = make([]int16, len(mic))
			}
			out = out[:len(mic)]
			v.aec.Process(mic, ref, out)
			res = out
			if n++; n%50 == 0 {
				v.erle.Store(float64(int(v.aec.ERLE()*10)) / 10)
			}
		}
		c := v.streamTo.Load()
		if c == nil {
			continue
		}
		b := make([]byte, 2*len(res))
		for i, s := range res {
			binary.LittleEndian.PutUint16(b[2*i:], uint16(s))
		}
		if err := c.Send(&pb.VoiceAssistantAudio{Data: b}); err == nil {
			v.sentFr.Add(1)
		}
	}
}
