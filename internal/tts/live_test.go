package tts

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"
)

// TestLiveEdge hits the real Edge read-aloud service. Run with VOICEBRIDGE_LIVE=1.
func TestLiveEdge(t *testing.T) {
	if os.Getenv("VOICEBRIDGE_LIVE") == "" {
		t.Skip("set VOICEBRIDGE_LIVE=1 to run against the real Edge TTS service")
	}
	e := NewEdge(slog.Default())
	for _, c := range []struct{ voice, text string }{
		{"ru-RU-SvetlanaNeural", "Привет, это проверка синтеза речи."},
		{"en-US-AvaNeural", "Hello, this is a speech synthesis check."},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		start := time.Now()
		var first time.Duration
		total := 0
		err := e.Synthesize(ctx, c.text, c.voice, func(p []byte) error {
			if total == 0 {
				first = time.Since(start)
			}
			total += len(p)
			return nil
		})
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", c.voice, err)
		}
		f, _ := e.Format()
		t.Logf("%s: first chunk %v, total %v, %d bytes = %.2fs audio", c.voice, first, time.Since(start), total, float64(total)/float64(f.Rate*f.FrameSize()))
		if total == 0 {
			t.Fatalf("%s: no audio", c.voice)
		}
	}
}
