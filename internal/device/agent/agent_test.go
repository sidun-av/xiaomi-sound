package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

func at(h, m int) time.Time { return time.Date(2026, 12, 18, h, m, 0, 0, time.UTC) }

func TestInNightAcrossMidnight(t *testing.T) {
	n := link.NightArgs{Enabled: true, Start: "22:15", Stop: "07:15"}
	for _, c := range []struct {
		h, m int
		want bool
	}{{22, 14, false}, {22, 15, true}, {23, 59, true}, {0, 0, true}, {7, 14, true}, {7, 15, false}, {12, 0, false}} {
		if got := inNight(n, at(c.h, c.m)); got != c.want {
			t.Errorf("%02d:%02d: got %v want %v", c.h, c.m, got, c.want)
		}
	}
}

func TestInNightSameDayAndDisabled(t *testing.T) {
	day := link.NightArgs{Enabled: true, Start: "13:00", Stop: "15:30"}
	if !inNight(day, at(14, 0)) || inNight(day, at(16, 0)) {
		t.Error("same-day window")
	}
	off := link.NightArgs{Enabled: false, Start: "00:00", Stop: "23:59"}
	if inNight(off, at(12, 0)) {
		t.Error("disabled window must never be active")
	}
	for _, bad := range []link.NightArgs{{Enabled: true, Start: "x", Stop: "07:00"}, {Enabled: true, Start: "22:00", Stop: "25:00"}, {Enabled: true, Start: "08:00", Stop: "08:00"}} {
		if inNight(bad, at(8, 0)) {
			t.Errorf("%+v must be inactive", bad)
		}
	}
}

func TestLoadSettingsDefaultsAndCorruption(t *testing.T) {
	dir := t.TempDir()
	s := loadSettings(filepath.Join(dir, "missing.json"))
	if s.Volume != DefaultVolume || len(s.Eq) != link.EqBands || s.Led.Mode != link.LedOff {
		t.Errorf("defaults: %+v", s)
	}
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte("{not json"), 0o644)
	if got := loadSettings(bad); got.Volume != DefaultVolume {
		t.Errorf("corrupt file must fall back to defaults: %+v", got)
	}
	odd := filepath.Join(dir, "odd.json")
	os.WriteFile(odd, []byte(`{"volume":400,"eq":[1,2,3],"muted":true}`), 0o644)
	got := loadSettings(odd)
	if got.Volume != DefaultVolume || len(got.Eq) != link.EqBands || !got.Muted {
		t.Errorf("out-of-range values must be repaired: %+v", got)
	}
}

func TestStoreFlushRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "state.json")
	want := defaultSettings()
	want.Volume, want.MicMuted, want.TZ = 42, true, "Europe/Berlin"
	st := &store{path: p, get: func() Settings { return want }}
	st.Flush()
	got := loadSettings(p)
	if got.Volume != 42 || !got.MicMuted || got.TZ != "Europe/Berlin" {
		t.Errorf("round trip: %+v", got)
	}
	if _, err := os.Stat(p + ".tmp"); err == nil {
		t.Error("temporary file left behind")
	}
}

func TestPickAmpPresetNames(t *testing.T) {
	if len(AmpPresets) != 3 {
		t.Fatalf("the ACM8625P has three firmware presets, got %d", len(AmpPresets))
	}
}
