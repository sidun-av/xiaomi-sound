package led

import (
	"testing"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

func TestHexRoundTrip(t *testing.T) {
	c, ok := ParseHex("#ff8000")
	if !ok || c != (RGB{255, 128, 0}) || c.Hex() != "#ff8000" {
		t.Fatalf("%v %v %s", c, ok, c.Hex())
	}
	if _, ok := ParseHex("#12"); ok {
		t.Fatal("accepted short colour")
	}
}

func TestHSV(t *testing.T) {
	if c := HSV(0, 1, 1); c != (RGB{255, 0, 0}) {
		t.Errorf("red: %v", c)
	}
	if c := HSV(1.0/3, 1, 1); c.G != 255 || c.R != 0 || c.B != 0 {
		t.Errorf("green: %v", c)
	}
	if c := HSV(0.5, 0, 1); c != (RGB{255, 255, 255}) {
		t.Errorf("white: %v", c)
	}
}

func TestRainbowIsDistinctAndRotates(t *testing.T) {
	a, b := Rainbow(0), Rainbow(5)
	seen := map[RGB]bool{}
	for _, c := range a {
		seen[c] = true
	}
	if len(seen) != N {
		t.Errorf("rainbow should have %d distinct colours, has %d", N, len(seen))
	}
	if a == b {
		t.Error("rainbow does not move")
	}
}

func TestBreatheRange(t *testing.T) {
	c := RGB{200, 100, 50}
	var lo, hi uint8 = 255, 0
	for i := 0; i < 400; i++ {
		f := Breathe(float64(i)*0.01, c)
		if f[0] != f[11] {
			t.Fatal("breathe must be uniform")
		}
		if f[0].R < lo {
			lo = f[0].R
		}
		if f[0].R > hi {
			hi = f[0].R
		}
	}
	if hi < 190 || lo > 20 {
		t.Errorf("breathe range lo=%d hi=%d", lo, hi)
	}
}

func TestFireCandleDeterministicAndBounded(t *testing.T) {
	if Fire(1.234) != Fire(1.234) || Candle(2.5) != Candle(2.5) {
		t.Fatal("effects must be pure")
	}
	if Fire(1.0) == Fire(1.5) {
		t.Error("fire is static")
	}
	f := Fire(3)
	for _, c := range f {
		if c.R < c.G || c.G < c.B { // heat palette: red >= green >= blue
			t.Errorf("fire palette order violated: %v", c)
		}
	}
	for _, c := range Candle(4) {
		if c.R <= c.G || c.G <= c.B {
			t.Errorf("candle should be warm: %v", c)
		}
	}
}

func TestVolumeBar(t *testing.T) {
	c := RGB{255, 255, 255}
	f := VolumeBar(50, c)
	lit := 0
	for i := range f {
		if f[i].R > 200 {
			lit++
		}
	}
	if lit != 6 {
		t.Errorf("50%% should light 6 of 12 LEDs, lit %d", lit)
	}
	if f[0].R > 20 || f[11].R > 20 || f[5].R < 200 || f[6].R < 200 {
		t.Errorf("50%% grows from the centre: ends %v %v, middle %v %v", f[0], f[11], f[5], f[6])
	}
	for i := 0; i < N/2; i++ {
		if f[i] != f[N-1-i] {
			t.Errorf("not symmetric at %d", i)
		}
	}
	if full := VolumeBar(100, c); full[11].R != 255 {
		t.Errorf("100%% must light all: %v", full[11])
	}
	if zero := VolumeBar(0, c); zero[0].R > 20 {
		t.Errorf("0%% must be dark: %v", zero[0])
	}
}

func TestMusicFillsWithLevel(t *testing.T) {
	quiet := Music(0.1, [3]float64{0.1, 0.1, 0.1}, 0)
	loud := Music(1, [3]float64{1, 0.2, 0.1}, 0)
	sum := func(f Frame) (s int) {
		for _, c := range f {
			s += int(c.R) + int(c.G) + int(c.B)
		}
		return
	}
	if sum(loud) <= sum(quiet)*3 {
		t.Errorf("loud %d should be much brighter than quiet %d", sum(loud), sum(quiet))
	}
	if loud[0].R <= loud[0].B { // bass dominant -> red-ish
		t.Errorf("bass-heavy music should be red: %v", loud[0])
	}
	// grows from the centre, symmetric: half level lights the middle, not the ends
	mid := Music(0.5, [3]float64{1, 1, 1}, 0)
	for i := 0; i < N/2; i++ {
		if mid[i] != mid[N-1-i] {
			t.Fatalf("not symmetric at %d: %v vs %v", i, mid[i], mid[N-1-i])
		}
	}
	if sum(Frame{mid[N/2]}) <= sum(Frame{mid[0]})*3 {
		t.Errorf("centre %v should be lit, ends %v dark", mid[N/2], mid[0])
	}
}

func TestVoicePhases(t *testing.T) {
	// wake sweep starts dark-ish and ends as a faint white glow
	if w := WakeSweep(0.25); w == (Frame{}) {
		t.Error("wake sweep empty mid-way")
	}
	end := WakeSweep(1)
	if end[0] != end[5] || end[0].R == 0 {
		t.Errorf("wake end glow: %v", end[0])
	}
	if l := Listening(0.4); l[0].B < l[0].R {
		t.Errorf("listening must be blue: %v", l[0])
	}
	if Thinking(0) == Thinking(0.3) {
		t.Error("thinking must rotate")
	}
	if Speaking(0) == Speaking(1) {
		t.Error("speaking must follow level")
	}
	on, off := ErrorBlink(0.05), ErrorBlink(0.25)
	if on[0] != (RGB{255, 0, 0}) || off[0] != (RGB{}) {
		t.Errorf("error blink: %v %v", on[0], off[0])
	}
}

type fakeOut struct {
	pixels map[int]RGB
	writes int
	gcc    uint8
	gccW   int
}

func newFake() *fakeOut { return &fakeOut{pixels: map[int]RGB{}} }

// SetPixel receives a channel number; the fake records it by logical position (inverse of Layout)
// so the tests read in the same order as effects and led.set pixels.
func (f *fakeOut) SetPixel(ch int, c RGB) error {
	for pos, x := range Layout {
		if x == ch {
			f.pixels[pos] = c
		}
	}
	f.writes++
	return nil
}
func (f *fakeOut) SetGCC(v uint8) error { f.gcc = v; f.gccW++; return nil }

func TestEngineWritesOnlyChanges(t *testing.T) {
	out := newFake()
	e := NewEngine(out, nil, nil)
	e.SetUser(link.LedState{Mode: link.LedSolid, Color: "#00ff00", Brightness: 200})
	now := time.Now()
	e.Tick(now)
	if out.writes != N || out.gcc != 200 {
		t.Fatalf("first tick: writes=%d gcc=%d", out.writes, out.gcc)
	}
	e.Tick(now.Add(33 * time.Millisecond))
	if out.writes != N || out.gccW != 1 {
		t.Fatalf("static frame must not be rewritten: writes=%d gccW=%d", out.writes, out.gccW)
	}
	// change a single pixel in pixels mode
	leds := make([]string, N)
	for i := range leds {
		leds[i] = "#00ff00"
	}
	leds[3] = "#ff0000"
	e.SetUser(link.LedState{Mode: link.LedPixels, Leds: leds, Brightness: 200})
	e.Tick(now.Add(66 * time.Millisecond))
	if out.writes != N+1 || out.pixels[3] != (RGB{255, 0, 0}) {
		t.Fatalf("expected exactly one changed LED written: writes=%d p3=%v", out.writes, out.pixels[3])
	}
}

func TestEngineVoiceOverrideAndRestore(t *testing.T) {
	out := newFake()
	e := NewEngine(out, nil, nil)
	user := link.LedState{Mode: link.LedSolid, Color: "#ff0000", Brightness: 50, ShowVoice: true}
	e.SetUser(user)
	now := time.Now()
	e.Tick(now)
	e.SetPhase(link.PhaseListening)
	e.Tick(now.Add(100 * time.Millisecond))
	if out.pixels[0].B == 0 || out.gcc < 140 {
		t.Fatalf("listening should be blue and bright: %v gcc=%d", out.pixels[0], out.gcc)
	}
	e.SetPhase(link.PhaseIdle)
	e.Tick(now.Add(200 * time.Millisecond))
	if out.pixels[0] != (RGB{255, 0, 0}) || out.gcc != 50 {
		t.Fatalf("user lighting not restored: %v gcc=%d", out.pixels[0], out.gcc)
	}
}

func TestEngineVoiceIgnoredWhenDisabled(t *testing.T) {
	out := newFake()
	e := NewEngine(out, nil, nil)
	e.SetUser(link.LedState{Mode: link.LedSolid, Color: "#ff0000", Brightness: 50, ShowVoice: false})
	e.SetPhase(link.PhaseListening)
	e.Tick(time.Now())
	if out.pixels[0] != (RGB{255, 0, 0}) {
		t.Fatalf("voice phase must be ignored: %v", out.pixels[0])
	}
}

func TestEngineNightMicMuteAndFrameEvent(t *testing.T) {
	out := newFake()
	var frames [][N]string
	e := NewEngine(out, func(f [N]string) { frames = append(frames, f) }, nil)
	e.SetUser(link.LedState{Mode: link.LedSolid, Color: "#ffffff", Brightness: 200})
	e.SetNight(true)
	e.SetMicMuted(true)
	now := time.Now()
	e.Tick(now)
	if out.gcc >= 100 {
		t.Errorf("night mode should dim: gcc=%d", out.gcc)
	}
	if out.pixels[N/2-1] != (RGB{255, 0, 0}) || out.pixels[N/2] != (RGB{255, 0, 0}) || out.pixels[0] == (RGB{255, 0, 0}) {
		t.Errorf("mic muted indicator must be the two middle LEDs: %v", out.pixels)
	}
	if len(frames) != 1 || frames[0][1] == "#ffffff" {
		t.Fatalf("frame event should carry dimmed colours, got %v", frames)
	}
	e.Tick(now.Add(40 * time.Millisecond)) // unchanged -> no event
	if len(frames) != 1 {
		t.Errorf("unchanged frame emitted again")
	}
}

func TestEngineErrorAutoExpires(t *testing.T) {
	out := newFake()
	e := NewEngine(out, nil, nil)
	e.SetUser(link.LedState{Mode: link.LedSolid, Color: "#00ff00", Brightness: 80, ShowVoice: true})
	e.SetPhase(link.PhaseError)
	now := time.Now()
	e.Tick(now.Add(3 * time.Second))
	if e.Phase() != link.PhaseIdle || out.pixels[0] != (RGB{0, 255, 0}) {
		t.Fatalf("error phase should expire: phase=%s px=%v", e.Phase(), out.pixels[0])
	}
}

func TestEngineSkipsTinyStepsWhileMovingButSettlesExactly(t *testing.T) {
	out := newFake()
	e := NewEngine(out, nil, nil)
	leds := make([]string, N)
	for i := range leds {
		leds[i] = "#101010"
	}
	e.SetUser(link.LedState{Mode: link.LedPixels, Leds: leds, Brightness: 255})
	now := time.Now()
	e.Tick(now)
	base := out.writes
	leds[0] = "#111010" // one step of one channel: invisible, not worth an I2C write while moving
	e.SetUser(link.LedState{Mode: link.LedPixels, Leds: leds, Brightness: 255})
	e.Tick(now.Add(33 * time.Millisecond))
	if out.writes != base {
		t.Fatalf("tiny step written while the picture was moving: %d writes", out.writes-base)
	}
	e.Tick(now.Add(66 * time.Millisecond)) // unchanged picture: flush the exact value
	if out.writes != base+1 || out.pixels[0] != (RGB{0x11, 0x10, 0x10}) {
		t.Fatalf("settled picture not flushed exactly: writes=%d p0=%v", out.writes-base, out.pixels[0])
	}
}

// Whatever plays lights the ring (stock-like) even when the user's lighting is off; a source that
// sends near-silence does not; the overlay holds briefly and then gives the ring back.
func TestEngineMusicOverlay(t *testing.T) {
	out := newFake()
	e := NewEngine(out, nil, nil)
	e.SetUser(link.LedState{Mode: link.LedOff, Brightness: 160, ShowMusic: true})
	now := time.Now()
	e.SetLevel(0.0003, [3]float64{0.0003, 0, 0}) // paused Bluetooth source: near-silence
	for i := 0; i < 20; i++ {
		e.Tick(now.Add(time.Duration(i) * 33 * time.Millisecond))
	}
	if out.gcc != 0 {
		t.Fatalf("near-silence must not light the ring: gcc=%d", out.gcc)
	}
	now = now.Add(time.Second)
	e.SetLevel(0.1, [3]float64{0.1, 0.05, 0.02})
	for i := 0; i < 15; i++ {
		e.Tick(now.Add(time.Duration(i) * 33 * time.Millisecond))
	}
	if out.gcc < 110 || out.pixels[0] == (RGB{}) {
		t.Fatalf("music should light the ring: gcc=%d p0=%v", out.gcc, out.pixels[0])
	}
	e.SetLevel(0, [3]float64{})
	e.Tick(now.Add(1500 * time.Millisecond))
	if out.gcc < 110 {
		t.Fatalf("overlay must hold through a short pause: gcc=%d", out.gcc)
	}
	e.Tick(now.Add(4 * time.Second))
	if out.gcc != 0 {
		t.Fatalf("ring must go back to off after the hold: gcc=%d", out.gcc)
	}
	e.SetUser(link.LedState{Mode: link.LedOff, Brightness: 160, ShowMusic: false})
	e.SetLevel(0.1, [3]float64{0.1, 0.05, 0.02})
	for i := 0; i < 15; i++ {
		e.Tick(now.Add(5*time.Second + time.Duration(i)*33*time.Millisecond))
	}
	if out.gcc != 0 {
		t.Fatalf("show_music off: ring must stay dark: gcc=%d", out.gcc)
	}
}

func TestEngineBTFlash(t *testing.T) {
	out := newFake()
	e := NewEngine(out, nil, nil)
	e.SetUser(link.LedState{Mode: link.LedOff, Brightness: 160, ShowBT: true})
	now := time.Now()
	e.BTEvent(true)
	e.Tick(now.Add(800 * time.Millisecond))
	c := Layout[N/2]
	if out.gcc < 140 || out.pixels[c].B < 100 || out.pixels[c].R > out.pixels[c].B {
		t.Fatalf("connect flash should be bright blue: gcc=%d centre=%v", out.gcc, out.pixels[c])
	}
	if f := BTFlash(0.2, true); f[N/2].B <= f[0].B {
		t.Fatalf("connect flash must start in the centre: centre=%v end=%v", f[N/2], f[0])
	}
	e.Tick(now.Add(3 * time.Second))
	if out.gcc != 0 {
		t.Fatalf("flash must end: gcc=%d", out.gcc)
	}
	e.SetUser(link.LedState{Mode: link.LedOff, Brightness: 160, ShowBT: false})
	e.BTEvent(false)
	e.Tick(time.Now().Add(300 * time.Millisecond))
	if out.gcc != 0 {
		t.Fatalf("show_bt off: no flash: gcc=%d", out.gcc)
	}
}
