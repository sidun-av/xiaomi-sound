package hub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/sidun-av/xiaomi-sound/internal/esphome"
	"github.com/sidun-av/xiaomi-sound/internal/esphome/pb"
	"github.com/sidun-av/xiaomi-sound/internal/fakespkd"
)

type rig struct {
	h       *Hub
	fake    *fakespkd.Device
	base    string
	espAddr string
	cancel  context.CancelFunc
}

func newRig(t *testing.T, mut func(*Config)) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() && os.Getenv("HUB_LOG") != "" {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	fake := fakespkd.New("tok", log)
	addr, err := fake.Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{SpeakerAddr: addr, SpeakerToken: "tok", DevNoAuth: true, FFmpeg: "ffmpeg", AEC: true, DataDir: t.TempDir()}
	if mut != nil {
		mut(&cfg)
	}
	h, err := New(cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	hl, _ := net.Listen("tcp", "127.0.0.1:0")
	el, _ := net.Listen("tcp", "127.0.0.1:0")
	go h.Serve(ctx, hl, el)
	r := &rig{h: h, fake: fake, base: "http://" + hl.Addr().String(), espAddr: el.Addr().String(), cancel: cancel}
	t.Cleanup(cancel)
	waitFor(t, "speaker link", 3*time.Second, func() bool { _, ok := h.devState(); return ok })
	return r
}

func waitFor(t *testing.T, what string, d time.Duration, f func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func do(t *testing.T, method, url, body string, hdr map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHTTPAuthAndAdmin(t *testing.T) {
	r := newRig(t, func(c *Config) { c.DevNoAuth = false; c.ProxySecret = "s3cret" })
	user := map[string]string{"X-Proxy-Secret": "s3cret", "X-authentik-username": "kid", "X-authentik-groups": "family"}
	admin := map[string]string{"X-Proxy-Secret": "s3cret", "X-authentik-username": "dad", "X-authentik-groups": "family|authentik Admins"}

	if c, _ := do(t, "GET", r.base+"/healthz", "", nil); c != 200 {
		t.Fatalf("healthz %d", c)
	}
	if c, _ := do(t, "GET", r.base+"/api/state", "", nil); c != 403 {
		t.Fatalf("no secret: %d", c)
	}
	if c, _ := do(t, "GET", r.base+"/", "", map[string]string{"X-Proxy-Secret": "nope"}); c != 403 {
		t.Fatalf("bad secret on /: %d", c)
	}
	if c, b := do(t, "GET", r.base+"/api/state", "", user); c != 200 || !strings.Contains(b, `"connected":true`) {
		t.Fatalf("state %d %s", c, b)
	}
	if c, _ := do(t, "GET", r.base+"/api/diag", "", user); c != 403 {
		t.Fatalf("diag as user: %d", c)
	}
	if c, _ := do(t, "POST", r.base+"/api/reboot", "{}", user); c != 403 {
		t.Fatalf("reboot as user: %d", c)
	}
	if c, _ := do(t, "GET", r.base+"/api/diag", "", admin); c != 200 {
		t.Fatalf("diag as admin: %d", c)
	}
	if c, b := do(t, "GET", r.base+"/api/me", "", admin); c != 200 || !strings.Contains(b, `"admin":true`) {
		t.Fatalf("me %d %s", c, b)
	}
	if c, b := do(t, "POST", r.base+"/api/volume", `{"level":101}`, user); c != 400 {
		t.Fatalf("bad volume accepted: %d %s", c, b)
	}
	if c, _ := do(t, "POST", r.base+"/api/volume", `{"level":61}`, user); c != 200 {
		t.Fatalf("volume %d", c)
	}
	if r.fake.State().Volume != 61 {
		t.Fatalf("fake volume %d", r.fake.State().Volume)
	}
	if c, _ := do(t, "POST", r.base+"/api/eq/preset", `{"name":"Ночь"}`, user); c != 200 {
		t.Fatalf("preset %d", c)
	}
	if got := r.fake.State().Eq[0]; got != -6 {
		t.Fatalf("night preset band0 %v", got)
	}
	// LED: fields not sent keep their value
	do(t, "POST", r.base+"/api/led", `{"mode":"solid","color":"#112233","brightness":50,"show_voice":true}`, user)
	do(t, "POST", r.base+"/api/led", `{"brightness":99}`, user)
	if l := r.fake.State().Led; l.Color != "#112233" || l.Brightness != 99 || !l.ShowVoice {
		t.Fatalf("led merge: %+v", l)
	}
	if c, _ := do(t, "POST", r.base+"/api/media", `{"action":"pause"}`, user); c != 200 || r.fake.State().AirPlay.Playing {
		t.Fatalf("airplay pause: %d", c)
	}
	if c, _ := do(t, "GET", r.base+"/api/cover", "", user); c != 200 {
		t.Fatalf("cover %d", c)
	}
	// settings persisted
	b, _ := os.ReadFile(r.h.store.path)
	if !strings.Contains(string(b), `"night"`) {
		t.Fatalf("settings not saved: %s", b)
	}
}

func TestSSE(t *testing.T) {
	r := newRig(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", r.base+"/api/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	seen := map[string]bool{}
	sc := bufio.NewScanner(resp.Body)
	go func() { time.Sleep(200 * time.Millisecond); r.h.SetVolume(12) }()
	for sc.Scan() && len(seen) < 5 {
		if ev, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			seen[ev] = true
		}
	}
	for _, e := range []string{"state", "voice", "airplay", "players", "led"} {
		if !seen[e] {
			t.Fatalf("no %q event (got %v)", e, seen)
		}
	}
}

// haConn is a minimal ESPHome API client.
type haConn struct {
	t  *testing.T
	nc net.Conn
	br *bufio.Reader
	ch chan proto.Message
}

func dialHA(t *testing.T, addr string) *haConn {
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c := &haConn{t: t, nc: nc, br: bufio.NewReader(nc), ch: make(chan proto.Message, 4096)}
	go func() {
		for {
			m, err := esphome.ReadMessage(c.br)
			if err != nil {
				close(c.ch)
				return
			}
			c.ch <- m
		}
	}()
	t.Cleanup(func() { nc.Close() })
	return c
}

func (c *haConn) send(m proto.Message) {
	if err := esphome.WriteMessage(c.nc, m); err != nil {
		c.t.Fatal(err)
	}
}

// expect returns the first message for which f is true.
func (c *haConn) expect(what string, d time.Duration, f func(proto.Message) bool) proto.Message {
	c.t.Helper()
	tm := time.After(d)
	for {
		select {
		case m, ok := <-c.ch:
			if !ok {
				c.t.Fatalf("connection closed waiting for %s", what)
			}
			if f(m) {
				return m
			}
		case <-tm:
			c.t.Fatalf("timeout waiting for %s", what)
		}
	}
}

func TestESPHomeHandshake(t *testing.T) {
	r := newRig(t, nil)
	c := dialHA(t, r.espAddr)
	c.send(&pb.HelloRequest{ClientInfo: "test", ApiVersionMajor: 1, ApiVersionMinor: 14})
	hr := c.expect("hello", time.Second, func(m proto.Message) bool { _, ok := m.(*pb.HelloResponse); return ok }).(*pb.HelloResponse)
	if hr.GetName() != "xiaomi-sound" || hr.GetApiVersionMajor() != 1 {
		t.Fatalf("hello %+v", hr)
	}
	c.send(&pb.DeviceInfoRequest{})
	di := c.expect("device info", time.Second, func(m proto.Message) bool { _, ok := m.(*pb.DeviceInfoResponse); return ok }).(*pb.DeviceInfoResponse)
	if di.GetVoiceAssistantFeatureFlags() != VoiceFeatures || di.GetMacAddress() != DefaultMAC {
		t.Fatalf("device info %+v", di)
	}
	c.send(&pb.ListEntitiesRequest{})
	n := 0
	c.expect("list done", time.Second, func(m proto.Message) bool {
		if _, ok := m.(*pb.ListEntitiesDoneResponse); ok {
			return true
		}
		n++
		return false
	})
	if n != 22 {
		t.Fatalf("%d entities, want 22", n)
	}
	c.send(&pb.SubscribeStatesRequest{})
	c.expect("volume state", time.Second, func(m proto.Message) bool { _, ok := m.(*pb.MediaPlayerStateResponse); return ok })
	c.send(&pb.PingRequest{})
	c.expect("pong", time.Second, func(m proto.Message) bool { _, ok := m.(*pb.PingResponse); return ok })
	// a change on the speaker reaches HA
	r.h.SetVolume(77)
	c.expect("pushed volume", time.Second, func(m proto.Message) bool {
		s, ok := m.(*pb.MediaPlayerStateResponse)
		return ok && math.Abs(float64(s.GetVolume())-0.77) < 0.001
	})
	c.send(&pb.DisconnectRequest{})
	c.expect("disconnect", time.Second, func(m proto.Message) bool { _, ok := m.(*pb.DisconnectResponse); return ok })
}

// noiseWAV is a 48 kHz mono WAV of white noise at -20 dBFS (the fake device is silent: nothing is audible).
func noiseWAV(sec float64) []byte {
	n := int(48000 * sec)
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(36+2*n))
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(48000), uint32(96000), uint16(2), uint16(16)} {
		binary.Write(&b, binary.LittleEndian, v)
	}
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(2*n))
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < n; i++ {
		binary.Write(&b, binary.LittleEndian, int16(rng.NormFloat64()*3277))
	}
	return b.Bytes()
}

