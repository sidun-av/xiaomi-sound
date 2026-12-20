package tts

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// Speaker adds voice fallback on top of Edge.
//
// Why: the Edge read-aloud service resets the connection (after ~3 s, with no
// audio) for a text-dependent subset of Russian sentences, for both ru-RU
// voices ("свет включён." fails, "Привет." works; deterministic, reproduced
// with the reference edge-tts client). Multilingual en-US voices speak the same
// Russian text fine. So a request carries an ordered list of candidate voices:
//
//   - the first candidate starts immediately;
//   - the next one starts when the previous failed, or when no audio has
//     arrived after Hedge (the failure itself only shows up after ~3 s);
//   - the first candidate to deliver PCM wins, the others are cancelled;
//   - (voice, text) pairs that failed are remembered, so a repeated phrase
//     goes straight to a voice that works.
type Speaker struct {
	Edge  Backend
	Hedge time.Duration // start the next candidate after this long without audio (0: only after a failure)
	Log   *slog.Logger

	bad badCache
}

// Backend is the single-voice synthesizer Speaker builds on (*Edge).
type Backend interface {
	Format() (Format, error)
	SynthesizeEscaped(ctx context.Context, escaped, voice string, emit func(pcm []byte) error) error
}

// NewSpeaker wraps a backend (normally an *Edge).
func NewSpeaker(e Backend, hedge time.Duration, log *slog.Logger) *Speaker {
	if log == nil {
		log = slog.Default()
	}
	return &Speaker{Edge: e, Hedge: hedge, Log: log, bad: badCache{ttl: 6 * time.Hour, max: 4096}}
}

// Format is the PCM format of the emitted audio.
func (s *Speaker) Format() (Format, error) { return s.Edge.Format() }

// Synthesize speaks text with the first working voice of voices. emit receives
// PCM of a single voice per request piece. It returns the voice that spoke the
// last piece.
func (s *Speaker) Synthesize(ctx context.Context, text string, voices []string, emit func([]byte) error) (string, error) {
	if len(voices) == 0 {
		return "", errors.New("tts: no voice")
	}
	pieces, err := PrepareText(text)
	if err != nil {
		return "", err
	}
	used := voices[0]
	order := append([]string(nil), voices...)
	for _, piece := range pieces {
		v, err := s.speakPiece(ctx, piece, order, emit)
		if err != nil {
			return used, err
		}
		used = v
		// Keep the voice that worked first for the remaining pieces.
		order = promote(order, v)
	}
	return used, nil
}

func promote(order []string, v string) []string {
	out := []string{v}
	for _, o := range order {
		if o != v {
			out = append(out, o)
		}
	}
	return out
}

var errLostRace = errors.New("tts: another voice answered first")

