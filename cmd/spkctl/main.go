// spkctl is a manual test client for spkd (the hub's counterpart on the speaker side of the link).
//
//	spkctl -addr speaker.local:8770 -token-file token.txt state
//	spkctl ... volume 20            spkctl ... mute on|off
//	spkctl ... led solid #ff0000 [brightness]     led effect rainbow [#color] [brightness]
//	spkctl ... led off | led pixels #rrggbb x12   | led voice listening
//	spkctl ... eq 0 0 0 0 0 0 0 0 0 0             eq flat | eq bass | eq voice
//	spkctl ... amp 0|1|2                          mic-mute on|off
//	spkctl ... mic out.wav 3                      capture N seconds of [mic, ref] to a WAV
//	spkctl ... play file.wav [-duck]              48 kHz stereo S16 WAV (keep it short and quiet)
//	spkctl ... ir-send FREQ CODE | ir-learn KEY | bt on|off | night on|off [start stop] | airplay ACTION
//	spkctl ... events [seconds]                   print events
//	spkctl ... raw CMD [JSON-ARGS]                reboot
package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

type client struct {
	c       *websocket.Conn
	nextID  atomic.Uint64
	mu      sync.Mutex
	pending map[uint64]chan link.Envelope
	events  chan link.Envelope
	audio   chan []byte
	wmu     sync.Mutex
}

func dial(addr, token string) (*client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws://"+addr+link.WSPath, &websocket.DialOptions{
		HTTPHeader: map[string][]string{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(8 << 20)
	cl := &client{c: c, pending: map[uint64]chan link.Envelope{}, events: make(chan link.Envelope, 256), audio: make(chan []byte, 1024)}
	go cl.readLoop()
	return cl, nil
}

func (cl *client) readLoop() {
	for {
		typ, data, err := cl.c.Read(context.Background())
		if err != nil {
			close(cl.events)
			return
		}
		if typ == websocket.MessageBinary {
			select {
			case cl.audio <- data:
			default:
			}
			continue
		}
		var env link.Envelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		if env.Event != "" {
			select {
			case cl.events <- env:
			default:
			}
			continue
		}
		cl.mu.Lock()
		ch := cl.pending[env.ID]
		delete(cl.pending, env.ID)
		cl.mu.Unlock()
		if ch != nil {
			ch <- env
		}
	}
}

func (cl *client) call(cmd string, args any) (json.RawMessage, error) {
	id := cl.nextID.Add(1)
	ch := make(chan link.Envelope, 1)
	cl.mu.Lock()
	cl.pending[id] = ch
	cl.mu.Unlock()
	env := link.Envelope{ID: id, Cmd: cmd}
	if args != nil {
		env.Args, _ = json.Marshal(args)
	}
	b, _ := json.Marshal(env)
	cl.wmu.Lock()
	err := cl.c.Write(context.Background(), websocket.MessageText, b)
	cl.wmu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if !r.OK {
			return nil, fmt.Errorf("%s", r.Error)
		}
		return r.Result, nil
	case <-time.After(30 * time.Second):
		return nil, fmt.Errorf("timeout waiting for %s", cmd)
	}
}

func (cl *client) sendBinary(ch byte, data []byte) error {
	cl.wmu.Lock()
	defer cl.wmu.Unlock()
	return cl.c.Write(context.Background(), websocket.MessageBinary, append([]byte{ch}, data...))
}

func die(f string, a ...any) {
	fmt.Fprintf(os.Stderr, f+"\n", a...)
	os.Exit(1)
}

func pretty(raw json.RawMessage) {
	if len(raw) == 0 {
		fmt.Println("ok")
		return
	}
	var v any
	json.Unmarshal(raw, &v)
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

func main() {
	addr := flag.String("addr", "speaker.local:8770", "spkd address")
	token := flag.String("token", "", "bearer token")
	tokenFile := flag.String("token-file", "", "file with the bearer token")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		die("usage: spkctl [flags] <command> ... (see source header)")
	}
	tk := *token
	if tk == "" && *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			die("token file: %v", err)
		}
		tk = strings.TrimSpace(string(b))
	}
	cl, err := dial(*addr, tk)
	if err != nil {
		die("connect: %v", err)
	}
	defer cl.c.Close(websocket.StatusNormalClosure, "bye")
	run(cl, args)
}

func need(args []string, n int, usage string) {
	if len(args) < n {
		die("usage: spkctl %s", usage)
	}
}

