// Command voicebridge exposes speech-to-text (Groq Whisper) and text-to-speech
// (Microsoft Edge read-aloud voices) to Home Assistant over the Wyoming
// protocol. See docs/voicebridge.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/stt"
	"github.com/sidun-av/xiaomi-sound/internal/tts"
	"github.com/sidun-av/xiaomi-sound/internal/wyoming"
)

// version is set with -ldflags "-X main.version=...".
var version = "dev"

func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				return "dev-" + s.Value[:7]
			}
		}
	}
	return version
}

func main() {
	hc := flag.Bool("healthcheck", false, "probe /healthz on HEALTH_LISTEN and exit 0/1 (for container HEALTHCHECK)")
	flag.Parse()

	cfg, err := LoadConfig(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "voicebridge: config:", err)
		os.Exit(2)
	}
	if *hc {
		if err := healthcheck(cfg.HealthListen); err != nil {
			fmt.Fprintln(os.Stderr, "unhealthy:", err)
			os.Exit(1)
		}
		return
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, cfg, log); err != nil {
		log.Error("voicebridge stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg Config, log *slog.Logger) error {
	ver := buildVersion()

	groq := stt.NewGroq(cfg.GroqAPIKey, log)
	groq.BaseURL, groq.Model, groq.Prompt, groq.Timeout = cfg.GroqBaseURL, cfg.STTModel, cfg.STTPrompt, cfg.STTTimeout
	edge := tts.NewEdge(log)
	edge.OutputFormat, edge.Rate, edge.Pitch, edge.Volume, edge.ReceiveTimeout = cfg.OutputFormat, cfg.Rate, cfg.Pitch, cfg.Volume, cfg.TTSTimeout

	speaker := tts.NewSpeaker(edge, cfg.Hedge, log)
	h, err := NewHandler(cfg, log, groq, speaker, ver)
	if err != nil {
		return err
	}
	if !groq.Configured() {
		log.Warn("GROQ_API_KEY is not set: speech-to-text requests will fail until it is configured")
	}

	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	srv := &wyoming.Server{Handler: h, Log: log}

	started := time.Now()
	haddr, herr, err := serveHealth(ctx, cfg.HealthListen, h.healthHandler(started, srv.ActiveConns))
	if err != nil {
		return err
	}
	log.Info("voicebridge started", "version", ver, "wyoming", l.Addr().String(), "health", haddr.String(),
		"stt_model", cfg.STTModel, "stt_configured", groq.Configured(),
		"voice_ru", cfg.VoiceRU, "voice_en", cfg.VoiceEN, "fallback_ru", cfg.FallbackRU, "fallback_en", cfg.FallbackEN, "hedge", cfg.Hedge.String(), "tts_streaming", cfg.TTSStreaming, "tts_format", cfg.OutputFormat)

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ctx, l) }()
	select {
	case err := <-serveErr:
		return err
	case err := <-herr:
		if err != nil {
			return fmt.Errorf("health server: %w", err)
		}
		return <-serveErr
	case <-ctx.Done():
		<-serveErr
		log.Info("voicebridge stopped")
		return nil
	}
}
