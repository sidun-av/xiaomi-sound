package audio

import (
	"context"
	"io"
	"math"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// FrameSamples is one 20 ms frame of interleaved [mic, ref] samples at 16 kHz (640 int16 = 1280 bytes).
const FrameSamples = 16 * 20 * 2

// Capture runs `arecord` only while somebody is subscribed, converts the 4-channel 48 kHz S32
// capture into 20 ms frames of 16 kHz S16 [mic, ref] and fans them out.
type Capture struct {
	Env  []string // environment for arecord (ALSA_CONFIG_PATH)
	Logf func(string, ...any)

	mu     sync.Mutex
	subs   map[int]func(frame []int16)
	nextID int
	cancel context.CancelFunc
	done   chan struct{}

	proc *MicProcessor
	mute bool
}

func NewCapture(env []string, logf func(string, ...any)) *Capture {
	return &Capture{Env: env, Logf: logf, subs: map[int]func([]int16){}, proc: NewMicProcessor()}
}

// SetMode / SetGain adjust the microphone mix (takes effect immediately).
func (c *Capture) SetMode(m MicMode) { c.mu.Lock(); c.proc.Mode = m; c.mu.Unlock() }
func (c *Capture) SetGain(g float64) { c.mu.Lock(); c.proc.Gain = g; c.mu.Unlock() }

// SetMicMute zeroes the microphone channel (the reference channel keeps flowing for the LED analyser).
func (c *Capture) SetMicMute(m bool) { c.mu.Lock(); c.mute = m; c.mu.Unlock() }

// Subscribe starts capturing if needed and delivers every frame to fn until the returned
// function is called. fn must not retain the slice.
func (c *Capture) Subscribe(fn func(frame []int16)) (unsubscribe func()) {
	c.mu.Lock()
	id := c.nextID
	c.nextID++
	c.subs[id] = fn
	if c.cancel == nil {
		ctx, cancel := context.WithCancel(context.Background())
		c.cancel = cancel
		c.done = make(chan struct{})
		go c.run(ctx, c.done)
	}
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			delete(c.subs, id)
			var cancel context.CancelFunc
			var done chan struct{}
			if len(c.subs) == 0 && c.cancel != nil {
				cancel, done = c.cancel, c.done
				c.cancel, c.done = nil, nil
			}
			c.mu.Unlock()
			if cancel != nil {
				cancel()
				select { // wait so a quick re-subscribe does not race the old arecord
				case <-done:
				case <-time.After(2 * time.Second):
				}
			}
		})
	}
}

// Active reports whether arecord is wanted.
func (c *Capture) Active() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cancel != nil
}

func (c *Capture) logf(f string, a ...any) {
	if c.Logf != nil {
		c.Logf(f, a...)
	}
}

func (c *Capture) run(ctx context.Context, done chan struct{}) {
	defer close(done)
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		started := time.Now()
		err := c.once(ctx)
		if ctx.Err() != nil {
			return
		}
		c.logf("arecord stopped: %v (restarting)", err)
		if time.Since(started) > 10*time.Second {
			backoff = 500 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 8*time.Second {
			backoff *= 2
		}
	}
}

func (c *Capture) once(ctx context.Context) error {
	cmd := exec.Command("arecord", "-q", "-D", "Capture", "-f", "S32_LE", "-r", "48000", "-c", "4", "-t", "raw")
	cmd.Env = c.Env
	setPdeathsig(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(time.Second):
				cmd.Process.Kill()
			}
		case <-exited:
		}
	}()
	defer func() { cmd.Wait(); close(exited) }()

	c.mu.Lock()
	np := NewMicProcessor() // fresh filter state, keep settings
	np.Mode, np.Gain = c.proc.Mode, c.proc.Gain
	c.proc = np
	c.mu.Unlock()
	framer := NewFramer(FrameSamples)
	buf := make([]byte, 16<<10)
	var samples []int16
	for {
		n, err := out.Read(buf)
		if n > 0 {
			c.mu.Lock()
			proc, mute := c.proc, c.mute
			samples = proc.Push(buf[:n], samples[:0])
			c.mu.Unlock()
			if mute {
				for i := 0; i < len(samples); i += 2 {
					samples[i] = 0
				}
			}
			framer.Push(samples, c.deliver)
		}
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
	}
}

func (c *Capture) deliver(frame []int16) {
	c.mu.Lock()
	fns := make([]func([]int16), 0, len(c.subs))
	for _, f := range c.subs {
		fns = append(fns, f)
	}
	c.mu.Unlock()
	for _, f := range fns {
		f(frame)
	}
}

// BandMeter splits a 16 kHz mono signal into bass / mid / treble RMS levels for the music effect.
type BandMeter struct {
	lp300, lp2k float64
}

// Measure returns overall RMS and three band RMS values (all 0..1) of one frame (channel ch, stride).
func (b *BandMeter) Measure(s []int16, ch, stride int) (level float64, bands [3]float64) {
	const a300 = 0.1105 // one-pole low-pass coefficients for 16 kHz: 1-exp(-2*pi*fc/fs)
	const a2k = 0.5228
	var sum, sb, sm, st float64
	n := 0
	for i := ch; i < len(s); i += stride {
		x := float64(s[i]) / 32768
		b.lp300 += a300 * (x - b.lp300)
		b.lp2k += a2k * (x - b.lp2k)
		bass := b.lp300
		mid := b.lp2k - b.lp300
		treble := x - b.lp2k
		sum += x * x
		sb += bass * bass
		sm += mid * mid
		st += treble * treble
		n++
	}
	if n == 0 {
		return 0, bands
	}
	f := float64(n)
	return math.Sqrt(sum / f), [3]float64{math.Sqrt(sb / f), math.Sqrt(sm / f), math.Sqrt(st / f)}
}