func run(cl *client, args []string) {
	cmd, rest := args[0], args[1:]
	do := func(c string, a any) {
		r, err := cl.call(c, a)
		if err != nil {
			die("%s: %v", c, err)
		}
		pretty(r)
	}
	switch cmd {
	case "state":
		do(link.CmdStateGet, nil)
	case "volume":
		need(rest, 1, "volume N")
		n, _ := strconv.Atoi(rest[0])
		do(link.CmdVolumeSet, link.VolumeArgs{Level: n})
	case "mute":
		need(rest, 1, "mute on|off")
		do(link.CmdMute, link.OnArgs{On: rest[0] == "on"})
	case "mic-mute":
		need(rest, 1, "mic-mute on|off")
		do(link.CmdMicMute, link.OnArgs{On: rest[0] == "on"})
	case "led":
		need(rest, 1, "led off|solid|effect|pixels|voice ...")
		ledCmd(cl, rest)
	case "eq":
		need(rest, 1, "eq flat|bass|voice|b0..b9")
		var b []float64
		switch rest[0] {
		case "flat":
			b = make([]float64, 10)
		case "bass":
			b = []float64{6, 5, 3, 1, 0, 0, 0, 0, 0, 0}
		case "voice":
			b = []float64{-3, -2, -1, 0, 2, 3, 3, 1, 0, -1}
		default:
			for _, s := range rest {
				v, err := strconv.ParseFloat(s, 64)
				if err != nil {
					die("bad band %q", s)
				}
				b = append(b, v)
			}
		}
		do(link.CmdEqSet, link.EqArgs{Bands: b})
	case "amp":
		need(rest, 1, "amp N")
		n, _ := strconv.Atoi(rest[0])
		do(link.CmdAmpPreset, link.AmpArgs{Index: n})
	case "ir-send":
		need(rest, 2, "ir-send FREQ CODE")
		f, _ := strconv.Atoi(rest[0])
		do(link.CmdIRSend, link.IRSendArgs{Freq: f, Code: rest[1]})
	case "ir-learn":
		need(rest, 1, "ir-learn KEY")
		do(link.CmdIRLearn, link.IRLearnArgs{Key: rest[0]})
	case "bt":
		need(rest, 1, "bt on|off")
		do(link.CmdBTSet, link.BTArgs{Enabled: rest[0] == "on"})
	case "night":
		need(rest, 1, "night on|off [start stop]")
		a := link.NightArgs{Enabled: rest[0] == "on"}
		if len(rest) >= 3 {
			a.Start, a.Stop = rest[1], rest[2]
		}
		do(link.CmdNightSet, a)
	case "airplay":
		need(rest, 1, "airplay play|pause|playpause|next|prev")
		do(link.CmdAirPlayCtl, link.AirPlayControlArgs{Action: rest[0]})
	case "reboot":
		do(link.CmdReboot, nil)
	case "raw":
		need(rest, 1, "raw CMD [JSON]")
		var a any
		if len(rest) > 1 {
			if err := json.Unmarshal([]byte(rest[1]), &a); err != nil {
				die("bad json: %v", err)
			}
		}
		do(rest[0], a)
	case "events":
		secs := 10
		if len(rest) > 0 {
			secs, _ = strconv.Atoi(rest[0])
		}
		deadline := time.After(time.Duration(secs) * time.Second)
		for {
			select {
			case ev, ok := <-cl.events:
				if !ok {
					return
				}
				d := string(ev.Data)
				if len(d) > 300 {
					d = d[:300] + "..."
				}
				fmt.Printf("%s %s %s\n", time.Now().Format("15:04:05.000"), ev.Event, d)
			case <-deadline:
				return
			}
		}
	case "mic":
		need(rest, 2, "mic out.wav SECONDS")
		secs, _ := strconv.ParseFloat(rest[1], 64)
		micCapture(cl, rest[0], secs)
	case "play":
		need(rest, 1, "play file.wav [-duck]")
		duck := len(rest) > 1 && rest[1] == "-duck"
		playWav(cl, rest[0], duck)
	default:
		die("unknown command %q", cmd)
	}
}

