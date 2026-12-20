// Package spk is the hub side of the spkd link (docs/SPEC.md, internal/link):
// one WebSocket to the speaker, request/response with ids and timeouts,
// event and mic fan-out, and the play channel.
package spk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// ErrNotConnected is returned by Call/SendPlay while the speaker is unreachable.
var ErrNotConnected = errors.New("speaker not connected")

// Client keeps one connection to spkd alive.
type Client struct {
	url   string
	token string
	log   *slog.Logger

	CallTimeout time.Duration

	mu      sync.Mutex
	conn    *websocket.Conn
	pending map[uint64]chan link.Envelope
	nextID  atomic.Uint64

	subMu    sync.RWMutex
	evSubs   map[int]chan link.Envelope
	micSubs  map[int]chan []byte
	connSubs map[int]chan bool
	subSeq   int

	connected atomic.Bool
	writeMu   sync.Mutex

	stats Stats
}

// Stats are link counters for /api/diag.
type Stats struct {
	Connects    atomic.Int64
	MicFrames   atomic.Int64
	PlayBytes   atomic.Int64
	Events      atomic.Int64
	CallErrors  atomic.Int64
	LastError   atomic.Value // string
	ConnectedAt atomic.Int64 // unix seconds
}

// New makes a client for ws://addr/ws. addr is host:port (port defaults to link.Port).
func New(addr, token string, log *slog.Logger) *Client {
	if log == nil {
		log = slog.Default()
	}
	return &Client{
		url:         "ws://" + addr + link.WSPath,
		token:       token,
		log:         log,
		CallTimeout: 5 * time.Second,
		pending:     map[uint64]chan link.Envelope{},
		evSubs:      map[int]chan link.Envelope{},
		micSubs:     map[int]chan []byte{},
		connSubs:    map[int]chan bool{},
	}
}

func (c *Client) Stats() *Stats   { return &c.stats }
func (c *Client) Connected() bool { return c.connected.Load() }
func (c *Client) URL() string     { return c.url }

// Run connects and reconnects with backoff until ctx ends.
func (c *Client) Run(ctx context.Context) {
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		start := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			c.stats.LastError.Store(err.Error())
			c.log.Warn("spkd link down", "err", err, "retry_in", backoff)
		}
		if time.Since(start) > 30*time.Second {
			backoff = 500 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > 15*time.Second {
			backoff = 15 * time.Second
		}
	}
}

func (c *Client) session(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	h := http.Header{}
	h.Set("Authorization", "Bearer "+c.token)
	conn, _, err := websocket.Dial(dctx, c.url, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		return err
	}
	conn.SetReadLimit(4 << 20) // cover art can be large
	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	c.connected.Store(true)
	c.stats.Connects.Add(1)
	c.stats.ConnectedAt.Store(time.Now().Unix())
	c.log.Info("spkd link up", "url", c.url)
	c.notifyConn(true)

	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	go c.keepalive(sctx, conn)

	err = c.readLoop(sctx, conn)

	c.connected.Store(false)
	c.mu.Lock()
	c.conn = nil
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	conn.Close(websocket.StatusNormalClosure, "")
	c.notifyConn(false)
	return err
}

func (c *Client) keepalive(ctx context.Context, conn *websocket.Conn) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(pctx)
			cancel()
			if err != nil && ctx.Err() == nil {
				c.log.Warn("spkd ping failed", "err", err)
				conn.Close(websocket.StatusGoingAway, "ping timeout")
				return
			}
		}
	}
}

func (c *Client) readLoop(ctx context.Context, conn *websocket.Conn) error {
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		switch typ {
		case websocket.MessageBinary:
			if len(data) < 1 {
				continue
			}
			if data[0] == link.ChanMic {
				c.stats.MicFrames.Add(1)
				c.fanMic(data[1:])
			}
		case websocket.MessageText:
			var env link.Envelope
			if err := json.Unmarshal(data, &env); err != nil {
				c.log.Warn("spkd bad frame", "err", err)
				continue
			}
			if env.Event != "" {
				c.stats.Events.Add(1)
				c.fanEvent(env)
				continue
			}
			c.mu.Lock()
			ch := c.pending[env.ID]
			delete(c.pending, env.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- env
			}
		}
	}
}

