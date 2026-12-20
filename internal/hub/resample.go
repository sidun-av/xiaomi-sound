package hub

import (
	"encoding/binary"
	"math"
)

// upsampler converts 16 kHz mono S16LE to 48 kHz stereo S16LE with a polyphase
// windowed-sinc low-pass (L=3, 16 taps per phase, cutoff 7.2 kHz).
type upsampler struct {
	h    [3][16]float64
	hist [16]float64
	odd  []byte // carry of an odd trailing byte
}

func newUpsampler() *upsampler {
	u := &upsampler{}
	const L, per = 3, 16
	const n = L * per
	fc := 7200.0 / 48000.0
	for k := 0; k < n; k++ {
		t := float64(k) - float64(n-1)/2
		s := 2 * fc
		if t != 0 {
			s = math.Sin(2*math.Pi*fc*t) / (math.Pi * t)
		}
		w := 0.42 - 0.5*math.Cos(2*math.Pi*float64(k)/float64(n-1)) + 0.08*math.Cos(4*math.Pi*float64(k)/float64(n-1)) // Blackman
		u.h[k%L][k/L] = s * w * L
	}
	return u
}

// process converts a chunk; output is 6x the input length in bytes.
func (u *upsampler) process(in []byte) []byte {
	if len(u.odd) > 0 {
		in = append(append([]byte(nil), u.odd...), in...)
		u.odd = nil
	}
	if len(in)%2 == 1 {
		u.odd = []byte{in[len(in)-1]}
		in = in[:len(in)-1]
	}
	out := make([]byte, 0, len(in)*6)
	for i := 0; i+1 < len(in); i += 2 {
		x := float64(int16(binary.LittleEndian.Uint16(in[i:])))
		copy(u.hist[1:], u.hist[:15])
		u.hist[0] = x
		for p := 0; p < 3; p++ {
			var y float64
			for j := 0; j < 16; j++ {
				y += u.h[p][j] * u.hist[j]
			}
			v := uint16(sat16(y))
			out = binary.LittleEndian.AppendUint16(out, v)
			out = binary.LittleEndian.AppendUint16(out, v)
		}
	}
	return out
}

func sat16(v float64) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(math.Round(v))
}
