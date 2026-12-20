package led

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Layout maps logical ring positions (the order used by effects, led.set pixels and led.frame
// events) to AW21036 channel numbers. The 12 LEDs form a bar; the volume bar was seen to fill from
// right to left with identity mapping (2026-12-19), so channel 0 is the RIGHT end: logical 0 (left,
// the minimum of a level bar) is channel 11.
var Layout = [N]int{11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0}

// writeEpsilon is the largest per-channel difference (in frame units, 0..255) that is not worth an
// I2C write: two levels of what is actually lit, i.e. the frame difference scaled by the global
// current (a dim ring shows a given frame step as a much smaller step of light).
func writeEpsilon(gcc int) int {
	if gcc < 8 {
		gcc = 8
	}
	e := (2*255 + gcc - 1) / gcc
	if e < 2 {
		e = 2
	}
	return e
}

func colourDist(a, b RGB) int {
	d := func(x, y uint8) int {
		if x > y {
			return int(x - y)
		}
		return int(y - x)
	}
	return max(d(a.R, b.R), d(a.G, b.G), d(a.B, b.B))
}

// Output is the hardware sink.
type Output interface {
	SetPixel(idx int, c RGB) error
	SetGCC(v uint8) error
}

// Engine renders the user's LED state plus overlays at ~30 fps and writes only what changed.
type Engine struct {
	mu     sync.Mutex
	out    Output
	layout [N]int

	user       link.LedState
	phase      string
	phaseAt    time.Time
	volAt      time.Time
	vol        int
	micMuted   bool
	night      bool
	nightScale float64

	lvlTarget, lvl float64
	bandsTarget    [3]float64
	bands          [3]float64
	peak           float64
	loudSince      time.Time // level above musicFloor continuously since then (zero = silent)
	musicUntil     time.Time // music overlay stays on until then
	btAt           time.Time // last Bluetooth connect/disconnect
	btConnected    bool

	start    time.Time
	hw       [N]RGB // what is on the hardware (by channel)
	prevF    Frame  // frame rendered by the previous tick (to detect a settled picture)
	hwOK     bool
	gcc      int
	gccOK    bool
	shown    Frame // logical frame with brightness applied
	onFrame  func(frame [N]string)
	lastEmit time.Time
	emitted  Frame
	errLog   func(string, ...any)
}

// NewEngine creates an engine. onFrame (optional) receives the actually lit colours (#rrggbb per
// logical position), at most 10 times per second and only when they changed.
func NewEngine(out Output, onFrame func([N]string), errLog func(string, ...any)) *Engine {
	return &Engine{
		out: out, layout: Layout, onFrame: onFrame, errLog: errLog,
		user:       link.LedState{Mode: link.LedEffect, Effect: "breathe", Color: "#2060ff", Brightness: 120, ShowVoice: true, ShowVolume: true, ShowMusic: true, ShowBT: true},
		phase:      link.PhaseIdle,
		nightScale: 0.2,
		start:      time.Now(),
		peak:       0.02,
	}
}

// SetUser replaces the user's LED state (validated by the caller).
func (e *Engine) SetUser(s link.LedState) {
	e.mu.Lock()
	e.user = s
	e.mu.Unlock()
}

func (e *Engine) User() link.LedState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.user
}

// SetPhase switches the voice phase overlay.
func (e *Engine) SetPhase(p string) {
	e.mu.Lock()
	if p != e.phase {
		e.phase = p
		e.phaseAt = time.Now()
	}
	e.mu.Unlock()
}

func (e *Engine) Phase() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.phase
}

// ShowVolume flashes the volume bar (if the user enabled show_volume).
func (e *Engine) ShowVolume(v int) {
	e.mu.Lock()
	e.vol, e.volAt = v, time.Now()
	e.mu.Unlock()
}

// BTEvent flashes the Bluetooth connect / disconnect animation (if the user enabled show_bt).
func (e *Engine) BTEvent(connected bool) {
	e.mu.Lock()
	e.btAt, e.btConnected = time.Now(), connected
	e.mu.Unlock()
}

// Music overlay gate: the playback reference is digital silence when nothing plays; a source that
// streams near-silence (a paused Bluetooth source) stays below the floor.
const (
	musicFloor = 0.0006                 // RMS of the playback reference, about -64 dBFS
	musicStart = 250 * time.Millisecond // that long above the floor turns the overlay on
	musicHold  = 2500 * time.Millisecond
)

