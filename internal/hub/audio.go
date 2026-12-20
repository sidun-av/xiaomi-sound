package hub

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// Output owns the single play channel to spkd. Announcements (TTS, HA announce,
// timer alarm) pre-empt media; media resumes afterwards. Audio is sent paced to
// real time with a small lead so spkd's buffer stays short.
const (
	chunkDur   = 20 * time.Millisecond
	chunkBytes = link.PlayRate / 50 * link.PlayChannels * 2 // 3840
	playLead   = 200 * time.Millisecond
)

type srcKind int

const (
	kindMedia srcKind = iota
	kindAnnounce
)

// MediaState is the hub player's state (HA media_player + panel).
type MediaState struct {
	State string `json:"state"` // idle|playing|paused|announcing
	URL   string `json:"url,omitempty"`
	Queue int    `json:"queue"`
}

type source struct {
	name     string
	kind     srcKind
	duck     bool
	ch       chan []byte
	cancel   context.CancelFunc
	finished chan struct{}
	errMu    sync.Mutex
	err      error
	got      atomic.Int64 // bytes produced
	alarm    bool
	stopped  atomic.Bool

	opens  int
	open   bool
	id     string
	base   time.Time
	sent   time.Duration
	ending bool
	onOpen func()
}

func (s *source) setErr(err error) {
	s.errMu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.errMu.Unlock()
}

func (s *source) getErr() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}

// stop cancels the source; audio already queued is dropped.
func (s *source) stop() {
	s.stopped.Store(true)
	s.cancel()
}

func newSource(name string, kind srcKind, duck bool) *source {
	return &source{name: name, kind: kind, duck: duck, ch: make(chan []byte, 64), finished: make(chan struct{}), cancel: func() {}}
}

type Output struct {
	h *Hub

	mu       sync.Mutex
	media    *source
	mediaURL string
	queue    []string
	paused   bool
	ann      []*source
	waiters  map[string]chan struct{}
	seq      int
	lastPub  MediaState
	wake     chan struct{}
	enqueueM func(string) // test hook
}

func newOutput(h *Hub) *Output {
	return &Output{h: h, waiters: map[string]chan struct{}{}, wake: make(chan struct{}, 1)}
}

func (o *Output) kick() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *Output) state() MediaState {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.stateLocked()
}

func (o *Output) stateLocked() MediaState {
	s := MediaState{State: "idle", Queue: len(o.queue)}
	switch {
	case len(o.ann) > 0:
		s.State = "announcing"
	case o.media != nil && o.paused:
		s.State = "paused"
	case o.media != nil:
		s.State = "playing"
	}
	if o.media != nil {
		s.URL = o.mediaURL
	}
	return s
}

// changed publishes the state if it differs from the last one (call without o.mu).
func (o *Output) changed() {
	o.mu.Lock()
	s := o.stateLocked()
	diff := s != o.lastPub
	o.lastPub = s
	o.mu.Unlock()
	if diff {
		o.h.publishState()
		o.h.pushHAStates()
	}
}

func (o *Output) hasMedia() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.media != nil
}

func (o *Output) nextID(prefix string) string {
	o.seq++
	return fmt.Sprintf("%s%d", prefix, o.seq)
}

// playMedia replaces the current media (enqueue=false) or appends to the queue.
func (o *Output) playMedia(u string, enqueue bool) {
	u = o.h.resolveURL(u)
	o.mu.Lock()
	if enqueue && o.media != nil {
		o.queue = append(o.queue, u)
		o.mu.Unlock()
		o.changed()
		return
	}
	old := o.media
	o.queue = nil
	o.startMediaLocked(u)
	o.mu.Unlock()
	if old != nil {
		old.cancel()
	}
	o.kick()
	o.changed()
}

func (o *Output) startMediaLocked(u string) {
	ctx, cancel := context.WithCancel(context.Background())
	s := newSource("media", kindMedia, false)
	s.cancel = cancel
	o.media, o.mediaURL, o.paused = s, u, false
	go o.h.decodeURLs(ctx, s, []string{u})
}

