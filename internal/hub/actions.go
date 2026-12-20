package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Actions shared by the HTTP API and the ESPHome entities.

func (h *Hub) SetVolume(level int) error {
	if level < 0 || level > 100 {
		return fmt.Errorf("level must be 0..100")
	}
	if err := h.call(link.CmdVolumeSet, link.VolumeArgs{Level: level}); err != nil {
		return err
	}
	h.patchDev(func(s *link.State) { s.Volume = level })
	return nil
}

func (h *Hub) SetMute(on bool) error {
	if err := h.call(link.CmdMute, link.OnArgs{On: on}); err != nil {
		return err
	}
	h.patchDev(func(s *link.State) { s.Muted = on })
	return nil
}

var hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (h *Hub) SetLed(l link.LedState) error {
	switch l.Mode {
	case link.LedOff, link.LedSolid, link.LedEffect, link.LedPixels:
	default:
		return fmt.Errorf("mode must be off|solid|effect|pixels")
	}
	if l.Color != "" && !hexColor.MatchString(l.Color) {
		return fmt.Errorf("color must be #rrggbb")
	}
	if l.Brightness < 0 || l.Brightness > 255 {
		return fmt.Errorf("brightness must be 0..255")
	}
	if l.Mode == link.LedPixels && len(l.Leds) != 12 {
		return fmt.Errorf("pixels mode needs 12 leds")
	}
	for _, c := range l.Leds {
		if !hexColor.MatchString(c) {
			return fmt.Errorf("leds must be #rrggbb")
		}
	}
	l.Color = strings.ToLower(l.Color)
	if err := h.call(link.CmdLedSet, l); err != nil {
		return err
	}
	h.store.Update(func(s *Settings) {
		if l.Mode != link.LedOff {
			cp := l
			s.LastLed = &cp
		}
		if l.Color != "" {
			s.LastColor = l.Color
		}
	})
	h.patchDev(func(s *link.State) { s.Led = l })
	return nil
}

func clampBands(b []float64) ([]float64, error) {
	if len(b) != link.EqBands {
		return nil, fmt.Errorf("need %d bands", link.EqBands)
	}
	out := make([]float64, len(b))
	for i, v := range b {
		if v < -12 || v > 12 {
			return nil, fmt.Errorf("band %d out of -12..12 dB", i)
		}
		out[i] = float64(int(v*2+sign(v)*0.5)) / 2 // 0.5 dB steps
	}
	return out, nil
}

func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

// SetEq sets a custom curve (preset becomes "Свой" and the curve is saved).
func (h *Hub) SetEq(bands []float64) error {
	b, err := clampBands(bands)
	if err != nil {
		return err
	}
	if err := h.call(link.CmdEqSet, link.EqArgs{Bands: b}); err != nil {
		return err
	}
	h.store.Update(func(s *Settings) { s.EqPreset = PresetCustom; s.EqCustom = b })
	h.patchDev(func(s *link.State) { s.Eq = b })
	return nil
}

// SetEqBand changes one band (HA number entity).
func (h *Hub) SetEqBand(i int, db float64) error {
	st, _ := h.devState()
	b := append([]float64(nil), st.Eq...)
	if len(b) != link.EqBands {
		b = make([]float64, link.EqBands)
	}
	b[i] = db
	return h.SetEq(b)
}

func (h *Hub) SetEqPreset(name string) error {
	if id := presetID(name); id != "" {
		name = id
	}
	bands, ok := h.store.PresetBands(name)
	if !ok {
		return fmt.Errorf("unknown preset %q", name)
	}
	if err := h.call(link.CmdEqSet, link.EqArgs{Bands: bands}); err != nil {
		return err
	}
	h.store.Update(func(s *Settings) { s.EqPreset = name })
	h.patchDev(func(s *link.State) { s.Eq = bands })
	return nil
}

