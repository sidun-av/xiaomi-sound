// Package audio holds the speaker's audio plumbing: microphone capture and conversion,
// playback streams, ducking and the single master volume.
package audio

import (
	"math"
)

// Capture format of the Capture ALSA pcm: 48 kHz, S32_LE, 4 channels (0-2 mics, 3 = playback reference).
const (
	CaptureRate     = 48000
	CaptureChannels = 4
	captureFrameLen = CaptureChannels * 4 // bytes per interleaved frame
)

// Decimate3 is a streaming 3:1 decimator (48 kHz -> 16 kHz) with a Kaiser-windowed-sinc
// anti-alias low-pass (pass edge 7 kHz, stop edge 9 kHz, > 70 dB rejection).
type Decimate3 struct {
	taps  []float64
	hist  []float64 // circular, len == len(taps)
	pos   int
	phase int
}

const decTaps = 127

// kaiser window helper
func bessel0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 50; k++ {
		term *= (x / 2) / float64(k)
		sum += term * term
	}
	return sum
}

// lowpassTaps designs a linear-phase low-pass FIR; fc is the -6 dB cut-off in cycles/sample.
func lowpassTaps(n int, fc, beta float64) []float64 {
	t := make([]float64, n)
	m := float64(n - 1)
	var sum float64
	for i := range t {
		x := float64(i) - m/2
		var h float64
		if x == 0 {
			h = 2 * fc
		} else {
			h = math.Sin(2*math.Pi*fc*x) / (math.Pi * x)
		}
		r := 2*float64(i)/m - 1
		w := bessel0(beta*math.Sqrt(1-r*r)) / bessel0(beta)
		t[i] = h * w
		sum += t[i]
	}
	for i := range t {
		t[i] /= sum // unity DC gain
	}
	return t
}

// NewDecimate3 returns a 48k -> 16k decimator.
func NewDecimate3() *Decimate3 {
	return &Decimate3{taps: lowpassTaps(decTaps, 8000.0/48000.0, 8.0), hist: make([]float64, decTaps)}
}

// Push feeds input samples (48 kHz) and appends the decimated output (16 kHz) to out.
func (d *Decimate3) Push(in []float64, out []float64) []float64 {
	n := len(d.taps)
	for _, x := range in {
		d.hist[d.pos] = x
		d.pos++
		if d.pos == n {
			d.pos = 0
		}
		d.phase++
		if d.phase < 3 {
			continue
		}
		d.phase = 0
		// newest sample is at pos-1; taps[0] multiplies the newest (symmetric filter, order is irrelevant)
		var acc float64
		idx := d.pos
		for _, c := range d.taps {
			idx--
			if idx < 0 {
				idx = n - 1
			}
			acc += c * d.hist[idx]
		}
		out = append(out, acc)
	}
	return out
}

// dcBlock is a one-pole DC blocker (fc about 20 Hz at 48 kHz).
type dcBlock struct{ x1, y1 float64 }

const dcR = 0.9974

func (b *dcBlock) step(x float64) float64 {
	y := x - b.x1 + dcR*b.y1
	b.x1, b.y1 = x, y
	return y
}

// MicMode selects how the three microphones are combined into the single "mic" channel.
type MicMode int

const (
	MicAvg  MicMode = iota // arithmetic mean of ch0..2 (default)
	MicBest                // the channel with the highest recent energy
	MicCh0
	MicCh1
	MicCh2
)

// MicProcessor turns raw 4 ch S32_LE @48 kHz capture bytes into 16 kHz S16 [mic, ref] pairs.
type MicProcessor struct {
	Mode MicMode
	Gain float64 // linear gain applied to the mic channel (ref is left untouched)

	dcMic, dcRef dcBlock
	decMic       *Decimate3
	decRef       *Decimate3
	mics         [3]dcBlock
	energy       [3]float64
	bufMic       []float64
	bufRef       []float64
	outMic       []float64
	outRef       []float64
	carry        []byte // partial frame between Push calls
}

func NewMicProcessor() *MicProcessor {
	return &MicProcessor{Mode: MicAvg, Gain: 1, decMic: NewDecimate3(), decRef: NewDecimate3()}
}

func s32(b []byte) float64 {
	return float64(int32(uint32(b[0])|uint32(b[1])<<8|uint32(b[2])<<16|uint32(b[3])<<24)) / 2147483648.0
}

func sat16(x float64) int16 {
	v := math.Round(x * 32767)
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}

// Push consumes raw capture bytes (any length) and appends 16 kHz interleaved [mic, ref] int16 to out.
func (p *MicProcessor) Push(raw []byte, out []int16) []int16 {
	if len(p.carry) > 0 {
		raw = append(p.carry, raw...)
		p.carry = nil
	}
	nf := len(raw) / captureFrameLen
	if rem := len(raw) - nf*captureFrameLen; rem > 0 {
		p.carry = append(p.carry[:0], raw[nf*captureFrameLen:]...)
	}
	p.bufMic = p.bufMic[:0]
	p.bufRef = p.bufRef[:0]
	for i := 0; i < nf; i++ {
		f := raw[i*captureFrameLen:]
		var c [3]float64
		for k := 0; k < 3; k++ {
			c[k] = p.mics[k].step(s32(f[k*4:]))
		}
		var m float64
		switch p.Mode {
		case MicBest:
			best := 0
			for k := 1; k < 3; k++ {
				if p.energy[k] > p.energy[best] {
					best = k
				}
			}
			m = c[best]
		case MicCh0:
			m = c[0]
		case MicCh1:
			m = c[1]
		case MicCh2:
			m = c[2]
		default:
			m = (c[0] + c[1] + c[2]) / 3
		}
		for k := 0; k < 3; k++ {
			p.energy[k] += (c[k]*c[k] - p.energy[k]) * 0.0005 // ~40 ms time constant
		}
		p.bufMic = append(p.bufMic, m*p.Gain)
		p.bufRef = append(p.bufRef, s32(f[12:]))
	}
	p.outMic = p.decMic.Push(p.bufMic, p.outMic[:0])
	p.outRef = p.decRef.Push(p.bufRef, p.outRef[:0])
	n := len(p.outMic)
	if len(p.outRef) < n {
		n = len(p.outRef)
	}
	for i := 0; i < n; i++ {
		out = append(out, sat16(p.outMic[i]), sat16(p.outRef[i]))
	}
	return out
}

// Framer slices a continuous int16 stream into fixed-size frames.
type Framer struct {
	size int // samples per frame (interleaved)
	buf  []int16
}

func NewFramer(samples int) *Framer { return &Framer{size: samples} }

// Push appends samples and calls emit for every complete frame; the frame slice is only valid during the call.
func (f *Framer) Push(s []int16, emit func(frame []int16)) {
	f.buf = append(f.buf, s...)
	for len(f.buf) >= f.size {
		emit(f.buf[:f.size])
		f.buf = append(f.buf[:0], f.buf[f.size:]...)
	}
}

// Level returns the RMS of interleaved samples at channel offset ch (stride) as 0..1.
func Level(s []int16, ch, stride int) float64 {
	var sum float64
	n := 0
	for i := ch; i < len(s); i += stride {
		v := float64(s[i]) / 32768
		sum += v * v
		n++
	}
	if n == 0 {
		return 0
	}
	return math.Sqrt(sum / float64(n))
}