func (o *Output) stopMedia() {
	o.mu.Lock()
	old := o.media
	o.media, o.mediaURL, o.queue, o.paused = nil, "", nil, false
	o.mu.Unlock()
	if old != nil {
		old.cancel()
	}
	o.kick()
	o.changed()
}

func (o *Output) next() {
	o.mu.Lock()
	if len(o.queue) == 0 {
		o.mu.Unlock()
		o.stopMedia()
		return
	}
	old := o.media
	u := o.queue[0]
	o.queue = o.queue[1:]
	o.startMediaLocked(u)
	o.mu.Unlock()
	if old != nil {
		old.cancel()
	}
	o.kick()
	o.changed()
}

func (o *Output) pause() {
	o.mu.Lock()
	if o.media != nil {
		o.paused = true
	}
	o.mu.Unlock()
	o.kick()
	o.changed()
}

func (o *Output) resume() {
	o.mu.Lock()
	o.paused = false
	o.mu.Unlock()
	o.kick()
	o.changed()
}

func (o *Output) togglePause() {
	o.mu.Lock()
	p := o.paused
	o.mu.Unlock()
	if p {
		o.resume()
	} else {
		o.pause()
	}
}

// addAnnouncement queues s and returns when it has finished playing.
func (o *Output) addAnnouncement(ctx context.Context, s *source) error {
	o.mu.Lock()
	o.ann = append(o.ann, s)
	o.mu.Unlock()
	o.kick()
	o.changed()
	select {
	case <-s.finished:
		return s.getErr()
	case <-ctx.Done():
		s.stop()
		<-s.finished
		return ctx.Err()
	}
}

// announce plays URLs in sequence as one ducked announcement and waits for it.
// onStart (optional) runs when its audio starts going out.
func (o *Output) announce(ctx context.Context, urls []string, onStart func()) error {
	dctx, cancel := context.WithCancel(context.Background())
	s := newSource("announce", kindAnnounce, true)
	s.cancel = cancel
	s.onOpen = onStart
	for i := range urls {
		urls[i] = o.h.resolveURL(urls[i])
	}
	go o.h.decodeURLs(dctx, s, urls)
	return o.addAnnouncement(ctx, s)
}

// stopAnnouncements cancels everything queued or playing as announcement; true if something was.
func (o *Output) stopAnnouncements() bool {
	o.mu.Lock()
	list := append([]*source(nil), o.ann...)
	o.mu.Unlock()
	for _, s := range list {
		s.stop()
	}
	o.kick()
	return len(list) > 0
}

// stopAlarm stops a ringing timer alarm; true if one was ringing.
func (o *Output) stopAlarm() bool {
	o.mu.Lock()
	var hit []*source
	for _, s := range o.ann {
		if s.alarm {
			hit = append(hit, s)
		}
	}
	o.mu.Unlock()
	for _, s := range hit {
		s.stop()
	}
	o.kick()
	return len(hit) > 0
}

func (o *Output) playDone(id string) {
	o.mu.Lock()
	ch := o.waiters[id]
	delete(o.waiters, id)
	o.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// run is the pump.
func (o *Output) run(ctx context.Context) {
	t := time.NewTicker(10 * time.Millisecond)
	defer t.Stop()
	var last *source
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-o.wake:
		}
		o.mu.Lock()
		var active *source
		if len(o.ann) > 0 {
			active = o.ann[0]
		} else if o.media != nil && !o.paused {
			active = o.media
		}
		o.mu.Unlock()

		if last != nil && last != active && !last.ending && last.open {
			// pre-empted or paused: close its stream; it reopens with a new id later
			o.stopStream(ctx, last)
		}
		last = active
		if active == nil || active.ending {
			continue
		}
		if active.stopped.Load() {
			active.ending = true
			active.setErr(context.Canceled)
			go o.finish(ctx, active)
			continue
		}
		if !o.h.spk.Connected() {
			continue
		}
		if !active.open {
			o.mu.Lock()
			active.opens++
			active.id = o.nextID(map[srcKind]string{kindMedia: "m", kindAnnounce: "a"}[active.kind])
			o.mu.Unlock()
			if err := o.h.spk.Call(ctx, link.CmdPlayStart, link.PlayArgs{StreamID: active.id, Duck: active.duck}, nil); err != nil {
				o.h.log.Warn("play.start", "err", err)
				continue
			}
			active.open = true
			active.base = time.Now()
			active.sent = 0
			if active.onOpen != nil && active.opens == 1 {
				go active.onOpen()
			}
		}
		o.pumpOne(ctx, active)
	}
}

