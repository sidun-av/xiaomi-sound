// Package esphome implements the device side of the ESPHome native API (plaintext
// transport): framing, the handshake (Hello, DeviceInfo, DeviceCapabilities, Ping,
// Disconnect), entity listing and state subscription. Everything device-specific is
// delegated to a Handler.
//
// Frame: 0x00, varint payload length, varint message type, protobuf payload.
// Message type ids come from the (id) option in api.proto, read from the descriptors.
package esphome

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/sidun-av/xiaomi-sound/internal/esphome/pb"
)

// API version this server speaks (ESPHome 2026.12.1 reports 1.20).
const (
	APIMajor = 1
	APIMinor = 20
)

var (
	idToType = map[uint32]protoreflect.MessageType{}
	typeToID = map[protoreflect.FullName]uint32{}
)

func init() {
	msgs := pb.File_api_proto.Messages()
	for i := 0; i < msgs.Len(); i++ {
		md := msgs.Get(i)
		opts, ok := md.Options().(*descriptorpb.MessageOptions)
		if !ok || opts == nil {
			continue
		}
		id, _ := proto.GetExtension(opts, pb.E_Id).(uint32)
		if id == 0 {
			continue
		}
		mt, err := protoregistry.GlobalTypes.FindMessageByName(md.FullName())
		if err != nil {
			continue
		}
		idToType[id] = mt
		typeToID[md.FullName()] = id
	}
}

// MessageID returns the wire type id of m (0 if unknown).
func MessageID(m proto.Message) uint32 { return typeToID[m.ProtoReflect().Descriptor().FullName()] }

// Handler is the device behind the API.
type Handler interface {
	DeviceInfo() *pb.DeviceInfoResponse
	Capabilities() *pb.DeviceCapabilitiesResponse
	// Entities returns the ListEntities*Response messages.
	Entities() []proto.Message
	// States returns the current state of every entity.
	States() []proto.Message
	// Message handles any other client message (commands, voice assistant, ...).
	Message(c *Conn, m proto.Message)
	// Closed is called when a connection ends.
	Closed(c *Conn)
}

// Server accepts API connections.
type Server struct {
	H   Handler
	Log *slog.Logger

	mu    sync.Mutex
	conns map[*Conn]struct{}
}

// Conn is one client connection (normally Home Assistant).
type Conn struct {
	srv        *Server
	nc         net.Conn
	wmu        sync.Mutex
	bw         *bufio.Writer
	ClientInfo string
	Remote     string
	subscribed atomic.Bool // SubscribeStates received
	helloDone  atomic.Bool
	closed     atomic.Bool
	ctx        context.Context
	cancel     context.CancelFunc
}

// Context is cancelled when the connection closes.
func (c *Conn) Context() context.Context { return c.ctx }

func NewServer(h Handler, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{H: h, Log: log, conns: map[*Conn]struct{}{}}
}

// ListenAndServe serves until ctx ends.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return s.Serve(ctx, ln)
}

// Serve accepts on ln until ctx ends.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	go func() { <-ctx.Done(); ln.Close(); s.CloseAll() }()
	for {
		nc, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		go s.serveConn(ctx, nc)
	}
}

// Clients returns the number of connections that completed Hello.
func (s *Server) Clients() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for c := range s.conns {
		if c.helloDone.Load() {
			n++
		}
	}
	return n
}

// Broadcast sends m to every connection subscribed to states.
func (s *Server) Broadcast(m proto.Message) {
	s.mu.Lock()
	list := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		if c.subscribed.Load() {
			list = append(list, c)
		}
	}
	s.mu.Unlock()
	for _, c := range list {
		if err := c.Send(m); err != nil {
			s.Log.Debug("esphome send failed", "remote", c.Remote, "err", err)
		}
	}
}

// CloseAll drops every connection (clients reconnect and list entities again).
func (s *Server) CloseAll() {
	s.mu.Lock()
	list := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		list = append(list, c)
	}
	s.mu.Unlock()
	for _, c := range list {
		c.Close()
	}
}

func (s *Server) serveConn(ctx context.Context, nc net.Conn) {
	cctx, cancel := context.WithCancel(ctx)
	c := &Conn{srv: s, nc: nc, bw: bufio.NewWriterSize(nc, 16<<10), Remote: nc.RemoteAddr().String(), ctx: cctx, cancel: cancel}
	if tc, ok := nc.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
		tc.SetKeepAlive(true)
	}
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	defer func() {
		c.Close()
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		s.H.Closed(c)
		s.Log.Info("esphome client gone", "remote", c.Remote, "client", c.ClientInfo)
	}()
	// Home Assistant only pings when it receives nothing, and the satellite streams mic audio all
	// the time, so HA may never write to us: ping it ourselves so its PingResponse keeps the read
	// deadline alive (without this the link dropped every 3 minutes).
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-cctx.Done():
				return
			case <-t.C:
				if c.helloDone.Load() {
					if err := c.Send(&pb.PingRequest{}); err != nil {
						return
					}
				}
			}
		}
	}()
	br := bufio.NewReaderSize(nc, 16<<10)
	for {
		// we ping every 30 s and HA answers; 3 min of silence means it is gone.
		nc.SetReadDeadline(time.Now().Add(3 * time.Minute))
		typ, payload, err := readFrame(br)
		if err != nil {
			if !errors.Is(err, io.EOF) && !c.closed.Load() {
				s.Log.Debug("esphome read", "remote", c.Remote, "err", err)
			}
			return
		}
		if !c.handle(typ, payload) {
			return
		}
	}
}

