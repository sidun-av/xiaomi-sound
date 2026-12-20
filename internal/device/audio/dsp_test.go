package audio

import (
	"encoding/binary"
	"math"
	"testing"
)

func rmsF(x []float64) float64 {
	var s float64
	for _, v := range x {
		s += v * v
	}
	return math.Sqrt(s / float64(len(x)))
}

func tone(f, amp float64, n int) []float64 {
	x := make([]float64, n)
	for i := range x {
		x[i] = amp * math.Sin(2*math.Pi*f*float64(i)/48000)
	}
	return x
}

func TestDecimateResponse(t *testing.T) {
	cases := []struct {
		f       float64
		wantMin float64 // dB relative to input
		wantMax float64
	}{
		{300, -0.5, 0.5},
		{1000, -0.5, 0.5},
		{5000, -0.5, 0.5},
		{6500, -1.5, 0.5},
		{9500, -200, -60},  // folds to 6.5 kHz without the filter
		{12000, -200, -70}, // folds to 4 kHz
		{15000, -200, -70}, // folds to 1 kHz
		{20000, -200, -70},
	}
	for _, c := range cases {
		d := NewDecimate3()
		in := tone(c.f, 0.5, 48000)
		out := d.Push(in, nil)
		if len(out) != 16000 {
			t.Fatalf("f=%v: want 16000 output samples, got %d", c.f, len(out))
		}
		out = out[2000:] // skip filter warm-up
		db := 20 * math.Log10(rmsF(out)/rmsF(in)+1e-12)
		if db < c.wantMin || db > c.wantMax {
			t.Errorf("f=%v: gain %.2f dB outside [%v, %v]", c.f, db, c.wantMin, c.wantMax)
		}
	}
}

func TestDecimateStreamingEqualsBlock(t *testing.T) {
	in := tone(1234, 0.3, 4800)
	a := NewDecimate3().Push(in, nil)
	d := NewDecimate3()
	var b []float64
	for i := 0; i < len(in); i += 97 { // odd chunking to exercise phase carry
		j := i + 97
		if j > len(in) {
			j = len(in)
		}
		b = d.Push(in[i:j], b)
	}
	if len(a) != len(b) {
		t.Fatalf("len %d vs %d", len(a), len(b))
	}
	for i := range a {
		if math.Abs(a[i]-b[i]) > 1e-12 {
			t.Fatalf("sample %d differs: %v vs %v", i, a[i], b[i])
		}
	}
}

// raw builds S32_LE 4-channel capture bytes.
func raw(n int, mic func(i int) float64, ref func(i int) float64) []byte {
	b := make([]byte, n*16)
	for i := 0; i < n; i++ {
		for ch := 0; ch < 4; ch++ {
			var v float64
			if ch < 3 {
				v = mic(i)
			} else {
				v = ref(i)
			}
			binary.LittleEndian.PutUint32(b[i*16+ch*4:], uint32(int32(v*2147483647)))
		}
	}
	return b
}

func TestMicProcessorChannels(t *testing.T) {
	p := NewMicProcessor()
	// mic = 1 kHz at -20 dB, ref = 2 kHz at -10 dB, 0.5 s
	b := raw(24000,
		func(i int) float64 { return 0.1 * math.Sin(2*math.Pi*1000*float64(i)/48000) },
		func(i int) float64 { return 0.316 * math.Sin(2*math.Pi*2000*float64(i)/48000) })
	out := p.Push(b, nil)
	if len(out) != 8000*2 {
		t.Fatalf("want 16000 interleaved samples, got %d", len(out))
	}
	out = out[4000:]
	mic := Level(out, 0, 2)
	ref := Level(out, 1, 2)
	wantMic := 0.1 / math.Sqrt2
	wantRef := 0.316 / math.Sqrt2
	if math.Abs(mic-wantMic)/wantMic > 0.05 {
		t.Errorf("mic rms %v want ~%v", mic, wantMic)
	}
	if math.Abs(ref-wantRef)/wantRef > 0.05 {
		t.Errorf("ref rms %v want ~%v", ref, wantRef)
	}
}

func TestMicProcessorRemovesDCAndHandlesPartialFrames(t *testing.T) {
	p := NewMicProcessor()
	b := raw(48000, func(i int) float64 { return 0.2 }, func(i int) float64 { return 0 })
	var out []int16
	// feed in awkward chunk sizes (not multiples of 16 bytes)
	for i := 0; i < len(b); i += 1001 {
		j := i + 1001
		if j > len(b) {
			j = len(b)
		}
		out = p.Push(b[i:j], out)
	}
	if n := len(out) / 2; n < 15990 || n > 16000 {
		t.Fatalf("expected ~16000 frames, got %d", n)
	}
	tail := out[len(out)-2000:]
	if l := Level(tail, 0, 2); l > 0.01 {
		t.Errorf("DC not removed from mic channel, level %v", l)
	}
}

func TestFramer(t *testing.T) {
	f := NewFramer(640)
	var frames int
	for i := 0; i < 10; i++ {
		f.Push(make([]int16, 300), func(fr []int16) {
			if len(fr) != 640 {
				t.Fatalf("frame len %d", len(fr))
			}
			frames++
		})
	}
	if frames != 4 { // 3000 / 640 = 4.69
		t.Errorf("frames=%d want 4", frames)
	}
}
