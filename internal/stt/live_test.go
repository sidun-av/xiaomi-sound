package stt

import (
	"context"
	"encoding/binary"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLiveGroq transcribes real speech against the Groq API. Run with
//
//	GROQ_API_KEY=... VOICEBRIDGE_WAV_DIR=/dir/with/wavs go test ./internal/stt -run Live -v
//
// WAVs must be 16 kHz mono 16-bit with a canonical 44-byte header.
func TestLiveGroq(t *testing.T) {
	key, dir := os.Getenv("GROQ_API_KEY"), os.Getenv("VOICEBRIDGE_WAV_DIR")
	if key == "" || dir == "" {
		t.Skip("set GROQ_API_KEY and VOICEBRIDGE_WAV_DIR to run against the real Groq API")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.wav"))
	if len(files) == 0 {
		t.Fatalf("no wav files in %s", dir)
	}
	g := NewGroq(key, slog.Default())
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil || len(raw) < 44 {
			t.Fatalf("%s: %v", f, err)
		}
		if binary.LittleEndian.Uint32(raw[24:]) != 16000 {
			t.Skipf("%s is not 16 kHz", f)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		start := time.Now()
		res, err := g.Transcribe(ctx, raw[44:], Audio{Rate: 16000, Width: 2, Channels: 1})
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		t.Logf("%s: %v -> lang=%q text=%q", filepath.Base(f), time.Since(start).Round(time.Millisecond), res.Language, res.Text)
		if res.Text == "" {
			t.Errorf("%s: empty transcript", f)
		}
	}
}
