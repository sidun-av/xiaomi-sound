package agent

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// hubConn is the single active hub connection.
type hubConn struct {
	c      *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	out    chan wsOut
	once   sync.Once
	drops  int
}

type wsOut struct {
	typ  websocket.MessageType
	data []byte
}

func (h *hubConn) close(code websocket.StatusCode, reason string) {
	h.once.Do(func() {
		h.cancel()
		h.c.Close(code, reason)
	})
}

// writer is the only goroutine writing to the socket.
func (h *hubConn) writer() {
	for {
		select {
		case <-h.ctx.Done():
			return
		case m := <-h.out:
			ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
			err := h.c.Write(ctx, m.typ, m.data)
			cancel()
			if err != nil {
				h.close(websocket.StatusInternalError, "write failed")
				return
			}
		}
	}
}

// sendText queues a JSON frame; control traffic must not be dropped, so it waits briefly.
func (h *hubConn) sendText(b []byte) bool {
	select {
	case h.out <- wsOut{websocket.MessageText, b}:
		return true
	case <-h.ctx.Done():
		return false
	case <-time.After(2 * time.Second):
		return false
	}
}

// sendAudio queues a binary frame; if the hub cannot keep up the frame is dropped.
func (h *hubConn) sendAudio(b []byte) {
	select {
	case h.out <- wsOut{websocket.MessageBinary, b}:
	default:
		h.drops++
	}
}

func (a *Agent) authorized(r *http.Request) bool {
	got := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if got == "" {
		got = r.URL.Query().Get("token")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(a.token)) == 1
}

func (a *Agent) serve(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc(link.WSPath, a.handleWS)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	srv := &http.Server{Addr: a.opt.Addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	a.logf("spkd %s listening on %s", Version, a.opt.Addr)
	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if h := a.hub.Load(); h != nil {
			h.close(websocket.StatusGoingAway, "spkd stopping")
		}
		srv.Shutdown(sctx)
		return nil
	case err := <-errc:
		return err
	}
}

func (a *Agent) handleWS(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"*"}})
	if err != nil {
		return
	}
	c.SetReadLimit(2 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	h := &hubConn{c: c, ctx: ctx, cancel: cancel, out: make(chan wsOut, 128)}
	if old := a.hub.Swap(h); old != nil {
		old.close(websocket.StatusGoingAway, "replaced by a new hub")
		a.logf("hub replaced by %s", r.RemoteAddr)
	} else {
		a.logf("hub connected from %s", r.RemoteAddr)
	}
	go h.writer()
	a.hubGone() // a new hub never inherits the previous hub's mic.start
	defer func() {
		h.close(websocket.StatusNormalClosure, "bye")
		if a.hub.CompareAndSwap(h, nil) {
			a.hubGone()
			a.logf("hub disconnected")
		}
	}()

	// greet with the full picture
	a.emitTo(h, link.EvState, a.snapshot(true))
	a.sendAirPlayFull(h)
	a.lastState = nil

	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		switch typ {
		case websocket.MessageBinary:
			if len(data) > 1 && data[0] == link.ChanPlay {
				if err := a.player.Write(data[1:]); err != nil {
					a.logf("play data dropped: %v", err)
				}
			}
		case websocket.MessageText:
			var env link.Envelope
			if json.Unmarshal(data, &env) != nil || env.Cmd == "" {
				continue
			}
			go a.dispatch(h, env)
		}
	}
}

func (a *Agent) dispatch(h *hubConn, env link.Envelope) {
	res, err := a.runCommand(env.Cmd, env.Args)
	resp := link.Envelope{ID: env.ID, OK: err == nil}
	if err != nil {
		resp.Error = err.Error()
		a.logf("cmd %s failed: %v", env.Cmd, err)
	} else if res != nil {
		resp.Result, _ = json.Marshal(res)
	}
	b, _ := json.Marshal(resp)
	h.sendText(b)
}

func marshalEvent(ev string, data any) []byte {
	d, _ := json.Marshal(data)
	b, _ := json.Marshal(link.Envelope{Event: ev, Data: d})
	return b
}

func (a *Agent) emitTo(h *hubConn, ev string, data any) {
	h.sendText(marshalEvent(ev, data))
}

// emit sends an event to the current hub, if any.
func (a *Agent) emit(ev string, data any) {
	if h := a.hub.Load(); h != nil {
		a.emitTo(h, ev, data)
	}
}

// hubGone cleans up per-hub resources: nobody is listening to the microphone any more.
func (a *Agent) hubGone() {
	a.mu.Lock()
	a.micWanted = false
	a.mu.Unlock()
	a.updateMicStream()
}
