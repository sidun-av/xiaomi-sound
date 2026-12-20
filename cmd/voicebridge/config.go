package main

import (
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/stt"
	"github.com/sidun-av/xiaomi-sound/internal/tts"
)

// Config is read from the environment (see docs/voicebridge.md).
type Config struct {
	Listen       string
	HealthListen string
	LogLevel     slog.Level
	LogText      bool // log transcripts / spoken text (off by default: it is private)

	GroqAPIKey  string
	GroqBaseURL string
	STTModel    string
	STTPrompt   string
	STTTimeout  time.Duration
	STTMaxAudio time.Duration

	VoiceRU      string
	VoiceEN      string
	FallbackRU   []string // voices tried after a ru-* voice failed on a text
	FallbackEN   []string
	Hedge        time.Duration // start the next voice after this long without audio (0: only after a failure)
	OutputFormat string
	Rate         string
	Pitch        string
	Volume       string
	TTSStreaming bool
	TTSTimeout   time.Duration // per-message receive timeout towards Edge
}

// voiceList parses a comma-separated voice list; "" keeps def, "none" means no fallbacks.
func voiceList(v string, def []string) ([]string, error) {
	v = strings.TrimSpace(v)
	switch strings.ToLower(v) {
	case "":
		return def, nil
	case "none", "off":
		return nil, nil
	}
	var out []string
	for _, name := range strings.Split(v, ",") {
		name = strings.TrimSpace(name)
		if !tts.ValidVoice(name) {
			return nil, fmt.Errorf("%q is not an Edge voice name like ru-RU-SvetlanaNeural", name)
		}
		out = append(out, name)
	}
	return out, nil
}

var (
	rateRe  = regexp.MustCompile(`^[+-]\d+%$`)
	pitchRe = regexp.MustCompile(`^[+-]\d+Hz$`)
)

// LoadConfig builds a Config from a getenv function (os.Getenv in production).
func LoadConfig(getenv func(string) string) (Config, error) {
	str := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	dur := func(key string, def time.Duration) (time.Duration, error) {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return def, nil
		}
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d, nil
		}
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return time.Duration(f * float64(time.Second)), nil
		}
		return 0, fmt.Errorf("%s: %q is not a positive duration (use e.g. 15s or 15)", key, v)
	}
	boolean := func(key string, def bool) (bool, error) {
		v := strings.ToLower(strings.TrimSpace(getenv(key)))
		switch v {
		case "":
			return def, nil
		case "1", "true", "yes", "on":
			return true, nil
		case "0", "false", "no", "off":
			return false, nil
		}
		return false, fmt.Errorf("%s: %q is not a boolean", key, v)
	}

	c := Config{
		Listen:       str("LISTEN", ":10300"),
		HealthListen: str("HEALTH_LISTEN", ":10301"),
		GroqAPIKey:   strings.TrimSpace(getenv("GROQ_API_KEY")),
		GroqBaseURL:  strings.TrimRight(str("GROQ_BASE_URL", stt.DefaultBaseURL), "/"),
		STTModel:     str("STT_MODEL", stt.DefaultModel),
		STTPrompt:    strings.TrimSpace(getenv("STT_PROMPT")),
		VoiceRU:      str("TTS_VOICE_RU", tts.DefaultVoiceRU),
		VoiceEN:      str("TTS_VOICE_EN", tts.DefaultVoiceEN),
		OutputFormat: str("TTS_OUTPUT_FORMAT", tts.DefaultOutputFormat),
		Rate:         str("TTS_RATE", "+0%"),
		Pitch:        str("TTS_PITCH", "+0Hz"),
		Volume:       str("TTS_VOLUME", "+0%"),
	}
	var err error
	if c.FallbackRU, err = voiceList(getenv("TTS_FALLBACK_RU"), tts.DefaultFallbackRU); err != nil {
		return c, fmt.Errorf("TTS_FALLBACK_RU: %w", err)
	}
	if c.FallbackEN, err = voiceList(getenv("TTS_FALLBACK_EN"), tts.DefaultFallbackEN); err != nil {
		return c, fmt.Errorf("TTS_FALLBACK_EN: %w", err)
	}
	c.Hedge = 1000 * time.Millisecond
	if v := strings.TrimSpace(getenv("TTS_HEDGE")); v != "" {
		if v == "0" || v == "off" {
			c.Hedge = 0
		} else if c.Hedge, err = dur("TTS_HEDGE", c.Hedge); err != nil {
			return c, err
		}
	}
	if c.STTTimeout, err = dur("STT_TIMEOUT", 15*time.Second); err != nil {
		return c, err
	}
	if c.STTMaxAudio, err = dur("STT_MAX_AUDIO", 120*time.Second); err != nil {
		return c, err
	}
	if c.TTSTimeout, err = dur("TTS_TIMEOUT", 20*time.Second); err != nil {
		return c, err
	}
	if c.TTSStreaming, err = boolean("TTS_STREAMING", true); err != nil {
		return c, err
	}
	if c.LogText, err = boolean("LOG_TEXT", false); err != nil {
		return c, err
	}
	if lv := strings.ToLower(str("LOG_LEVEL", "info")); lv != "" {
		if err := c.LogLevel.UnmarshalText([]byte(lv)); err != nil {
			return c, fmt.Errorf("LOG_LEVEL: %w", err)
		}
	}
	for _, v := range [][2]string{{"TTS_VOICE_RU", c.VoiceRU}, {"TTS_VOICE_EN", c.VoiceEN}} {
		if !tts.ValidVoice(v[1]) {
			return c, fmt.Errorf("%s: %q is not an Edge voice name like ru-RU-SvetlanaNeural", v[0], v[1])
		}
	}
	if _, err := tts.FormatFor(c.OutputFormat); err != nil {
		return c, fmt.Errorf("TTS_OUTPUT_FORMAT: %w", err)
	}
	if !rateRe.MatchString(c.Rate) || !rateRe.MatchString(c.Volume) || !pitchRe.MatchString(c.Pitch) {
		return c, fmt.Errorf("TTS_RATE/TTS_VOLUME must look like +10%% or -5%%, TTS_PITCH like +2Hz or -10Hz")
	}
	return c, nil
}
