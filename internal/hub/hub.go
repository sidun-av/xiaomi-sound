// Package hub is the server side of xiaomi-sound: it keeps the spkd link, presents the
// speaker to Home Assistant as an ESPHome device, plays media/TTS, runs the voice
// satellite and serves the web panel API.
package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/esphome"
	"github.com/sidun-av/xiaomi-sound/internal/hub/ha"
	"github.com/sidun-av/xiaomi-sound/internal/hub/spk"
	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Version of the hub (shown in DeviceInfo and /api/diag).
var Version = "0.1.0"

// Config comes from the environment (see cmd/hub).
type Config struct {
	SpeakerAddr  string // host:port of spkd
	SpeakerToken string
	HTTPAddr     string // :8790
	ESPHomeAddr  string // :6053
	ProxySecret  string // X-Proxy-Secret set by the reverse proxy; empty only with DevNoAuth
	DevNoAuth    bool   // trust every request as admin (local development / -fake)
	AdminGroup   string // "authentik Admins"
	HAURL        string // http://homeassistant:8123 (TTS URLs, /api/say)
	HAToken      string
	HATTSEngine  string // e.g. tts.piper; /api/say uses tts_get_url + local playback
	HASatellite  string // assist_satellite.* entity; /api/say fallback via assist_satellite.announce
	HAAgent      string // conversation agent for typed questions (/api/ask), e.g. conversation.google_ai_conversation
	HADeviceID   string // HA device id of the speaker (ESPHome), so "here"/area context works for typed questions
	FFmpeg       string
	DataDir      string
	AEC          bool
	MAC          string // MAC reported to HA
	Web          fs.FS  // panel files (embedded web/ or a directory)
	// Players on the panel (PLAYERS env); nil = DefaultPlayersJSON. HA players need HAURL+HAToken.
	Players []PlayerConfig
}

// VoiceStatus is shown on the panel.
type VoiceStatus struct {
	Phase     string      `json:"phase"`
	LastText  string      `json:"last_text"`
	LastReply string      `json:"last_reply"`
	Active    bool        `json:"active"` // HA is subscribed and the mic streams to it
	Timers    []TimerInfo `json:"timers,omitempty"`
}

// TimerInfo mirrors VoiceAssistantTimerEventResponse.
type TimerInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Total       uint32 `json:"total_seconds"`
	Left        uint32 `json:"seconds_left"`
	Active      bool   `json:"active"`
	UpdatedUnix int64  `json:"updated"`
}

// Hub ties everything together.
type Hub struct {
	cfg   Config
	log   *slog.Logger
	spk   *spk.Client
	store *Store
	sse   *broker
	esp   *esphome.Server
	pl    playerHub
	out   *Output
	voice *Voice
	start time.Time

	mu        sync.Mutex
	dev       link.State
	haveDev   bool
	cover     []byte
	coverID   string
	voiceSt   VoiceStatus
	lastLed   time.Time
	listedAmp []string // amp preset names HA was given in ListEntities

	askMu   sync.Mutex // one typed question at a time; keeps the conversation between them
	askConv string
	askAt   time.Time
}

