// Package agent is spkd proper: it owns all device facilities and serves them to the hub over a
// WebSocket (internal/link).
package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/device/airplay"
	"github.com/sidun-av/xiaomi-sound/internal/device/audio"
	"github.com/sidun-av/xiaomi-sound/internal/device/eq"
	"github.com/sidun-av/xiaomi-sound/internal/device/input"
	"github.com/sidun-av/xiaomi-sound/internal/device/led"
	"github.com/sidun-av/xiaomi-sound/internal/device/sys"
	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Version is set by the linker (-ldflags -X) or defaults to dev.
var Version = "dev"

// AmpPresets are the three DSP presets of the ACM8625P amplifier (pasound0/1/2.bin). The names come
// from the vendor's sound.cfg comment: 0 = powerful bass, 1 = balanced full range (factory
// default), 2 = clear and pure (vocals).
var AmpPresets = []string{"Мощный бас", "Сбалансированный", "Чистый звук"}

// Options configure Run.
type Options struct {
	Addr       string // listen address, default ":8770"
	DataDir    string // default /data/spkd
	KeepLedd   bool   // do not stop the vendor LED daemon / touchpad service (debugging)
	NoHardware bool   // do not touch LEDs/buttons/sound (development on a laptop)
	Logf       func(string, ...any)
}

// Agent is the running daemon.
type Agent struct {
	opt  Options
	logf func(string, ...any)
	env  []string

	mu    sync.Mutex // guards set and the fields below
	set   Settings
	store *store

	lastMasterCtl int // value last written to master.ctl (-1 = none yet)

	token string
	hub   atomic.Pointer[hubConn]

	mixer   *audio.Mixer
	master  *audio.Ramper
	pre     *audio.Ramper
	duck    *audio.Ramper
	capture *audio.Capture
	player  *audio.Player
	eqf     *eq.File
	leds    *led.Engine
	air     *airplay.Tracker

	micWanted bool   // hub asked for mic.start
	micUnsub  func() // mic stream subscription
	anaUnsub  func() // LED analyser subscription
	anaMeter  audio.BandMeter
	pcmFrames atomic.Int64

	ampMu   sync.Mutex
	ampHold atomic.Bool

	bt       link.BT
	presence *bool
	night    bool
	loc      *time.Location

	duckTimer *time.Timer
	duckOn    bool

	stateKick chan struct{}
	lastState []byte
	lastSend  time.Time

	airTimer   *time.Timer
	airPending atomic.Bool

	coverMu   sync.Mutex
	coverID   string // id of coverJPEG (conversion cache)
	coverJPEG []byte
	coverSent string // cover id the hub already has

	volRepeat time.Time // throttle for button auto-repeat

	cancel context.CancelFunc
}

// New builds an Agent (nothing is started yet).
func New(opt Options) *Agent {
	if opt.Addr == "" {
		opt.Addr = fmt.Sprintf(":%d", link.Port)
	}
	if opt.DataDir == "" {
		opt.DataDir = Dir
	}
	a := &Agent{opt: opt, logf: opt.Logf, stateKick: make(chan struct{}, 1), lastMasterCtl: -1}
	if a.logf == nil {
		a.logf = func(string, ...any) {}
	}
	return a
}

func (a *Agent) settings() Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.set
	s.Eq = append([]float64(nil), a.set.Eq...)
	s.Led = a.leds.User()
	return s
}

