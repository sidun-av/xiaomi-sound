package eq

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func newTestFile(t *testing.T, channels int) *File {
	t.Helper()
	b := make([]byte, headerSize+Bands*recordSize)
	binary.LittleEndian.PutUint32(b[0:], uint32(len(b)))
	binary.LittleEndian.PutUint32(b[offChannels:], uint32(channels))
	binary.LittleEndian.PutUint32(b[offBands:], Bands)
	for i := 0; i < Bands; i++ {
		binary.LittleEndian.PutUint32(b[headerSize+i*recordSize:], uint32(i))
	}
	p := filepath.Join(t.TempDir(), "eq.bin")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return NewFile(p)
}

func TestFileRoundTripAllChannels(t *testing.T) {
	f := newTestFile(t, 2)
	want := [Bands]float64{1, -2, 3.5, 0, 0, 12, -12, 6, 0.25, -0.5}
	if err := f.Set(want); err != nil {
		t.Fatal(err)
	}
	got, err := f.Get()
	if err != nil {
		t.Fatal(err)
	}
	for i := range want {
		if math.Abs(got[i]-want[i]) > 1e-6 {
			t.Errorf("band %d: got %v want %v", i, got[i], want[i])
		}
	}
	// the second channel must carry the same gains
	b, _ := os.ReadFile(f.Path)
	for i := 0; i < Bands; i++ {
		v := math.Float32frombits(binary.LittleEndian.Uint32(b[headerSize+i*recordSize+8:]))
		if math.Abs(float64(v)-want[i]) > 1e-6 {
			t.Errorf("channel 1 band %d: %v", i, v)
		}
	}
}

func TestFileRejectsForeignHeader(t *testing.T) {
	f := newTestFile(t, 2)
	b, _ := os.ReadFile(f.Path)
	binary.LittleEndian.PutUint32(b[offBands:], 31)
	os.WriteFile(f.Path, b, 0o644)
	if err := f.Set([Bands]float64{}); err == nil {
		t.Fatal("Set must refuse a file that is not a 10-band Eq10 file")
	}
}

func TestValidate(t *testing.T) {
	if _, err := Validate(make([]float64, 9)); err == nil {
		t.Error("9 bands accepted")
	}
	if _, err := Validate([]float64{0, 0, 0, 0, 0, 0, 0, 0, 0, math.NaN()}); err == nil {
		t.Error("NaN accepted")
	}
	v, err := Validate([]float64{99, -99, 0, 0, 0, 0, 0, 0, 0, 0})
	if err != nil || v[0] != MaxDB || v[1] != MinDB {
		t.Errorf("clamp: %v %v", v, err)
	}
}

func TestCompensateFlatIsFlat(t *testing.T) {
	raw := Compensate([Bands]float64{})
	for i, v := range raw {
		if math.Abs(v) > 1e-9 {
			t.Errorf("band %d: %v", i, v)
		}
	}
	if PeakBoost(raw) > 1e-9 {
		t.Errorf("peak boost of a flat response: %v", PeakBoost(raw))
	}
}

// The model must reproduce smooth user curves at the band centres (the whole point of Compensate).
func TestCompensateReachesSmoothTargets(t *testing.T) {
	targets := map[string][Bands]float64{
		"bass":  {6, 5, 3, 1, 0, 0, 0, 0, 0, 0},
		"voice": {-3, -2, -1, 0, 2, 3, 3, 1, 0, -1},
		"loud":  {6, 4, 2, 0, -1, -1, 0, 2, 4, 6},
		"all+6": {6, 6, 6, 6, 6, 6, 6, 6, 6, 6},
		"all-6": {-6, -6, -6, -6, -6, -6, -6, -6, -6, -6},
	}
	for name, want := range targets {
		got := Response(Compensate(want))
		for i := range want {
			if math.Abs(got[i]-want[i]) > 0.35 {
				t.Errorf("%s band %d: want %.1f dB, model gives %.2f dB", name, i, want[i], got[i])
			}
		}
	}
}

func TestCompensateStaysInPluginRange(t *testing.T) {
	for _, user := range [][Bands]float64{
		{12, 12, 12, 12, 12, 12, 12, 12, 12, 12},
		{-12, -12, -12, -12, -12, -12, -12, -12, -12, -12},
		{12, -12, 12, -12, 12, -12, 12, -12, 12, -12},
		{0, 0, 0, -12, 0, 0, 0, 0, 0, 0},
		{0, 0, 0, 0, 0, 12, 0, 0, 0, 0},
	} {
		for i, v := range Compensate(user) {
			if math.IsNaN(v) || v < rawMinDB || v > rawMaxDB {
				t.Errorf("%v: band %d raw %v outside [%v, %v]", user, i, v, rawMinDB, rawMaxDB)
			}
		}
	}
}

// A lone boost must not turn into a wildly alternating pattern (regularisation).
func TestCompensateSingleBoostIsTame(t *testing.T) {
	raw := Compensate([Bands]float64{0, 0, 0, 0, 0, 8, 0, 0, 0, 0})
	if raw[5] < 8 || raw[5] > 13 {
		t.Errorf("centre band raw gain %.1f, expected a boost of 8..13 dB", raw[5])
	}
	for _, i := range []int{4, 6} {
		if raw[i] < -11 || raw[i] > 0 {
			t.Errorf("neighbour %d raw gain %.1f, expected a mild cut", i, raw[i])
		}
	}
	if got := Response(raw)[5]; math.Abs(got-8) > 0.6 {
		t.Errorf("response at the boosted band: %.2f dB", got)
	}
}

func TestPeakBoost(t *testing.T) {
	raw := Compensate([Bands]float64{6, 5, 3, 1, 0, 0, 0, 0, 0, 0})
	if p := PeakBoost(raw); p < 5.5 || p > 6.5 {
		t.Errorf("peak boost %.2f, want about 6", p)
	}
	if p := PeakBoost(Compensate([Bands]float64{-6, -6, -6, -6, -6, -6, -6, -6, -6, -6})); p != 0 {
		t.Errorf("a pure cut needs no headroom, got %.2f", p)
	}
}