func (h *Hub) SetAmp(i int) error {
	st, _ := h.devState()
	if i < 0 || (len(st.AmpPresets) > 0 && i >= len(st.AmpPresets)) {
		return fmt.Errorf("bad preset index")
	}
	if err := h.call(link.CmdAmpPreset, link.AmpArgs{Index: i}); err != nil {
		return err
	}
	h.patchDev(func(s *link.State) { s.AmpPreset = i })
	return nil
}

func (h *Hub) SetMicMuted(on bool) error {
	if err := h.call(link.CmdMicMute, link.OnArgs{On: on}); err != nil {
		return err
	}
	h.patchDev(func(s *link.State) { s.MicMuted = on })
	h.voice.micMuteChanged(on)
	return nil
}

func (h *Hub) SetBT(on bool) error {
	if err := h.call(link.CmdBTSet, link.BTArgs{Enabled: on}); err != nil {
		return err
	}
	h.patchDev(func(s *link.State) { s.BT.Enabled = on })
	return nil
}

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

func (h *Hub) SetNight(n link.NightArgs) error {
	if (n.Start != "" && !hhmm.MatchString(n.Start)) || (n.Stop != "" && !hhmm.MatchString(n.Stop)) {
		return fmt.Errorf("start/stop must be HH:MM")
	}
	st, _ := h.devState()
	if n.Start == "" {
		n.Start = st.Night.Start
	}
	if n.Stop == "" {
		n.Stop = st.Night.Stop
	}
	if err := h.call(link.CmdNightSet, n); err != nil {
		return err
	}
	h.patchDev(func(s *link.State) { s.Night = n })
	return nil
}

// MediaAction controls what is playing: the hub's own HA media if any, else AirPlay.
func (h *Hub) MediaAction(action string) error {
	switch action {
	case "play", "pause", "playpause", "next", "prev", "stop":
	default:
		return fmt.Errorf("action must be play|pause|playpause|next|prev|stop")
	}
	if h.out.hasMedia() {
		switch action {
		case "play":
			h.out.resume()
		case "pause":
			h.out.pause()
		case "playpause":
			h.out.togglePause()
		case "stop":
			h.out.stopMedia()
		case "next":
			h.out.next()
		case "prev":
			return fmt.Errorf("prev is not supported for Home Assistant media")
		}
		return nil
	}
	if action == "stop" {
		action = "pause"
	}
	// Without an AirPlay session there is no sender to remote-control (spkd: "no DACP handles"),
	// and Music Assistant streaming over AirPlay answers no DACP either ("no mDNS answer"): in both
	// cases transport goes to the speaker's Music Assistant player, which drives its own queue.
	ma := ""
	if ent := h.nativeMAEntity(); ent != "" && h.haUp() {
		ma = ent
	}
	toMA := func() error {
		svc := map[string]string{"play": "media_play", "pause": "media_pause", "playpause": "media_play_pause",
			"next": "media_next_track", "prev": "media_previous_track"}[action]
		return h.pl.ha.Call(context.Background(), "media_player", svc, ma, nil)
	}
	if st, ok := h.devState(); ok && !st.AirPlay.Active && ma != "" {
		return toMA()
	}
	if err := h.call(link.CmdAirPlayCtl, link.AirPlayControlArgs{Action: action}); err != nil {
		if ma == "" {
			return err
		}
		if maErr := toMA(); maErr != nil {
			return fmt.Errorf("airplay: %v; music assistant: %w", err, maErr)
		}
		return nil
	}
	if action == "play" || action == "pause" {
		h.patchDev(func(s *link.State) { s.AirPlay.Playing = action == "play" })
	}
	return nil
}

// nativeMAEntity: the Music Assistant entity of the speaker itself (players config, kind "native").
func (h *Hub) nativeMAEntity() string {
	for _, p := range h.pl.cfg {
		if p.Kind == "native" {
			return p.MAEntity
		}
	}
	return ""
}

func (h *Hub) Reboot() error { return h.call(link.CmdReboot, nil) }

