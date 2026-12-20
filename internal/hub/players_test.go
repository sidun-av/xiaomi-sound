package hub

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/fakespkd"
	"github.com/sidun-av/xiaomi-sound/internal/hub/ha"
)

func haRig(t *testing.T) (*rig, *ha.Fake) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f := ha.NewFake("ha-secret-token")
	ha.SeedDemo(f)
	url, err := f.Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, func(c *Config) {
		c.HAURL, c.HAToken = url, "ha-secret-token"
		c.Players, _ = ParsePlayers(DemoPlayersJSON)
	})
	waitFor(t, "ha link", 3*time.Second, r.h.haUp)
	return r, f
}

func getPlayers(t *testing.T, r *rig) map[string]Player {
	t.Helper()
	c, b := do(t, "GET", r.base+"/api/players", "", nil)
	if c != 200 {
		t.Fatalf("players %d %s", c, b)
	}
	var l []Player
	if err := json.Unmarshal([]byte(b), &l); err != nil {
		t.Fatal(err)
	}
	m := map[string]Player{}
	for _, p := range l {
		m[p.ID] = p
	}
	return m
}

func TestParsePlayers(t *testing.T) {
	l, err := ParsePlayers("")
	if err != nil || len(l) != 1 || l[0].MAEntity != "media_player.xiaomi_sound" {
		t.Fatalf("default: %v %+v", err, l)
	}
	l, err = ParsePlayers(DemoPlayersJSON)
	if err != nil || len(l) != 2 || l[1].Color != "space_gray" {
		t.Fatalf("demo: %v %+v", err, l)
	}
	for _, bad := range []string{`[{"id":"a b","kind":"ha","entity":"x"}]`, `[{"id":"a","kind":"ha"}]`, `[{"id":"a","kind":"zzz"}]`,
		`[{"id":"a","kind":"native"},{"id":"b","kind":"native"}]`, `[{"id":"a","kind":"ha","entity":"x"},{"id":"a","kind":"ha","entity":"y"}]`, `{`} {
		if _, err := ParsePlayers(bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func mustPlayers(t *testing.T) []PlayerConfig {
	t.Helper()
	l, err := ParsePlayers(DemoPlayersJSON)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestPlayersWithoutHA(t *testing.T) {
	r := newRig(t, nil)
	m := getPlayers(t, r)
	if len(m) != 1 || !m["xiaomi"].Online {
		t.Fatalf("without HA only the native speaker: %+v", m)
	}
	if c, _ := do(t, "POST", r.base+"/api/players/homepod/play", "", nil); c != 404 {
		t.Fatalf("HA player without HA: %d", c)
	}
	if c, _ := do(t, "POST", r.base+"/api/players/xiaomi/group", `{"with":["x"]}`, nil); c != 503 {
		t.Fatalf("group without HA: %d", c)
	}
}

func TestPlayersLiveAndActions(t *testing.T) {
	r, f := haRig(t)
	m := getPlayers(t, r)
	hp := m["homepod"]
	if !hp.Online || hp.State != "playing" || hp.Title == "" || hp.App != "Music Assistant" || hp.Volume != 35 || !hp.HasArt ||
		hp.Model != "homepod_mini" || hp.Room != "Kitchen" || hp.Color != "space_gray" {
		t.Fatalf("homepod: %+v", hp)
	}
	for _, f := range []string{"volume", "mute", "transport", "group"} {
		if !strings.Contains(strings.Join(hp.Features, ","), f) {
			t.Fatalf("homepod features %v lack %s", hp.Features, f)
		}
	}
	x := m["xiaomi"]
	if !x.Online || x.Kind != "native" || !strings.Contains(strings.Join(x.Features, ","), "group") {
		t.Fatalf("xiaomi: %+v", x)
	}
	// /api/state carries the list too
	if _, b := do(t, "GET", r.base+"/api/state", "", nil); !strings.Contains(b, `"players":[`) || !strings.Contains(b, `"homepod"`) {
		t.Fatalf("state without players: %.300s", b)
	}

	// volume → MA entity; the change comes back over the subscription
	if c, b := do(t, "POST", r.base+"/api/players/homepod/volume", `{"level":62}`, nil); c != 200 {
		t.Fatalf("volume %d %s", c, b)
	}
	waitFor(t, "volume 62", 2*time.Second, func() bool { return getPlayers(t, r)["homepod"].Volume == 62 })
	calls := f.Calls()
	if l := calls[len(calls)-1]; l.Entity != "media_player.homepod_ma" || l.Service != "volume_set" || l.Data["volume_level"] != 0.62 {
		t.Fatalf("volume call %+v", l)
	}
	do(t, "POST", r.base+"/api/players/homepod/mute", `{"on":true}`, nil)
	waitFor(t, "muted", 2*time.Second, func() bool { return getPlayers(t, r)["homepod"].Muted })
	do(t, "POST", r.base+"/api/players/homepod/pause", "", nil)
	waitFor(t, "paused", 2*time.Second, func() bool { return getPlayers(t, r)["homepod"].State == "paused" })
	before := getPlayers(t, r)["homepod"]
	do(t, "POST", r.base+"/api/players/homepod/next", "", nil)
	waitFor(t, "next track", 2*time.Second, func() bool {
		p := getPlayers(t, r)["homepod"]
		return p.Title != before.Title && p.ArtID != before.ArtID
	})

	// validation and errors
	for _, tc := range []struct {
		path, body string
		code       int
	}{
		{"/api/players/homepod/volume", `{"level":101}`, 400},
		{"/api/players/homepod/volume", `{}`, 400},
		{"/api/players/homepod/mute", `{}`, 400},
		{"/api/players/homepod/dance", ``, 400},
		{"/api/players/nope/play", ``, 404},
		{"/api/players/homepod/group", `{"with":["homepod"]}`, 400},
		{"/api/players/homepod/group", `{"with":["ghost"]}`, 400},
		{"/api/players/homepod/volume", `{bad`, 400},
	} {
		c, b := do(t, "POST", r.base+tc.path, tc.body, nil)
		if c != tc.code || !strings.Contains(b, `"error"`) {
			t.Fatalf("%s %s: %d %s", tc.path, tc.body, c, b)
		}
	}

	// group: the HomePod leads, the Xiaomi's MA player joins
	if c, b := do(t, "POST", r.base+"/api/players/homepod/group", `{"with":["xiaomi"]}`, nil); c != 200 {
		t.Fatalf("group %d %s", c, b)
	}
	waitFor(t, "grouped", 2*time.Second, func() bool {
		m := getPlayers(t, r)
		return strings.Join(m["homepod"].Group, ",") == "homepod,xiaomi" &&
			strings.Join(m["xiaomi"].Group, ",") == "homepod,xiaomi"
	})
	if l := f.Calls()[len(f.Calls())-1]; l.Service != "join" || l.Entity != "media_player.homepod_ma" {
		t.Fatalf("join call %+v", l)
	}
	if c, _ := do(t, "POST", r.base+"/api/players/xiaomi/ungroup", "", nil); c != 200 {
		t.Fatalf("ungroup %d", c)
	}
	waitFor(t, "ungrouped", 2*time.Second, func() bool {
		m := getPlayers(t, r)
		return len(m["homepod"].Group) == 0 && len(m["xiaomi"].Group) == 0
	})
	if l := f.Calls()[len(f.Calls())-1]; l.Service != "unjoin" || l.Entity != "media_player.xiaomi_sound" {
		t.Fatalf("unjoin call %+v", l)
	}

	// native actions still go to the speaker
	if c, _ := do(t, "POST", r.base+"/api/players/xiaomi/volume", `{"level":33}`, nil); c != 200 || r.fake.State().Volume != 33 {
		t.Fatalf("native volume %d", r.fake.State().Volume)
	}
}

func TestPlayerArtProxy(t *testing.T) {
	r, f := haRig(t)
	p := getPlayers(t, r)["homepod"]
	req := r.base + "/api/players/homepod/art"
	c, b := do(t, "GET", req, "", nil)
	if c != 200 || !strings.HasPrefix(b, "\x89PNG") {
		t.Fatalf("art %d %.40q", c, b)
	}
	if c, _ := do(t, "GET", req, "", map[string]string{"If-None-Match": `"` + p.ArtID + `"`}); c != 304 {
		t.Fatalf("art etag %d", c)
	}
	// the HA token never reaches the browser
	for _, path := range []string{"/api/players", "/api/state"} {
		if _, b := do(t, "GET", r.base+path, "", nil); strings.Contains(b, "ha-secret-token") || strings.Contains(b, "media_player_proxy") {
			t.Fatalf("%s leaks HA details: %.200s", path, b)
		}
	}
	// the native speaker's AirPlay cover (fake speaker plays with a cover)
	if c, _ := do(t, "GET", r.base+"/api/players/xiaomi/art", "", nil); c != 200 {
		t.Fatalf("xiaomi art %d", c)
	}
	// nothing playing → 404
	f.Patch("media_player.homepod_ma", "idle", map[string]any{"media_title": nil, "media_artist": nil, "entity_picture": nil})
	f.Patch("media_player.homepod_atv", "idle", map[string]any{"media_title": nil, "media_artist": nil, "entity_picture": nil})
	waitFor(t, "idle", 2*time.Second, func() bool { return !getPlayers(t, r)["homepod"].HasArt })
	if c, _ := do(t, "GET", req, "", nil); c != 404 {
		t.Fatalf("no art: %d", c)
	}
}

func TestPlayersHADown(t *testing.T) {
	r, f := haRig(t)
	f.SetDown(true)
	waitFor(t, "ha down", 3*time.Second, func() bool { return !r.h.haUp() })
	p := getPlayers(t, r)["homepod"]
	if p.Online {
		t.Fatalf("online while HA is down: %+v", p)
	}
	if c, b := do(t, "POST", r.base+"/api/players/homepod/play", "", nil); c != 503 || !strings.Contains(b, "Home Assistant") {
		t.Fatalf("play while down: %d %s", c, b)
	}
	// the native speaker keeps working
	if c, _ := do(t, "POST", r.base+"/api/players/xiaomi/mute", `{"on":true}`, nil); c != 200 {
		t.Fatalf("native mute while HA down: %d", c)
	}
}

func TestPlayersSSE(t *testing.T) {
	r, f := haRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ch := sseEvents(t, ctx, r.base+"/api/events")
	go func() {
		time.Sleep(300 * time.Millisecond)
		f.Patch("media_player.homepod_ma", "", map[string]any{"volume_level": 0.11})
	}()
	for ev := range ch {
		if ev[0] == "players" && strings.Contains(ev[1], `"volume":11`) {
			return
		}
	}
	t.Fatal("no players event after an HA change")
}

// sseEvents streams [event, data] pairs until ctx ends.
func sseEvents(t *testing.T, ctx context.Context, url string) <-chan [2]string {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan [2]string, 64)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		ev := ""
		for sc.Scan() {
			line := sc.Text()
			if e, ok := strings.CutPrefix(line, "event: "); ok {
				ev = e
			} else if d, ok := strings.CutPrefix(line, "data: "); ok {
				ch <- [2]string{ev, d}
			}
		}
	}()
	return ch
}

// TestRealHAPlayersSmoke builds the player list from the real Home Assistant, read-only
// (the HA client refuses service calls; nothing is posted).
// Run: HA_SMOKE=1 HA_URL=… HA_TOKEN=… go test ./internal/hub -run RealHAPlayers -v
func TestRealHAPlayersSmoke(t *testing.T) {
	if os.Getenv("HA_SMOKE") != "1" {
		t.Skip("HA_SMOKE=1 not set")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	fake := fakespkd.New("tok", log)
	addr, _ := fake.Listen(ctx, "127.0.0.1:0")
	h, err := New(Config{SpeakerAddr: addr, SpeakerToken: "tok", DevNoAuth: true, HAURL: os.Getenv("HA_URL"), HAToken: os.Getenv("HA_TOKEN"), Players: mustPlayers(t)}, log)
	if err != nil {
		t.Fatal(err)
	}
	h.pl.ha.ReadOnly = true
	hl, _ := net.Listen("tcp", "127.0.0.1:0")
	el, _ := net.Listen("tcp", "127.0.0.1:0")
	go h.Serve(ctx, hl, el)
	waitFor(t, "real HA", 10*time.Second, h.haUp)
	for _, p := range h.Players() {
		p.Features = nil
		b, _ := json.Marshal(p)
		t.Logf("player %s", b)
		if p.ID == "homepod" && !p.Online {
			t.Fatal("HomePod not online in the real HA")
		}
	}
	if err := h.PlayerAction(ctx, "homepod", "play", PlayerArgs{}); err == nil {
		t.Fatal("read-only client allowed a service call")
	}
}