func ledCmd(cl *client, rest []string) {
	st := map[string]any{}
	bright := func(i int) {
		if len(rest) > i {
			b, _ := strconv.Atoi(rest[i])
			st["brightness"] = b
		}
	}
	switch rest[0] {
	case "off":
		st["mode"] = "off"
	case "solid":
		need(rest, 2, "led solid #rrggbb [brightness]")
		st["mode"], st["color"] = "solid", rest[1]
		bright(2)
	case "effect":
		need(rest, 2, "led effect NAME [#color] [brightness]")
		st["mode"], st["effect"] = "effect", rest[1]
		if len(rest) > 2 {
			st["color"] = rest[2]
		}
		bright(3)
	case "pixels":
		need(rest, 13, "led pixels #rrggbb x12")
		st["mode"], st["leds"] = "pixels", rest[1:13]
	case "voice":
		need(rest, 2, "led voice PHASE")
		r, err := cl.call(link.CmdLedVoice, link.VoicePhaseArgs{Phase: rest[1]})
		if err != nil {
			die("%v", err)
		}
		pretty(r)
		return
	default:
		die("unknown led command")
	}
	r, err := cl.call(link.CmdLedSet, st)
	if err != nil {
		die("%v", err)
	}
	pretty(r)
}

func micCapture(cl *client, path string, secs float64) {
	if _, err := cl.call(link.CmdMicStart, nil); err != nil {
		die("mic.start: %v", err)
	}
	var pcm []byte
	deadline := time.After(time.Duration(secs * float64(time.Second)))
loop:
	for {
		select {
		case b := <-cl.audio:
			if len(b) > 1 && b[0] == link.ChanMic {
				pcm = append(pcm, b[1:]...)
			}
		case <-deadline:
			break loop
		}
	}
	cl.call(link.CmdMicStop, nil)
	hdr := make([]byte, 44)
	copy(hdr, "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], uint32(36+len(pcm)))
	copy(hdr[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(hdr[16:], 16)
	binary.LittleEndian.PutUint16(hdr[20:], 1)
	binary.LittleEndian.PutUint16(hdr[22:], link.MicChannels)
	binary.LittleEndian.PutUint32(hdr[24:], link.MicRate)
	binary.LittleEndian.PutUint32(hdr[28:], link.MicRate*link.MicChannels*2)
	binary.LittleEndian.PutUint16(hdr[32:], link.MicChannels*2)
	binary.LittleEndian.PutUint16(hdr[34:], 16)
	copy(hdr[36:], "data")
	binary.LittleEndian.PutUint32(hdr[40:], uint32(len(pcm)))
	if err := os.WriteFile(path, append(hdr, pcm...), 0o644); err != nil {
		die("write: %v", err)
	}
	fmt.Printf("wrote %s: %d frames of %d bytes (%.2f s), channels [mic, ref] @16 kHz\n", path, len(pcm)/link.MicFrameSize, link.MicFrameSize, float64(len(pcm))/float64(link.MicRate*link.MicChannels*2))
}

func playWav(cl *client, path string, duck bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		die("%v", err)
	}
	if len(b) < 44 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		die("not a WAV file")
	}
	// find fmt and data chunks
	var rate, ch, bits uint32
	var data []byte
	for p := 12; p+8 <= len(b); {
		id, sz := string(b[p:p+4]), int(binary.LittleEndian.Uint32(b[p+4:]))
		body := b[p+8:]
		if sz > len(body) {
			sz = len(body)
		}
		switch id {
		case "fmt ":
			ch = uint32(binary.LittleEndian.Uint16(body[2:]))
			rate = binary.LittleEndian.Uint32(body[4:])
			bits = uint32(binary.LittleEndian.Uint16(body[14:]))
		case "data":
			data = body[:sz]
		}
		p += 8 + sz + sz&1
	}
	if rate != link.PlayRate || ch != link.PlayChannels || bits != 16 {
		die("need 48 kHz stereo S16 WAV (have %d Hz %d ch %d bit): ffmpeg -i in -ar 48000 -ac 2 -sample_fmt s16 out.wav", rate, ch, bits)
	}
	if secs := float64(len(data)) / (48000 * 4); secs > 3 {
		die("refusing to play %.1f s: keep test sounds under 3 s", secs)
	}
	id := fmt.Sprintf("spkctl-%d", time.Now().Unix())
	if _, err := cl.call(link.CmdPlayStart, link.PlayArgs{StreamID: id, Duck: duck}); err != nil {
		die("play.start: %v", err)
	}
	const chunk = 48000 / 50 * 4 // 20 ms
	for i := 0; i < len(data); i += chunk {
		j := i + chunk
		if j > len(data) {
			j = len(data)
		}
		if err := cl.sendBinary(link.ChanPlay, data[i:j]); err != nil {
			die("send: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := cl.call(link.CmdPlayStop, link.PlayArgs{StreamID: id}); err != nil {
		die("play.stop: %v", err)
	}
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-cl.events:
			if !ok {
				return
			}
			if ev.Event == link.EvPlayDone {
				fmt.Println("play.done", string(ev.Data))
				return
			}
		case <-deadline:
			die("timeout waiting for play.done")
		}
	}
}
