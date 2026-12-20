// Package led drives the speaker's 12-LED RGB ring (AW21036 over sysfs): pure effect functions,
// a ~30 fps engine with voice-phase overlays, and the sysfs output.
package led

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// N is the number of LEDs in the ring.
const N = 12

// RGB is an 8-bit colour.
type RGB struct{ R, G, B uint8 }

// Frame is one colour per LED, indexed by logical position (see Layout).
type Frame [N]RGB

func (c RGB) Hex() string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }

// ParseHex accepts "#rrggbb" or "rrggbb".
func ParseHex(s string) (RGB, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return RGB{}, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return RGB{}, false
	}
	return RGB{uint8(v >> 16), uint8(v >> 8), uint8(v)}, true
}

func clamp01(x float64) float64 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

func u8(x float64) uint8 {
	x = math.Round(x * 255)
	if x < 0 {
		return 0
	}
	if x > 255 {
		return 255
	}
	return uint8(x)
}

// Scale multiplies a colour by f (0..1) linearly.
func (c RGB) Scale(f float64) RGB {
	f = clamp01(f)
	return RGB{uint8(math.Round(float64(c.R) * f)), uint8(math.Round(float64(c.G) * f)), uint8(math.Round(float64(c.B) * f))}
}

// Mix blends a->b by t.
func Mix(a, b RGB, t float64) RGB {
	t = clamp01(t)
	m := func(x, y uint8) uint8 { return uint8(math.Round(float64(x)*(1-t) + float64(y)*t)) }
	return RGB{m(a.R, b.R), m(a.G, b.G), m(a.B, b.B)}
}

// Gamma maps a perceptual brightness 0..1 to PWM duty so fades look even.
func Gamma(x float64) float64 { return math.Pow(clamp01(x), 2.2) }

// HSV converts hue (0..1), saturation, value to RGB.
func HSV(h, s, v float64) RGB {
	h = h - math.Floor(h)
	i := int(h * 6)
	f := h*6 - float64(i)
	p, q, t := v*(1-s), v*(1-f*s), v*(1-(1-f)*s)
	var r, g, b float64
	switch i % 6 {
	case 0:
		r, g, b = v, t, p
	case 1:
		r, g, b = q, v, p
	case 2:
		r, g, b = p, v, t
	case 3:
		r, g, b = p, q, v
	case 4:
		r, g, b = t, p, v
	default:
		r, g, b = v, p, q
	}
	return RGB{u8(r), u8(g), u8(b)}
}

// ringDist is the circular distance between LED i and a (fractional) position p.
func ringDist(i int, p float64) float64 {
	d := math.Abs(float64(i) - math.Mod(p, N))
	if d > N/2 {
		d = N - d
	}
	return d
}

// ---- noise (deterministic, so effects are pure functions of time) ----

func hash(n uint32) float64 {
	n = (n << 13) ^ n
	n = n*(n*n*15731+789221) + 1376312589
	return float64(n&0x7fffffff) / float64(0x7fffffff)
}

// vnoise is 1-D value noise in [0,1] with smooth interpolation.
func vnoise(x float64, seed uint32) float64 {
	i := math.Floor(x)
	f := x - i
	f = f * f * (3 - 2*f)
	a := hash(uint32(int64(i)) + seed*7919)
	b := hash(uint32(int64(i)+1) + seed*7919)
	return a + (b-a)*f
}

// ---- effects ----

// EffectNames lists the supported effect names for led.set {mode:"effect"}.
var EffectNames = []string{"rainbow", "breathe", "fire", "candle", "music", "volume"}

// Rainbow is a slowly rotating colour wheel.
func Rainbow(t float64) Frame {
	var f Frame
	for i := range f {
		f[i] = HSV(float64(i)/N+t*0.08, 1, 1)
	}
	return f
}

// Breathe pulses the whole ring in one colour (4 s period).
func Breathe(t float64, c RGB) Frame {
	v := 0.5 - 0.5*math.Cos(2*math.Pi*t/4)
	v = 0.06 + 0.94*v
	var f Frame
	for i := range f {
		f[i] = c.Scale(Gamma(v))
	}
	return f
}

func heat(h float64) RGB {
	h = clamp01(h)
	return RGB{u8(h * 3), u8(h*3 - 1), u8((h*3 - 2) * 0.35)}
}

// Fire flickers each LED independently between deep red and yellow.
func Fire(t float64) Frame {
	var f Frame
	for i := range f {
		n := 0.6*vnoise(t*5+float64(i)*1.7, uint32(i)+1) + 0.4*vnoise(t*13+float64(i)*3.1, uint32(i)+101)
		f[i] = heat(0.25 + 0.7*n)
		f[i] = f[i].Scale(Gamma(0.35 + 0.65*n))
	}
	return f
}

// Candle is a warm amber glow with a gentle shared flicker.
func Candle(t float64) Frame {
	warm := RGB{255, 140, 30}
	common := vnoise(t*3, 77)
	var f Frame
	for i := range f {
		own := vnoise(t*7+float64(i)*2.3, uint32(i)+31)
		v := 0.45 + 0.35*common + 0.2*own
		f[i] = warm.Scale(Gamma(v))
	}
	return f
}