// TestAECOnFakeEcho streams the mic to a fake HA while media plays and compares
// the echo left in the stream with AEC off and on.
func TestAECOnFakeEcho(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	wav := noiseWAV(6)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(wav) }))
	defer srv.Close()

	measure := func(aecOn bool) float64 {
		r := newRig(t, func(c *Config) { c.AEC = aecOn })
		r.fake.SetMicTone(0) // only echo in the mic
		c := dialHA(t, r.espAddr)
		c.send(&pb.HelloRequest{ClientInfo: "test", ApiVersionMajor: 1, ApiVersionMinor: 20})
		c.send(&pb.SubscribeVoiceAssistantRequest{Subscribe: true, Flags: 4})
		c.expect("pipeline start", 3*time.Second, func(m proto.Message) bool { _, ok := m.(*pb.VoiceAssistantRequest); return ok })
		c.send(&pb.VoiceAssistantResponse{Port: 0})
		r.h.out.playMedia(srv.URL+"/n.wav", false)
		// skip 3 s (playback start + AEC convergence), then measure 2 s
		var pcm []int16
		start := time.Now()
		for time.Since(start) < 5*time.Second {
			m := c.expect("audio", 2*time.Second, func(m proto.Message) bool { _, ok := m.(*pb.VoiceAssistantAudio); return ok }).(*pb.VoiceAssistantAudio)
			if time.Since(start) < 3*time.Second {
				continue
			}
			d := m.GetData()
			for i := 0; i+1 < len(d); i += 2 {
				pcm = append(pcm, int16(binary.LittleEndian.Uint16(d[i:])))
			}
		}
		var e float64
		for _, s := range pcm {
			e += float64(s) * float64(s)
		}
		r.cancel()
		return 10 * math.Log10(e/float64(len(pcm))+1e-9)
	}
	off := measure(false)
	on := measure(true)
	t.Logf("echo power in the mic stream during playback: AEC off %.1f dB, AEC on %.1f dB → ERLE %.1f dB", off, on, off-on)
	if off-on < 15 {
		t.Fatalf("AEC removed only %.1f dB", off-on)
	}
}

