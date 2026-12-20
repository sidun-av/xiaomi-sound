package hub

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/hub/ha"
	"github.com/sidun-av/xiaomi-sound/internal/hub/spk"
	"github.com/sidun-av/xiaomi-sound/internal/link"
)

type ctxKey int

const userKey ctxKey = 0

// User is who the proxy says is calling.
type User struct {
	Name  string `json:"name"`
	Admin bool   `json:"admin"`
}

func userOf(r *http.Request) User {
	u, _ := r.Context().Value(userKey).(User)
	return u
}

// Handler returns the HTTP handler: /healthz, /api/..., and the panel at /.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		u := userOf(r)
		writeJSON(w, struct {
			APIState
			User User `json:"user"`
		}{h.apiState(), u})
	})
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, userOf(r)) })
	mux.HandleFunc("GET /api/events", h.serveSSE)
	mux.HandleFunc("GET /api/cover", h.serveCover)
	mux.HandleFunc("GET /api/players", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, h.Players()) })
	mux.HandleFunc("GET /api/players/{id}/art", h.servePlayerArt)
	mux.HandleFunc("POST /api/players/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		var a PlayerArgs
		if r.ContentLength != 0 {
			if err := decode(r, &a); err != nil {
				httpError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		err := h.PlayerAction(r.Context(), r.PathValue("id"), r.PathValue("action"), a)
		if err != nil {
			var se *ha.ServiceError
			code := http.StatusBadRequest
			switch {
			case errors.Is(err, errNoPlayer):
				code = http.StatusNotFound
			case errors.Is(err, ErrHADown), errors.Is(err, ha.ErrNotConnected), errors.Is(err, spk.ErrNotConnected):
				code = http.StatusServiceUnavailable
			case errors.As(err, &se), errors.Is(err, context.DeadlineExceeded):
				code = http.StatusBadGateway
			}
			httpError(w, code, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})

	post := func(path string, admin bool, fn func(r *http.Request) error) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			if admin && !userOf(r).Admin {
				httpError(w, http.StatusForbidden, "admin only")
				return
			}
			if err := fn(r); err != nil {
				code := http.StatusBadRequest
				if errors.Is(err, spk.ErrNotConnected) {
					code = http.StatusServiceUnavailable
				}
				h.log.Warn("api", "path", path, "err", err)
				httpError(w, code, err.Error())
				return
			}
			writeJSON(w, map[string]any{"ok": true})
		})
	}
	post("/api/volume", false, func(r *http.Request) error {
		var a link.VolumeArgs
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetVolume(a.Level)
	})
	post("/api/mute", false, func(r *http.Request) error {
		var a link.OnArgs
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetMute(a.On)
	})
	post("/api/led", false, func(r *http.Request) error {
		st, _ := h.devState()
		a := st.Led // fields left out of the body keep their current value
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetLed(a)
	})
	post("/api/eq", false, func(r *http.Request) error {
		var a link.EqArgs
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetEq(a.Bands)
	})
	post("/api/eq/preset", false, func(r *http.Request) error {
		var a struct {
			Name string `json:"name"`
		}
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetEqPreset(a.Name)
	})
	post("/api/amp", false, func(r *http.Request) error {
		var a link.AmpArgs
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetAmp(a.Index)
	})
	post("/api/mic", false, func(r *http.Request) error {
		var a struct {
			Muted bool `json:"muted"`
		}
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetMicMuted(a.Muted)
	})
	post("/api/bt", false, func(r *http.Request) error {
		var a link.BTArgs
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetBT(a.Enabled)
	})
	post("/api/night", false, func(r *http.Request) error {
		var a link.NightArgs
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.SetNight(a)
	})
	post("/api/media", false, func(r *http.Request) error {
		var a link.AirPlayControlArgs
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.MediaAction(a.Action)
	})
	post("/api/say", false, func(r *http.Request) error {
		var a struct {
			Text string `json:"text"`
			Lang string `json:"lang"`
		}
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.Say(r.Context(), a.Text, a.Lang)
	})
	post("/api/ask", false, func(r *http.Request) error {
		var a struct {
			Text string `json:"text"`
			Lang string `json:"lang"`
		}
		if err := decode(r, &a); err != nil {
			return err
		}
		return h.Ask(r.Context(), a.Text, a.Lang)
	})
	post("/api/reboot", true, func(r *http.Request) error { return h.Reboot() })
	mux.HandleFunc("GET /api/diag", func(w http.ResponseWriter, r *http.Request) {
		if !userOf(r).Admin {
			httpError(w, http.StatusForbidden, "admin only")
			return
		}
		writeJSON(w, h.diag())
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) { httpError(w, http.StatusNotFound, "no such endpoint") })
	mux.Handle("/", h.staticHandler())

	auth := h.authMiddleware(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "text/plain")
			if h.spk.Connected() {
				fmt.Fprintln(w, "ok")
			} else {
				fmt.Fprintln(w, "ok (speaker offline)")
			}
			return
		}
		auth.ServeHTTP(w, r)
	})
}

