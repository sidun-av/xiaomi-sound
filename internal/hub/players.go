package hub

// Players: the other sound devices on the panel (HomePod mini via Home Assistant /
// Music Assistant) next to the native Xiaomi. State comes from the HA WebSocket API
// (internal/hub/ha), actions go back as HA services; grouping = Music Assistant
// media_player.join/unjoin.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/sidun-av/xiaomi-sound/internal/hub/ha"
)

// PlayerConfig is one entry of the PLAYERS env (JSON array).
type PlayerConfig struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Room       string `json:"room,omitempty"`
	Model      string `json:"model"`           // xiaomi_oh2p | homepod_mini | …
	Kind       string `json:"kind"`            // native (the spkd speaker) | ha
	Entity     string `json:"entity"`          // ha: the media_player to control (Music Assistant)
	MetaEntity string `json:"meta_entity"`     // ha: optional richer metadata (apple_tv)
	MAEntity   string `json:"ma_entity"`       // native: its Music Assistant player (grouping, now playing)
	Color      string `json:"color,omitempty"` // model finish: space_gray | white | yellow | orange | blue
}

// DefaultPlayersJSON is used when PLAYERS is not set.
const DefaultPlayersJSON = `[
 {"id":"xiaomi","name":"Xiaomi Sound","model":"xiaomi_oh2p","kind":"native","ma_entity":"media_player.xiaomi_sound"}
]`

// DemoPlayersJSON is what `hub -fake` uses together with the fake Home Assistant
// (ha.SeedDemo); it is also a template for the PLAYERS setting (see deploy/example.env).
const DemoPlayersJSON = `[
 {"id":"xiaomi","name":"Xiaomi Sound","model":"xiaomi_oh2p","kind":"native","ma_entity":"media_player.xiaomi_sound"},
 {"id":"homepod","name":"HomePod mini","room":"Kitchen","model":"homepod_mini","kind":"ha","entity":"media_player.homepod_ma","meta_entity":"media_player.homepod_atv","color":"space_gray"}
]`

// ParsePlayers reads and checks a PLAYERS value ("" = the default).
func ParsePlayers(s string) ([]PlayerConfig, error) {
	if strings.TrimSpace(s) == "" {
		s = DefaultPlayersJSON
	}
	var l []PlayerConfig
	if err := json.Unmarshal([]byte(s), &l); err != nil {
		return nil, fmt.Errorf("PLAYERS: %w", err)
	}
	seen := map[string]bool{}
	native := 0
	for i := range l {
		p := &l[i]
		if p.ID == "" || strings.ContainsAny(p.ID, "/?#% ") {
			return nil, fmt.Errorf("PLAYERS[%d]: id must be a non-empty slug", i)
		}
		if seen[p.ID] {
			return nil, fmt.Errorf("PLAYERS: duplicate id %q", p.ID)
		}
		seen[p.ID] = true
		if p.Name == "" {
			p.Name = p.ID
		}
		switch p.Kind {
		case "native":
			native++
		case "ha":
			if p.Entity == "" && p.MetaEntity == "" {
				return nil, fmt.Errorf("PLAYERS[%s]: kind ha needs entity", p.ID)
			}
		default:
			return nil, fmt.Errorf("PLAYERS[%s]: kind must be native or ha", p.ID)
		}
		if p.Model == "homepod_mini" && p.Color == "" {
			p.Color = "space_gray"
		}
	}
	if native > 1 {
		return nil, errors.New("PLAYERS: at most one native player")
	}
	return l, nil
}

// Player is one device on the panel (GET /api/players, /api/state "players", SSE "players").
type Player struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Room     string   `json:"room,omitempty"`
	Model    string   `json:"model"`
	Kind     string   `json:"kind"`
	Color    string   `json:"color,omitempty"`
	Online   bool     `json:"online"`
	State    string   `json:"state"` // playing | paused | idle | off
	Volume   int      `json:"volume"`
	Muted    bool     `json:"muted"`
	Title    string   `json:"title,omitempty"`
	Artist   string   `json:"artist,omitempty"`
	Album    string   `json:"album,omitempty"`
	App      string   `json:"app,omitempty"`
	HasArt   bool     `json:"has_art"`
	ArtID    string   `json:"art_id,omitempty"` // changes with the picture (cache buster)
	Group    []string `json:"group,omitempty"`  // player ids playing together, leader first (incl. this one)
	Features []string `json:"features"`         // volume mute transport group | eq light voice device (native)
	Source   string   `json:"source,omitempty"` // airplay | ha | music_assistant
}

// HA media_player supported_features bits.
const (
	featPause      = 1
	featVolumeSet  = 4
	featVolumeMute = 8
	featPrev       = 16
	featNext       = 32
	featPlay       = 16384
	featGrouping   = 524288
)

