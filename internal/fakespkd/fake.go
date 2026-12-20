// Package fakespkd is an in-process fake of spkd (the speaker daemon) that speaks the
// internal/link protocol, so the hub, its tests and the web panel run without hardware.
//
// It keeps a link.State, answers every command, emits state/airplay/led.frame/play.done
// events, consumes ChanPlay audio in real time, and while the mic is started sends
// ChanMic frames: mic = a quiet 300 Hz tone plus a delayed, attenuated echo of what is
// being played; ref = what is being played (16 kHz mono), like channel 3 on the device.
package fakespkd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Device is the fake speaker.
type Device struct {
	Token string
	log   *slog.Logger

	mu        sync.Mutex
	st        link.State
	coverB64  string
	start     time.Time
	conn      *websocket.Conn
	connCtx   context.Context
	micOn     bool
	playing   map[string]bool // open streams
	playBuf   []int16         // queued 48 kHz stereo samples
	refHist   []int16         // last played 16 kHz mono (for echo)
	dirty     bool
	lastState time.Time
	writeMu   sync.Mutex

	// Calls records every command received (for tests).
	Calls []string
	// PlayedBytes counts ChanPlay payload bytes consumed.
	PlayedBytes int64
	// MicTone is the amplitude of the fake mic's 300 Hz tone (default 300 ≈ -40 dBFS).
	MicTone float64
}

// New returns a fake with a plausible initial state.
func New(token string, log *slog.Logger) *Device {
	if log == nil {
		log = slog.Default()
	}
	d := &Device{Token: token, log: log, start: time.Now(), playing: map[string]bool{}, MicTone: 300}
	d.st = link.State{
		Volume:     35,
		Led:        link.LedState{Mode: link.LedSolid, Color: "#ff8800", Brightness: 120, ShowVoice: true, ShowVolume: true, ShowMusic: true, ShowBT: true},
		VoicePhase: link.PhaseIdle,
		Eq:         make([]float64, link.EqBands),
		AmpPreset:  0,
		AmpPresets: []string{"Стандарт", "Музыка", "Кино", "Без обработки", "Заводской"},
		AirPlay: link.AirPlay{Active: true, Playing: true, Title: "Fake Track", Artist: "Fake Artist",
			Album: "Fake Album", CoverID: "fake-1", Volume: 60, ClientName: "iPhone"},
		BT:          link.BT{Enabled: true},
		Night:       link.NightArgs{Enabled: false, Start: "22:15", Stop: "07:15"},
		Firmware:    "1.62.41",
		SpkdVersion: "fake",
		MemFreeKB:   61234,
	}
	d.coverB64 = makeCover()
	return d
}

// State returns a copy of the current state.
func (d *Device) State() link.State {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.st
	s.UptimeS = int64(time.Since(d.start).Seconds())
	return s
}

// Listen serves the fake on addr ("127.0.0.1:0" for a random port) and returns the bound address.
func (d *Device) Listen(ctx context.Context, addr string) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	mux := http.NewServeMux()
	mux.HandleFunc(link.WSPath, d.serveWS)
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	go func() { <-ctx.Done(); srv.Close() }()
	go d.ticker(ctx)
	return ln.Addr().String(), nil
}

func (d *Device) serveWS(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+d.Token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	d.mu.Lock()
	if d.conn != nil {
		d.conn.Close(websocket.StatusPolicyViolation, "replaced by a new hub")
	}
	d.conn = c
	d.connCtx = ctx
	d.mu.Unlock()
	d.log.Info("fake spkd: hub connected")
	d.sendEvent(link.EvState, d.State())
	d.sendAirPlay(true)
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			break
		}
		if typ == websocket.MessageBinary {
			if len(data) > 1 && data[0] == link.ChanPlay {
				d.queuePlay(data[1:])
			}
			continue
		}
		var env link.Envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		res, err := d.handle(env.Cmd, env.Args)
		resp := link.Envelope{ID: env.ID, OK: err == nil}
		if err != nil {
			resp.Error = err.Error()
		} else if res != nil {
			resp.Result, _ = json.Marshal(res)
		}
		d.write(ctx, c, websocket.MessageText, mustJSON(resp))
	}
	d.mu.Lock()
	if d.conn == c {
		d.conn = nil
		d.micOn = false
	}
	d.mu.Unlock()
	c.Close(websocket.StatusNormalClosure, "")
}

