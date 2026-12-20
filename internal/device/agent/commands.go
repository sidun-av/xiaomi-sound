package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/device/airplay"
	"github.com/sidun-av/xiaomi-sound/internal/device/led"
	"github.com/sidun-av/xiaomi-sound/internal/device/sys"
	"github.com/sidun-av/xiaomi-sound/internal/link"
)

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("bad arguments: %w", err)
	}
	return v, nil
}

// runCommand executes one hub request and returns its result (nil for none).
func (a *Agent) runCommand(cmd string, raw json.RawMessage) (any, error) {
	switch cmd {
	case link.CmdStateGet:
		a.pollOnce()
		return a.snapshot(true), nil

	case link.CmdVolumeSet:
		args, err := decode[link.VolumeArgs](raw)
		if err != nil {
			return nil, err
		}
		if args.Level < 0 || args.Level > 100 {
			return nil, fmt.Errorf("volume.set: level %d out of range 0..100", args.Level)
		}
		a.SetVolume(args.Level, false)
		return map[string]any{"level": args.Level, "muted": a.set.Muted}, nil

	case link.CmdMute:
		args, err := decode[link.OnArgs](raw)
		if err != nil {
			return nil, err
		}
		a.SetMute(args.On)
		return nil, nil

	case link.CmdLedSet:
		return a.cmdLedSet(raw)

	case link.CmdLedVoice:
		args, err := decode[link.VoicePhaseArgs](raw)
		if err != nil {
			return nil, err
		}
		switch args.Phase {
		case link.PhaseIdle, link.PhaseWake, link.PhaseListening, link.PhaseThinking, link.PhaseSpeaking, link.PhaseError:
		default:
			return nil, fmt.Errorf("led.voice: unknown phase %q", args.Phase)
		}
		a.leds.SetPhase(args.Phase)
		a.updateAnalyzer()
		a.markDirty()
		return nil, nil

	case link.CmdEqSet:
		args, err := decode[link.EqArgs](raw)
		if err != nil {
			return nil, err
		}
		if err := a.SetEq(args.Bands); err != nil {
			return nil, err
		}
		return link.EqArgs{Bands: a.settings().Eq}, nil

	case link.CmdAmpPreset:
		args, err := decode[link.AmpArgs](raw)
		if err != nil {
			return nil, err
		}
		if err := a.SetAmpPreset(args.Index); err != nil {
			return nil, err
		}
		return link.AmpArgs{Index: args.Index}, nil

	case link.CmdMicStart:
		a.mu.Lock()
		a.micWanted = true
		a.mu.Unlock()
		a.updateMicStream()
		return nil, nil

	case link.CmdMicStop:
		a.mu.Lock()
		a.micWanted = false
		a.mu.Unlock()
		a.updateMicStream()
		return nil, nil

	case link.CmdMicMute:
		args, err := decode[link.OnArgs](raw)
		if err != nil {
			return nil, err
		}
		a.SetMicMute(args.On)
		return nil, nil

	case link.CmdPlayStart:
		args, err := decode[link.PlayArgs](raw)
		if err != nil {
			return nil, err
		}
		return nil, a.player.Start(args.StreamID, args.Duck)

	case link.CmdPlayStop:
		var args link.PlayArgs // Flush cuts the audio immediately instead of letting the buffer play out
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &args); err != nil {
				return nil, fmt.Errorf("bad arguments: %w", err)
			}
		}
		return nil, a.player.Stop(args.StreamID, args.Flush)

	case link.CmdIRSend:
		args, err := decode[link.IRSendArgs](raw)
		if err != nil {
			return nil, err
		}
		if args.Freq <= 0 || args.Code == "" {
			return nil, errors.New("ir.send: freq and code are required")
		}
		_, err = sys.Ubus("ir_agent", "play", map[string]any{"freq": args.Freq, "code": args.Code, "async": 0})
		return nil, err

	case link.CmdIRLearn:
		args, err := decode[link.IRLearnArgs](raw)
		if err != nil {
			return nil, err
		}
		return a.irLearn(args.Key)

	case link.CmdBTSet:
		args, err := decode[link.BTArgs](raw)
		if err != nil {
			return nil, err
		}
		action := "close"
		payload := map[string]any{"btmode": "classic", "action": action}
		if args.Enabled {
			payload["action"] = "open"
		}
		if _, err := sys.Ubus("mibt", "enable", payload); err != nil {
			return nil, err
		}
		time.Sleep(300 * time.Millisecond)
		a.pollOnce()
		return nil, nil

	case link.CmdNightSet:
		args, err := decode[link.NightArgs](raw)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		cur := a.set.Night
		if args.Start == "" {
			args.Start = cur.Start
		}
		if args.Stop == "" {
			args.Stop = cur.Stop
		}
		if _, ok := parseHM(args.Start); !ok {
			a.mu.Unlock()
			return nil, fmt.Errorf("night.set: bad start %q (want HH:MM)", args.Start)
		}
		if _, ok := parseHM(args.Stop); !ok {
			a.mu.Unlock()
			return nil, fmt.Errorf("night.set: bad stop %q (want HH:MM)", args.Stop)
		}
		a.set.Night = args
		n := inNight(args, time.Now().In(a.loc))
		a.night = n
		a.mu.Unlock()
		a.leds.SetNight(n)
		a.applyMaster()
		a.store.Save()
		a.markDirty()
		return args, nil

	case link.CmdReboot:
		go func() {
			time.Sleep(500 * time.Millisecond)
			a.store.Flush()
			if err := exec.Command("reboot").Run(); err != nil {
				a.logf("reboot: %v", err)
			}
		}()
		return nil, nil

	case link.CmdAirPlayCtl:
		args, err := decode[link.AirPlayControlArgs](raw)
		if err != nil {
			return nil, err
		}
		return nil, airplay.Control(a.air.Info(), args.Action)
	}
	return nil, fmt.Errorf("unknown command %q", cmd)
}

