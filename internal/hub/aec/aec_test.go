package aec

import (
	"math"
	"math/rand"
	"testing"
)

const rate = 16000

// roomIR is a synthetic echo path: 3 ms direct delay, then an exponentially
// decaying random tail of ~60 ms (RT60-ish), overall gain g.
func roomIR(rng *rand.Rand, g float64) []float64 {
	h := make([]float64, 1100)
	h[48] = 0.6
	for i := 60; i < len(h); i++ {
		h[i] = rng.NormFloat64() * 0.25 * math.Exp(-float64(i-60)/220)
	}
	for i := range h {
		h[i] *= g
	}
	return h
}

func conv(x, h []float64) []float64 {
	y := make([]float64, len(x))
	for i := range x {
		var s float64
		for k := 0; k < len(h) && k <= i; k++ {
			s += h[k] * x[i-k]
		}
		y[i] = s
	}
	return y
}

// speechLike is AR(2)-coloured noise with a syllable-rate on/off envelope.
func speechLike(rng *rand.Rand, n int, amp float64) []float64 {
	out := make([]float64, n)
	var y1, y2 float64
	for i := range out {
		e := rng.NormFloat64()
		y := 1.6*y1 - 0.8*y2 + e
		y2, y1 = y1, y
		env := 0.2 + 0.8*math.Max(0, math.Sin(2*math.Pi*4*float64(i)/rate))
		out[i] = y * env
	}
	normalize(out, amp)
	return out
}

func normalize(x []float64, rms float64) {
	var s float64
	for _, v := range x {
		s += v * v
	}
	k := rms / math.Sqrt(s/float64(len(x)))
	for i := range x {
		x[i] *= k
	}
}

func i16(x []float64) []int16 {
	o := make([]int16, len(x))
	for i, v := range x {
		o[i] = int16(math.Max(-32768, math.Min(32767, v)))
	}
	return o
}

// run feeds 20 ms frames like the hub does and returns the output aligned to the input.
func run(c *Canceller, mic, ref []int16) []float64 {
	out := make([]float64, len(mic))
	buf := make([]int16, 320)
	lat := c.Latency()
	for off := 0; off+320 <= len(mic); off += 320 {
		c.Process(mic[off:off+320], ref[off:off+320], buf)
		for i, v := range buf {
			j := off + i - lat
			if j >= 0 {
				out[j] = float64(v)
			}
		}
	}
	return out
}

func energy(x []float64, from, to int) float64 {
	var s float64
	for i := from; i < to; i++ {
		s += x[i] * x[i]
	}
	return s
}

func db(r float64) float64 { return 10 * math.Log10(r) }

func TestERLEWhiteNoise(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	n := 8 * rate
	x := make([]float64, n)
	for i := range x {
		x[i] = rng.NormFloat64()
	}
	normalize(x, 3000)
	echo := conv(x, roomIR(rng, 1))
	mic := make([]float64, n)
	for i := range mic {
		mic[i] = echo[i] + rng.NormFloat64()*3 // -60 dB noise floor
	}
	c := New(128, 16)
	out := run(c, i16(mic), i16(x))
	from, to := 6*rate, n-400
	erle := db(energy(mic, from, to) / energy(out, from, to))
	t.Logf("white noise: ERLE %.1f dB over the last 2 s", erle)
	if erle < 15 {
		t.Fatalf("ERLE %.1f dB < 15 dB", erle)
	}
}

func TestERLESpeechLike(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	n := 10 * rate
	x := speechLike(rng, n, 4000)
	echo := conv(x, roomIR(rng, 0.8))
	mic := make([]float64, n)
	for i := range mic {
		mic[i] = echo[i] + rng.NormFloat64()*3
	}
	c := New(128, 16)
	out := run(c, i16(mic), i16(x))
	from, to := 7*rate, n-400
	erle := db(energy(mic, from, to) / energy(out, from, to))
	t.Logf("speech-like far end: ERLE %.1f dB over the last 3 s", erle)
	if erle < 15 {
		t.Fatalf("ERLE %.1f dB < 15 dB", erle)
	}
}

// Near-end speech during far-end playback (double talk) must pass through while
// the echo stays cancelled.
func TestDoubleTalkKeepsNearEnd(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	n := 12 * rate
	x := speechLike(rng, n, 3000)
	echo := conv(x, roomIR(rng, 1))
	near := speechLike(rand.New(rand.NewSource(9)), n, 1500)
	for i := 0; i < 6*rate; i++ {
		near[i] = 0 // talker starts after the filter converged
	}
	mic := make([]float64, n)
	for i := range mic {
		mic[i] = echo[i] + near[i] + rng.NormFloat64()*3
	}
	c := New(128, 16)
	out := run(c, i16(mic), i16(x))
	from, to := 8*rate, n-400
	// residual = output - near-end; it must be well below the echo
	res := make([]float64, n)
	for i := range res {
		res[i] = out[i] - near[i]
	}
	erle := db(energy(echo, from, to) / energy(res, from, to))
	nearLoss := db(energy(near, from, to) / energy(out, from, to))
	t.Logf("double talk: echo suppressed %.1f dB, near-end level change %.1f dB", erle, -nearLoss)
	if erle < 10 {
		t.Fatalf("echo only %.1f dB down during double talk", erle)
	}
	if math.Abs(nearLoss) > 3 {
		t.Fatalf("near-end level changed by %.1f dB", nearLoss)
	}
}

func BenchmarkBlock(b *testing.B) {
	c := New(128, 16)
	rng := rand.New(rand.NewSource(1))
	mic := make([]int16, 320)
	ref := make([]int16, 320)
	for i := range mic {
		mic[i] = int16(rng.Intn(2000) - 1000)
		ref[i] = int16(rng.Intn(2000) - 1000)
	}
	out := make([]int16, 320)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.Process(mic, ref, out) // 20 ms of audio
	}
}