func (a *Agent) loadToken() error {
	b, err := os.ReadFile(TokenFile)
	if err == nil {
		if t := strings.TrimSpace(string(b)); len(t) >= 16 {
			a.token = t
			return nil
		}
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	a.token = hex.EncodeToString(raw)
	if err := os.MkdirAll(a.opt.DataDir, 0o755); err != nil {
		return err
	}
	if err := atomicWrite(TokenFile, []byte(a.token+"\n")); err != nil {
		return err
	}
	return os.Chmod(TokenFile, 0o600)
}

// Run starts everything and blocks until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	ctx, a.cancel = context.WithCancel(ctx)
	defer a.cancel()

	if err := a.loadToken(); err != nil {
		return fmt.Errorf("token: %w", err)
	}
	a.set = loadSettings(SettingsFile)
	a.store = &store{path: SettingsFile, logf: a.logf, get: a.settings}
	alsaConf := AlsaConf
	if v := os.Getenv("SPKD_ALSA_CONFIG"); v != "" { // test hook: e.g. alsa-filesink.conf writes the sink to a file
		alsaConf = v
	}
	a.env = append(os.Environ(), "ALSA_CONFIG_PATH="+alsaConf)
	tz := a.set.TZ
	if tz == "" {
		tz = "UTC"
	}
	if l, err := time.LoadLocation(tz); err == nil {
		a.loc = l
		a.env = append(a.env, "TZ="+tz)
	} else {
		a.loc = time.Local
		a.logf("time zone %q: %v (using local)", tz, err)
	}

	// --- audio plumbing ---
	a.mixer = audio.NewMixer()
	a.eqf = eq.NewFile(eq.FilePath)
	a.master = audio.NewRamper(a.mixer, audio.CtlMaster, 10, 14, 12*time.Millisecond)
	a.pre = audio.NewRamper(a.mixer, audio.CtlPre, 4, 4, 20*time.Millisecond)
	a.duck = audio.NewRamper(a.mixer, audio.CtlDuck, 3, 10, 20*time.Millisecond)
	a.capture = audio.NewCapture(a.env, a.logf)
	a.player = audio.NewPlayer(a.env, a.logf)
	a.player.Done = a.onPlayDone
	a.player.DuckChange = a.onDuckChange
	a.applyMicTuning()

	if !a.opt.NoHardware {
		a.initAudio()
	}
	go a.master.Run(ctx)
	go a.pre.Run(ctx)
	go a.duck.Run(ctx)

	// --- LEDs ---
	var out led.Output = nopLed{}
	if !a.opt.NoHardware {
		if !a.opt.KeepLedd {
			if err := sys.Service("ledd", "stop"); err != nil {
				a.logf("stop ledd: %v", err)
			}
			time.Sleep(300 * time.Millisecond)
		}
		if o, err := led.OpenSysfs(led.SysfsDir); err != nil {
			a.logf("LED sysfs unavailable: %v", err)
		} else {
			defer o.Close()
			out = o
		}
	}
	a.leds = led.NewEngine(out, a.onLedFrame, a.logf)
	a.leds.SetUser(a.set.Led)
	a.leds.SetMicMuted(a.set.MicMuted)
	a.capture.SetMicMute(a.set.MicMuted)
	go a.leds.Run(ctx)
	a.updateAnalyzer()

	// --- everything else ---
	a.air = airplay.NewTracker(a.onAirPlay)
	if !a.opt.NoHardware {
		go airplay.ReadPipe(ctx, airplay.DefaultPipe, a.air, a.logf)
		if !a.opt.KeepLedd {
			if err := sys.Service("touchpad", "stop"); err != nil {
				a.logf("stop touchpad: %v", err)
			}
		}
		go input.Run(ctx, input.DefaultDevice, a.onKey, a.logf)
	}
	a.applyEq(a.set.Eq)
	go a.stateLoop(ctx)
	go a.nightLoop(ctx)
	go a.pollLoop(ctx)
	if !a.opt.NoHardware {
		go a.btVolumeLoop(ctx)
	}

	err := a.serve(ctx)

	// --- shutdown: leave the speaker in a sane state ---
	a.logf("shutting down")
	a.player.StopAll()
	if a.micUnsub != nil {
		a.micUnsub()
	}
	if a.anaUnsub != nil {
		a.anaUnsub()
	}
	a.duck.Jump(audio.DuckCtlValue(1))
	a.master.Jump(a.masterTarget())
	a.store.Flush()
	if !a.opt.NoHardware && !a.opt.KeepLedd {
		sys.Service("ledd", "start")
		sys.Service("touchpad", "start")
	}
	return err
}

type nopLed struct{}

func (nopLed) SetPixel(int, led.RGB) error { return nil }
func (nopLed) SetGCC(uint8) error          { return nil }

// initAudio makes sure the softvol controls exist and puts the master volume in a safe place
// BEFORE anything can play (new softvol controls start at their maximum = 0 dB).
func (a *Agent) initAudio() {
	// A stale master.ctl from the boot script is the safest starting value if the controls are new.
	if v, err := a.mixer.Get(audio.CtlMaster); err == nil && v > 0 {
		a.mixer.Set(audio.CtlMaster, min(v, a.masterTarget()))
	}
	audio.EnsureControls(a.env, "spk_music", "spk_play")
	a.mixer.Set(audio.CtlMaster, min(a.masterTarget(), 60)) // never louder than ~-45 dB while we set up
	for _, c := range []string{audio.CtlMaster, audio.CtlPre, audio.CtlDuck} {
		if _, err := a.mixer.Get(c); err != nil {
			a.logf("ALSA control %s missing: %v (is /data/spkd/asound.conf in place?)", c, err)
		}
	}
	a.master.Jump(a.masterTarget())
	a.pre.Jump(audio.PreCtlValue(0))
	a.duck.Jump(audio.DuckCtlValue(1))
	a.writeMasterCtl()
}

func (a *Agent) applyMicTuning() {
	modes := map[string]audio.MicMode{"avg": audio.MicAvg, "best": audio.MicBest, "ch0": audio.MicCh0, "ch1": audio.MicCh1, "ch2": audio.MicCh2}
	if m, ok := modes[a.set.MicMode]; ok {
		a.capture.SetMode(m)
	}
	if a.set.MicGain > 0 {
		a.capture.SetGain(a.set.MicGain)
	}
}

// ---------------------------------------------------------------- state

