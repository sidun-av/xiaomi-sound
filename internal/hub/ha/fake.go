package ha

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"
)

// Fake is an in-process Home Assistant for tests and `hub -fake`: the WebSocket API
// (auth, subscribe_entities, get_states, call_service for media_player, ping) and
// /api/media_player_proxy/ pictures. Services change the fake states the way
// Music Assistant / HA would, so the panel sees its own actions come back.
type Fake struct {
	Token string

	mu     sync.Mutex
	states map[string]Entity
	subs   map[*fakeConn]int // conn → subscribe_entities id
	calls  []FakeCall
	down   bool
	// Mirror: an MA entity → the entity that reports the same device's metadata
	// (HomePod: homepod_ma → homepod_atv); transport and metadata are copied over.
	Mirror map[string]string
}

// FakeCall is a recorded call_service.
type FakeCall struct {
	Domain, Service, Entity string
	Data                    map[string]any
}

// fakeConn: messages go out in order through one writer goroutine.
type fakeConn struct {
	c   *websocket.Conn
	out chan []byte
}

func (fc *fakeConn) send(_ context.Context, v any) {
	b, _ := json.Marshal(v)
	select {
	case fc.out <- b:
	default: // a stuck client loses messages, like HA would drop it
	}
}

func (fc *fakeConn) writer(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-fc.out:
			if fc.c.Write(ctx, websocket.MessageText, b) != nil {
				return
			}
		}
	}
}

// NewFake makes an empty fake HA that accepts token.
func NewFake(token string) *Fake {
	return &Fake{Token: token, states: map[string]Entity{}, subs: map[*fakeConn]int{}, Mirror: map[string]string{}}
}

// Calls returns the recorded service calls.
func (f *Fake) Calls() []FakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]FakeCall(nil), f.calls...)
}

// Get returns a fake state.
func (f *Fake) Get(id string) (Entity, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.states[id]
	return e, ok
}

// Set replaces an entity's state and attributes (nil attrs keep the old ones) and
// pushes the change to subscribers.
func (f *Fake) Set(id, state string, attrs map[string]any) {
	f.mu.Lock()
	f.set(id, state, attrs)
	f.mu.Unlock()
}

