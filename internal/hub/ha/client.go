// Package ha is a small Home Assistant WebSocket API client: it keeps the live state
// of a few entities (subscribe_entities, no polling) and calls services over the
// same socket. Pictures (entity_picture) are fetched over HTTP with the token, so
// the token never has to leave the hub.
package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

var (
	// ErrNotConnected: the socket to Home Assistant is down (or not authenticated yet).
	ErrNotConnected = errors.New("Home Assistant is not connected")
	// ErrReadOnly: the client was built read-only and refuses service calls.
	ErrReadOnly = errors.New("read-only Home Assistant client")
	errAuth     = errors.New("Home Assistant refused the token")
)

// ServiceError is a failed command result from Home Assistant.
type ServiceError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *ServiceError) Error() string { return "Home Assistant: " + e.Code + ": " + e.Message }

// Client is a Home Assistant WebSocket client. Create it with New and start Run.
type Client struct {
	base     string // http(s)://host:port, no trailing slash
	wsURL    string
	token    string
	entities []string
	log      *slog.Logger
	http     *http.Client

	// ReadOnly refuses every service call (smoke tests against a real HA).
	ReadOnly bool
	// OnChange is called after the known states change or the connection goes up
	// or down. It runs on the reader goroutine: keep it short, never call back into
	// Call from it synchronously.
	OnChange func()

	mu        sync.Mutex
	conn      *websocket.Conn
	connected bool
	states    map[string]Entity
	nextID    int
	subID     int
	pending   map[int]chan reply
	lastErr   string
}

type reply struct {
	ok     bool
	result json.RawMessage
	err    error
}

// New makes a client for the HA at baseURL (http://host:8123) that follows entityIDs.
func New(baseURL, token string, entityIDs []string, log *slog.Logger) (*Client, error) {
	if log == nil {
		log = slog.Default()
	}
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("HA_URL must be http(s)://host[:port], got %q", baseURL)
	}
	ws := *u
	ws.Scheme = map[string]string{"http": "ws", "https": "wss"}[u.Scheme]
	ws.Path = strings.TrimRight(u.Path, "/") + "/api/websocket"
	return &Client{
		base:     u.String(),
		wsURL:    ws.String(),
		token:    token,
		entities: append([]string(nil), entityIDs...),
		log:      log,
		http:     &http.Client{Timeout: 20 * time.Second},
		states:   map[string]Entity{},
		pending:  map[int]chan reply{},
	}, nil
}

// Connected reports whether the socket is up and the subscription is live.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// LastError is the reason of the last disconnect (for diagnostics).
func (c *Client) LastError() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// State returns the last known state of an entity.
func (c *Client) State(id string) (Entity, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.states[id]
	return e, ok
}

// Run keeps the connection up until ctx ends (reconnects with backoff 1 s … 30 s).
func (c *Client) Run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := c.session(ctx)
		c.down(err)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		wait := backoff
		if errors.Is(err, errAuth) {
			wait = 5 * time.Minute // a bad token will not fix itself quickly
		}
		c.log.Warn("home assistant disconnected", "err", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

type inMsg struct {
	ID      int             `json:"id"`
	Type    string          `json:"type"`
	Success bool            `json:"success"`
	Result  json.RawMessage `json:"result"`
	Event   json.RawMessage `json:"event"`
	Error   *ServiceError   `json:"error"`
	Message string          `json:"message"`
}

func (c *Client) session(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	conn, _, err := websocket.Dial(dctx, c.wsURL, nil)
	cancel()
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(16 << 20)

	// auth handshake
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var m inMsg
	if err := readJSON(actx, conn, &m); err != nil {
		return err
	}
	if m.Type != "auth_required" {
		return fmt.Errorf("unexpected first message %q", m.Type)
	}
	if err := writeJSON(actx, conn, map[string]any{"type": "auth", "access_token": c.token}); err != nil {
		return err
	}
	if err := readJSON(actx, conn, &m); err != nil {
		return err
	}
	switch m.Type {
	case "auth_ok":
	case "auth_invalid":
		return fmt.Errorf("%w: %s", errAuth, m.Message)
	default:
		return fmt.Errorf("unexpected auth reply %q", m.Type)
	}

	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	c.mu.Lock()
	c.conn = conn
	c.nextID = 0
	c.mu.Unlock()
	errc := make(chan error, 1)
	go func() { errc <- c.readLoop(sctx, conn) }()

	id := c.newID()
	c.mu.Lock()
	c.subID = id
	c.mu.Unlock()
	qctx, qcancel := context.WithTimeout(sctx, 15*time.Second)
	_, err = c.roundTrip(qctx, id, map[string]any{"id": id, "type": "subscribe_entities", "entity_ids": c.entities})
	qcancel()
	if err != nil {
		return fmt.Errorf("subscribe_entities: %w", err)
	}
	c.mu.Lock()
	c.connected = true
	c.lastErr = ""
	c.mu.Unlock()
	c.log.Info("home assistant connected", "url", c.base, "entities", len(c.entities))
	c.changed()

	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			conn.Close(websocket.StatusNormalClosure, "")
			return nil
		case err := <-errc:
			return err
		case <-tick.C:
			pid := c.newID()
			pctx, pcancel := context.WithTimeout(sctx, 10*time.Second)
			_, err := c.roundTrip(pctx, pid, map[string]any{"id": pid, "type": "ping"})
			pcancel()
			if err != nil {
				return fmt.Errorf("ping: %w", err)
			}
		}
	}
}