func (h *Hub) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var u User
		switch {
		case h.cfg.ProxySecret != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Proxy-Secret")), []byte(h.cfg.ProxySecret)) == 1:
			u.Name = r.Header.Get("X-authentik-username")
			for _, g := range splitGroups(r.Header.Get("X-authentik-groups")) {
				if g == h.cfg.AdminGroup {
					u.Admin = true
				}
			}
		case h.cfg.DevNoAuth:
			u = User{Name: "dev", Admin: true}
			if n := r.Header.Get("X-authentik-username"); n != "" { // lets the panel preview a non-admin view
				u.Name = n
				u.Admin = false
				for _, g := range splitGroups(r.Header.Get("X-authentik-groups")) {
					u.Admin = u.Admin || g == h.cfg.AdminGroup
				}
			}
		default:
			httpError(w, http.StatusForbidden, "forbidden")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
	})
}

// Authentik sends groups separated by "|".
func splitGroups(s string) []string {
	var out []string
	for _, g := range strings.FieldsFunc(s, func(r rune) bool { return r == '|' || r == ',' }) {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return out
}

func decode(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad json: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": msg})
}

func (h *Hub) serveSSE(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		httpError(w, http.StatusInternalServerError, "no streaming")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, cancel := h.sse.subscribe()
	defer cancel()
	send := func(ev string, v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, b)
	}
	st := h.apiState()
	send("state", st)
	send("voice", st.Voice)
	send("airplay", st.Device.AirPlay)
	send("players", st.Players)
	fl.Flush()
	ka := time.NewTicker(20 * time.Second)
	defer ka.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-ch:
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.event, m.data)
			// drain what is queued before flushing
			for n := len(ch); n > 0; n-- {
				m = <-ch
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.event, m.data)
			}
			fl.Flush()
		case <-ka.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		}
	}
}