func (o *Output) stopStream(ctx context.Context, s *source) {
	s.open = false
	// pre-empted or paused: cut what spkd has buffered so the pause is immediate
	if err := o.h.spk.Call(ctx, link.CmdPlayStop, link.PlayArgs{StreamID: s.id, Flush: true}, nil); err != nil {
		o.h.log.Debug("play.stop", "err", err)
	}
}

func (o *Output) pumpOne(ctx context.Context, s *source) {
	elapsed := time.Since(s.base)
	if s.sent+50*time.Millisecond < elapsed { // underrun: restart the clock instead of bursting
		s.base = time.Now().Add(-s.sent)
		elapsed = s.sent
	}
	for s.sent < elapsed+playLead {
		select {
		case b, ok := <-s.ch:
			if !ok {
				s.ending = true
				go o.finish(ctx, s)
				return
			}
			if err := o.h.spk.SendPlay(ctx, b); err != nil {
				o.h.log.Debug("send play", "err", err)
				return
			}
			s.sent += chunkDur
		default:
			return
		}
	}
}

// finish closes the stream after the last chunk, waits for play.done and removes the source.
func (o *Output) finish(ctx context.Context, s *source) {
	// called once, from the pump, after s.ending was set; the pump no longer touches s
	if s.open {
		done := make(chan struct{})
		o.mu.Lock()
		o.waiters[s.id] = done
		o.mu.Unlock()
		if err := o.h.spk.Call(ctx, link.CmdPlayStop, link.PlayArgs{StreamID: s.id}, nil); err != nil {
			o.h.log.Debug("play.stop", "err", err)
		}
		left := s.sent - time.Since(s.base)
		if left < 0 {
			left = 0
		}
		select {
		case <-done:
		case <-time.After(left + 3*time.Second):
			o.mu.Lock()
			delete(o.waiters, s.id)
			o.mu.Unlock()
		case <-ctx.Done():
		}
	}
	o.mu.Lock()
	switch s.kind {
	case kindAnnounce:
		for i, a := range o.ann {
			if a == s {
				o.ann = append(o.ann[:i:i], o.ann[i+1:]...)
				break
			}
		}
	case kindMedia:
		if o.media == s {
			if len(o.queue) > 0 {
				u := o.queue[0]
				o.queue = o.queue[1:]
				o.startMediaLocked(u)
			} else {
				o.media, o.mediaURL, o.paused = nil, "", false
			}
		}
	}
	o.mu.Unlock()
	close(s.finished)
	o.kick()
	o.changed()
}

// decodeURLs runs ffmpeg for each URL in turn and feeds s; closes s.ch at the end.
func (h *Hub) decodeURLs(ctx context.Context, s *source, urls []string) {
	defer close(s.ch)
	var errs []string
	for _, u := range urls {
		if u == "" {
			continue
		}
		if err := h.decodeURL(ctx, s, u); err != nil {
			if ctx.Err() != nil {
				break
			}
			h.log.Warn("decode failed", "url", redactURL(u), "err", err)
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 && s.got.Load() == 0 {
		s.setErr(errors.New(strings.Join(errs, "; ")))
	}
	if ctx.Err() != nil {
		s.setErr(ctx.Err())
	}
}

// httpClient fetches media for ffmpeg. HTTP is done in Go, not by ffmpeg: the static
// glibc ffmpeg build cannot resolve host names (no NSS) and Go has the CA bundle.
var httpClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	ResponseHeaderTimeout: 15 * time.Second,
	IdleConnTimeout:       30 * time.Second,
}}

