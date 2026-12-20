package hub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// EQ preset ids (API, settings) — see SPEC v1.1. HA shows PresetLabels.
const (
	PresetFlat   = "flat"
	PresetBass   = "bass"
	PresetVoice  = "voice"
	PresetNight  = "night"
	PresetCustom = "custom"
)

// PresetNames are the ids in display order.
var PresetNames = []string{PresetFlat, PresetBass, PresetVoice, PresetNight, PresetCustom}

// PresetLabels are the Russian names Home Assistant shows for each id.
var PresetLabels = map[string]string{PresetFlat: "Ровно", PresetBass: "Бас", PresetVoice: "Голос", PresetNight: "Ночь", PresetCustom: "Свой"}

// presetLabelList is PresetLabels in PresetNames order (HA select options).
func presetLabelList() []string {
	out := make([]string, len(PresetNames))
	for i, id := range PresetNames {
		out[i] = PresetLabels[id]
	}
	return out
}

// presetID accepts an id or a Russian label and returns the id ("" if unknown).
func presetID(v string) string {
	for _, id := range PresetNames {
		if v == id || v == PresetLabels[id] {
			return id
		}
	}
	return ""
}

// Built-in curves, 31 Hz … 16 kHz.
var builtinPresets = map[string][]float64{
	PresetFlat:  {0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	PresetBass:  {6, 5, 3.5, 1.5, 0, 0, 0, 0, 0.5, 1},
	PresetVoice: {-3, -2, -1, 0, 1.5, 3, 3.5, 2.5, 0.5, -1},
	PresetNight: {-6, -4.5, -3, -1, 0, 1, 1.5, 0.5, -1.5, -3},
}

// Settings are the hub's persisted user settings (DATA_DIR/settings.json).
type Settings struct {
	EqPreset  string         `json:"eq_preset"`
	EqCustom  []float64      `json:"eq_custom"`
	LastColor string         `json:"last_color"` // colour to restore when the light is turned on
	LastLed   *link.LedState `json:"last_led,omitempty"`
	Voice     bool           `json:"voice"` // stream the mic to HA (wake word on HA)
	AEC       *bool          `json:"aec,omitempty"`
}

// Store persists Settings as JSON.
type Store struct {
	path string
	mu   sync.Mutex
	s    Settings
}

// OpenStore loads dir/settings.json (missing file = defaults).
func OpenStore(dir string) (*Store, error) {
	st := &Store{path: filepath.Join(dir, "settings.json")}
	st.s = Settings{EqPreset: PresetFlat, EqCustom: make([]float64, link.EqBands), LastColor: "#ffffff", Voice: true}
	if dir == "" {
		st.path = ""
		return st, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(st.path)
	if err == nil {
		if err := json.Unmarshal(b, &st.s); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if len(st.s.EqCustom) != link.EqBands {
		st.s.EqCustom = make([]float64, link.EqBands)
	}
	if id := presetID(st.s.EqPreset); id != "" { // settings saved before ids were introduced
		st.s.EqPreset = id
	}
	if !validPreset(st.s.EqPreset) {
		st.s.EqPreset = PresetFlat
	}
	return st, nil
}

func validPreset(n string) bool {
	for _, p := range PresetNames {
		if p == n {
			return true
		}
	}
	return false
}

// Get returns a copy.
func (st *Store) Get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.s
	s.EqCustom = append([]float64(nil), st.s.EqCustom...)
	return s
}

// Update applies fn and saves atomically.
func (st *Store) Update(fn func(*Settings)) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	fn(&st.s)
	if st.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(st.s, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}

// PresetBands returns the curve of a preset (Свой = the saved custom curve).
func (st *Store) PresetBands(name string) ([]float64, bool) {
	if name == PresetCustom {
		return st.Get().EqCustom, true
	}
	b, ok := builtinPresets[name]
	return append([]float64(nil), b...), ok
}