func (e *Engine) SetMicMuted(m bool) { e.mu.Lock(); e.micMuted = m; e.mu.Unlock() }
func (e *Engine) SetNight(n bool)    { e.mu.Lock(); e.night = n; e.mu.Unlock() }

// SetLevel feeds the audio level (RMS 0..1) and three band energies for music/speaking effects.
func (e *Engine) SetLevel(level float64, bands [3]float64) {
	e.mu.Lock()
	e.lvlTarget, e.bandsTarget = level, bands
	e.mu.Unlock()
}

// Frame returns the last rendered frame with brightness applied (logical order).
func (e *Engine) Frame() Frame {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.shown
}

func ease(cur, target, up, down float64) float64 {
	if target > cur {
		return cur + (target-cur)*up
	}
	return cur + (target-cur)*down
}

// render builds the logical frame and the global current for time now. Caller holds e.mu.
func (e *Engine) render(now time.Time) (Frame, int) {
	t := now.Sub(e.start).Seconds()
	u := e.user

	// level smoothing + slow automatic gain so quiet and loud music both fill the ring
	e.lvl = ease(e.lvl, e.lvlTarget, 0.6, 0.12)
	for i := range e.bands {
		e.bands[i] = ease(e.bands[i], e.bandsTarget[i], 0.5, 0.15)
	}
	e.peak = e.peak * (1 - 1/(30*8.0))
	if e.lvlTarget > e.peak {
		e.peak = e.lvlTarget
	}
	if e.peak < 0.02 {
		e.peak = 0.02
	}
	normLvl := clamp01(e.lvl / e.peak)
	if e.lvlTarget > musicFloor {
		if e.loudSince.IsZero() {
			e.loudSince = now
		}
		if now.Sub(e.loudSince) >= musicStart {
			e.musicUntil = now.Add(musicHold)
		}
	} else {
		e.loudSince = time.Time{}
	}

	col, ok := ParseHex(u.Color)
	if !ok {
		col = RGB{255, 255, 255}
	}
	gcc := u.Brightness
	if gcc < 0 {
		gcc = 0
	}
	if gcc > 255 {
		gcc = 255
	}

	var f Frame
	switch u.Mode {
	case link.LedSolid:
		f = Solid(col)
	case link.LedEffect:
		switch u.Effect {
		case "rainbow":
			f = Rainbow(t)
		case "breathe":
			f = Breathe(t, col)
		case "fire":
			f = Fire(t)
		case "candle":
			f = Candle(t)
		case "music":
			f = Music(normLvl, e.bands, t)
		case "volume":
			f = VolumeBar(e.vol, col)
		default:
			f = Breathe(t, col)
		}
	case link.LedPixels:
		for i := 0; i < N && i < len(u.Leds); i++ {
			if c, ok := ParseHex(u.Leds[i]); ok {
				f[i] = c
			}
		}
	default: // off
		gcc = 0
	}

	boost := func(min int) {
		if gcc < min {
			gcc = min
		}
	}
	// stock-like: whatever plays lights the ring, unless the user already picked a music-reactive effect
	if u.ShowMusic && now.Before(e.musicUntil) && !(u.Mode == link.LedEffect && u.Effect == "music") {
		f = Music(normLvl, e.bands, t)
		boost(110)
	}
	if u.ShowBT && !e.btAt.IsZero() {
		if since := now.Sub(e.btAt).Seconds(); since < btFlashSeconds {
			f = BTFlash(since, e.btConnected)
			boost(140)
		}
	}
	if u.ShowVolume && !e.volAt.IsZero() && now.Sub(e.volAt) < 1500*time.Millisecond {
		f = VolumeBar(e.vol, RGB{255, 255, 255})
		boost(110)
	}
	if u.ShowVoice && e.phase != link.PhaseIdle && e.phase != "" {
		since := now.Sub(e.phaseAt).Seconds()
		switch e.phase {
		case link.PhaseWake:
			f = WakeSweep(since)
		case link.PhaseListening:
			f = Listening(since)
		case link.PhaseThinking:
			f = Thinking(since)
		case link.PhaseSpeaking:
			f = Speaking(normLvl)
		case link.PhaseError:
			if since > 2.5 { // auto-expire: back to the user's lighting
				e.phase = link.PhaseIdle
			} else {
				f = ErrorBlink(since)
			}
		}
		if e.phase != link.PhaseIdle {
			boost(140)
		}
	}
	if e.micMuted {
		// the two middle LEDs, like the stock firmware's mic-off indicator
		f[N/2-1], f[N/2] = RGB{255, 0, 0}, RGB{255, 0, 0}
		boost(60)
	}
	if e.night {
		gcc = int(float64(gcc)*e.nightScale + 0.5)
	}
	return f, gcc
}