// Say speaks text: with HA_TTS_ENGINE the hub asks HA for a TTS URL and plays it as an
// announcement; otherwise it calls assist_satellite.announce on HA_SATELLITE.
func (h *Hub) Say(ctx context.Context, text, lang string) error {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 1000 {
		return fmt.Errorf("text must be 1..1000 bytes")
	}
	if h.cfg.HAURL == "" || h.cfg.HAToken == "" {
		return errors.New("HA_URL/HA_TOKEN not configured")
	}
	if h.cfg.HATTSEngine != "" {
		body := map[string]any{"engine_id": h.cfg.HATTSEngine, "message": text}
		if lang != "" {
			body["language"] = lang
		}
		var res struct {
			URL  string `json:"url"`
			Path string `json:"path"`
		}
		if err := h.haPost(ctx, "/api/tts_get_url", body, &res); err != nil {
			return err
		}
		u := res.URL
		if u == "" {
			u = res.Path
		}
		if u == "" {
			return errors.New("HA returned no TTS url")
		}
		go h.out.announce(context.Background(), []string{u}, nil)
		return nil
	}
	if h.cfg.HASatellite != "" {
		return h.haPost(ctx, "/api/services/assist_satellite/announce",
			map[string]any{"entity_id": h.cfg.HASatellite, "message": text}, nil)
	}
	return errors.New("set HA_TTS_ENGINE or HA_SATELLITE for /api/say")
}

// askConvTTL: HA forgets a conversation after 5 minutes of silence; start a new one after that.
const askConvTTL = 4 * time.Minute

// Ask sends a typed question to the assistant (HA conversation agent, the same one the voice
// pipeline uses), shows it and the answer in the voice card and speaks the answer on the speaker.
func (h *Hub) Ask(ctx context.Context, text, lang string) error {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 1000 {
		return fmt.Errorf("text must be 1..1000 bytes")
	}
	if h.cfg.HAURL == "" || h.cfg.HAToken == "" {
		return errors.New("HA_URL/HA_TOKEN not configured")
	}
	h.askMu.Lock()
	defer h.askMu.Unlock()
	h.setVoice(func(v *VoiceStatus) { v.LastText, v.LastReply = text, "" })

	body := map[string]any{"text": text}
	if lang != "" {
		body["language"] = lang
	}
	if h.cfg.HAAgent != "" {
		body["agent_id"] = h.cfg.HAAgent
	}
	if h.cfg.HADeviceID != "" {
		body["device_id"] = h.cfg.HADeviceID
	}
	if h.askConv != "" && time.Since(h.askAt) < askConvTTL {
		body["conversation_id"] = h.askConv
	}
	var res struct {
		ConversationID string `json:"conversation_id"`
		Response       struct {
			Speech struct {
				Plain struct {
					Speech string `json:"speech"`
				} `json:"plain"`
			} `json:"speech"`
		} `json:"response"`
	}
	if err := h.haPost(ctx, "/api/conversation/process", body, &res); err != nil {
		return err
	}
	h.askConv, h.askAt = res.ConversationID, time.Now()
	reply := strings.TrimSpace(res.Response.Speech.Plain.Speech)
	h.setVoice(func(v *VoiceStatus) { v.LastReply = reply })
	if reply != "" && h.cfg.HASatellite != "" {
		go func() {
			err := h.haPost(context.Background(), "/api/services/assist_satellite/announce",
				map[string]any{"entity_id": h.cfg.HASatellite, "message": reply, "preannounce": false}, nil)
			if err != nil {
				h.log.Warn("ask: speak reply", "err", err)
			}
		}()
	}
	return nil
}

func (h *Hub) haPost(ctx context.Context, path string, body, out any) error {
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(h.cfg.HAURL, "/")+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.cfg.HAToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HA %s: %s %s", path, resp.Status, strings.TrimSpace(string(rb)))
	}
	if out != nil {
		return json.Unmarshal(rb, out)
	}
	return nil
}

// resolveURL turns HA-relative paths into absolute URLs.
func (h *Hub) resolveURL(u string) string {
	if strings.HasPrefix(u, "/") && h.cfg.HAURL != "" {
		return strings.TrimRight(h.cfg.HAURL, "/") + u
	}
	return u
}
