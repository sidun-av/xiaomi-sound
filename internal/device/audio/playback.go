package audio

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Player plays hub-supplied audio (48 kHz stereo S16LE) through the `spk_play` ALSA chain (EQ,
// master volume, dmix mixing with AirPlay) using one `aplay` per stream. Binary frames carry no
// stream id, so audio always belongs to the most recently started stream.
type Player struct {
	Env  []string
	Pcm  string // default "spk_play"
	Logf func(string, ...any)

	// Done is called (from a goroutine) when a stream's audio has finished playing or was flushed.
	Done func(id string)
	// DuckChange is called when the number of active ducking streams goes 0 <-> >0.
	DuckChange func(on bool)

	mu      sync.Mutex
	cur     *stream
	streams map[string]*stream
	duckCnt int
}

// ErrNoStream is returned by Write when no stream was started.
var ErrNoStream = errors.New("play: no active stream (send play.start first)")

// maxQueuedBytes bounds the audio waiting for aplay per stream (about 5 s); Write blocks beyond
// it, which pushes back on the hub through TCP.
const maxQueuedBytes = 1 << 20

type stream struct {
	queued atomic.Int64
	id     string
	duck   bool
	q      chan []byte
	end    chan struct{} // closed when the sender finished (play.stop)
	flush  chan struct{} // closed to abort immediately
	odd    []byte        // carry of a partial frame
	once   sync.Once
	fl     sync.Once
}

func NewPlayer(env []string, logf func(string, ...any)) *Player {
	return &Player{Env: env, Pcm: "spk_play", Logf: logf, streams: map[string]*stream{}}
}

func (p *Player) logf(f string, a ...any) {
	if p.Logf != nil {
		p.Logf(f, a...)
	}
}

// Start begins a stream. A previous current stream is told "no more data" and drains by itself.
func (p *Player) Start(id string, duck bool) error {
	if id == "" {
		return errors.New("play.start: empty stream_id")
	}
	p.mu.Lock()
	if old, ok := p.streams[id]; ok { // restart with the same id: abort the old one
		p.mu.Unlock()
		old.abort()
		p.mu.Lock()
		delete(p.streams, id)
	}
	if len(p.streams) >= 4 {
		p.mu.Unlock()
		return errors.New("play.start: too many concurrent streams")
	}
	s := &stream{id: id, duck: duck, q: make(chan []byte, 4096), end: make(chan struct{}), flush: make(chan struct{})}
	if p.cur != nil {
		p.cur.finish()
	}
	p.cur = s
	p.streams[id] = s
	if duck {
		p.duckCnt++
		if p.duckCnt == 1 && p.DuckChange != nil {
			go p.DuckChange(true)
		}
	}
	p.mu.Unlock()
	go p.run(s)
	return nil
}

// Write queues PCM for the current stream. It blocks when the queue is full (backpressure to the hub).
func (p *Player) Write(data []byte) error {
	p.mu.Lock()
	s := p.cur
	p.mu.Unlock()
	if s == nil {
		return ErrNoStream
	}
	// keep whole stereo frames (4 bytes)
	if len(s.odd) > 0 {
		data = append(s.odd, data...)
		s.odd = nil
	}
	if r := len(data) % 4; r != 0 {
		s.odd = append([]byte(nil), data[len(data)-r:]...)
		data = data[:len(data)-r]
	}
	if len(data) == 0 {
		return nil
	}
	deadline := time.Now().Add(30 * time.Second)
	for s.queued.Load() >= maxQueuedBytes {
		select {
		case <-s.flush:
			return nil
		case <-time.After(5 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return errors.New("play: queue stuck")
		}
	}
	chunk := append([]byte(nil), data...)
	s.queued.Add(int64(len(chunk)))
	select {
	case s.q <- chunk:
		return nil
	case <-s.flush:
		return nil
	}
}

// Stop ends a stream: normally it lets buffered audio finish (Done fires afterwards); with flush
// it cuts the audio immediately.
func (p *Player) Stop(id string, flush bool) error {
	p.mu.Lock()
	s := p.streams[id]
	p.mu.Unlock()
	if s == nil {
		return fmt.Errorf("play.stop: unknown stream %q", id)
	}
	if flush {
		s.abort()
	} else {
		s.finish()
	}
	return nil
}

// StopAll aborts everything (shutdown).
func (p *Player) StopAll() {
	p.mu.Lock()
	var all []*stream
	for _, s := range p.streams {
		all = append(all, s)
	}
	p.mu.Unlock()
	for _, s := range all {
		s.abort()
	}
}

// Active reports whether any stream is still playing.
func (p *Player) Active() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.streams) > 0
}

func (s *stream) finish() { s.once.Do(func() { close(s.end) }) }
func (s *stream) abort()  { s.fl.Do(func() { close(s.flush) }); s.finish() }

func (p *Player) run(s *stream) {
	cmd := exec.Command("aplay", "-q", "-D", p.Pcm, "-t", "raw", "-f", "S16_LE", "-r", "48000", "-c", "2",
		"--buffer-time=400000", "--period-time=50000", "-")
	cmd.Env = p.Env
	setPdeathsig(cmd)
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		p.logf("aplay start failed: %v", err)
		p.finished(s)
		return
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	kill := func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-waitCh:
		case <-time.After(time.Second):
			cmd.Process.Kill()
			<-waitCh
		}
	}
	write := func(b []byte) bool {
		defer s.queued.Add(-int64(len(b)))
		for len(b) > 0 {
			n, err := in.Write(b)
			if err != nil {
				return false
			}
			b = b[n:]
		}
		return true
	}

loop:
	for {
		select {
		case <-s.flush:
			kill()
			p.finished(s)
			return
		case b := <-s.q:
			if !write(b) {
				break loop
			}
		case err := <-waitCh:
			p.logf("aplay exited early: %v", err)
			p.finished(s)
			return
		case <-s.end:
			// drain what is queued, then close stdin so aplay plays out its buffer and exits
			for {
				select {
				case b := <-s.q:
					if !write(b) {
						break loop
					}
				case <-s.flush:
					kill()
					p.finished(s)
					return
				default:
					in.Close()
					select {
					case <-waitCh:
					case <-s.flush:
						kill()
					case <-time.After(60 * time.Second):
						kill()
					}
					p.finished(s)
					return
				}
			}
		}
	}
	// write error: aplay is gone or broken
	in.Close()
	kill()
	p.finished(s)
}

func (p *Player) finished(s *stream) {
	p.mu.Lock()
	if p.streams[s.id] == s {
		delete(p.streams, s.id)
	}
	if p.cur == s {
		p.cur = nil
	}
	endDuck := false
	if s.duck {
		p.duckCnt--
		endDuck = p.duckCnt == 0
	}
	p.mu.Unlock()
	if endDuck && p.DuckChange != nil {
		p.DuckChange(false)
	}
	if p.Done != nil {
		p.Done(s.id)
	}
}