// New builds a hub; call Run to start it.
func New(cfg Config, log *slog.Logger) (*Hub, error) {
	if log == nil {
		log = slog.Default()
	}
	if cfg.AdminGroup == "" {
		cfg.AdminGroup = "authentik Admins"
	}
	if cfg.FFmpeg == "" {
		cfg.FFmpeg = "ffmpeg"
	}
	if cfg.MAC == "" {
		cfg.MAC = DefaultMAC
	}
	if cfg.ProxySecret == "" && !cfg.DevNoAuth {
		return nil, errors.New("PROXY_SECRET is required (or DEV_NO_AUTH=1 for local development)")
	}
	st, err := OpenStore(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	h := &Hub{cfg: cfg, log: log, store: st, sse: newBroker(), start: time.Now()}
	h.spk = spk.New(cfg.SpeakerAddr, cfg.SpeakerToken, log.With("c", "spk"))
	h.voiceSt.Phase = link.PhaseIdle
	h.out = newOutput(h)
	h.voice = newVoice(h)
	h.esp = esphome.NewServer(&espDevice{h: h}, log.With("c", "esphome"))
	if cfg.Players == nil {
		if cfg.Players, err = ParsePlayers(""); err != nil {
			return nil, err
		}
		h.cfg.Players = cfg.Players
	}
	h.pl.cfg = cfg.Players
	if ents := playerEntities(cfg.Players); len(ents) > 0 && cfg.HAURL != "" && cfg.HAToken != "" {
		c, err := ha.New(cfg.HAURL, cfg.HAToken, ents, log.With("c", "ha"))
		if err != nil {
			return nil, err
		}
		c.OnChange = h.publishPlayers
		h.pl.ha = c
	}
	return h, nil
}

// DefaultMAC is a locally-administered placeholder. Best practice: set DEVICE_MAC to the
// speaker's real MAC with the locally-administered bit (0x02) set in the first octet.
// Using the real MAC would let HA's DHCP discovery "move" the ESPHome entry to the speaker's IP.
const DefaultMAC = "02:00:00:58:53:01"

// Run starts every part and blocks until ctx ends.
func (h *Hub) Run(ctx context.Context) error {
	httpLn, err := net.Listen("tcp", h.cfg.HTTPAddr)
	if err != nil {
		return err
	}
	espLn, err := net.Listen("tcp", h.cfg.ESPHomeAddr)
	if err != nil {
		httpLn.Close()
		return err
	}
	return h.Serve(ctx, httpLn, espLn)
}

// Serve is Run with ready listeners (tests).
func (h *Hub) Serve(ctx context.Context, httpLn, espLn net.Listener) error {
	srv := &http.Server{Handler: h.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 2*time.Second)
		srv.Shutdown(sctx)
		c()
	}()
	go srv.Serve(httpLn)
	go h.esp.Serve(ctx, espLn)
	go h.spk.Run(ctx)
	go h.out.run(ctx)
	go h.voice.run(ctx)
	if h.pl.ha != nil {
		go h.pl.ha.Run(ctx)
	}
	h.log.Info("hub up", "http", httpLn.Addr().String(), "esphome", espLn.Addr().String(), "speaker", h.spk.URL())
	h.eventLoop(ctx)
	return nil
}

func (h *Hub) eventLoop(ctx context.Context) {
	evs, cancelEv := h.spk.SubscribeEvents(256)
	defer cancelEv()
	conns, cancelConn := h.spk.SubscribeConn()
	defer cancelConn()
	for {
		select {
		case <-ctx.Done():
			return
		case up := <-conns:
			if up {
				go h.onSpeakerUp(ctx)
			} else {
				h.publishState()
				h.pushHAStates()
			}
		case ev := <-evs:
			h.onEvent(ev)
		}
	}
}

func (h *Hub) onSpeakerUp(ctx context.Context) {
	var st link.State
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := h.spk.Call(cctx, link.CmdStateGet, nil, &st)
	cancel()
	if err != nil {
		h.log.Warn("state.get failed", "err", err)
		return
	}
	h.setDevState(st)
	// re-apply the persisted EQ preset if the speaker came back with another curve
	s := h.store.Get()
	if bands, ok := h.store.PresetBands(s.EqPreset); ok && !sameBands(bands, st.Eq) {
		if err := h.call(link.CmdEqSet, link.EqArgs{Bands: bands}); err != nil {
			h.log.Warn("re-apply eq", "err", err)
		}
	}
	h.voice.speakerUp()
}

func sameBands(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if d := a[i] - b[i]; d > 0.01 || d < -0.01 {
			return false
		}
	}
	return true
}

