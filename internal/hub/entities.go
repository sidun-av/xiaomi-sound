package hub

import (
	"bytes"
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/sidun-av/xiaomi-sound/internal/esphome"
	"github.com/sidun-av/xiaomi-sound/internal/esphome/pb"
	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Voice assistant feature flags (aioesphomeapi VoiceAssistantFeature).
const (
	vaFeatVoiceAssistant    = 1 << 0
	vaFeatSpeaker           = 1 << 1
	vaFeatAPIAudio          = 1 << 2
	vaFeatTimers            = 1 << 3
	vaFeatAnnounce          = 1 << 4
	vaFeatStartConversation = 1 << 5
)

// VoiceFeatures is what the hub advertises (docs/SPEC.md).
const VoiceFeatures = vaFeatVoiceAssistant | vaFeatSpeaker | vaFeatAPIAudio | vaFeatTimers | vaFeatAnnounce | vaFeatStartConversation

// Media player feature flags (aioesphomeapi MediaPlayerEntityFeature).
const (
	mpPause         = 1 << 0
	mpVolumeSet     = 1 << 2
	mpVolumeMute    = 1 << 3
	mpNextTrack     = 1 << 5
	mpTurnOn        = 1 << 7
	mpTurnOff       = 1 << 8
	mpPlayMedia     = 1 << 9
	mpVolumeStep    = 1 << 10
	mpStop          = 1 << 12
	mpClearPlaylist = 1 << 13
	mpPlay          = 1 << 14
	mpBrowseMedia   = 1 << 17
	mpAnnounce      = 1 << 20
	mpEnqueue       = 1 << 21
)

// object ids (stable: HA's unique ids derive from the names, keys from these)
const (
	oidMedia     = "speaker"
	oidLight     = "ring_light"
	oidSoundMode = "sound_mode"
	oidEqPreset  = "eq_preset"
	oidMicMuted  = "mic_muted"
	oidBT        = "bluetooth"
	oidNight     = "night_mode"
	oidNowPlay   = "airplay_now_playing"
	oidMemFree   = "free_memory"
	oidAPActive  = "airplay_active"
	oidPresence  = "presence"
	oidReboot    = "reboot"
)

var eqNames = [link.EqBands]string{"31 Гц", "63 Гц", "125 Гц", "250 Гц", "500 Гц", "1 кГц", "2 кГц", "4 кГц", "8 кГц", "16 кГц"}

func eqOID(i int) string { return fmt.Sprintf("eq_%d", link.EqFreqs[i]) }

// Effects: HA name ↔ spkd effect id. "None" first, like ESPHome.
var effects = []struct{ name, id string }{
	{"Радуга", "rainbow"}, {"Дыхание", "breathe"}, {"Музыка", "music"},
	{"Огонь", "fire"}, {"Свеча", "candle"}, {"Громкость", "volume"},
}

var defaultAmpPresets = []string{"Режим 0", "Режим 1", "Режим 2", "Без обработки", "Заводской"}

// key is the entity key: FNV-1 32 of the object id (ESPHome uses the same hash).
func key(oid string) uint32 {
	h := fnv.New32()
	h.Write([]byte(oid))
	return h.Sum32()
}

// espDevice adapts the hub to esphome.Handler.
type espDevice struct {
	h *Hub

	mu   sync.Mutex
	sent map[uint32][]byte
}

func (d *espDevice) DeviceInfo() *pb.DeviceInfoResponse {
	return &pb.DeviceInfoResponse{
		Name:                       "xiaomi-sound",
		FriendlyName:               "Xiaomi Sound",
		MacAddress:                 d.h.cfg.MAC,
		EsphomeVersion:             "2026.12.1",
		CompilationTime:            buildTime,
		Model:                      "OH2P",
		Manufacturer:               "Xiaomi",
		ProjectName:                "xiaomi-sound.hub",
		ProjectVersion:             Version,
		VoiceAssistantFeatureFlags: VoiceFeatures,
		ApiEncryptionSupported:     false,
	}
}

var buildTime = time.Now().UTC().Format("Jan 02 2006, 15:04:05")

func (d *espDevice) Capabilities() *pb.DeviceCapabilitiesResponse {
	return &pb.DeviceCapabilitiesResponse{VoiceAssistant: &pb.VoiceAssistantCapabilities{FeatureFlags: VoiceFeatures}}
}

func (d *espDevice) ampPresets() []string {
	st, ok := d.h.devState()
	if ok && len(st.AmpPresets) > 0 {
		return st.AmpPresets
	}
	return defaultAmpPresets
}

func (d *espDevice) Entities() []proto.Message {
	amp := d.ampPresets()
	d.h.mu.Lock()
	d.h.listedAmp = append([]string(nil), amp...)
	d.h.mu.Unlock()
	effNames := []string{"None"}
	for _, e := range effects {
		effNames = append(effNames, e.name)
	}
	cfg := pb.EntityCategory_ENTITY_CATEGORY_CONFIG
	diag := pb.EntityCategory_ENTITY_CATEGORY_DIAGNOSTIC
	ents := []proto.Message{
		&pb.ListEntitiesMediaPlayerResponse{ObjectId: oidMedia, Key: key(oidMedia), Name: "Колонка", Icon: "mdi:speaker",
			FeatureFlags: mpPause | mpPlay | mpStop | mpVolumeSet | mpVolumeMute | mpVolumeStep | mpPlayMedia |
				mpBrowseMedia | mpAnnounce | mpEnqueue | mpClearPlaylist | mpTurnOn | mpTurnOff | mpNextTrack,
			SupportedFormats: []*pb.MediaPlayerSupportedFormat{
				{Format: "flac", SampleRate: 48000, NumChannels: 2, SampleBytes: 2, Purpose: pb.MediaPlayerFormatPurpose_MEDIA_PLAYER_FORMAT_PURPOSE_DEFAULT},
				{Format: "flac", SampleRate: 48000, NumChannels: 2, SampleBytes: 2, Purpose: pb.MediaPlayerFormatPurpose_MEDIA_PLAYER_FORMAT_PURPOSE_ANNOUNCEMENT},
			}},
		&pb.ListEntitiesLightResponse{ObjectId: oidLight, Key: key(oidLight), Name: "Подсветка", Icon: "mdi:led-strip-variant",
			SupportedColorModes: []pb.ColorMode{pb.ColorMode_COLOR_MODE_RGB}, Effects: effNames},
		&pb.ListEntitiesSelectResponse{ObjectId: oidSoundMode, Key: key(oidSoundMode), Name: "Звуковой режим", Icon: "mdi:tune-vertical",
			Options: amp, EntityCategory: cfg},
		&pb.ListEntitiesSelectResponse{ObjectId: oidEqPreset, Key: key(oidEqPreset), Name: "Пресет эквалайзера", Icon: "mdi:equalizer",
			Options: presetLabelList(), EntityCategory: cfg},
	}
	for i := 0; i < link.EqBands; i++ {
		ents = append(ents, &pb.ListEntitiesNumberResponse{ObjectId: eqOID(i), Key: key(eqOID(i)), Name: "EQ " + eqNames[i],
			Icon: "mdi:sine-wave", MinValue: -12, MaxValue: 12, Step: 0.5, UnitOfMeasurement: "dB",
			Mode: pb.NumberMode_NUMBER_MODE_SLIDER, EntityCategory: cfg})
	}
	ents = append(ents,
		&pb.ListEntitiesSwitchResponse{ObjectId: oidMicMuted, Key: key(oidMicMuted), Name: "Микрофон выключен", Icon: "mdi:microphone-off"},
		&pb.ListEntitiesSwitchResponse{ObjectId: oidBT, Key: key(oidBT), Name: "Bluetooth", Icon: "mdi:bluetooth", EntityCategory: cfg},
		&pb.ListEntitiesSwitchResponse{ObjectId: oidNight, Key: key(oidNight), Name: "Ночной режим", Icon: "mdi:weather-night"},
		&pb.ListEntitiesTextSensorResponse{ObjectId: oidNowPlay, Key: key(oidNowPlay), Name: "AirPlay: сейчас играет", Icon: "mdi:music"},
		&pb.ListEntitiesSensorResponse{ObjectId: oidMemFree, Key: key(oidMemFree), Name: "Свободная память", Icon: "mdi:memory",
			UnitOfMeasurement: "kB", DeviceClass: "data_size", StateClass: pb.SensorStateClass_STATE_CLASS_MEASUREMENT, EntityCategory: diag},
		&pb.ListEntitiesBinarySensorResponse{ObjectId: oidAPActive, Key: key(oidAPActive), Name: "AirPlay активен", Icon: "mdi:cast-audio"},
		&pb.ListEntitiesBinarySensorResponse{ObjectId: oidPresence, Key: key(oidPresence), Name: "Присутствие", DeviceClass: "occupancy"},
		&pb.ListEntitiesButtonResponse{ObjectId: oidReboot, Key: key(oidReboot), Name: "Перезагрузить колонку", DeviceClass: "restart", EntityCategory: cfg},
	)
	return ents
}

func parseRGB(s string) (r, g, b float64, ok bool) {
	var ri, gi, bi int
	if len(s) != 7 || s[0] != '#' {
		return 0, 0, 0, false
	}
	if _, err := fmt.Sscanf(s[1:], "%02x%02x%02x", &ri, &gi, &bi); err != nil {
		return 0, 0, 0, false
	}
	return float64(ri) / 255, float64(gi) / 255, float64(bi) / 255, true
}

func (d *espDevice) States() []proto.Message { return d.computeStates() }

func (d *espDevice) computeStates() []proto.Message {
	h := d.h
	st, have := h.devState()
	set := h.store.Get()
	missing := !have || !h.spk.Connected()

	// media player
	ms := h.out.state()
	mpState := pb.MediaPlayerState_MEDIA_PLAYER_STATE_IDLE
	switch ms.State {
	case "announcing", "playing": // ESPHome reports ANNOUNCING as PLAYING to the API
		mpState = pb.MediaPlayerState_MEDIA_PLAYER_STATE_PLAYING
	case "paused":
		mpState = pb.MediaPlayerState_MEDIA_PLAYER_STATE_PAUSED
	default:
		if st.AirPlay.Active && st.AirPlay.Playing {
			mpState = pb.MediaPlayerState_MEDIA_PLAYER_STATE_PLAYING
		} else if st.AirPlay.Active {
			mpState = pb.MediaPlayerState_MEDIA_PLAYER_STATE_PAUSED
		}
	}

	// light
	l := st.Led
	ls := &pb.LightStateResponse{Key: key(oidLight), State: l.Mode != link.LedOff && l.Mode != "",
		ColorMode: pb.ColorMode_COLOR_MODE_RGB, Brightness: float32(l.Brightness) / 255, Effect: "None"}
	col := l.Color
	if l.Mode == link.LedPixels && len(l.Leds) > 0 {
		col = l.Leds[0]
	}
	if col == "" {
		col = set.LastColor
	}
	if r, g, b, ok := parseRGB(col); ok {
		mx := math.Max(r, math.Max(g, b))
		if mx > 0 {
			ls.Red, ls.Green, ls.Blue = float32(r/mx), float32(g/mx), float32(b/mx)
			ls.ColorBrightness = float32(mx)
		} else {
			ls.Red, ls.Green, ls.Blue, ls.ColorBrightness = 1, 1, 1, 0
		}
	}
	if l.Mode == link.LedEffect {
		for _, e := range effects {
			if e.id == l.Effect {
				ls.Effect = e.name
			}
		}
	}

	amp := d.ampPresets()
	ampName := ""
	if st.AmpPreset >= 0 && st.AmpPreset < len(amp) {
		ampName = amp[st.AmpPreset]
	}
	nowPlaying := ""
	if st.AirPlay.Active {
		nowPlaying = strings.TrimSpace(strings.Trim(st.AirPlay.Artist+" — "+st.AirPlay.Title, " —"))
	}
	out := []proto.Message{
		&pb.MediaPlayerStateResponse{Key: key(oidMedia), State: mpState, Volume: float32(st.Volume) / 100, Muted: st.Muted},
		ls,
		&pb.SelectStateResponse{Key: key(oidSoundMode), State: ampName, MissingState: missing || ampName == ""},
		&pb.SelectStateResponse{Key: key(oidEqPreset), State: PresetLabels[set.EqPreset]},
	}
	for i := 0; i < link.EqBands; i++ {
		var v float64
		if i < len(st.Eq) {
			v = st.Eq[i]
		}
		out = append(out, &pb.NumberStateResponse{Key: key(eqOID(i)), State: float32(v), MissingState: missing})
	}
	presence := false
	if st.Presence != nil {
		presence = *st.Presence
	}
	out = append(out,
		&pb.SwitchStateResponse{Key: key(oidMicMuted), State: st.MicMuted, MissingState: missing},
		&pb.SwitchStateResponse{Key: key(oidBT), State: st.BT.Enabled, MissingState: missing},
		&pb.SwitchStateResponse{Key: key(oidNight), State: st.Night.Enabled, MissingState: missing},
		&pb.TextSensorStateResponse{Key: key(oidNowPlay), State: nowPlaying, MissingState: missing},
		&pb.SensorStateResponse{Key: key(oidMemFree), State: float32(st.MemFreeKB), MissingState: missing},
		&pb.BinarySensorStateResponse{Key: key(oidAPActive), State: st.AirPlay.Active, MissingState: missing},
		&pb.BinarySensorStateResponse{Key: key(oidPresence), State: presence, MissingState: missing || st.Presence == nil},
	)
	return out
}

func stateKey(m proto.Message) uint32 {
	fd := m.ProtoReflect().Descriptor().Fields().ByName("key")
	return uint32(m.ProtoReflect().Get(fd).Uint())
}

// pushHAStates sends changed entity states to subscribed HA connections.
func (h *Hub) pushHAStates() {
	d := h.esp.H.(*espDevice)
	d.mu.Lock()
	defer d.mu.Unlock()
	if h.esp.Clients() == 0 {
		d.sent = nil
		return
	}
	if d.sent == nil {
		d.sent = map[uint32][]byte{}
	}
	for _, m := range d.computeStates() {
		b, _ := proto.Marshal(m)
		k := stateKey(m)
		if old, ok := d.sent[k]; ok && bytes.Equal(old, b) {
			continue
		}
		d.sent[k] = b
		h.esp.Broadcast(m)
	}
}

func (d *espDevice) Closed(c *esphome.Conn) { d.h.voice.onClosed(c) }

func (d *espDevice) Message(c *esphome.Conn, m proto.Message) {
	h := d.h
	var err error
	switch msg := m.(type) {
	case *pb.MediaPlayerCommandRequest:
		err = d.mediaCommand(msg)
	case *pb.LightCommandRequest:
		err = d.lightCommand(msg)
	case *pb.SelectCommandRequest:
		switch msg.GetKey() {
		case key(oidSoundMode):
			for i, n := range d.ampPresets() {
				if n == msg.GetState() {
					err = h.SetAmp(i)
				}
			}
		case key(oidEqPreset):
			err = h.SetEqPreset(msg.GetState())
		}
	case *pb.NumberCommandRequest:
		for i := 0; i < link.EqBands; i++ {
			if msg.GetKey() == key(eqOID(i)) {
				err = h.SetEqBand(i, float64(msg.GetState()))
			}
		}
	case *pb.SwitchCommandRequest:
		switch msg.GetKey() {
		case key(oidMicMuted):
			err = h.SetMicMuted(msg.GetState())
		case key(oidBT):
			err = h.SetBT(msg.GetState())
		case key(oidNight):
			st, _ := h.devState()
			n := st.Night
			n.Enabled = msg.GetState()
			err = h.SetNight(n)
		}
	case *pb.ButtonCommandRequest:
		if msg.GetKey() == key(oidReboot) {
			err = h.Reboot()
		}
	case *pb.SubscribeVoiceAssistantRequest, *pb.VoiceAssistantResponse, *pb.VoiceAssistantEventResponse,
		*pb.VoiceAssistantAudio, *pb.VoiceAssistantAnnounceRequest, *pb.VoiceAssistantTimerEventResponse,
		*pb.VoiceAssistantConfigurationRequest, *pb.VoiceAssistantSetConfiguration:
		h.voice.onMessage(c, msg)
		return
	default:
		h.log.Debug("esphome: unhandled message", "type", string(m.ProtoReflect().Descriptor().Name()))
		return
	}
	if err != nil {
		h.log.Warn("esphome command failed", "type", string(m.ProtoReflect().Descriptor().Name()), "err", err)
		// re-send the real state so HA's optimistic UI snaps back
		d.mu.Lock()
		d.sent = nil
		d.mu.Unlock()
	}
	h.pushHAStates()
}

func (d *espDevice) mediaCommand(m *pb.MediaPlayerCommandRequest) error {
	h := d.h
	if m.GetHasMediaUrl() && m.GetMediaUrl() != "" {
		u := m.GetMediaUrl()
		if m.GetHasAnnouncement() && m.GetAnnouncement() {
			go func() {
				if err := h.out.announce(context.Background(), []string{u}, nil); err != nil {
					h.log.Warn("announcement", "err", err)
				}
			}()
		} else {
			enqueue := m.GetHasCommand() && m.GetCommand() == pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_ENQUEUE
			h.out.playMedia(u, enqueue)
		}
	}
	if m.GetHasVolume() {
		if err := h.SetVolume(int(math.Round(float64(m.GetVolume()) * 100))); err != nil {
			return err
		}
	}
	if !m.GetHasCommand() {
		return nil
	}
	st, _ := h.devState()
	switch m.GetCommand() {
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_PLAY:
		return h.MediaAction("play")
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_PAUSE:
		return h.MediaAction("pause")
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_TOGGLE:
		return h.MediaAction("playpause")
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_STOP:
		h.out.stopAnnouncements()
		if h.out.hasMedia() {
			h.out.stopMedia()
			return nil
		}
		return h.MediaAction("pause")
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_MUTE:
		return h.SetMute(true)
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_UNMUTE:
		return h.SetMute(false)
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_VOLUME_UP:
		return h.SetVolume(min(100, st.Volume+5))
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_VOLUME_DOWN:
		return h.SetVolume(max(0, st.Volume-5))
	case pb.MediaPlayerCommand_MEDIA_PLAYER_COMMAND_CLEAR_PLAYLIST:
		h.out.mu.Lock()
		h.out.queue = nil
		h.out.mu.Unlock()
		h.out.changed()
	}
	return nil
}

func (d *espDevice) lightCommand(m *pb.LightCommandRequest) error {
	h := d.h
	st, _ := h.devState()
	set := h.store.Get()
	if m.GetHasState() && !m.GetState() {
		l := st.Led
		l.Mode = link.LedOff
		return h.SetLed(l)
	}
	l := st.Led
	if l.Mode == link.LedOff || l.Mode == "" {
		if set.LastLed != nil {
			l = *set.LastLed
		} else {
			l.Mode, l.Color, l.Brightness = link.LedSolid, set.LastColor, 128
		}
	}
	if l.Brightness == 0 {
		l.Brightness = 128
	}
	if m.GetHasBrightness() {
		l.Brightness = max(1, int(math.Round(float64(m.GetBrightness())*255)))
	}
	if m.GetHasRgb() {
		cb := float64(1)
		if m.GetHasColorBrightness() {
			cb = float64(m.GetColorBrightness())
		}
		c := func(v float32) int { return int(math.Max(0, math.Min(255, math.Round(float64(v)*cb*255)))) }
		l.Color = fmt.Sprintf("#%02x%02x%02x", c(m.GetRed()), c(m.GetGreen()), c(m.GetBlue()))
		if l.Mode == link.LedPixels || (l.Mode == link.LedEffect && !m.GetHasEffect()) {
			l.Mode = link.LedSolid
		}
	}
	if m.GetHasEffect() {
		name := m.GetEffect()
		l.Mode = link.LedSolid
		for _, e := range effects {
			if strings.EqualFold(e.name, name) || e.id == name {
				l.Mode, l.Effect = link.LedEffect, e.id
			}
		}
	}
	if l.Color == "" {
		l.Color = set.LastColor
	}
	return h.SetLed(l)
}