var (
	errNoPlayer = errors.New("no such player")
	// ErrHADown: the action needs Home Assistant and it is not connected.
	ErrHADown = errors.New("Home Assistant is not connected")
)

type playerHub struct {
	cfg  []PlayerConfig
	ha   *ha.Client // nil: HA not configured
	mu   sync.Mutex
	last []byte
}

// playerEntities: what the HA client subscribes to.
func playerEntities(cfg []PlayerConfig) []string {
	var l []string
	seen := map[string]bool{}
	for _, p := range cfg {
		for _, e := range []string{p.Entity, p.MetaEntity, p.MAEntity} {
			if e != "" && !seen[e] {
				seen[e] = true
				l = append(l, e)
			}
		}
	}
	return l
}

func (h *Hub) playerCfg(id string) (PlayerConfig, bool) {
	for _, p := range h.pl.cfg {
		if p.ID == id {
			return p, true
		}
	}
	return PlayerConfig{}, false
}

func (h *Hub) haEntity(id string) (ha.Entity, bool) {
	if h.pl.ha == nil || id == "" {
		return ha.Entity{}, false
	}
	e, ok := h.pl.ha.State(id)
	return e, ok && e.Available()
}

func (h *Hub) haUp() bool { return h.pl.ha != nil && h.pl.ha.Connected() }

func normState(s string) string {
	switch s {
	case "playing", "buffering":
		return "playing"
	case "paused":
		return "paused"
	case "off", "unavailable", "unknown", "":
		return "off"
	}
	return "idle"
}

func active(e ha.Entity) bool {
	s := normState(e.State)
	return (s == "playing" || s == "paused") && (e.Str("media_title") != "" || e.Str("media_artist") != "")
}

func artID(ref string) string {
	if ref == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(ref))
	return hex.EncodeToString(sum[:6])
}