func (h *Hub) setDevState(st link.State) {
	h.mu.Lock()
	h.dev = st
	h.haveDev = true
	if st.Led.Mode == link.LedSolid && st.Led.Color != "" && st.Led.Color != h.store.Get().LastColor {
		c := st.Led.Color
		go h.store.Update(func(s *Settings) { s.LastColor = c })
	}
	amp := st.AmpPresets
	listed := h.listedAmp
	h.mu.Unlock()
	h.publishState()
	h.pushHAStates()
	// amp preset names are part of the HA select's options: make HA re-list if they changed
	if listed != nil && len(amp) > 0 && !sameStrings(amp, listed) {
		h.log.Info("amp presets changed, asking HA to reconnect")
		h.esp.CloseAll()
	}
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (h *Hub) onEvent(ev link.Envelope) {
	switch ev.Event {
	case link.EvState:
		var st link.State
		if json.Unmarshal(ev.Data, &st) == nil {
			h.setDevState(st)
		}
	case link.EvAirPlay:
		var ap link.AirPlay
		if json.Unmarshal(ev.Data, &ap) != nil {
			return
		}
		h.mu.Lock()
		if ap.CoverB64 != "" {
			if b, err := base64.StdEncoding.DecodeString(ap.CoverB64); err == nil {
				h.cover = b
				h.coverID = ap.CoverID
			}
		} else if !ap.Active {
			h.cover, h.coverID = nil, ""
		}
		ap.CoverB64 = ""
		h.dev.AirPlay = ap
		h.mu.Unlock()
		h.sse.publish("airplay", ap)
		h.publishState()
		h.pushHAStates()
	case link.EvLedFrame:
		h.mu.Lock()
		ok := time.Since(h.lastLed) >= time.Second/15
		if ok {
			h.lastLed = time.Now()
		}
		h.mu.Unlock()
		if ok {
			var f link.LedFrame
			if json.Unmarshal(ev.Data, &f) == nil {
				h.sse.publish("led", f.Leds)
			}
		}
	case link.EvPlayDone:
		var a link.PlayArgs
		if json.Unmarshal(ev.Data, &a) == nil {
			h.out.playDone(a.StreamID)
		}
	case link.EvButton:
		var b link.ButtonEvent
		if json.Unmarshal(ev.Data, &b) == nil {
			h.onButton(b)
		}
	}
}

// onButton: the hub handles play (pause/resume, stop a response or timer, long = push-to-talk)
// and action/voice keys; volume and mic keys are handled on the speaker by spkd.
func (h *Hub) onButton(b link.ButtonEvent) {
	h.log.Info("button", "key", b.Key, "action", b.Action)
	switch b.Key {
	case "play":
		switch b.Action {
		case "press":
			if h.voice.stopResponse() || h.out.stopAlarm() {
				return
			}
			if h.out.hasMedia() {
				h.out.togglePause()
				return
			}
			h.call(link.CmdAirPlayCtl, link.AirPlayControlArgs{Action: "playpause"})
		case "long":
			h.voice.pushToTalk()
		}
	case "action", "voice", "ai":
		if b.Action == "press" || b.Action == "long" {
			if h.voice.stopResponse() || h.out.stopAlarm() {
				return
			}
			h.voice.pushToTalk()
		}
	}
}

// call runs a spkd command with the default timeout.
func (h *Hub) call(cmd string, args any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	return h.spk.Call(ctx, cmd, args, nil)
}

// devState returns the last known device state.
func (h *Hub) devState() (link.State, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dev, h.haveDev
}

// patchDev applies an optimistic change after a successful command (spkd's state event confirms it).
func (h *Hub) patchDev(fn func(*link.State)) {
	h.mu.Lock()
	fn(&h.dev)
	h.mu.Unlock()
	h.publishState()
	h.pushHAStates()
}

// setVoice updates the voice status shown to the panel.
func (h *Hub) setVoice(fn func(*VoiceStatus)) {
	h.mu.Lock()
	fn(&h.voiceSt)
	v := h.voiceSt
	v.Timers = append([]TimerInfo(nil), h.voiceSt.Timers...)
	h.mu.Unlock()
	h.sse.publish("voice", v)
}

// APIState is GET /api/state and the SSE "state" payload.
type APIState struct {
	Device     link.State  `json:"device"`
	Connected  bool        `json:"connected"`
	Voice      VoiceStatus `json:"voice"`
	EntitiesHA bool        `json:"entities_ha"`
	EqPreset   string      `json:"eq_preset"`
	EqPresets  []string    `json:"eq_presets"`
	Media      MediaState  `json:"media"`
	HasCover   bool        `json:"has_cover"`
	Players    []Player    `json:"players"`
	HAPlayers  bool        `json:"ha_players"` // the Home Assistant link for other players is up
}

func (h *Hub) apiState() APIState {
	h.mu.Lock()
	s := APIState{Device: h.dev, Voice: h.voiceSt, HasCover: len(h.cover) > 0}
	s.Voice.Timers = append([]TimerInfo(nil), h.voiceSt.Timers...)
	h.mu.Unlock()
	if s.Device.Eq == nil {
		s.Device.Eq = make([]float64, link.EqBands)
	}
	s.Connected = h.spk.Connected()
	s.EntitiesHA = h.esp.Clients() > 0
	s.EqPreset = h.store.Get().EqPreset
	s.EqPresets = PresetNames
	s.Media = h.out.state()
	s.Players = h.Players()
	s.HAPlayers = h.haUp()
	return s
}

func (h *Hub) publishState() {
	h.sse.publish("state", h.apiState())
	h.publishPlayers()
}