// Tick renders one frame and writes the differences to the hardware. Exposed for tests.
func (e *Engine) Tick(now time.Time) {
	e.mu.Lock()
	f, gcc := e.render(now)
	layout := e.layout
	// frame as lit: apply the global current to the colours (what is actually seen)
	var shown Frame
	for i, c := range f {
		shown[i] = c.Scale(float64(gcc) / 255)
	}
	e.shown = shown
	// Every sysfs write is an I2C transfer (about 1 ms of kernel time): a moving effect would cost a
	// third of a core at 30 fps. Differences below writeEpsilon are invisible, so skip them while the
	// picture is still moving and flush the exact values as soon as it settles.
	settled := f == e.prevF
	eps := writeEpsilon(gcc)
	e.prevF = f
	var writes []int
	for i := 0; i < N; i++ {
		cur := e.hw[layout[i]]
		if !e.hwOK || (cur != f[i] && (settled || colourDist(cur, f[i]) >= eps)) {
			writes = append(writes, i)
		}
	}
	setGCC := !e.gccOK || e.gcc != gcc
	hw := e.hw
	e.mu.Unlock()

	// hardware I/O outside the lock
	failed := false
	if setGCC {
		if err := e.out.SetGCC(uint8(gcc)); err != nil {
			failed = true
			e.logf("led gcc: %v", err)
		}
	}
	for _, i := range writes {
		if err := e.out.SetPixel(layout[i], f[i]); err != nil {
			failed = true
			e.logf("led pixel: %v", err)
			break
		}
		hw[layout[i]] = f[i]
	}
	e.mu.Lock()
	if !failed {
		e.hw = hw
		e.hwOK = true
		if setGCC {
			e.gcc, e.gccOK = gcc, true
		}
	} else {
		e.hwOK, e.gccOK = false, false // rewrite everything next time
	}
	emit := e.onFrame != nil && shown != e.emitted && now.Sub(e.lastEmit) >= 100*time.Millisecond
	if emit {
		e.emitted, e.lastEmit = shown, now
	}
	e.mu.Unlock()
	if emit {
		var s [N]string
		for i, c := range shown {
			s[i] = c.Hex()
		}
		e.onFrame(s)
	}
}

func (e *Engine) logf(f string, a ...any) {
	if e.errLog != nil {
		e.errLog(f, a...)
	}
}

// Run ticks at ~30 fps until ctx is done.
func (e *Engine) Run(ctx context.Context) {
	tk := time.NewTicker(33 * time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tk.C:
			e.Tick(now)
		}
	}
}

// Sysfs is the real AW21036 output.
type Sysfs struct {
	rgb, gcc *os.File
}

const (
	SysfsDir = "/sys/devices/i2c-2/2-0034"
)

func OpenSysfs(dir string) (*Sysfs, error) {
	rgb, err := os.OpenFile(dir+"/led_rgb", os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	gcc, err := os.OpenFile(dir+"/led_gcc", os.O_WRONLY, 0)
	if err != nil {
		rgb.Close()
		return nil, err
	}
	return &Sysfs{rgb: rgb, gcc: gcc}, nil
}

func (s *Sysfs) SetPixel(idx int, c RGB) error {
	_, err := s.rgb.WriteString(fmt.Sprintf("%d 0x%02x%02x%02x\n", idx, c.B, c.G, c.R))
	return err
}

func (s *Sysfs) SetGCC(v uint8) error {
	_, err := s.gcc.WriteString(fmt.Sprintf("0x%02x\n", v))
	return err
}

func (s *Sysfs) Close() {
	s.rgb.Close()
	s.gcc.Close()
}