func readFrame(br *bufio.Reader) (uint32, []byte, error) {
	b, err := br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	if b != 0x00 {
		if b == 0x01 {
			return 0, nil, errors.New("client wants noise encryption; this device is plaintext")
		}
		return 0, nil, fmt.Errorf("bad preamble 0x%02x", b)
	}
	n, err := binary.ReadUvarint(br)
	if err != nil {
		return 0, nil, err
	}
	t, err := binary.ReadUvarint(br)
	if err != nil {
		return 0, nil, err
	}
	if n > 1<<20 {
		return 0, nil, fmt.Errorf("frame too large: %d", n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(br, p); err != nil {
		return 0, nil, err
	}
	return uint32(t), p, nil
}

// Send writes one message.
func (c *Conn) Send(m proto.Message) error {
	return c.SendMany(m)
}

// SendMany writes several messages with one flush.
func (c *Conn) SendMany(ms ...proto.Message) error {
	if c.closed.Load() {
		return net.ErrClosed
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.nc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	var hdr [1 + 2*binary.MaxVarintLen32]byte
	for _, m := range ms {
		id := MessageID(m)
		if id == 0 {
			return fmt.Errorf("no id for %s", m.ProtoReflect().Descriptor().FullName())
		}
		p, err := proto.Marshal(m)
		if err != nil {
			return err
		}
		h := hdr[:0]
		h = append(h, 0)
		h = binary.AppendUvarint(h, uint64(len(p)))
		h = binary.AppendUvarint(h, uint64(id))
		c.bw.Write(h)
		c.bw.Write(p)
	}
	err := c.bw.Flush()
	if err != nil {
		go c.Close()
	}
	return err
}

// Close ends the connection.
func (c *Conn) Close() {
	if c.closed.Swap(true) {
		return
	}
	c.cancel()
	c.nc.Close()
}

// StatesSubscribed reports whether the client asked for state pushes.
func (c *Conn) StatesSubscribed() bool { return c.subscribed.Load() }

// handle processes one frame; false closes the connection.
func (c *Conn) handle(typ uint32, payload []byte) bool {
	s := c.srv
	mt, ok := idToType[typ]
	if !ok {
		s.Log.Debug("esphome unknown message", "type", typ)
		return true
	}
	m := mt.New().Interface()
	if err := proto.Unmarshal(payload, m); err != nil {
		s.Log.Warn("esphome bad message", "type", typ, "err", err)
		return false
	}
	switch msg := m.(type) {
	case *pb.HelloRequest:
		c.ClientInfo = msg.GetClientInfo()
		if msg.GetApiVersionMajor() != 0 && msg.GetApiVersionMajor() != APIMajor {
			s.Log.Warn("esphome client API major mismatch", "client", c.ClientInfo, "major", msg.GetApiVersionMajor())
		}
		info := s.H.DeviceInfo()
		c.helloDone.Store(true)
		s.Log.Info("esphome client hello", "remote", c.Remote, "client", c.ClientInfo,
			"api", fmt.Sprintf("%d.%d", msg.GetApiVersionMajor(), msg.GetApiVersionMinor()))
		return c.Send(&pb.HelloResponse{ApiVersionMajor: APIMajor, ApiVersionMinor: APIMinor,
			ServerInfo: "xiaomi-sound hub (esphome api)", Name: info.GetName()}) == nil
	case *pb.AuthenticationRequest: // removed in 2026.1; answer old clients anyway
		return c.Send(&pb.AuthenticationResponse{}) == nil
	case *pb.DisconnectRequest:
		c.Send(&pb.DisconnectResponse{})
		return false
	case *pb.DisconnectResponse:
		return false
	case *pb.PingRequest:
		return c.Send(&pb.PingResponse{}) == nil
	case *pb.PingResponse:
		return true
	}
	if !c.helloDone.Load() {
		s.Log.Warn("esphome message before hello", "type", typ)
		return false
	}
	switch msg := m.(type) {
	case *pb.DeviceInfoRequest:
		return c.Send(s.H.DeviceInfo()) == nil
	case *pb.DeviceCapabilitiesRequest:
		return c.Send(s.H.Capabilities()) == nil
	case *pb.ListEntitiesRequest:
		ents := append(s.H.Entities(), &pb.ListEntitiesDoneResponse{})
		return c.SendMany(ents...) == nil
	case *pb.SubscribeStatesRequest:
		c.subscribed.Store(true)
		if st := s.H.States(); len(st) > 0 {
			return c.SendMany(st...) == nil
		}
		return true
	case *pb.SubscribeHomeassistantServicesRequest, *pb.SubscribeHomeAssistantStatesRequest,
		*pb.SubscribeLogsRequest, *pb.GetTimeResponse, *pb.HomeAssistantStateResponse:
		// Nothing to subscribe to: no homeassistant.* actions, no imported states, no logs.
		return true
	case *pb.GetTimeRequest:
		now := time.Now()
		return c.Send(&pb.GetTimeResponse{EpochSeconds: uint32(now.Unix())}) == nil
	default:
		_ = msg
		s.H.Message(c, m)
		return true
	}
}

// ReadMessage reads and decodes one plaintext frame (client side helper for tests/tools).
func ReadMessage(br *bufio.Reader) (proto.Message, error) {
	typ, p, err := readFrame(br)
	if err != nil {
		return nil, err
	}
	mt, ok := idToType[typ]
	if !ok {
		return nil, fmt.Errorf("unknown message type %d", typ)
	}
	m := mt.New().Interface()
	return m, proto.Unmarshal(p, m)
}

// WriteMessage encodes one plaintext frame.
func WriteMessage(w io.Writer, m proto.Message) error {
	p, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	h := []byte{0}
	h = binary.AppendUvarint(h, uint64(len(p)))
	h = binary.AppendUvarint(h, uint64(MessageID(m)))
	_, err = w.Write(append(h, p...))
	return err
}