func (c *Client) down(err error) {
	c.mu.Lock()
	was := c.connected || len(c.states) > 0
	c.conn = nil
	c.connected = false
	c.states = map[string]Entity{}
	for id, ch := range c.pending {
		ch <- reply{err: ErrNotConnected}
		delete(c.pending, id)
	}
	if err != nil {
		c.lastErr = err.Error()
	}
	c.mu.Unlock()
	if was {
		c.changed()
	}
}

func (c *Client) changed() {
	if c.OnChange != nil {
		c.OnChange()
	}
}

func (c *Client) newID() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

// roundTrip sends a command with a pre-allocated id and waits for its result.
func (c *Client) roundTrip(ctx context.Context, id int, msg map[string]any) (json.RawMessage, error) {
	ch := make(chan reply, 1)
	c.mu.Lock()
	conn := c.conn
	if conn == nil {
		c.mu.Unlock()
		return nil, ErrNotConnected
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if err := writeJSON(ctx, conn, msg); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		return r.result, r.err
	}
}

func (c *Client) readLoop(ctx context.Context, conn *websocket.Conn) error {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		data = []byte(strings.TrimSpace(string(data)))
		var msgs []inMsg
		if len(data) > 0 && data[0] == '[' { // coalesced messages
			if err := json.Unmarshal(data, &msgs); err != nil {
				c.log.Debug("ha: bad message", "err", err)
				continue
			}
		} else {
			var m inMsg
			if err := json.Unmarshal(data, &m); err != nil {
				c.log.Debug("ha: bad message", "err", err)
				continue
			}
			msgs = []inMsg{m}
		}
		for _, m := range msgs {
			c.handle(m)
		}
	}
}

func (c *Client) handle(m inMsg) {
	switch m.Type {
	case "result", "pong":
		c.mu.Lock()
		ch := c.pending[m.ID]
		c.mu.Unlock()
		if ch == nil {
			return
		}
		r := reply{ok: m.Success || m.Type == "pong", result: m.Result}
		if !r.ok {
			if m.Error != nil {
				r.err = m.Error
			} else {
				r.err = &ServiceError{Code: "unknown_error", Message: "command failed"}
			}
		}
		select {
		case ch <- r:
		default:
		}
	case "event":
		c.mu.Lock()
		sub := c.subID
		c.mu.Unlock()
		if m.ID != sub {
			return
		}
		var ev EntitiesEvent
		if err := json.Unmarshal(m.Event, &ev); err != nil {
			c.log.Debug("ha: bad entities event", "err", err)
			return
		}
		c.mu.Lock()
		ev.Apply(c.states)
		c.mu.Unlock()
		c.changed()
	}
}

// Call runs a service (call_service) on the entity: Call(ctx, "media_player",
// "volume_set", "media_player.homepod_ma", map[string]any{"volume_level": 0.3}).
func (c *Client) Call(ctx context.Context, domain, service, entityID string, data map[string]any) error {
	if c.ReadOnly {
		return ErrReadOnly
	}
	if !c.Connected() {
		return ErrNotConnected
	}
	if data == nil {
		data = map[string]any{}
	}
	id := c.newID()
	msg := map[string]any{"id": id, "type": "call_service", "domain": domain, "service": service, "service_data": data}
	if entityID != "" {
		msg["target"] = map[string]any{"entity_id": entityID}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := c.roundTrip(ctx, id, msg)
	return err
}

// Fetch GETs a picture reference from an entity attribute (entity_picture): a path on
// the HA server (sent with the token) or an absolute URL (token only for HA's own host).
func (c *Client) Fetch(ctx context.Context, ref string) (*http.Response, error) {
	u, withToken, err := c.resolve(ref)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	if withToken {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return c.http.Do(req)
}

func (c *Client) resolve(ref string) (string, bool, error) {
	if strings.HasPrefix(ref, "/") && !strings.HasPrefix(ref, "//") {
		return c.base + ref, true, nil
	}
	u, err := url.Parse(ref)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false, fmt.Errorf("bad picture url")
	}
	b, _ := url.Parse(c.base)
	return ref, strings.EqualFold(u.Host, b.Host) && u.Scheme == b.Scheme, nil
}

// FetchStates reads entities over the REST API (GET /api/states/<id>), read-only;
// missing entities are skipped. For smoke tests and diagnostics.
func (c *Client) FetchStates(ctx context.Context, ids []string) ([]Entity, error) {
	var out []Entity
	for _, id := range ids {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/states/"+url.PathEscape(id), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET /api/states/%s: %s", id, resp.Status)
		}
		var e Entity
		if err := json.Unmarshal(b, &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

func readJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	_, b, err := conn.Read(ctx)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, b)
}