// Music draws a VU bar that grows from the centre of the strip towards both ends (like the stock
// firmware), coloured by bass/mid/treble energy.
// level and bands are 0..1 (already smoothed by the engine).
func Music(level float64, bands [3]float64, t float64) Frame {
	var f Frame
	// bass -> red, mid -> green, treble -> blue; normalise so the dominant band is at full value
	mx := math.Max(bands[0], math.Max(bands[1], bands[2])) + 1e-6
	base := RGB{u8(0.25 + 0.75*bands[0]/mx), u8(0.15 + 0.85*bands[1]/mx), u8(0.25 + 0.75*bands[2]/mx)}
	half := float64(N) / 2
	fill := clamp01(level) * half
	for i := range f {
		// 0 for the two middle LEDs, half-1 for the two ends
		d := math.Abs(float64(i)-(half-0.5)) - 0.5
		lit := clamp01(fill - d)
		// a faint resting glow so the ring never looks dead while music plays
		v := 0.04 + 0.96*lit
		f[i] = base.Scale(Gamma(v))
	}
	return f
}

// btFlashSeconds is how long the Bluetooth connect/disconnect animation runs.
const btFlashSeconds = 2.0

// BTFlash: connect = blue grows from the centre of the strip to both ends and pulses once;
// disconnect = the full blue strip shrinks into the centre and fades. since is seconds from the event.
func BTFlash(since float64, connected bool) Frame {
	var f Frame
	blue := RGB{20, 90, 255}
	for i := range f {
		// distance from the centre of the strip, 0 (middle pair) .. 1 (ends)
		d := (math.Abs(float64(i)-(float64(N)/2-0.5)) - 0.5) / (float64(N)/2 - 1)
		var v float64
		if connected {
			fill := clamp01(since / 0.6)
			v = clamp01((fill - d) * 4)
			if since > 0.6 {
				v *= 0.55 + 0.45*math.Cos((since-0.6)/(btFlashSeconds-0.6)*2*math.Pi)
			}
		} else {
			left := 1 - clamp01(since/1.2)
			v = clamp01((left - d) * 4)
			v *= 1 - clamp01((since-1.2)/(btFlashSeconds-1.2))
		}
		f[i] = blue.Scale(Gamma(v))
	}
	return f
}

// VolumeBar shows a volume level 0..100 as a bar growing from the centre of the strip to both ends.
func VolumeBar(vol int, c RGB) Frame {
	var f Frame
	// grows from the centre of the strip towards both ends, like the music bar
	half := float64(N) / 2
	fill := float64(vol) / 100 * half
	for i := range f {
		d := math.Abs(float64(i)-(half-0.5)) - 0.5 // 0 for the middle pair, half-1 for the ends
		lit := clamp01(fill - d)
		f[i] = c.Scale(Gamma(0.03 + 0.97*lit))
	}
	return f
}

// Solid fills the ring.
func Solid(c RGB) Frame {
	var f Frame
	for i := range f {
		f[i] = c
	}
	return f
}

// ---- voice phases ----

// WakeSweep is a white comet running once around the ring in 0.5 s, then a soft white glow.
func WakeSweep(since float64) Frame {
	const dur = 0.5
	var f Frame
	white := RGB{255, 255, 255}
	if since >= dur {
		return Solid(white.Scale(Gamma(0.18)))
	}
	head := since / dur * N
	for i := range f {
		// distance behind the head along the direction of travel
		behind := math.Mod(head-float64(i)+2*N, N)
		v := 0.0
		if behind < 4 || behind > N-0.6 {
			if behind > N-0.6 {
				behind = 0
			}
			v = 1 - behind/4
		}
		v = math.Max(v, 0.12*since/dur)
		f[i] = white.Scale(Gamma(v))
	}
	return f
}

// Listening is a steady blue ring that breathes gently.
func Listening(t float64) Frame {
	v := 0.6 + 0.4*math.Sin(2*math.Pi*t/1.6)
	return Solid(RGB{0, 90, 255}.Scale(Gamma(v)))
}

// Thinking is a violet comet rotating once per 1.2 s.
func Thinking(t float64) Frame {
	var f Frame
	head := math.Mod(t/1.2, 1) * N
	c := RGB{140, 60, 255}
	for i := range f {
		behind := math.Mod(head-float64(i)+2*N, N)
		v := 0.08
		if behind < 5 {
			v = math.Max(v, 1-behind/5)
		}
		f[i] = c.Scale(Gamma(v))
	}
	return f
}

// Speaking pulses cyan with the output level (0..1).
func Speaking(level float64) Frame {
	return Solid(RGB{30, 200, 255}.Scale(Gamma(0.2 + 0.8*clamp01(level*1.6))))
}

// ErrorBlink blinks red at 3 Hz.
func ErrorBlink(t float64) Frame {
	if math.Mod(t*3, 1) < 0.5 {
		return Solid(RGB{255, 0, 0})
	}
	return Frame{}
}