// ---------------------------------------------------------------- LEDs

func validColor(s string) bool { _, ok := led.ParseHex(s); return ok }

func (a *Agent) cmdLedSet(raw json.RawMessage) (any, error) {
	s := a.leds.User()
	// Partial update: fields absent from the request keep their current value.
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("bad arguments: %w", err)
	}
	switch s.Mode {
	case link.LedOff, link.LedSolid, link.LedEffect, link.LedPixels:
	case "system": // vendor-style idle: dark ring, only voice phases / volume show
		s.Mode = link.LedOff
	default:
		return nil, fmt.Errorf("led.set: unknown mode %q", s.Mode)
	}
	if s.Brightness < 0 || s.Brightness > 255 {
		return nil, fmt.Errorf("led.set: brightness %d out of range 0..255", s.Brightness)
	}
	if s.Color != "" && !validColor(s.Color) {
		return nil, fmt.Errorf("led.set: bad color %q (want #rrggbb)", s.Color)
	}
	if s.Mode == link.LedEffect {
		ok := false
		for _, e := range led.EffectNames {
			if e == s.Effect {
				ok = true
			}
		}
		if !ok {
			return nil, fmt.Errorf("led.set: unknown effect %q (have %s)", s.Effect, strings.Join(led.EffectNames, ", "))
		}
	}
	if s.Mode == link.LedPixels {
		if len(s.Leds) != led.N {
			return nil, fmt.Errorf("led.set: pixels mode needs %d colours, got %d", led.N, len(s.Leds))
		}
		for _, c := range s.Leds {
			if !validColor(c) {
				return nil, fmt.Errorf("led.set: bad pixel colour %q", c)
			}
		}
	}
	a.leds.SetUser(s)
	a.updateAnalyzer()
	a.store.Save()
	a.markDirty()
	return s, nil
}

// ---------------------------------------------------------------- IR

func (a *Agent) irLearn(key string) (any, error) {
	if key == "" {
		key = "spkd"
	}
	if _, err := sys.Ubus("ir_agent", "learn", map[string]string{"key": key}); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		out, err := sys.Ubus("ir_agent", "read", map[string]string{"key": key})
		if err != nil {
			continue
		}
		var r struct {
			Code int    `json:"code"`
			Info string `json:"info"`
		}
		if json.Unmarshal(out, &r) != nil || r.Code != 0 || r.Info == "" {
			continue
		}
		res := link.IRLearnResult{Freq: 38000, Code: r.Info}
		var m map[string]any
		if json.Unmarshal([]byte(r.Info), &m) == nil {
			if f, ok := m["freq"].(float64); ok {
				res.Freq = int(f)
			}
			if c, ok := m["code"].(string); ok {
				res.Code = c
			}
		} else if i := strings.Index(r.Info, "|"); i > 0 { // "freq|code" style
			var f int
			if _, err := fmt.Sscanf(r.Info[:i], "%d", &f); err == nil {
				res.Freq, res.Code = f, r.Info[i+1:]
			}
		}
		return res, nil
	}
	sys.Ubus("ir_agent", "learn_stop", map[string]string{"key": key})
	return nil, errors.New("ir.learn: no signal received within 20 s")
}

// ---------------------------------------------------------------- mic

func (a *Agent) SetMicMute(on bool) {
	a.mu.Lock()
	a.set.MicMuted = on
	a.mu.Unlock()
	a.capture.SetMicMute(on)
	a.leds.SetMicMuted(on)
	a.updateMicStream()
	a.store.Save()
	a.markDirty()
}

// updateMicStream (un)subscribes the hub mic stream according to micWanted && !muted && hub.
func (a *Agent) updateMicStream() {
	a.mu.Lock()
	want := a.micWanted && !a.set.MicMuted && a.hub.Load() != nil
	have := a.micUnsub != nil
	var unsub func()
	switch {
	case want && !have:
		a.micUnsub = a.capture.Subscribe(a.sendMicFrame)
	case !want && have:
		unsub, a.micUnsub = a.micUnsub, nil
	}
	a.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (a *Agent) sendMicFrame(frame []int16) {
	h := a.hub.Load()
	if h == nil {
		return
	}
	b := make([]byte, 1+len(frame)*2)
	b[0] = link.ChanMic
	for i, s := range frame {
		b[1+2*i] = byte(s)
		b[2+2*i] = byte(uint16(s) >> 8)
	}
	h.sendAudio(b)
}

// updateAnalyzer runs the reference-channel level meter only while an effect or voice phase uses it.
func (a *Agent) updateAnalyzer() {
	if a.leds == nil {
		return
	}
	u := a.leds.User()
	need := (u.Mode == link.LedEffect && u.Effect == "music") || a.leds.Phase() == link.PhaseSpeaking || u.ShowMusic
	a.mu.Lock()
	have := a.anaUnsub != nil
	var unsub func()
	switch {
	case need && !have && !a.opt.NoHardware:
		a.anaUnsub = a.capture.Subscribe(func(frame []int16) {
			level, bands := a.anaMeter.Measure(frame, 1, 2) // reference channel = what is being played
			a.leds.SetLevel(level, bands)
		})
	case !need && have:
		unsub, a.anaUnsub = a.anaUnsub, nil
	}
	a.mu.Unlock()
	if unsub != nil {
		unsub()
		a.leds.SetLevel(0, [3]float64{})
	}
}

func (a *Agent) onLedFrame(f [led.N]string) {
	if h := a.hub.Load(); h != nil {
		a.emitTo(h, link.EvLedFrame, link.LedFrame{Leds: f[:]})
	}
}

var _ = os.Stdout