// groupIDs maps a Music Assistant group_members list to player ids.
func (h *Hub) groupIDs(e ha.Entity) []string {
	members := e.Strings("group_members")
	if len(members) < 2 {
		return nil
	}
	var out []string
	for _, m := range members {
		for _, p := range h.pl.cfg {
			if p.groupEntity() == m {
				out = append(out, p.ID)
			}
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// groupEntity: the Music Assistant entity used for join/unjoin.
func (p PlayerConfig) groupEntity() string {
	if p.Kind == "native" {
		return p.MAEntity
	}
	return p.Entity
}

func featureList(bits int64) []string {
	var f []string
	if bits&featVolumeSet != 0 {
		f = append(f, "volume")
	}
	if bits&featVolumeMute != 0 {
		f = append(f, "mute")
	}
	if bits&(featPause|featPlay) != 0 {
		f = append(f, "transport")
	}
	if bits&(featNext|featPrev) != 0 {
		f = append(f, "skip")
	}
	if bits&featGrouping != 0 {
		f = append(f, "group")
	}
	return f
}

// Players builds the live list.
func (h *Hub) Players() []Player {
	out := make([]Player, 0, len(h.pl.cfg))
	for _, c := range h.pl.cfg {
		if c.Kind == "ha" && h.pl.ha == nil {
			continue // HA not configured: nothing to show for HA devices
		}
		p := Player{ID: c.ID, Name: c.Name, Room: c.Room, Model: c.Model, Kind: c.Kind, Color: c.Color, State: "off"}
		if c.Kind == "native" {
			h.fillNative(&p, c)
		} else {
			h.fillHA(&p, c)
		}
		if p.Features == nil {
			p.Features = []string{}
		}
		out = append(out, p)
	}
	return out
}

func (h *Hub) fillNative(p *Player, c PlayerConfig) {
	h.mu.Lock()
	dev := h.dev
	hasCover := len(h.cover) > 0
	coverID := h.coverID
	h.mu.Unlock()
	p.Online = h.spk.Connected()
	p.Volume, p.Muted = dev.Volume, dev.Muted
	p.Features = []string{"volume", "mute", "transport", "skip", "eq", "light", "voice", "device"}
	p.State = "idle"
	if !p.Online {
		p.State = "off"
	}
	ap := dev.AirPlay
	ma, maOK := h.haEntity(c.MAEntity)
	switch {
	case ap.Active && (ap.Title != "" || ap.Artist != ""):
		p.State = map[bool]string{true: "playing", false: "paused"}[ap.Playing]
		p.Title, p.Artist, p.Album = ap.Title, ap.Artist, ap.Album
		p.App = ap.ClientName
		p.Source = "airplay"
		if hasCover {
			p.HasArt, p.ArtID = true, "ap-"+coverID
			if coverID == "" {
				p.ArtID = "ap"
			}
		}
	case h.out.hasMedia():
		ms := h.out.state()
		p.State = map[bool]string{true: "playing", false: "paused"}[ms.State == "playing" || ms.State == "announcing"]
		p.Source = "ha"
		if maOK && active(ma) { // the hub's own media has no titles; MA may know them
			p.Title, p.Artist, p.Album = ma.Str("media_title"), ma.Str("media_artist"), ma.Str("media_album_name")
		}
	case maOK && active(ma):
		p.State = normState(ma.State)
		p.Title, p.Artist, p.Album = ma.Str("media_title"), ma.Str("media_artist"), ma.Str("media_album_name")
		p.App = ma.Str("app_name")
		p.Source = "music_assistant"
		if pic := ma.Str("entity_picture"); pic != "" {
			p.HasArt, p.ArtID = true, artID(pic)
		}
	}
	if maOK && h.haUp() {
		p.Group = h.groupIDs(ma)
		if bits, _ := ma.Float("supported_features"); int64(bits)&featGrouping != 0 {
			p.Features = append(p.Features, "group")
		}
	}
}

func playScore(e ha.Entity, ok bool) int {
	if !ok || !active(e) {
		return 0
	}
	if normState(e.State) == "playing" {
		return 2
	}
	return 1
}

// pickMeta: whether the metadata entity (apple_tv) describes what plays better than the
// control entity (Music Assistant). Playing beats paused beats idle; on a tie the
// richer apple_tv entity wins for display (forDisplay) and MA wins for control.
func pickMeta(ctl ha.Entity, ctlOK bool, meta ha.Entity, metaOK bool, forDisplay bool) bool {
	if !metaOK {
		return false
	}
	if !ctlOK {
		return true
	}
	c, m := playScore(ctl, ctlOK), playScore(meta, metaOK)
	if m != c {
		return m > c
	}
	return forDisplay && m > 0 && meta.Str("app_name") != ""
}

// haSources returns the control entity and the metadata entity to show.
func (h *Hub) haSources(c PlayerConfig) (ctl ha.Entity, ctlOK bool, meta ha.Entity, metaOK bool) {
	ctl, ctlOK = h.haEntity(c.Entity)
	meta, metaOK = h.haEntity(c.MetaEntity)
	return
}

func (h *Hub) fillHA(p *Player, c PlayerConfig) {
	ctl, ctlOK, meta, metaOK := h.haSources(c)
	p.Online = h.haUp() && (ctlOK || metaOK)
	if !p.Online {
		return
	}
	src := ctl
	if pickMeta(ctl, ctlOK, meta, metaOK, true) {
		src = meta // e.g. AirPlay from a phone: only the apple_tv entity knows the track
	}
	p.State = normState(src.State)
	if p.State == "off" && ctlOK {
		p.State = normState(ctl.State)
	}
	p.Title, p.Artist, p.Album = src.Str("media_title"), src.Str("media_artist"), src.Str("media_album_name")
	p.App = src.Str("app_name")
	if src.ID == c.Entity {
		p.Source = "music_assistant"
	} else {
		p.Source = "ha"
	}
	if pic := src.Str("entity_picture"); pic != "" && (p.Title != "" || p.Artist != "") {
		p.HasArt, p.ArtID = true, artID(pic)
	}
	volSrc := ctl
	if !ctlOK {
		volSrc = meta
	}
	if v, ok := volSrc.Float("volume_level"); ok {
		p.Volume = int(v*100 + 0.5)
	} else if v, ok := meta.Float("volume_level"); ok && metaOK {
		p.Volume = int(v*100 + 0.5)
	}
	p.Muted = volSrc.Bool("is_volume_muted")
	var bits int64
	if f, ok := volSrc.Float("supported_features"); ok {
		bits = int64(f)
	}
	p.Features = featureList(bits)
	if ctlOK {
		p.Group = h.groupIDs(ctl)
	}
}

// publishPlayers sends SSE "players" when the list changed.
func (h *Hub) publishPlayers() {
	l := h.Players()
	b, _ := json.Marshal(l)
	h.pl.mu.Lock()
	same := bytes.Equal(b, h.pl.last)
	h.pl.last = b
	h.pl.mu.Unlock()
	if !same {
		h.sse.publish("players", l)
	}
}

// PlayerArgs is the body of POST /api/players/{id}/{action}.
type PlayerArgs struct {
	Level *int     `json:"level"`
	On    *bool    `json:"on"`
	With  []string `json:"with"`
}

// PlayerAction runs volume | mute | play | pause | playpause | next | prev | group | ungroup.
func (h *Hub) PlayerAction(ctx context.Context, id, action string, a PlayerArgs) error {
	c, ok := h.playerCfg(id)
	if !ok || (c.Kind == "ha" && h.pl.ha == nil) {
		return errNoPlayer
	}
	switch action {
	case "volume":
		if a.Level == nil || *a.Level < 0 || *a.Level > 100 {
			return errors.New("level must be 0..100")
		}
	case "mute":
		if a.On == nil {
			return errors.New("on is required")
		}
	case "play", "pause", "playpause", "next", "prev", "ungroup":
	case "group":
		if len(a.With) == 0 {
			return errors.New("with: list of player ids")
		}
	default:
		return errors.New("action must be volume|mute|play|pause|playpause|next|prev|group|ungroup")
	}

	if c.Kind == "native" {
		switch action {
		case "volume":
			return h.SetVolume(*a.Level)
		case "mute":
			return h.SetMute(*a.On)
		case "play", "pause", "playpause", "next", "prev":
			return h.MediaAction(action)
		}
	}

	// everything else goes to Home Assistant
	if !h.haUp() {
		return ErrHADown
	}
	call := func(target, service string, data map[string]any) error {
		if target == "" {
			return errors.New("this player has no Home Assistant entity for that")
		}
		return h.pl.ha.Call(ctx, "media_player", service, target, data)
	}
	switch action {
	case "group":
		leader := c.groupEntity()
		var members []string
		for _, oid := range a.With {
			o, ok := h.playerCfg(oid)
			if !ok || oid == id {
				return fmt.Errorf("with: unknown player %q", oid)
			}
			if o.groupEntity() == "" {
				return fmt.Errorf("player %q cannot be grouped", oid)
			}
			members = append(members, o.groupEntity())
		}
		return call(leader, "join", map[string]any{"group_members": members})
	case "ungroup":
		return call(c.groupEntity(), "unjoin", nil)
	}

	ctl, ctlOK, meta, metaOK := h.haSources(c)
	volTarget := c.Entity
	if !ctlOK && metaOK {
		volTarget = c.MetaEntity
	}
	// transport goes where the music is: the apple_tv entity knows AirPlay from a phone,
	// Music Assistant only its own queue
	tTarget := c.Entity
	if pickMeta(ctl, ctlOK, meta, metaOK, false) {
		tTarget = c.MetaEntity
	}
	switch action {
	case "volume":
		return call(volTarget, "volume_set", map[string]any{"volume_level": float64(*a.Level) / 100})
	case "mute":
		return call(volTarget, "volume_mute", map[string]any{"is_volume_muted": *a.On})
	case "play":
		return call(tTarget, "media_play", nil)
	case "pause":
		return call(tTarget, "media_pause", nil)
	case "playpause":
		return call(tTarget, "media_play_pause", nil)
	case "next":
		return call(tTarget, "media_next_track", nil)
	case "prev":
		return call(tTarget, "media_previous_track", nil)
	}
	return nil
}

// servePlayerArt: GET /api/players/{id}/art — the AirPlay cover of the native speaker,
// or the entity_picture proxied from HA with the hub's token.
func (h *Hub) servePlayerArt(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c, ok := h.playerCfg(id)
	if !ok {
		httpError(w, http.StatusNotFound, "no such player")
		return
	}
	var p *Player
	for _, x := range h.Players() {
		if x.ID == id {
			p = &x
			break
		}
	}
	if p == nil || !p.HasArt {
		httpError(w, http.StatusNotFound, "no artwork")
		return
	}
	etag := `"` + p.ArtID + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if c.Kind == "native" && p.Source == "airplay" {
		h.mu.Lock()
		b := h.cover
		h.mu.Unlock()
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", http.DetectContentType(b))
		w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
		w.Write(b)
		return
	}
	if !h.haUp() {
		httpError(w, http.StatusServiceUnavailable, ErrHADown.Error())
		return
	}
	var ref string
	if c.Kind == "native" {
		if e, ok := h.haEntity(c.MAEntity); ok {
			ref = e.Str("entity_picture")
		}
	} else {
		ctl, ctlOK, meta, metaOK := h.haSources(c)
		switch {
		case p.Source == "ha" && metaOK:
			ref = meta.Str("entity_picture")
		case ctlOK:
			ref = ctl.Str("entity_picture")
		}
	}
	if ref == "" {
		httpError(w, http.StatusNotFound, "no artwork")
		return
	}
	resp, err := h.pl.ha.Fetch(r.Context(), ref)
	if err != nil {
		httpError(w, http.StatusBadGateway, "artwork: "+err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		httpError(w, http.StatusBadGateway, "artwork: Home Assistant answered "+resp.Status)
		return
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "image/") {
		httpError(w, http.StatusBadGateway, "artwork: not an image")
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
	io.Copy(w, io.LimitReader(resp.Body, 10<<20))
}