func (h *Hub) serveCover(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	b, id := h.cover, h.coverID
	h.mu.Unlock()
	if len(b) == 0 {
		http.NotFound(w, r)
		return
	}
	etag := `"` + strings.ReplaceAll(id, `"`, "") + `"`
	if id != "" {
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.Header().Set("Content-Type", http.DetectContentType(b))
	w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
	w.Write(b)
}

const placeholderPage = `<!doctype html><meta charset="utf-8"><title>Xiaomi Sound</title>
<body style="font:16px -apple-system,system-ui,sans-serif;margin:3em">
<h1>Xiaomi Sound hub</h1><p>The web panel is not built into this binary yet. API: <a href="/api/state">/api/state</a>, events: /api/events.</p>`

func (h *Hub) staticHandler() http.Handler {
	if h.cfg.Web == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, placeholderPage)
		})
	}
	files := http.FileServerFS(h.cfg.Web)
	etags := newETagCache(h.cfg.Web)
	// Assets are served under /assets-<content hash>/ and index.html is rewritten to
	// point there: a new build changes every asset URL, so no browser can keep an old
	// module (a hard reload does not refetch modules imported dynamically).
	ver := webVersion(h.cfg.Web)
	assetsPrefix := "assets-" + ver + "/"
	var index []byte
	if b, err := fs.ReadFile(h.cfg.Web, "index.html"); err == nil {
		index = bytes.ReplaceAll(b, []byte(`"assets/`), []byte(`"`+assetsPrefix))
	}
	indexTag := `"` + ver + `"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if index == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, placeholderPage)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" || name == "index.html" {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", indexTag)
			if r.Header.Get("If-None-Match") == indexTag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(index)
			return
		}
		if rest, ok := strings.CutPrefix(name, "assets-"); ok {
			if i := strings.IndexByte(rest, '/'); i > 0 {
				name = "assets/" + rest[i+1:]
				r = r.Clone(r.Context())
				r.URL.Path = "/" + name
			}
		}
		w.Header().Set("Cache-Control", "no-cache")
		if tag := etags.get(name); tag != "" {
			w.Header().Set("ETag", tag)
			if r.Header.Get("If-None-Match") == tag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		if strings.HasSuffix(name, ".js") || strings.HasSuffix(name, ".mjs") {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		}
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") && compressible(name) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Add("Vary", "Accept-Encoding")
			r.Header.Del("Range") // byte ranges of the uncompressed file make no sense here
			gz := gzip.NewWriter(w)
			defer gz.Close()
			files.ServeHTTP(gzipResponseWriter{ResponseWriter: w, w: gz}, r)
			return
		}
		files.ServeHTTP(w, r)
	})
}

func (h *Hub) diag() map[string]any {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	ss := h.spk.Stats()
	lastErr, _ := ss.LastError.Load().(string)
	d := map[string]any{
		"version":       Version,
		"uptime_s":      int64(time.Since(h.start).Seconds()),
		"go_heap_kb":    ms.HeapAlloc / 1024,
		"goroutines":    runtime.NumGoroutine(),
		"sse_clients":   h.sse.count(),
		"ha_clients":    h.esp.Clients(),
		"speaker":       h.spk.URL(),
		"speaker_up":    h.spk.Connected(),
		"link_connects": ss.Connects.Load(),
		"mic_frames":    ss.MicFrames.Load(),
		"play_bytes":    ss.PlayBytes.Load(),
		"events":        ss.Events.Load(),
		"call_errors":   ss.CallErrors.Load(),
		"last_error":    lastErr,
		"voice":         h.voice.diag(),
		"media":         h.out.state(),
		"settings":      h.store.Get(),
		"ha_players":    h.haUp(),
	}
	if h.pl.ha != nil && !h.haUp() {
		d["ha_error"] = h.pl.ha.LastError()
	}
	return d
}

// etagCache hashes panel files on first use.
type etagCache struct {
	fsys fs.FS
	mu   sync.Mutex
	m    map[string]string
}

func newETagCache(fsys fs.FS) *etagCache { return &etagCache{fsys: fsys, m: map[string]string{}} }

func (c *etagCache) get(name string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.m[name]; ok {
		return t
	}
	b, err := fs.ReadFile(c.fsys, name)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	t := `"` + hex.EncodeToString(sum[:8]) + `"`
	c.m[name] = t
	return t
}

// webVersion is a short hash of every file of the panel.
func webVersion(fsys fs.FS) string {
	h := sha256.New()
	fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		b, err := fs.ReadFile(fsys, p)
		if err == nil {
			h.Write([]byte(p))
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil)[:5])
}

func compressible(name string) bool {
	for _, ext := range []string{".js", ".mjs", ".css", ".html", ".svg", ".json"} {
		if strings.HasSuffix(name, ext) {
			return true
		}
	}
	return name == "index.html"
}

type gzipResponseWriter struct {
	http.ResponseWriter
	w *gzip.Writer
}

func (g gzipResponseWriter) Write(b []byte) (int, error) { return g.w.Write(b) }
func (g gzipResponseWriter) WriteHeader(code int) {
	g.ResponseWriter.Header().Del("Content-Length")
	g.ResponseWriter.WriteHeader(code)
}
