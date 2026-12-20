package ha

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	end := time.Now().Add(3 * time.Second)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestEntitiesEventApply(t *testing.T) {
	st := map[string]Entity{}
	var ev EntitiesEvent
	json.Unmarshal([]byte(`{"a":{"media_player.k":{"s":"idle","a":{"volume_level":0.3,"friendly_name":"K"},"c":"x","lc":1.5,"lu":1.5}}}`), &ev)
	ev.Apply(st)
	if e := st["media_player.k"]; e.State != "idle" || e.Str("friendly_name") != "K" {
		t.Fatalf("add: %+v", e)
	}
	ev = EntitiesEvent{}
	json.Unmarshal([]byte(`{"c":{"media_player.k":{"+":{"s":"playing","a":{"media_title":"T"},"lc":2,"c":{"id":"y"}},"-":{"a":["friendly_name"]}}}}`), &ev)
	ev.Apply(st)
	e := st["media_player.k"]
	if e.State != "playing" || e.Str("media_title") != "T" || e.Str("friendly_name") != "" {
		t.Fatalf("change: %+v", e)
	}
	if v, _ := e.Float("volume_level"); v != 0.3 {
		t.Fatalf("kept attr: %v", v)
	}
	ev = EntitiesEvent{}
	json.Unmarshal([]byte(`{"r":["media_player.k"]}`), &ev)
	ev.Apply(st)
	if len(st) != 0 {
		t.Fatal("remove")
	}
}

func TestClientLiveStateAndCalls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := NewFake("tok")
	SeedDemo(f)
	url, err := f.Listen(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(url+"/", "tok", []string{"media_player.homepod_ma", "media_player.homepod_atv", "media_player.nope"}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	var changes atomic.Int32
	c.OnChange = func() { changes.Add(1) }
	go c.Run(ctx)
	waitFor(t, "connected", c.Connected)
	e, ok := c.State("media_player.homepod_ma")
	if !ok || e.State != "playing" || e.Str("media_title") == "" {
		t.Fatalf("initial state %+v", e)
	}
	if _, ok := c.State("media_player.xiaomi_sound"); ok {
		t.Fatal("subscribed to an entity that was not asked for")
	}
	if err := c.Call(ctx, "media_player", "volume_set", "media_player.homepod_ma", map[string]any{"volume_level": 0.55}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "volume change", func() bool {
		e, _ := c.State("media_player.homepod_ma")
		v, _ := e.Float("volume_level")
		return v == 0.55
	})
	// a failing service is a ServiceError
	err = c.Call(ctx, "media_player", "volume_set", "media_player.homepod_ma", map[string]any{"volume_level": 7})
	var se *ServiceError
	if !errors.As(err, &se) {
		t.Fatalf("want ServiceError, got %v", err)
	}
	// external change arrives as a diff
	f.Patch("media_player.homepod_atv", "paused", map[string]any{"app_name": nil, "media_title": "Other"})
	waitFor(t, "diff", func() bool {
		e, _ := c.State("media_player.homepod_atv")
		return e.State == "paused" && e.Str("media_title") == "Other" && e.Str("app_name") == ""
	})
	// HA goes away: state is dropped, calls fail fast; it comes back by itself
	f.SetDown(true)
	waitFor(t, "disconnect", func() bool { return !c.Connected() })
	if _, ok := c.State("media_player.homepod_ma"); ok {
		t.Fatal("stale state kept after disconnect")
	}
	if err := c.Call(ctx, "media_player", "media_play", "media_player.homepod_ma", nil); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("call while down: %v", err)
	}
	f.SetDown(false)
	end := time.Now().Add(5 * time.Second)
	for !c.Connected() && time.Now().Before(end) {
		time.Sleep(20 * time.Millisecond)
	}
	if !c.Connected() {
		t.Fatal("no reconnect")
	}
	if changes.Load() < 3 {
		t.Fatalf("OnChange calls: %d", changes.Load())
	}
	// read-only clients never call services
	c.ReadOnly = true
	if err := c.Call(ctx, "media_player", "media_play", "media_player.homepod_ma", nil); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only: %v", err)
	}
}

func TestClientBadToken(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := NewFake("tok")
	url, _ := f.Listen(ctx, "127.0.0.1:0")
	c, _ := New(url, "wrong", nil, quiet())
	err := c.session(ctx)
	if !errors.Is(err, errAuth) {
		t.Fatalf("want auth error, got %v", err)
	}
}

func TestFetchToken(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := NewFake("tok")
	url, _ := f.Listen(ctx, "127.0.0.1:0")
	c, _ := New(url, "tok", nil, quiet())
	resp, err := c.Fetch(ctx, "/api/media_player_proxy/media_player.x?token=a&cache=2")
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("fetch: %v %v", err, resp)
	}
	resp.Body.Close()
	if _, _, err := c.resolve("file:///etc/passwd"); err == nil {
		t.Fatal("non-http picture url accepted")
	}
	if u, tok, _ := c.resolve("http://elsewhere.example/x.jpg"); tok || !strings.HasPrefix(u, "http://elsewhere") {
		t.Fatal("token would leak to another host")
	}
}

// TestRealHASmoke reads the HomePod entities from a real Home Assistant
// (GET only, never a service call). Run: HA_SMOKE=1 HA_URL=… HA_TOKEN=… go test -run RealHA -v
func TestRealHASmoke(t *testing.T) {
	if os.Getenv("HA_SMOKE") != "1" {
		t.Skip("HA_SMOKE=1 not set")
	}
	ids := []string{"media_player.homepod_ma", "media_player.homepod_atv", "media_player.xiaomi_sound"}
	c, err := New(os.Getenv("HA_URL"), os.Getenv("HA_TOKEN"), ids, quiet())
	if err != nil {
		t.Fatal(err)
	}
	c.ReadOnly = true
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rest, err := c.FetchStates(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rest {
		t.Logf("REST %s state=%s title=%q artist=%q app=%q vol=%v muted=%v pic=%v group=%v features=%v",
			e.ID, e.State, e.Str("media_title"), e.Str("media_artist"), e.Str("app_name"), e.Attr["volume_level"],
			e.Attr["is_volume_muted"], e.Str("entity_picture") != "", e.Strings("group_members"), e.Attr["supported_features"])
	}
	go c.Run(ctx)
	waitFor(t, "websocket subscription", c.Connected)
	for _, id := range ids {
		e, ok := c.State(id)
		t.Logf("WS   %s ok=%v state=%s title=%q", id, ok, e.State, e.Str("media_title"))
		if id == "media_player.homepod_ma" && !ok {
			t.Fatal("media_player.homepod_ma missing over the websocket")
		}
	}
}