func TestUpsampler(t *testing.T) {
	u := newUpsampler()
	in := make([]byte, 3200) // 100 ms 1 kHz tone at 16 kHz
	for i := 0; i < 1600; i++ {
		binary.LittleEndian.PutUint16(in[2*i:], uint16(int16(10000*math.Sin(2*math.Pi*1000*float64(i)/16000))))
	}
	out := u.process(in)
	if len(out) != len(in)*6 {
		t.Fatalf("len %d", len(out))
	}
	// steady-state amplitude ≈ 10000 and both channels equal
	var mx float64
	for i := 2000; i < len(out)/4; i++ {
		l := int16(binary.LittleEndian.Uint16(out[4*i:]))
		r := int16(binary.LittleEndian.Uint16(out[4*i+2:]))
		if l != r {
			t.Fatal("channels differ")
		}
		mx = math.Max(mx, math.Abs(float64(l)))
	}
	if mx < 9000 || mx > 11000 {
		t.Fatalf("amplitude %v", mx)
	}
}

func TestSettingsPersist(t *testing.T) {
	dir := t.TempDir()
	st, _ := OpenStore(dir)
	st.Update(func(s *Settings) { s.EqPreset = PresetVoice; s.EqCustom[3] = 2.5 })
	st2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	g := st2.Get()
	if g.EqPreset != PresetVoice || g.EqCustom[3] != 2.5 {
		t.Fatalf("%+v", g)
	}
	b, _ := json.Marshal(g)
	if !strings.Contains(string(b), `"voice"`) {
		t.Fatal(string(b))
	}
}
