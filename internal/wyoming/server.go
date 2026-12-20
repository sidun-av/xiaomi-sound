package wyoming

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"
)

// IdleTimeout is how long a connection may stay silent before it is dropped.
// Streaming TTS can legitimately idle while an LLM is still thinking.
const IdleTimeout = 5 * time.Minute

// Conn is one accepted Wyoming connection. Events are read by a background
// goroutine so that a peer hanging up is noticed (Context is cancelled) even
// while the handler is busy in a slow backend call.
type Conn struct {
	Remote string

	nc     net.Conn
	events chan Event
	ctx    context.Context
	cancel context.CancelFunc

	wmu sync.Mutex

	errMu   sync.Mutex
	readErr error
}

// Context is cancelled when the peer disconnects or the server stops.
func (c *Conn) Context() context.Context { return c.ctx }

// Events yields incoming events and is closed when the connection ends.
func (c *Conn) Events() <-chan Event { return c.events }

// ReadErr reports why the event stream ended (nil or io.EOF for a clean close).
func (c *Conn) ReadErr() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.readErr
}

// Write sends an event; it is safe for concurrent use.
func (c *Conn) Write(e Event) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.nc.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return WriteEvent(c.nc, e)
}

// Send encodes v as event data and writes it.
func (c *Conn) Send(typ string, v any) error {
	e, err := NewEvent(typ, v)
	if err != nil {
		return err
	}
	return c.Write(e)
}

// Close drops the connection.
func (c *Conn) Close() { c.cancel(); _ = c.nc.Close() }

func (c *Conn) readLoop(log *slog.Logger) {
	defer close(c.events)
	defer c.cancel()
	r := bufio.NewReaderSize(c.nc, 64<<10)
	for {
		_ = c.nc.SetReadDeadline(time.Now().Add(IdleTimeout))
		e, err := ReadEvent(r)
		if err != nil {
			c.errMu.Lock()
			c.readErr = err
			c.errMu.Unlock()
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && c.ctx.Err() == nil {
				log.Debug("connection read ended", "remote", c.Remote, "err", err)
			}
			return
		}
		select {
		case c.events <- e:
		case <-c.ctx.Done():
			return
		}
	}
}

// Handler serves one connection and returns when it is done; the server closes
// the connection afterwards.
type Handler interface {
	Serve(c *Conn)
}

// HandlerFunc adapts a function to Handler.
type HandlerFunc func(c *Conn)

func (f HandlerFunc) Serve(c *Conn) { f(c) }

// Server accepts Wyoming connections.
type Server struct {
	Handler Handler
	Log     *slog.Logger

	mu    sync.Mutex
	conns map[*Conn]struct{}
	wg    sync.WaitGroup
}

// Serve accepts connections on l until ctx is cancelled, then closes l and all
// connections and waits for handlers to finish.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	if s.Log == nil {
		s.Log = slog.Default()
	}
	go func() {
		<-ctx.Done()
		_ = l.Close()
	}()
	var tempDelay time.Duration
	for {
		nc, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.shutdown()
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if tempDelay == 0 {
					tempDelay = 5 * time.Millisecond
				} else if tempDelay *= 2; tempDelay > time.Second {
					tempDelay = time.Second
				}
				time.Sleep(tempDelay)
				continue
			}
			s.shutdown()
			return err
		}
		tempDelay = 0
		cctx, cancel := context.WithCancel(ctx)
		c := &Conn{Remote: nc.RemoteAddr().String(), nc: nc, events: make(chan Event, 64), ctx: cctx, cancel: cancel}
		if tc, ok := nc.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
			_ = tc.SetKeepAlive(true)
			_ = tc.SetKeepAlivePeriod(30 * time.Second)
		}
		s.mu.Lock()
		if s.conns == nil {
			s.conns = map[*Conn]struct{}{}
		}
		s.conns[c] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			go c.readLoop(s.Log)
			defer func() {
				if r := recover(); r != nil {
					s.Log.Error("handler panic", "remote", c.Remote, "panic", r)
				}
				c.Close()
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
			}()
			s.Handler.Serve(c)
		}()
	}
}

func (s *Server) shutdown() {
	s.mu.Lock()
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// ActiveConns returns the number of open connections.
func (s *Server) ActiveConns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}
