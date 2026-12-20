package tts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeBackend struct {
	mu    sync.Mutex
	calls []string
	// behaviour per voice
	fn func(ctx context.Context, text, voice string, emit func([]byte) error) error
}

func (f *fakeBackend) Format() (Format, error) { return Format{24000, 2, 1}, nil }
func (f *fakeBackend) SynthesizeEscaped(ctx context.Context, text, voice string, emit func([]byte) error) error {
	f.mu.Lock()
	f.calls = append(f.calls, voice)
	f.mu.Unlock()
	return f.fn(ctx, text, voice, emit)
}

func (f *fakeBackend) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

func newTestSpeaker(b Backend, hedge time.Duration) *Speaker {
	return NewSpeaker(b, hedge, slog.New(slog.DiscardHandler))
}

func collect(sp *Speaker, text string, voices ...string) (string, string, error) {
	var got strings.Builder
	used, err := sp.Synthesize(context.Background(), text, voices, func(p []byte) error {
		got.Write(p)
		return nil
	})
	return used, got.String(), err
}

func say(voice string) func([]byte) []byte { return func([]byte) []byte { return []byte(voice) } }

func TestSpeakerPrimaryWins(t *testing.T) {
	fb := &fakeBackend{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		return emit([]byte(voice + ":" + text))
	}}
	used, got, err := collect(newTestSpeaker(fb, 50*time.Millisecond), "hello", "A", "B")
	if err != nil || used != "A" || got != "A:hello" {
		t.Fatalf("used=%q got=%q err=%v", used, got, err)
	}
	time.Sleep(100 * time.Millisecond) // past the hedge delay: B must never start
	if fb.called() != "A" {
		t.Errorf("calls %s", fb.called())
	}
}

func TestSpeakerFallsBackAfterFailureAndRemembers(t *testing.T) {
	fb := &fakeBackend{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		if voice == "A" && text == "bad" {
			return fmt.Errorf("%w: reset", ErrClosedBeforeAudio)
		}
		return emit([]byte(voice + ":" + text))
	}}
	sp := newTestSpeaker(fb, 0)
	used, got, err := collect(sp, "bad", "A", "B", "C")
	if err != nil || used != "B" || got != "B:bad" {
		t.Fatalf("used=%q got=%q err=%v", used, got, err)
	}
	if fb.called() != "A,B" {
		t.Errorf("calls %s", fb.called())
	}
	// Same text again: A is known to fail, so it is not even tried.
	used, _, err = collect(sp, "bad", "A", "B", "C")
	if err != nil || used != "B" {
		t.Fatalf("used=%q err=%v", used, err)
	}
	if fb.called() != "A,B,B" {
		t.Errorf("calls %s (A must be skipped the second time)", fb.called())
	}
	// A different text still tries A first.
	used, _, _ = collect(sp, "good", "A", "B")
	if used != "A" {
		t.Errorf("used %q for a text A can speak", used)
	}
}

func TestSpeakerHedgesSlowVoice(t *testing.T) {
	cancelled := make(chan struct{})
	fb := &fakeBackend{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		if voice == "A" {
			<-ctx.Done() // never answers, like a hung request; must be cancelled when B wins
			close(cancelled)
			return ctx.Err()
		}
		return emit([]byte("B-audio"))
	}}
	start := time.Now()
	used, got, err := collect(newTestSpeaker(fb, 80*time.Millisecond), "x", "A", "B")
	if err != nil || used != "B" || got != "B-audio" {
		t.Fatalf("used=%q got=%q err=%v", used, got, err)
	}
	if d := time.Since(start); d < 70*time.Millisecond || d > 2*time.Second {
		t.Errorf("answered after %v, want ~hedge delay", d)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Error("slow voice was not cancelled after the fallback won")
	}
}

func TestSpeakerSlowVoiceBecomesSuspectNotBad(t *testing.T) {
	fb := &fakeBackend{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		if voice == "A" {
			select {
			case <-ctx.Done():
				return fmt.Errorf("%w: wrapped %v", ErrClosedBeforeAudio, ctx.Err()) // looks text-specific, but we cancelled it
			case <-time.After(2 * time.Second):
				return nil
			}
		}
		return emit([]byte("B"))
	}}
	sp := newTestSpeaker(fb, 30*time.Millisecond)
	if used, _, err := collect(sp, "t", "A", "B"); err != nil || used != "B" {
		t.Fatalf("used=%q err=%v", used, err)
	}
	time.Sleep(50 * time.Millisecond)
	// A did not answer before B won: skipped for this text for a while ...
	if !sp.bad.has("A", "t") {
		t.Error("a voice that was silent while the fallback won should be skipped for the same text")
	}
	// ... but only for the short suspicion window, not the full failure TTL.
	sp.bad.mu.Lock()
	age := time.Since(sp.bad.m[badKey("A", "t")])
	sp.bad.mu.Unlock()
	if remaining := sp.bad.ttl - age; remaining > suspectTTL+time.Minute || remaining < suspectTTL-time.Minute {
		t.Errorf("suspect entry expires in %v, want about %v", remaining, suspectTTL)
	}
	if used, _, _ := collect(sp, "t", "A", "B"); used != "B" || strings.Count(fb.called(), "A") != 1 {
		t.Errorf("second request should go straight to B: used=%q calls=%s", used, fb.called())
	}
}