func (a *Agent) snapshot(full bool) link.State {
	a.mu.Lock()
	s := link.State{
		Volume:      a.set.Volume,
		Muted:       a.set.Muted,
		MicMuted:    a.set.MicMuted,
		Eq:          append([]float64(nil), a.set.Eq...),
		AmpPresets:  AmpPresets,
		BT:          a.bt,
		Night:       a.set.Night,
		Presence:    a.presence,
		Firmware:    firmwareOnce(),
		SpkdVersion: Version,
	}
	a.mu.Unlock()
	s.Led = a.leds.User()
	s.VoicePhase = a.leds.Phase()
	s.AmpPreset = readAmpPreset()
	s.AirPlay = a.airplayState(false)
	s.UptimeS = sys.UptimeS()
	s.MemFreeKB = sys.MemAvailableKB()
	return s
}

var fwCache atomic.Value

func firmwareOnce() string {
	if v, ok := fwCache.Load().(string); ok {
		return v
	}
	v := sys.Firmware()
	fwCache.Store(v)
	return v
}

func readAmpPreset() int {
	b, err := os.ReadFile("/sys/bus/i2c/devices/4-002c/dsp_config_index")
	if err != nil {
		return -1
	}
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "current bin mode:%d", &n); err != nil {
		return -1
	}
	return n
}

// markDirty asks the state loop to look for changes.
func (a *Agent) markDirty() {
	select {
	case a.stateKick <- struct{}{}:
	default:
	}
}

// stateLoop emits `state` events: on change, at most 5/s, plus a slow heartbeat for uptime/memory.
func (a *Agent) stateLoop(ctx context.Context) {
	hb := time.NewTicker(30 * time.Second)
	defer hb.Stop()
	for {
		force := false
		select {
		case <-ctx.Done():
			return
		case <-a.stateKick:
		case <-hb.C:
			force = true
		}
		if wait := 200*time.Millisecond - time.Since(a.lastSend); wait > 0 {
			time.Sleep(wait)
		}
		if a.hub.Load() == nil {
			continue
		}
		st := a.snapshot(false)
		cmp := st
		cmp.UptimeS, cmp.MemFreeKB = 0, 0
		b, _ := json.Marshal(cmp)
		if !force && bytes.Equal(b, a.lastState) {
			continue
		}
		a.lastState = b
		a.lastSend = time.Now()
		a.emit(link.EvState, st)
	}
}

// pollLoop refreshes slow-changing facts (Bluetooth, presence) every 10 s, and every 2 s checks
// for a Bluetooth link coming or going (hcitool, which does not write to the syslog the way
// `ubus call mibt status` does) to flash the ring and refresh the state at once.
func (a *Agent) pollLoop(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	links := -1
	for n := 0; ; n++ {
		full := n%5 == 0
		if !a.opt.NoHardware {
			if c, err := sys.BTLinks(); err == nil {
				if links >= 0 && (c > 0) != (links > 0) && a.leds != nil {
					a.leds.BTEvent(c > 0)
					full = true
				}
				links = c
			}
		}
		if full {
			a.pollOnce()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *Agent) pollOnce() {
	if a.opt.NoHardware {
		return
	}
	changed := false
	if info, err := sys.UbusInfo("mibt", "status", nil); err == nil {
		bt := link.BT{Enabled: info["enable"] == "true"}
		if list, ok := info["devices_list"].([]any); ok {
			for _, d := range list {
				if m, ok := d.(map[string]any); ok && m["connect"] == "true" {
					bt.Connected = true
					bt.Device, _ = m["name"].(string)
				}
			}
		}
		// mibt "enable" is the pairing window (it closes by itself after 15 min); a connected device
		// means Bluetooth is on all the same
		bt.Enabled = bt.Enabled || bt.Connected
		a.mu.Lock()
		if bt != a.bt {
			a.bt, changed = bt, true
		}
		a.mu.Unlock()
	}
	a.mu.Lock()
	pres := a.set.Presence
	a.mu.Unlock()
	if pres {
		if info, err := sys.UbusInfo("ultrasense", "status", nil); err == nil {
			p := fmt.Sprint(info["status"]) != "0"
			a.mu.Lock()
			if a.presence == nil || *a.presence != p {
				a.presence, changed = &p, true
			}
			a.mu.Unlock()
		}
	}
	if changed {
		a.markDirty()
	}
}

// ---------------------------------------------------------------- night mode

func parseHM(s string) (int, bool) {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// inNight reports whether now falls inside the configured night window.
func inNight(n link.NightArgs, now time.Time) bool {
	if !n.Enabled {
		return false
	}
	st, ok1 := parseHM(n.Start)
	sp, ok2 := parseHM(n.Stop)
	if !ok1 || !ok2 || st == sp {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if st < sp {
		return cur >= st && cur < sp
	}
	return cur >= st || cur < sp
}

func (a *Agent) nightLoop(ctx context.Context) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		a.mu.Lock()
		n := inNight(a.set.Night, time.Now().In(a.loc))
		changed := n != a.night
		a.night = n
		a.mu.Unlock()
		a.leds.SetNight(n)
		if changed {
			a.applyMaster()
			a.markDirty()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