func (s *Speaker) speakPiece(ctx context.Context, piece string, voices []string, emit func([]byte) error) (string, error) {
	// Skip voices already known to fail on this exact text (unless that leaves nothing).
	live := make([]string, 0, len(voices))
	for _, v := range voices {
		if !s.bad.has(v, piece) {
			live = append(live, v)
		}
	}
	if len(live) == 0 {
		live = voices
	}
	if skipped := len(voices) - len(live); skipped > 0 && live[0] != voices[0] {
		s.Log.Info("tts: skipping voice known to fail on this text", "voice", voices[0], "using", live[0])
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu      sync.Mutex
		winner  = -1
		cancels = make([]context.CancelFunc, len(live))
	)
	type result struct {
		idx int
		err error
	}
	results := make(chan result, len(live))
	launch := func(i int) {
		vctx, vcancel := context.WithCancel(ctx)
		mu.Lock()
		cancels[i] = vcancel
		mu.Unlock()
		go func() {
			err := s.Edge.SynthesizeEscaped(vctx, piece, live[i], func(p []byte) error {
				mu.Lock()
				defer mu.Unlock()
				if winner == -1 {
					winner = i
					for j, c := range cancels {
						if j != i && c != nil {
							c()
						}
					}
				}
				if winner != i {
					return errLostRace
				}
				return emit(p)
			})
			results <- result{i, err}
		}()
	}

	launched, pending := 1, 1
	launch(0)
	var hedge <-chan time.Time
	var timer *time.Timer
	if s.Hedge > 0 && len(live) > 1 {
		timer = time.NewTimer(s.Hedge)
		defer timer.Stop()
		hedge = timer.C
	}
	var lastErr error
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-hedge:
			mu.Lock()
			noWinner := winner == -1
			mu.Unlock()
			if noWinner && launched < len(live) {
				s.Log.Info("tts: no audio yet, starting fallback voice in parallel", "slow_voice", live[launched-1], "fallback", live[launched], "after_ms", s.Hedge.Milliseconds())
				launch(launched)
				launched++
				pending++
				timer.Reset(s.Hedge)
			}
		case r := <-results:
			pending--
			mu.Lock()
			w := winner
			mu.Unlock()
			if w == r.idx {
				if r.err != nil {
					return live[r.idx], r.err // failed mid-stream: audio already sent, cannot switch
				}
				if r.idx > 0 || len(live) != len(voices) {
					s.Log.Warn("tts: used fallback voice", "voice", live[r.idx], "preferred", voices[0])
				}
				// Voices that were still silent when this one won are suspect for
				// this text (failures are deterministic): skip them for a while.
				for j := 0; j < r.idx; j++ {
					s.bad.addSuspect(live[j], piece, suspectTTL)
				}
				return live[r.idx], nil
			}
			if w != -1 {
				continue // a loser finishing (we cancelled it): never blame it
			}
			if r.err != nil && !errors.Is(r.err, context.Canceled) {
				lastErr = r.err
				if textSpecific(r.err) {
					s.bad.add(live[r.idx], piece)
				}
				s.Log.Warn("tts: voice failed", "voice", live[r.idx], "err", r.err)
			}
			{
				if launched < len(live) {
					launch(launched) // next candidate right away
					launched++
					pending++
				} else if pending == 0 {
					if lastErr == nil {
						lastErr = ErrNoAudio
					}
					return "", lastErr
				}
			}
		}
	}
}

// suspectTTL is how long a voice that lost a hedged race is skipped for the
// same text (confirmed failures are remembered for badCache.ttl).
const suspectTTL = 30 * time.Minute

// badCache remembers (voice, text) pairs the service failed on.
type badCache struct {
	mu  sync.Mutex
	m   map[string]time.Time
	ttl time.Duration
	max int
}

func badKey(voice, text string) string { return voice + "\x00" + text }

func (b *badCache) has(voice, text string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.m[badKey(voice, text)]
	if !ok {
		return false
	}
	if time.Since(t) > b.ttl {
		delete(b.m, badKey(voice, text))
		return false
	}
	return true
}

// addSuspect records a voice as bad for suspectTTL unless it is already
// recorded (a confirmed failure outlives a suspicion).
func (b *badCache) addSuspect(voice, text string, ttl time.Duration) {
	b.mu.Lock()
	known := false
	if t, ok := b.m[badKey(voice, text)]; ok && time.Since(t) <= b.ttl {
		known = true
	}
	b.mu.Unlock()
	if known {
		return
	}
	b.add(voice, text)
	b.mu.Lock()
	// Backdate so the entry expires after ttl instead of b.ttl.
	b.m[badKey(voice, text)] = time.Now().Add(ttl - b.ttl)
	b.mu.Unlock()
}

func (b *badCache) add(voice, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string]time.Time{}
	}
	if len(b.m) >= b.max {
		// Drop expired entries, then (if still full) an arbitrary one.
		for k, t := range b.m {
			if time.Since(t) > b.ttl {
				delete(b.m, k)
			}
		}
		for k := range b.m {
			if len(b.m) < b.max {
				break
			}
			delete(b.m, k)
		}
	}
	b.m[badKey(voice, text)] = time.Now()
}