// Patch merges attributes (and the state, when not empty).
func (f *Fake) Patch(id, state string, attrs map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := f.states[id]
	m := map[string]any{}
	for k, v := range e.Attr {
		m[k] = v
	}
	for k, v := range attrs {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	if state == "" {
		state = e.State
	}
	f.set(id, state, m)
}

// set: f.mu held.
func (f *Fake) set(id, state string, attrs map[string]any) {
	old, existed := f.states[id]
	if attrs == nil {
		attrs = old.Attr
	}
	attrs = normaliseJSON(attrs)
	e := Entity{ID: id, State: state, Attr: attrs}
	f.states[id] = e
	var ev map[string]any
	if !existed {
		ev = map[string]any{"a": map[string]any{id: map[string]any{"s": state, "a": attrs, "c": "fake", "lc": 0, "lu": 0}}}
	} else {
		plus := map[string]any{"lu": 0}
		if state != old.State {
			plus["s"] = state
			plus["lc"] = 0
		}
		changed := map[string]any{}
		for k, v := range attrs {
			if ov, ok := old.Attr[k]; !ok || !jsonEqual(ov, v) {
				changed[k] = v
			}
		}
		if len(changed) > 0 {
			plus["a"] = changed
		}
		d := map[string]any{"+": plus}
		var gone []string
		for k := range old.Attr {
			if _, ok := attrs[k]; !ok {
				gone = append(gone, k)
			}
		}
		if len(gone) > 0 {
			d["-"] = map[string]any{"a": gone}
		}
		ev = map[string]any{"c": map[string]any{id: d}}
	}
	for fc, sub := range f.subs {
		fc.send(context.Background(), map[string]any{"id": sub, "type": "event", "event": ev})
	}
}

func normaliseJSON(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	json.Unmarshal(b, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// SetDown makes the fake refuse new connections and drops the current ones.
func (f *Fake) SetDown(down bool) {
	f.mu.Lock()
	f.down = down
	var conns []*fakeConn
	if down {
		for fc := range f.subs {
			conns = append(conns, fc)
		}
	}
	f.mu.Unlock()
	for _, fc := range conns {
		fc.c.Close(websocket.StatusGoingAway, "down")
	}
}

// Handler serves /api/websocket and /api/media_player_proxy/.
func (f *Fake) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/websocket", f.serveWS)
	mux.HandleFunc("/api/media_player_proxy/", f.servePicture)
	mux.HandleFunc("/api/states/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+f.Token {
			http.Error(w, "401", http.StatusUnauthorized)
			return
		}
		e, ok := f.Get(strings.TrimPrefix(r.URL.Path, "/api/states/"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(e)
	})
	return mux
}

// Listen serves the fake on addr until ctx ends; returns its base URL.
func (f *Fake) Listen(ctx context.Context, addr string) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	srv := &http.Server{Handler: f.Handler()}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	go srv.Serve(ln)
	return "http://" + ln.Addr().String(), nil
}

func (f *Fake) serveWS(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	down := f.down
	f.mu.Unlock()
	if down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	fc := &fakeConn{c: c, out: make(chan []byte, 1024)}
	go fc.writer(ctx)
	defer func() {
		f.mu.Lock()
		delete(f.subs, fc)
		f.mu.Unlock()
	}()
	fc.send(ctx, map[string]any{"type": "auth_required", "ha_version": "2026.11.0"})
	var auth struct {
		Type        string `json:"type"`
		AccessToken string `json:"access_token"`
	}
	if _, b, err := c.Read(ctx); err != nil || json.Unmarshal(b, &auth) != nil || auth.Type != "auth" {
		return
	}
	if auth.AccessToken != f.Token {
		b, _ := json.Marshal(map[string]any{"type": "auth_invalid", "message": "Invalid access token or password"})
		cancel() // stop the writer; this last message goes directly
		c.Write(r.Context(), websocket.MessageText, b)
		return
	}
	fc.send(ctx, map[string]any{"type": "auth_ok", "ha_version": "2026.11.0"})
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		var m struct {
			ID          int            `json:"id"`
			Type        string         `json:"type"`
			EntityIDs   []string       `json:"entity_ids"`
			Domain      string         `json:"domain"`
			Service     string         `json:"service"`
			ServiceData map[string]any `json:"service_data"`
			Target      struct {
				EntityID any `json:"entity_id"`
			} `json:"target"`
		}
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		ok := func(res any) {
			fc.send(ctx, map[string]any{"id": m.ID, "type": "result", "success": true, "result": res})
		}
		switch m.Type {
		case "ping":
			fc.send(ctx, map[string]any{"id": m.ID, "type": "pong"})
		case "get_states":
			f.mu.Lock()
			var l []Entity
			for _, e := range f.states {
				l = append(l, e)
			}
			f.mu.Unlock()
			ok(l)
		case "subscribe_entities":
			ok(nil)
			f.mu.Lock()
			add := map[string]any{}
			for id, e := range f.states {
				if len(m.EntityIDs) == 0 || contains(m.EntityIDs, id) {
					add[id] = map[string]any{"s": e.State, "a": e.Attr, "c": "fake", "lc": 0, "lu": 0}
				}
			}
			f.subs[fc] = m.ID
			f.mu.Unlock()
			fc.send(ctx, map[string]any{"id": m.ID, "type": "event", "event": map[string]any{"a": add}})
		case "call_service":
			ent, _ := m.Target.EntityID.(string)
			if ent == "" {
				ent, _ = m.ServiceData["entity_id"].(string)
			}
			if err := f.callService(m.Domain, m.Service, ent, m.ServiceData); err != nil {
				fc.send(ctx, map[string]any{"id": m.ID, "type": "result", "success": false,
					"error": map[string]any{"code": "service_validation_error", "message": err.Error()}})
				continue
			}
			ok(map[string]any{"context": map[string]any{"id": "fake"}, "response": nil})
		default:
			fc.send(ctx, map[string]any{"id": m.ID, "type": "result", "success": false,
				"error": map[string]any{"code": "unknown_command", "message": "Unknown command."}})
		}
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// demo tracks for next/previous
var fakeTracks = []map[string]any{
	{"media_title": "Северный ветер", "media_artist": "Демо-ансамбль", "media_album_name": "Тестовая пластинка"},
	{"media_title": "Kitchen Lights", "media_artist": "The Fakes", "media_album_name": "Demo Tapes"},
	{"media_title": "Тихая гавань", "media_artist": "Оркестр заглушек", "media_album_name": "Без звука"},
}

func (f *Fake) callService(domain, service, ent string, data map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, FakeCall{Domain: domain, Service: service, Entity: ent, Data: data})
	if domain != "media_player" {
		return fmt.Errorf("fake HA: domain %s not supported", domain)
	}
	e, ok := f.states[ent]
	if !ok {
		return fmt.Errorf("entity %s not found", ent)
	}
	attrs := map[string]any{}
	for k, v := range e.Attr {
		attrs[k] = v
	}
	state := e.State
	trackIdx := func() int {
		for i, t := range fakeTracks {
			if t["media_title"] == attrs["media_title"] {
				return i
			}
		}
		return 0
	}
	setTrack := func(i int) {
		i = (i + len(fakeTracks)) % len(fakeTracks)
		for k, v := range fakeTracks[i] {
			attrs[k] = v
		}
		attrs["entity_picture"] = fmt.Sprintf("/api/media_player_proxy/%s?token=fake&cache=%d", ent, i+1)
		if state != "playing" && state != "paused" {
			state = "playing"
		}
	}
	switch service {
	case "volume_set":
		v, ok := data["volume_level"].(float64)
		if !ok || v < 0 || v > 1 {
			return fmt.Errorf("volume_level must be 0..1")
		}
		attrs["volume_level"] = v
	case "volume_mute":
		m, ok := data["is_volume_muted"].(bool)
		if !ok {
			return fmt.Errorf("is_volume_muted required")
		}
		attrs["is_volume_muted"] = m
	case "media_play":
		if _, ok := attrs["media_title"]; !ok {
			setTrack(0)
		}
		state = "playing"
	case "media_pause":
		if state == "playing" {
			state = "paused"
		}
	case "media_play_pause":
		if state == "playing" {
			state = "paused"
		} else {
			if _, ok := attrs["media_title"]; !ok {
				setTrack(0)
			}
			state = "playing"
		}
	case "media_next_track":
		setTrack(trackIdx() + 1)
	case "media_previous_track":
		setTrack(trackIdx() - 1)
	case "join":
		var members []string
		if l, ok := data["group_members"].([]any); ok {
			for _, x := range l {
				if s, ok := x.(string); ok && s != ent {
					members = append(members, s)
				}
			}
		}
		if len(members) == 0 {
			return fmt.Errorf("group_members required")
		}
		group := append([]any{ent}, toAny(members)...)
		attrs["group_members"] = group
		for _, m := range members {
			me, ok := f.states[m]
			if !ok {
				return fmt.Errorf("entity %s not found", m)
			}
			ma := map[string]any{}
			for k, v := range me.Attr {
				ma[k] = v
			}
			for _, k := range []string{"media_title", "media_artist", "media_album_name", "entity_picture"} {
				if v, ok := attrs[k]; ok {
					ma[k] = v
				} else {
					delete(ma, k)
				}
			}
			ma["group_members"] = group
			f.set(m, state, ma)
		}
	case "unjoin":
		group, _ := attrs["group_members"].([]any)
		if len(group) > 0 && group[0] == ent { // the leader leaves: the group ends
			for _, x := range group[1:] {
				if s, ok := x.(string); ok {
					f.ungroup(s, "idle")
				}
			}
		} else if len(group) > 0 { // a member leaves
			var rest []any
			for _, x := range group {
				if x != ent {
					rest = append(rest, x)
				}
			}
			for _, x := range rest {
				if s, ok := x.(string); ok {
					oe := f.states[s]
					oa := map[string]any{}
					for k, v := range oe.Attr {
						oa[k] = v
					}
					if len(rest) > 1 {
						oa["group_members"] = rest
					} else {
						oa["group_members"] = []any{s}
					}
					f.set(s, oe.State, oa)
				}
			}
			state = "idle"
			for _, k := range []string{"media_title", "media_artist", "media_album_name", "entity_picture"} {
				delete(attrs, k)
			}
		}
		attrs["group_members"] = []any{ent}
	default:
		return fmt.Errorf("fake HA: service media_player.%s not supported", service)
	}
	f.set(ent, state, attrs)
	if meta := f.Mirror[ent]; meta != "" {
		if me, ok := f.states[meta]; ok {
			ma := map[string]any{}
			for k, v := range me.Attr {
				ma[k] = v
			}
			for _, k := range []string{"media_title", "media_artist", "media_album_name", "entity_picture", "volume_level", "is_volume_muted"} {
				if v, ok := attrs[k]; ok {
					ma[k] = v
				}
			}
			f.set(meta, state, ma)
		}
	}
	return nil
}

func (f *Fake) ungroup(id, state string) {
	e, ok := f.states[id]
	if !ok {
		return
	}
	a := map[string]any{}
	for k, v := range e.Attr {
		a[k] = v
	}
	a["group_members"] = []any{id}
	for _, k := range []string{"media_title", "media_artist", "media_album_name", "entity_picture"} {
		delete(a, k)
	}
	f.set(id, state, a)
}

func toAny(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

// servePicture draws a cover: a soft two-colour gradient picked by ?cache=N.
func (f *Fake) servePicture(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.Token {
		http.Error(w, "401: Unauthorized", http.StatusUnauthorized)
		return
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("cache"))
	palettes := [][2]color.RGBA{
		{{255, 94, 98, 255}, {255, 195, 113, 255}},
		{{58, 123, 213, 255}, {0, 210, 255, 255}},
		{{142, 45, 226, 255}, {74, 0, 224, 255}},
		{{17, 153, 142, 255}, {56, 239, 125, 255}},
	}
	p := palettes[((n%len(palettes))+len(palettes))%len(palettes)]
	const S = 300
	img := image.NewRGBA(image.Rect(0, 0, S, S))
	for y := 0; y < S; y++ {
		for x := 0; x < S; x++ {
			t := (float64(x) + float64(y)) / (2 * S)
			// a soft disc in the middle so it reads as "artwork"
			d := math.Hypot(float64(x)-S*0.62, float64(y)-S*0.4) / S
			g := math.Max(0, 0.35-d) * 1.6
			mix := func(a, b uint8) uint8 {
				v := float64(a)*(1-t) + float64(b)*t + g*255
				return uint8(math.Min(255, v))
			}
			img.Set(x, y, color.RGBA{mix(p[0].R, p[1].R), mix(p[0].G, p[1].G), mix(p[0].B, p[1].B), 255})
		}
	}
	w.Header().Set("Content-Type", "image/png")
	png.Encode(w, img)
}

// SeedDemo fills the fake with a demo setup: a HomePod mini "Kitchen" (Music
// Assistant player + the apple_tv entity with metadata) playing, and the Xiaomi's
// Music Assistant AirPlay player idle.
func SeedDemo(f *Fake) {
	const feats = 8320575
	f.Mirror["media_player.homepod_ma"] = "media_player.homepod_atv"
	tr := fakeTracks[0]
	f.Set("media_player.homepod_ma", "playing", map[string]any{
		"friendly_name": "HomePod Kitchen", "volume_level": 0.35, "is_volume_muted": false,
		"media_title": tr["media_title"], "media_artist": tr["media_artist"], "media_album_name": tr["media_album_name"],
		"entity_picture":     "/api/media_player_proxy/media_player.homepod_ma?token=fake&cache=1",
		"group_members":      []any{"media_player.homepod_ma"},
		"supported_features": feats, "mass_player_type": "player",
	})
	f.Set("media_player.homepod_atv", "playing", map[string]any{
		"friendly_name": "HomePod Kitchen", "volume_level": 0.35,
		"media_title": tr["media_title"], "media_artist": tr["media_artist"], "media_album_name": tr["media_album_name"],
		"app_name": "Music Assistant", "media_content_type": "music",
		"entity_picture":     "/api/media_player_proxy/media_player.homepod_atv?token=fake&cache=1",
		"supported_features": 317363,
	})
	f.Set("media_player.xiaomi_sound", "idle", map[string]any{
		"friendly_name": "Xiaomi Sound", "volume_level": 0.4, "is_volume_muted": false,
		"group_members": []any{"media_player.xiaomi_sound"}, "supported_features": feats, "mass_player_type": "player",
	})
}