func TestSpeakerAllFail(t *testing.T) {
	fb := &fakeBackend{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		return fmt.Errorf("%w: %s", ErrClosedBeforeAudio, voice)
	}}
	_, _, err := collect(newTestSpeaker(fb, 0), "x", "A", "B")
	if err == nil || !errors.Is(err, ErrClosedBeforeAudio) {
		t.Fatalf("err %v", err)
	}
	if fb.called() != "A,B" {
		t.Errorf("calls %s", fb.called())
	}
}

func TestSpeakerNoFallbackOnceAudioStarted(t *testing.T) {
	fb := &fakeBackend{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		if err := emit([]byte("partial")); err != nil {
			return err
		}
		return errors.New("connection lost mid-audio")
	}}
	used, got, err := collect(newTestSpeaker(fb, 0), "x", "A", "B")
	if err == nil || used != "A" || got != "partial" {
		t.Fatalf("used=%q got=%q err=%v", used, got, err)
	}
	if fb.called() != "A" {
		t.Errorf("calls %s: must not restart with another voice after audio was sent", fb.called())
	}
}

func TestSpeakerContextCancel(t *testing.T) {
	fb := &fakeBackend{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := newTestSpeaker(fb, 10*time.Millisecond).Synthesize(ctx, "x", []string{"A", "B"}, func([]byte) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v", err)
	}
}

func TestSpeakerMultiPieceKeepsWorkingVoice(t *testing.T) {
	fb := &fakeBackend{fn: func(ctx context.Context, text, voice string, emit func([]byte) error) error {
		if voice == "A" {
			return fmt.Errorf("%w", ErrClosedBeforeAudio)
		}
		return emit([]byte(voice))
	}}
	long := strings.Repeat("слово ", 1000) // > 4096 bytes -> several pieces
	used, _, err := collect(newTestSpeaker(fb, 0), long, "A", "B")
	if err != nil || used != "B" {
		t.Fatalf("used=%q err=%v", used, err)
	}
	// A is tried for the first piece only; later pieces start with B.
	if n := strings.Count(fb.called(), "A"); n != 1 {
		t.Errorf("A tried %d times: %s", n, fb.called())
	}
}

func TestPrepareText(t *testing.T) {
	got, err := PrepareText("**Привет** & <мир>\x0b `код`")
	if err != nil || len(got) != 1 || got[0] != "Привет &amp; &lt;мир&gt;  код" {
		t.Errorf("got %q err %v", got, err)
	}
	for _, empty := range []string{"", "   ", "\x0b\x0c", "***"} {
		if _, err := PrepareText(empty); !errors.Is(err, ErrNoAudio) {
			t.Errorf("PrepareText(%q) err %v, want ErrNoAudio", empty, err)
		}
	}
}

func TestCandidates(t *testing.T) {
	v := NewVoices("", "")
	got := v.Candidates("auto", "", "Привет")
	want := []string{DefaultVoiceRU, "en-US-AvaMultilingualNeural", "en-US-EmmaMultilingualNeural", "ru-RU-DmitryNeural"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("ru candidates %v", got)
	}
	got = v.Candidates("", "", "Hello")
	if strings.Join(got, ",") != DefaultVoiceEN+",en-US-EmmaNeural" {
		t.Errorf("en candidates %v", got)
	}
	// A configured fallback equal to the primary is not repeated.
	v.FallbackEN = []string{DefaultVoiceEN, "en-GB-SoniaNeural"}
	if got := v.Candidates("", "", "Hello"); strings.Join(got, ",") != DefaultVoiceEN+",en-GB-SoniaNeural" {
		t.Errorf("dedupe: %v", got)
	}
	// An explicit voice keeps its own fallbacks by language.
	if got := v.Candidates("ru-RU-DmitryNeural", "", "Hello"); got[0] != "ru-RU-DmitryNeural" || len(got) < 2 {
		t.Errorf("explicit: %v", got)
	}
	v.FallbackRU = nil
	if got := v.Candidates("", "", "Привет"); len(got) != 1 {
		t.Errorf("no fallbacks: %v", got)
	}
}