// Call sends cmd with args and decodes the result into out (may be nil).
func (c *Client) Call(ctx context.Context, cmd string, args any, out any) error {
	c.mu.Lock()
	conn := c.conn
	if conn == nil {
		c.mu.Unlock()
		return ErrNotConnected
	}
	id := c.nextID.Add(1)
	ch := make(chan link.Envelope, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	env := link.Envelope{ID: id, Cmd: cmd}
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			c.drop(id)
			return err
		}
		env.Args = b
	}
	b, _ := json.Marshal(env)
	tctx, cancel := context.WithTimeout(ctx, c.CallTimeout)
	defer cancel()
	c.writeMu.Lock()
	err := conn.Write(tctx, websocket.MessageText, b)
	c.writeMu.Unlock()
	if err != nil {
		c.drop(id)
		c.stats.CallErrors.Add(1)
		return err
	}
	select {
	case resp, ok := <-ch:
		if !ok {
			c.stats.CallErrors.Add(1)
			return ErrNotConnected
		}
		if !resp.OK {
			c.stats.CallErrors.Add(1)
			if resp.Error == "" {
				resp.Error = "failed"
			}
			return fmt.Errorf("%s: %s", cmd, resp.Error)
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	case <-tctx.Done():
		c.drop(id)
		c.stats.CallErrors.Add(1)
		return fmt.Errorf("%s: %w", cmd, tctx.Err())
	}
}

func (c *Client) drop(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// SendPlay writes one ChanPlay frame (48 kHz stereo S16LE).
func (c *Client) SendPlay(ctx context.Context, pcm []byte) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return ErrNotConnected
	}
	buf := make([]byte, 1+len(pcm))
	buf[0] = link.ChanPlay
	copy(buf[1:], pcm)
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c.writeMu.Lock()
	err := conn.Write(tctx, websocket.MessageBinary, buf)
	c.writeMu.Unlock()
	if err == nil {
		c.stats.PlayBytes.Add(int64(len(pcm)))
	}
	return err
}

// SubscribeEvents returns a channel of spkd events. Slow readers lose events.
func (c *Client) SubscribeEvents(buf int) (<-chan link.Envelope, func()) {
	ch := make(chan link.Envelope, buf)
	c.subMu.Lock()
	c.subSeq++
	id := c.subSeq
	c.evSubs[id] = ch
	c.subMu.Unlock()
	return ch, func() {
		c.subMu.Lock()
		delete(c.evSubs, id)
		c.subMu.Unlock()
	}
}

// SubscribeMic returns raw ChanMic payloads ([mic, ref] interleaved, 16 kHz S16LE).
func (c *Client) SubscribeMic(buf int) (<-chan []byte, func()) {
	ch := make(chan []byte, buf)
	c.subMu.Lock()
	c.subSeq++
	id := c.subSeq
	c.micSubs[id] = ch
	c.subMu.Unlock()
	return ch, func() {
		c.subMu.Lock()
		delete(c.micSubs, id)
		c.subMu.Unlock()
	}
}

// SubscribeConn reports link up (true) / down (false) transitions.
func (c *Client) SubscribeConn() (<-chan bool, func()) {
	ch := make(chan bool, 4)
	c.subMu.Lock()
	c.subSeq++
	id := c.subSeq
	c.connSubs[id] = ch
	c.subMu.Unlock()
	return ch, func() {
		c.subMu.Lock()
		delete(c.connSubs, id)
		c.subMu.Unlock()
	}
}

func (c *Client) fanEvent(env link.Envelope) {
	c.subMu.RLock()
	defer c.subMu.RUnlock()
	for _, ch := range c.evSubs {
		select {
		case ch <- env:
		default:
		}
	}
}

func (c *Client) fanMic(p []byte) {
	c.subMu.RLock()
	defer c.subMu.RUnlock()
	for _, ch := range c.micSubs {
		cp := make([]byte, len(p))
		copy(cp, p)
		select {
		case ch <- cp:
		default:
		}
	}
}

func (c *Client) notifyConn(up bool) {
	c.subMu.RLock()
	defer c.subMu.RUnlock()
	for _, ch := range c.connSubs {
		select {
		case ch <- up:
		default:
		}
	}
}
