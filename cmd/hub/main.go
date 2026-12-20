// Command hub is the server side of xiaomi-sound (docs/SPEC.md): spkd client,
// ESPHome native API device for Home Assistant, HTTP API + web panel.
//
//	hub          — run against the speaker (env SPEAKER_ADDR, SPEAKER_TOKEN, PROXY_SECRET, ...)
//	hub -fake    — run against an in-process fake speaker and fake Home Assistant (no auth, for the panel and tests)
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/fakespkd"
	"github.com/sidun-av/xiaomi-sound/internal/hub"
	"github.com/sidun-av/xiaomi-sound/internal/hub/ha"
	"github.com/sidun-av/xiaomi-sound/internal/link"
	"github.com/sidun-av/xiaomi-sound/web"
)

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func main() {
	fake := flag.Bool("fake", false, "run against an in-process fake speaker (implies DEV_NO_AUTH unless PROXY_SECRET is set)")
	version := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *version {
		fmt.Println(hub.Version)
		return
	}
	if flag.Arg(0) == "healthcheck" { // for the distroless image (no shell, no curl)
		addr := env("HTTP_ADDR", ":8790")
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		c := &http.Client{Timeout: 3 * time.Second}
		resp, err := c.Get("http://" + addr + "/healthz")
		if err != nil || resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}

	level := slog.LevelInfo
	if env("LOG_LEVEL", "") == "debug" {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := hub.Config{
		SpeakerAddr:  env("SPEAKER_ADDR", fmt.Sprintf("speaker.local:%d", link.Port)),
		SpeakerToken: env("SPEAKER_TOKEN", ""),
		HTTPAddr:     env("HTTP_ADDR", ":8790"),
		ESPHomeAddr:  env("ESPHOME_ADDR", ":6053"),
		ProxySecret:  env("PROXY_SECRET", ""),
		DevNoAuth:    env("DEV_NO_AUTH", "") == "1",
		AdminGroup:   env("ADMIN_GROUP", "authentik Admins"),
		HAURL:        env("HA_URL", ""),
		HAToken:      env("HA_TOKEN", ""),
		HATTSEngine:  env("HA_TTS_ENGINE", ""),
		HASatellite:  env("HA_SATELLITE", ""),
		HAAgent:      env("HA_AGENT", ""),
		HADeviceID:   env("HA_DEVICE_ID", ""),
		FFmpeg:       env("FFMPEG", "ffmpeg"),
		DataDir:      env("DATA_DIR", "/data"),
		AEC:          env("AEC", "1") != "0",
		MAC:          env("DEVICE_MAC", hub.DefaultMAC),
	}
	players, err := hub.ParsePlayers(env("PLAYERS", ""))
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	cfg.Players = players
	if !strings.Contains(cfg.SpeakerAddr, ":") {
		cfg.SpeakerAddr = fmt.Sprintf("%s:%d", cfg.SpeakerAddr, link.Port)
	}
	if dir := env("WEB_DIR", ""); dir != "" {
		cfg.Web = os.DirFS(dir) // serve the panel from disk (development)
	} else {
		cfg.Web = web.FS
	}
	if _, err := fs.Stat(cfg.Web, "index.html"); err != nil {
		log.Warn("web panel has no index.html; serving a placeholder page")
	}

	if *fake {
		var b [16]byte
		rand.Read(b[:])
		tok := hex.EncodeToString(b[:])
		dev := fakespkd.New(tok, log.With("c", "fake"))
		addr, err := dev.Listen(ctx, "127.0.0.1:0")
		if err != nil {
			log.Error("fake speaker", "err", err)
			os.Exit(1)
		}
		cfg.SpeakerAddr, cfg.SpeakerToken = addr, tok
		if cfg.ProxySecret == "" {
			cfg.DevNoAuth = true
		}
		if os.Getenv("DATA_DIR") == "" {
			cfg.DataDir = "" // settings in memory only
		}
		log.Info("fake speaker running", "addr", addr)
		// a fake Home Assistant with a HomePod mini and the Xiaomi's Music Assistant
		// player: -fake never talks to a real HA, whatever HA_URL says
		fha := ha.NewFake(tok)
		ha.SeedDemo(fha)
		haURL, err := fha.Listen(ctx, "127.0.0.1:0")
		if err != nil {
			log.Error("fake home assistant", "err", err)
			os.Exit(1)
		}
		cfg.HAURL, cfg.HAToken, cfg.HATTSEngine, cfg.HASatellite = haURL, tok, "", ""
		if strings.TrimSpace(os.Getenv("PLAYERS")) == "" {
			if cfg.Players, err = hub.ParsePlayers(hub.DemoPlayersJSON); err != nil {
				log.Error("config", "err", err)
				os.Exit(2)
			}
		}
		log.Info("fake home assistant running", "url", haURL)
	}
	if cfg.SpeakerToken == "" {
		log.Warn("SPEAKER_TOKEN is empty; spkd will refuse the connection")
	}

	h, err := hub.New(cfg, log)
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	if err := h.Run(ctx); err != nil {
		log.Error("hub", "err", err)
		os.Exit(1)
	}
}