func (d *Device) write(ctx context.Context, c *websocket.Conn, typ websocket.MessageType, b []byte) {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c.Write(wctx, typ, b)
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func (d *Device) sendEvent(name string, data any) {
	d.mu.Lock()
	c, ctx := d.conn, d.connCtx
	d.mu.Unlock()
	if c == nil {
		return
	}
	d.write(ctx, c, websocket.MessageText, mustJSON(link.Envelope{Event: name, Data: mustJSON(data)}))
}

func (d *Device) sendAirPlay(withCover bool) {
	d.mu.Lock()
	ap := d.st.AirPlay
	if withCover {
		ap.CoverB64 = d.coverB64
	}
	d.mu.Unlock()
	d.sendEvent(link.EvAirPlay, ap)
}

// PressButton emits a button event, as the real top buttons would.
func (d *Device) PressButton(key, action string) {
	d.sendEvent(link.EvButton, link.ButtonEvent{Key: key, Action: action})
}

func (d *Device) markDirty() { d.dirty = true }

func (d *Device) handle(cmd string, raw json.RawMessage) (any, error) {
	d.mu.Lock()
	d.Calls = append(d.Calls, cmd)
	d.mu.Unlock()
	dec := func(v any) error {
		if len(raw) == 0 {
			return nil
		}
		return json.Unmarshal(raw, v)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch cmd {
	case link.CmdStateGet:
		s := d.st
		s.UptimeS = int64(time.Since(d.start).Seconds())
		return s, nil
	case link.CmdVolumeSet:
		var a link.VolumeArgs
		if err := dec(&a); err != nil {
			return nil, err
		}
		if a.Level < 0 || a.Level > 100 {
			return nil, fmt.Errorf("level out of range")
		}
		d.st.Volume = a.Level
	case link.CmdMute:
		var a link.OnArgs
		dec(&a)
		d.st.Muted = a.On
	case link.CmdLedSet:
		var a link.LedState
		if err := dec(&a); err != nil {
			return nil, err
		}
		switch a.Mode {
		case link.LedOff, link.LedSolid, link.LedEffect, link.LedPixels:
		default:
			return nil, fmt.Errorf("bad led mode %q", a.Mode)
		}
		d.st.Led = a
	case link.CmdLedVoice:
		var a link.VoicePhaseArgs
		dec(&a)
		d.st.VoicePhase = a.Phase
	case link.CmdEqSet:
		var a link.EqArgs
		if err := dec(&a); err != nil {
			return nil, err
		}
		if len(a.Bands) != link.EqBands {
			return nil, fmt.Errorf("need %d bands", link.EqBands)
		}
		d.st.Eq = append([]float64(nil), a.Bands...)
	case link.CmdAmpPreset:
		var a link.AmpArgs
		dec(&a)
		if a.Index < 0 || a.Index >= len(d.st.AmpPresets) {
			return nil, fmt.Errorf("bad preset")
		}
		d.st.AmpPreset = a.Index
	case link.CmdMicStart:
		d.micOn = true
		return nil, nil
	case link.CmdMicStop:
		d.micOn = false
		return nil, nil
	case link.CmdMicMute:
		var a link.OnArgs
		dec(&a)
		d.st.MicMuted = a.On
	case link.CmdPlayStart:
		var a link.PlayArgs
		dec(&a)
		d.playing[a.StreamID] = true
		return nil, nil
	case link.CmdPlayStop:
		var a link.PlayArgs
		dec(&a)
		if d.playing[a.StreamID] {
			delete(d.playing, a.StreamID)
			id := a.StreamID
			go d.donePlaying(id)
		}
		return nil, nil
	case link.CmdIRSend:
		return nil, nil
	case link.CmdIRLearn:
		var a link.IRLearnArgs
		dec(&a)
		return link.IRLearnResult{Freq: 38000, Code: "fake-" + a.Key}, nil
	case link.CmdBTSet:
		var a link.BTArgs
		dec(&a)
		d.st.BT.Enabled = a.Enabled
	case link.CmdNightSet:
		var a link.NightArgs
		dec(&a)
		d.st.Night = a
	case link.CmdAirPlayCtl:
		var a link.AirPlayControlArgs
		dec(&a)
		switch a.Action {
		case "play":
			d.st.AirPlay.Playing = true
		case "pause":
			d.st.AirPlay.Playing = false
		case "playpause":
			d.st.AirPlay.Playing = !d.st.AirPlay.Playing
		case "next", "prev":
			n := 1
			fmt.Sscanf(strings.TrimPrefix(d.st.AirPlay.CoverID, "fake-"), "%d", &n)
			if a.Action == "next" {
				n++
			} else if n > 1 {
				n--
			}
			d.st.AirPlay.Title = fmt.Sprintf("Fake Track %d", n)
			d.st.AirPlay.CoverID = fmt.Sprintf("fake-%d", n)
		default:
			return nil, fmt.Errorf("bad action")
		}
		go d.sendAirPlay(false)
	case link.CmdReboot:
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown command %q", cmd)
	}
	d.markDirty()
	return nil, nil
}

func (d *Device) donePlaying(id string) {
	// wait until queued audio has been "played"
	for i := 0; i < 600; i++ {
		d.mu.Lock()
		n := len(d.playBuf)
		d.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.sendEvent(link.EvPlayDone, link.PlayArgs{StreamID: id})
}

func (d *Device) queuePlay(p []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.PlayedBytes += int64(len(p))
	for i := 0; i+1 < len(p); i += 2 {
		d.playBuf = append(d.playBuf, int16(binary.LittleEndian.Uint16(p[i:])))
	}
	// cap at 3 s so a runaway sender cannot eat memory
	if max := 3 * link.PlayRate * link.PlayChannels; len(d.playBuf) > max {
		d.playBuf = d.playBuf[len(d.playBuf)-max:]
	}
}

// ticker drives real-time playback consumption, mic frames, LED frames and throttled state events.
func (d *Device) ticker(ctx context.Context) {
	t := time.NewTicker(link.MicFrameMs * time.Millisecond)
	defer t.Stop()
	var n int
	var phase float64
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n++
		const per = link.MicRate / 1000 * link.MicFrameMs // 320 samples @16k
		d.mu.Lock()
		// consume 20 ms of 48k stereo = 960 frames * 2 ch
		take := 960 * 2
		ref := make([]int16, per)
		for i := 0; i < per; i++ {
			var s int32
			for k := 0; k < 3; k++ { // 3 stereo frames → 1 mono sample (box decimation)
				idx := (i*3 + k) * 2
				if idx+1 < len(d.playBuf) && idx+1 < take {
					s += (int32(d.playBuf[idx]) + int32(d.playBuf[idx+1])) / 2
				}
			}
			ref[i] = int16(s / 3)
		}
		if len(d.playBuf) >= take {
			d.playBuf = d.playBuf[take:]
		} else {
			d.playBuf = d.playBuf[:0]
		}
		d.refHist = append(d.refHist, ref...)
		if len(d.refHist) > 16000 {
			d.refHist = d.refHist[len(d.refHist)-16000:]
		}
		micOn, muted, tone := d.micOn, d.st.MicMuted, d.MicTone
		hist := d.refHist
		dirty := d.dirty && time.Since(d.lastState) >= 200*time.Millisecond
		if dirty {
			d.dirty = false
			d.lastState = time.Now()
		}
		ledFrame := d.ledFrame(n)
		d.mu.Unlock()

		if micOn {
			buf := make([]byte, 1+link.MicFrameSize)
			buf[0] = link.ChanMic
			const delay = 40 // 2.5 ms echo path
			for i := 0; i < per; i++ {
				phase += 2 * math.Pi * 300 / link.MicRate
				var mic float64
				if !muted {
					mic = tone * math.Sin(phase)
					if j := len(hist) - per + i - delay; j >= 0 {
						mic += 0.5 * float64(hist[j])
						if j-80 >= 0 {
							mic += 0.2 * float64(hist[j-80])
						}
					}
				}
				binary.LittleEndian.PutUint16(buf[1+i*4:], uint16(clamp16(mic)))
				binary.LittleEndian.PutUint16(buf[1+i*4+2:], uint16(ref[i]))
			}
			d.mu.Lock()
			c, cctx := d.conn, d.connCtx
			d.mu.Unlock()
			if c != nil {
				d.write(cctx, c, websocket.MessageBinary, buf)
			}
		}
		if dirty {
			d.sendEvent(link.EvState, d.State())
		}
		if n%7 == 0 { // ~7 frames/s
			d.sendEvent(link.EvLedFrame, link.LedFrame{Leds: ledFrame})
		}
	}
}

func clamp16(v float64) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}

// ledFrame computes the 12 colours currently "lit" (called with d.mu held).
func (d *Device) ledFrame(tick int) []string {
	out := make([]string, 12)
	t := float64(tick) * 0.02
	l := d.st.Led
	scale := float64(l.Brightness) / 255
	base := parseHex(l.Color)
	if l.ShowVoice {
		switch d.st.VoicePhase {
		case link.PhaseWake, link.PhaseListening:
			for i := range out {
				out[i] = "#2060ff"
			}
			return out
		case link.PhaseThinking:
			for i := range out {
				v := 0.3 + 0.7*math.Max(0, math.Cos(t*6-float64(i)*math.Pi/6))
				out[i] = hex(scaleRGB([3]float64{150, 60, 255}, v))
			}
			return out
		case link.PhaseSpeaking:
			v := 0.5 + 0.5*math.Abs(math.Sin(t*5))
			for i := range out {
				out[i] = hex(scaleRGB([3]float64{0, 220, 255}, v))
			}
			return out
		case link.PhaseError:
			for i := range out {
				out[i] = "#ff0000"
			}
			return out
		}
	}
	switch l.Mode {
	case link.LedOff:
		for i := range out {
			out[i] = "#000000"
		}
	case link.LedPixels:
		for i := range out {
			c := [3]float64{}
			if i < len(l.Leds) {
				c = parseHex(l.Leds[i])
			}
			out[i] = hex(scaleRGB(c, scale))
		}
	case link.LedEffect:
		for i := range out {
			var c [3]float64
			switch l.Effect {
			case "rainbow":
				c = hsv(math.Mod(t*0.2+float64(i)/12, 1))
			case "breathe":
				c = scaleRGB(base, 0.2+0.8*(0.5+0.5*math.Sin(t*2)))
			case "fire", "candle":
				f := 0.6 + 0.4*math.Sin(t*13+float64(i)*1.7)*math.Sin(t*7.3+float64(i))
				c = scaleRGB([3]float64{255, 90, 10}, f)
			default:
				c = scaleRGB(base, 0.5+0.5*math.Sin(t*4+float64(i)))
			}
			out[i] = hex(scaleRGB(c, scale))
		}
	default:
		for i := range out {
			out[i] = hex(scaleRGB(base, scale))
		}
	}
	return out
}

func parseHex(s string) [3]float64 {
	var r, g, b int
	if len(s) == 7 && s[0] == '#' {
		fmt.Sscanf(s[1:], "%02x%02x%02x", &r, &g, &b)
	}
	return [3]float64{float64(r), float64(g), float64(b)}
}

func scaleRGB(c [3]float64, k float64) [3]float64 {
	return [3]float64{c[0] * k, c[1] * k, c[2] * k}
}

func hex(c [3]float64) string {
	cl := func(v float64) int { return int(math.Max(0, math.Min(255, math.Round(v)))) }
	return fmt.Sprintf("#%02x%02x%02x", cl(c[0]), cl(c[1]), cl(c[2]))
}

func hsv(h float64) [3]float64 {
	i := int(h * 6)
	f := h*6 - float64(i)
	q, t := 1-f, f
	var r, g, b float64
	switch i % 6 {
	case 0:
		r, g, b = 1, t, 0
	case 1:
		r, g, b = q, 1, 0
	case 2:
		r, g, b = 0, 1, t
	case 3:
		r, g, b = 0, q, 1
	case 4:
		r, g, b = t, 0, 1
	default:
		r, g, b = 1, 0, q
	}
	return [3]float64{r * 255, g * 255, b * 255}
}

// makeCover renders a small gradient JPEG as fake album art.
func makeCover() string {
	img := image.NewRGBA(image.Rect(0, 0, 300, 300))
	for y := 0; y < 300; y++ {
		for x := 0; x < 300; x++ {
			img.Set(x, y, color.RGBA{uint8(255 - y*200/300), uint8(80 + x*100/300), uint8(160 + y*90/300), 255})
		}
	}
	var buf bytes.Buffer
	jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80})
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// SetMicTone changes the fake mic tone amplitude (0 = echo only).
func (d *Device) SetMicTone(a float64) {
	d.mu.Lock()
	d.MicTone = a
	d.mu.Unlock()
}
