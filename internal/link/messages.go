// Package link is the wire contract between spkd (on the speaker) and hub (on the server).
// See docs/SPEC.md. Both sides import this file.
package link

import "encoding/json"

// Port and path spkd listens on.
const (
	Port   = 8770
	WSPath = "/ws"
)

// Binary frame channels (first byte of a binary WebSocket message).
const (
	ChanMic  byte = 0x01 // spkd→hub: 16 kHz, S16LE, 2 ch interleaved [mic, ref], 20 ms frames
	ChanPlay byte = 0x02 // hub→spkd: 48 kHz, S16LE, stereo, any chunk size
)

// Audio formats.
const (
	MicRate      = 16000
	MicChannels  = 2
	MicFrameMs   = 20
	MicFrameSize = MicRate / 1000 * MicFrameMs * MicChannels * 2 // 1280 bytes (320 samples × 2 ch × 2 B)
	PlayRate     = 48000
	PlayChannels = 2
)

// Envelope is every JSON text frame. Requests carry ID+Cmd+Args, responses ID+OK+Result/Error,
// events Event+Data.
type Envelope struct {
	ID     uint64          `json:"id,omitempty"`
	Cmd    string          `json:"cmd,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
	OK     bool            `json:"ok,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	Event  string          `json:"event,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// Commands (hub→spkd).
const (
	CmdStateGet   = "state.get"  // → State
	CmdVolumeSet  = "volume.set" // VolumeArgs
	CmdMute       = "mute"       // OnArgs
	CmdLedSet     = "led.set"    // LedState
	CmdLedVoice   = "led.voice"  // VoicePhaseArgs
	CmdEqSet      = "eq.set"     // EqArgs
	CmdAmpPreset  = "amp.preset" // AmpArgs
	CmdMicStart   = "mic.start"  // no args
	CmdMicStop    = "mic.stop"   // no args
	CmdMicMute    = "mic.mute"   // OnArgs
	CmdPlayStart  = "play.start" // PlayArgs
	CmdPlayStop   = "play.stop"  // PlayArgs
	CmdIRSend     = "ir.send"    // IRSendArgs
	CmdIRLearn    = "ir.learn"   // IRLearnArgs → IRLearnResult
	CmdBTSet      = "bt.set"     // BTArgs
	CmdNightSet   = "night.set"  // NightArgs
	CmdReboot     = "system.reboot"
	CmdAirPlayCtl = "airplay.control" // AirPlayControlArgs (play/pause/next/prev via DACP)
)

// Events (spkd→hub).
const (
	EvState    = "state"     // State
	EvButton   = "button"    // ButtonEvent
	EvAirPlay  = "airplay"   // AirPlay
	EvPlayDone = "play.done" // PlayArgs
	EvLedFrame = "led.frame" // LedFrame (actual colours shown, ≤15/s, only while someone listens)
)

type VolumeArgs struct {
	Level int `json:"level"` // 0..100
}

type OnArgs struct {
	On bool `json:"on"`
}

// LED modes.
const (
	LedOff    = "off"
	LedSolid  = "solid"
	LedEffect = "effect"
	LedPixels = "pixels"
)

// LedState is the user's chosen lighting. Voice phases override it temporarily.
type LedState struct {
	Mode       string   `json:"mode"`             // off|solid|effect|pixels
	Color      string   `json:"color,omitempty"`  // "#rrggbb"
	Brightness int      `json:"brightness"`       // 0..255
	Effect     string   `json:"effect,omitempty"` // rainbow|breathe|music|fire|candle|volume
	Leds       []string `json:"leds,omitempty"`   // 12 × "#rrggbb" for pixels mode
	ShowVoice  bool     `json:"show_voice"`       // show voice phases on the ring
	ShowVolume bool     `json:"show_volume"`      // flash the volume level on change
	ShowMusic  bool     `json:"show_music"`       // light the ring to whatever plays (Bluetooth, AirPlay, voice), like the stock firmware
	ShowBT     bool     `json:"show_bt"`          // flash blue when a Bluetooth device connects / disconnects
}

// LedFrame is what is lit right now (12 colours), for the 3D model.
type LedFrame struct {
	Leds []string `json:"leds"`
}

// Voice phases for led.voice.
const (
	PhaseIdle      = "idle"
	PhaseWake      = "wake"
	PhaseListening = "listening"
	PhaseThinking  = "thinking"
	PhaseSpeaking  = "speaking"
	PhaseError     = "error"
)

type VoicePhaseArgs struct {
	Phase string `json:"phase"`
}

const EqBands = 10

// EqFreqs are the band centres of the caps Eq10 plugin, in Hz.
var EqFreqs = [EqBands]int{31, 63, 125, 250, 500, 1000, 2000, 4000, 8000, 16000}

type EqArgs struct {
	Bands []float64 `json:"bands"` // 10 values, dB, -12..+12
}

type AmpArgs struct {
	Index int `json:"index"`
}

type PlayArgs struct {
	StreamID string `json:"stream_id"`
	Duck     bool   `json:"duck,omitempty"`  // play.start: duck AirPlay while the stream plays
	Flush    bool   `json:"flush,omitempty"` // play.stop: cut the buffered audio now instead of playing it out
}

type IRSendArgs struct {
	Freq int    `json:"freq"`
	Code string `json:"code"`
}

type IRLearnArgs struct {
	Key string `json:"key"`
}

type IRLearnResult struct {
	Freq int    `json:"freq"`
	Code string `json:"code"`
}

type BTArgs struct {
	Enabled bool `json:"enabled"`
}

type NightArgs struct {
	Enabled bool   `json:"enabled"`
	Start   string `json:"start,omitempty"` // "22:15"
	Stop    string `json:"stop,omitempty"`  // "07:15"
}

type AirPlayControlArgs struct {
	Action string `json:"action"` // play|pause|playpause|next|prev
}

// Button keys and actions.
type ButtonEvent struct {
	Key    string `json:"key"`    // vol_up|vol_down|play|mic|...
	Action string `json:"action"` // press|long|release
}

type AirPlay struct {
	Active     bool   `json:"active"`
	Playing    bool   `json:"playing"`
	Title      string `json:"title,omitempty"`
	Artist     string `json:"artist,omitempty"`
	Album      string `json:"album,omitempty"`
	CoverB64   string `json:"cover_jpeg_b64,omitempty"` // only in the airplay event, not in State
	CoverID    string `json:"cover_id,omitempty"`       // changes when the cover changes
	Volume     int    `json:"volume"`                   // sender volume 0..100
	ClientName string `json:"client,omitempty"`
}

type BT struct {
	Enabled   bool   `json:"enabled"`
	Connected bool   `json:"connected"`
	Device    string `json:"device,omitempty"`
}

type State struct {
	Volume      int       `json:"volume"`
	Muted       bool      `json:"muted"`
	MicMuted    bool      `json:"mic_muted"`
	Led         LedState  `json:"led"`
	VoicePhase  string    `json:"voice_phase"`
	Eq          []float64 `json:"eq"`
	AmpPreset   int       `json:"amp_preset"`
	AmpPresets  []string  `json:"amp_presets"`
	AirPlay     AirPlay   `json:"airplay"`
	BT          BT        `json:"bt"`
	Night       NightArgs `json:"night"`
	Presence    *bool     `json:"presence,omitempty"`
	UptimeS     int64     `json:"uptime_s"`
	MemFreeKB   int64     `json:"mem_free_kb"`
	Firmware    string    `json:"firmware"`
	SpkdVersion string    `json:"spkd_version"`
}
