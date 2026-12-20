package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Paths on the speaker.
const (
	Dir          = "/data/spkd"
	SettingsFile = Dir + "/state.json"
	TokenFile    = Dir + "/token"
	MasterCtl    = Dir + "/master.ctl" // last master control value, read by prep-audio.sh before AirPlay starts
	LogFile      = Dir + "/spkd.log"
	AlsaConf     = Dir + "/alsa-spkd.conf"
)

// Settings is everything that survives a restart.
type Settings struct {
	Volume   int            `json:"volume"` // master 0..100
	Muted    bool           `json:"muted"`
	MicMuted bool           `json:"mic_muted"`
	Led      link.LedState  `json:"led"`
	Eq       []float64      `json:"eq"`
	Night    link.NightArgs `json:"night"`

	// Tunables (hand-editable; spkd rewrites the file, keeping them).
	MicMode        string  `json:"mic_mode,omitempty"`         // avg (default) | best | ch0 | ch1 | ch2
	MicGain        float64 `json:"mic_gain,omitempty"`         // linear gain on the mic channel (default 1)
	DuckFactor     float64 `json:"duck_factor,omitempty"`      // amplitude factor while ducked (default 0.3)
	VolumeStep     int     `json:"volume_step,omitempty"`      // per button press (default 5)
	NightVolumeMax int     `json:"night_volume_max,omitempty"` // cap on master volume during night mode (0 = off)
	TZ             string  `json:"tz,omitempty"`               // night schedule time zone (default UTC)
	Presence       bool    `json:"presence,omitempty"`         // poll ultrasense for presence
}

// DefaultVolume is the master level of a fresh install: about -14 dB, which together with the
// AirPlay sender at its maximum (shairport volume_max_db = 0) equals the old AirPlay-only setup
// (shairport volume_max_db = -14, no master), so the speaker is no louder or quieter than before.
const DefaultVolume = 60

func defaultSettings() Settings {
	return Settings{
		Volume: DefaultVolume,
		Led:    link.LedState{Mode: link.LedOff, Color: "#ffffff", Brightness: 160, ShowVoice: true, ShowVolume: true, ShowMusic: true, ShowBT: true},
		Eq:     make([]float64, link.EqBands),
		Night:  link.NightArgs{Enabled: false, Start: "22:15", Stop: "07:15"},
	}
}

// store persists Settings with a debounce so button auto-repeat does not wear the flash.
type store struct {
	path string
	mu   sync.Mutex
	t    *time.Timer
	get  func() Settings
	logf func(string, ...any)
}

func loadSettings(path string) Settings {
	s := defaultSettings()
	if b, err := os.ReadFile(path); err == nil {
		var in Settings
		in = s // unmarshal over the defaults so new fields get sane values
		if json.Unmarshal(b, &in) == nil {
			s = in
		}
	}
	if len(s.Eq) != link.EqBands {
		s.Eq = make([]float64, link.EqBands)
	}
	if s.Volume < 0 || s.Volume > 100 {
		s.Volume = DefaultVolume
	}
	return s
}

// atomicWrite replaces path durably. /data is UBIFS with write-back caching: on 2026-12-19 a power
// cut a minute after writes left state.json, master.ctl and the spkd binary as 0-byte files, so the
// data is fsynced before the rename and the directory after it.
func atomicWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// Save schedules a write ~2 s from now (coalescing bursts).
func (st *store) Save() {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.t != nil {
		return
	}
	st.t = time.AfterFunc(2*time.Second, func() {
		st.mu.Lock()
		st.t = nil
		st.mu.Unlock()
		st.Flush()
	})
}

// Flush writes immediately.
func (st *store) Flush() {
	s := st.get()
	b, _ := json.MarshalIndent(s, "", "  ")
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err == nil {
		if err := atomicWrite(st.path, b); err != nil && st.logf != nil {
			st.logf("save settings: %v", err)
		}
	}
}
