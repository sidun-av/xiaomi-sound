package audio

import (
	"math"
	"testing"
)

// ctlDB is the dB the softvol controls apply (measured on the speaker, docs/device-notes.md).
func masterCtlDB(v int) float64 { return float64(v)*60/255 - 60 }
func preCtlDB(v int) float64    { return float64(v)*0.5 - 30 }
func duckCtlDB(v int) float64   { return float64(v)*40/81 - 40 }

func TestMasterCurveAnchors(t *testing.T) {
	if MasterCtlValue(0) != 0 {
		t.Error("level 0 must be mute (control value 0)")
	}
	if MasterCtlValue(100) != 255 || MasterDB(100) != 0 {
		t.Errorf("level 100: ctl %d dB %v", MasterCtlValue(100), MasterDB(100))
	}
	// the curve is documented to match the stock Xiaomi table: -19 dB at 52, -6 dB at 76
	for _, c := range []struct {
		level int
		dB    float64
	}{{52, -19}, {76, -6}} {
		if got := MasterDB(c.level); math.Abs(got-c.dB) > 1.5 {
			t.Errorf("level %d: %.1f dB, want about %.0f", c.level, got, c.dB)
		}
	}
}

func TestMasterMonotonicAndAccurate(t *testing.T) {
	prev := 0
	for l := 1; l <= 100; l++ {
		v := MasterCtlValue(l)
		if v < prev {
			t.Fatalf("level %d -> %d is below level %d -> %d", l, v, l-1, prev)
		}
		prev = v
		if v < 1 || v > 255 {
			t.Fatalf("level %d -> ctl %d out of range", l, v)
		}
		if err := math.Abs(masterCtlDB(v) - MasterDB(l)); err > 0.13 {
			t.Errorf("level %d: control gives %.2f dB, wanted %.2f", l, masterCtlDB(v), MasterDB(l))
		}
	}
}

func TestPreCtl(t *testing.T) {
	if PreCtlValue(0) != 60 || PreCtlValue(5) != 60 {
		t.Errorf("0 dB: %d / %d", PreCtlValue(0), PreCtlValue(5))
	}
	// control value 0 is MUTE for these softvols (measured): the floor must be 1
	if PreCtlValue(-30) != 1 || PreCtlValue(-99) != 1 {
		t.Errorf("-30 dB: %d / %d", PreCtlValue(-30), PreCtlValue(-99))
	}
	for _, db := range []float64{-0.4, -1, -4.2, -6, -12.7} {
		if err := math.Abs(preCtlDB(PreCtlValue(db)) - db); err > 0.26 {
			t.Errorf("%.1f dB -> control gives %.2f dB", db, preCtlDB(PreCtlValue(db)))
		}
	}
}

func TestDuckCtl(t *testing.T) {
	if DuckCtlValue(1) != 81 || DuckCtlValue(2) != 81 {
		t.Errorf("not ducked: %d / %d", DuckCtlValue(1), DuckCtlValue(2))
	}
	// about 70 % lower amplitude = factor 0.3
	v := DuckCtlValue(0.3)
	if got, want := duckCtlDB(v), 20*math.Log10(0.3); math.Abs(got-want) > 0.3 {
		t.Errorf("factor 0.3: %.2f dB, want %.2f", got, want)
	}
	if DuckCtlValue(0) != 1 {
		t.Errorf("factor 0 must bottom out at the quietest non-mute value, got %d", DuckCtlValue(0))
	}
}