func (h *Hub) decodeURL(ctx context.Context, s *source, u string) error {
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error"}
	var body io.ReadCloser
	if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		if h.cfg.HAToken != "" && sameHost(u, h.cfg.HAURL) {
			req.Header.Set("Authorization", "Bearer "+h.cfg.HAToken)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return fmt.Errorf("GET: %s", resp.Status)
		}
		body = resp.Body
		args = append(args, "-i", "pipe:0")
	} else {
		args = append(args, "-i", u)
	}
	args = append(args, "-vn", "-f", "s16le", "-acodec", "pcm_s16le", "-ac", "2", "-ar", "48000", "pipe:1")
	if body != nil {
		args = args[1:] // ffmpeg reads stdin
	}
	cmd := exec.CommandContext(ctx, h.cfg.FFmpeg, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedBuf{b: &stderr, n: 4096}
	if body != nil {
		defer body.Close()
		cmd.Stdin = body
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	rerr := pumpChunks(ctx, out, s)
	if body != nil {
		body.Close() // unblock the stdin copier if ffmpeg stopped early
	}
	werr := cmd.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if rerr != nil {
		return rerr
	}
	if werr != nil {
		return fmt.Errorf("ffmpeg: %v: %s", werr, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func pumpChunks(ctx context.Context, r io.Reader, s *source) error {
	for {
		b := make([]byte, chunkBytes)
		n, err := io.ReadFull(r, b)
		if n > 0 {
			s.got.Add(int64(n))
			select {
			case s.ch <- b: // partial last chunk is zero padded
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type limitedBuf struct {
	b *bytes.Buffer
	n int
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	if room := l.n - l.b.Len(); room > 0 {
		if len(p) > room {
			l.b.Write(p[:room])
		} else {
			l.b.Write(p)
		}
	}
	return len(p), nil
}

func sameHost(a, b string) bool {
	ua, err1 := url.Parse(a)
	ub, err2 := url.Parse(b)
	return err1 == nil && err2 == nil && ua.Host != "" && ua.Host == ub.Host
}

func redactURL(u string) string {
	if i := strings.IndexByte(u, '?'); i >= 0 {
		return u[:i] + "?…"
	}
	return u
}

// streamSource is fed PCM (16 kHz mono from HA's TTS stream) and upsampled.
type streamSource struct {
	*source
	up      *upsampler
	pending []byte
	mu      sync.Mutex
	closed  bool
}

func newStreamSource(name string) *streamSource {
	s := newSource(name, kindAnnounce, true)
	return &streamSource{source: s, up: newUpsampler()}
}

// Write adds 16 kHz mono S16LE audio. Never blocks: overflow is dropped.
func (s *streamSource) Write(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.pending = append(s.pending, s.up.process(p)...)
	s.got.Add(int64(len(p)))
	for len(s.pending) >= chunkBytes {
		b := make([]byte, chunkBytes)
		copy(b, s.pending)
		s.pending = s.pending[chunkBytes:]
		select {
		case s.ch <- b:
		default:
		}
	}
}

// Close flushes and ends the stream.
func (s *streamSource) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if len(s.pending) > 0 {
		b := make([]byte, chunkBytes)
		copy(b, s.pending)
		select {
		case s.ch <- b:
		default:
		}
	}
	close(s.ch)
}

// alarmSource rings a soft two-tone chime for up to d (timer finished).
func alarmSource(d time.Duration) *source {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	s := newSource("alarm", kindAnnounce, true)
	s.alarm = true
	s.cancel = cancel
	go func() {
		defer close(s.ch)
		const rate = link.PlayRate
		pos := 0
		for {
			b := make([]byte, chunkBytes)
			for i := 0; i < chunkBytes/4; i++ {
				t := float64(pos%(rate*2)) / rate // 2 s cycle
				var v float64
				switch {
				case t < 0.35:
					v = math.Sin(2*math.Pi*880*t) * math.Exp(-t*6)
				case t >= 0.4 && t < 0.9:
					tt := t - 0.4
					v = math.Sin(2*math.Pi*660*tt) * math.Exp(-tt*5)
				}
				x := uint16(int16(v * 9000))
				binary.LittleEndian.PutUint16(b[i*4:], x)
				binary.LittleEndian.PutUint16(b[i*4+2:], x)
				pos++
			}
			s.got.Add(chunkBytes)
			select {
			case s.ch <- b:
			case <-ctx.Done():
				return
			}
		}
	}()
	return s
}
