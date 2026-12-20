// Package stt turns PCM audio into text using Groq's OpenAI-compatible Whisper
// endpoint. No language is sent, so Whisper auto-detects it per utterance;
// that is the point of this backend (a pipeline set to "ru" must still
// transcribe English speech as English).
package stt

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"
)

const (
	DefaultBaseURL = "https://api.groq.com/openai/v1"
	DefaultModel   = "whisper-large-v3-turbo"
)

// Audio describes raw PCM (little-endian, interleaved) handed to Transcribe.
type Audio struct {
	Rate     int
	Width    int // bytes per sample
	Channels int
}

// Result is a transcription.
type Result struct {
	Text     string
	Language string  // ISO 639-1 code when known, e.g. "ru"; "" otherwise
	Duration float64 // seconds of audio as reported by the service
}

// Groq is a client for the Groq audio transcription endpoint.
type Groq struct {
	APIKey  string
	BaseURL string
	Model   string
	Prompt  string // optional Whisper prompt (vocabulary / style hint)
	Timeout time.Duration
	Retries int // extra attempts after a transient failure (default 1)
	HTTP    *http.Client
	Log     *slog.Logger
}

// NewGroq returns a client with production defaults.
func NewGroq(apiKey string, log *slog.Logger) *Groq {
	if log == nil {
		log = slog.Default()
	}
	return &Groq{
		APIKey:  apiKey,
		BaseURL: DefaultBaseURL,
		Model:   DefaultModel,
		Timeout: 15 * time.Second,
		Retries: 1,
		HTTP:    &http.Client{},
		Log:     log,
	}
}

// Configured reports whether an API key is set.
func (g *Groq) Configured() bool { return g.APIKey != "" }

// Warm opens (and keeps alive) a TLS connection to the API host so the real
// request does not pay for the handshake. Errors are ignored.
func (g *Groq) Warm(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, g.BaseURL+"/models", nil)
	if err != nil {
		return
	}
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	resp.Body.Close()
}

// WAV wraps PCM in a canonical 44-byte-header RIFF/WAVE container.
func WAV(pcm []byte, a Audio) []byte {
	var b bytes.Buffer
	b.Grow(44 + len(pcm))
	blockAlign := a.Width * a.Channels
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+len(pcm)))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&b, binary.LittleEndian, uint16(a.Channels))
	_ = binary.Write(&b, binary.LittleEndian, uint32(a.Rate))
	_ = binary.Write(&b, binary.LittleEndian, uint32(a.Rate*blockAlign))
	_ = binary.Write(&b, binary.LittleEndian, uint16(blockAlign))
	_ = binary.Write(&b, binary.LittleEndian, uint16(a.Width*8))
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(pcm)))
	b.Write(pcm)
	return b.Bytes()
}

type verboseResponse struct {
	Text     string  `json:"text"`
	Language string  `json:"language"`
	Duration float64 `json:"duration"`
	Segments []struct {
		Text         string  `json:"text"`
		NoSpeechProb float64 `json:"no_speech_prob"`
		AvgLogprob   float64 `json:"avg_logprob"`
	} `json:"segments"`
}

// Transcribe sends pcm (wrapped as WAV) to Groq and returns the transcript.
func (g *Groq) Transcribe(ctx context.Context, pcm []byte, a Audio) (Result, error) {
	if !g.Configured() {
		return Result{}, errors.New("GROQ_API_KEY is not configured")
	}
	if a.Rate <= 0 || a.Width <= 0 || a.Channels <= 0 {
		return Result{}, fmt.Errorf("invalid audio format %+v", a)
	}
	frame := a.Width * a.Channels
	pcm = pcm[:len(pcm)-len(pcm)%frame]
	if len(pcm) == 0 {
		return Result{}, nil
	}
	body, contentType, err := g.buildBody(WAV(pcm, a))
	if err != nil {
		return Result{}, err
	}

	var lastErr error
	for attempt := 0; attempt <= g.Retries; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(250 * time.Millisecond):
			case <-ctx.Done():
				return Result{}, ctx.Err()
			}
			g.Log.Warn("groq retry", "attempt", attempt, "err", lastErr)
		}
		res, retry, err := g.once(ctx, body, contentType)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !retry || ctx.Err() != nil {
			break
		}
	}
	return Result{}, lastErr
}

func (g *Groq) buildBody(wav []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="file"; filename="audio.wav"`)
	h.Set("Content-Type", "audio/wav")
	fw, err := mw.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err := fw.Write(wav); err != nil {
		return nil, "", err
	}
	fields := [][2]string{
		{"model", g.Model},
		{"response_format", "verbose_json"},
		{"temperature", "0"},
		// Deliberately no "language": Whisper auto-detects it.
	}
	if g.Prompt != "" {
		fields = append(fields, [2]string{"prompt", g.Prompt})
	}
	for _, f := range fields {
		if err := mw.WriteField(f[0], f[1]); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

// once performs a single HTTP attempt. retry reports whether the failure is
// transient (network error, timeout, 429, 5xx).
func (g *Groq) once(ctx context.Context, body []byte, contentType string) (res Result, retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, g.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.BaseURL+"/audio/transcriptions", bytes.NewReader(body))
	if err != nil {
		return Result{}, false, err
	}
	req.Header.Set("Authorization", "Bearer "+g.APIKey)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	resp, err := g.HTTP.Do(req)
	if err != nil {
		return Result{}, true, redactKey(fmt.Errorf("groq request: %w", err), g.APIKey)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return Result{}, true, fmt.Errorf("groq read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return Result{}, retry, fmt.Errorf("groq http %d: %s", resp.StatusCode, apiErrorMessage(data))
	}
	var vr verboseResponse
	if err := json.Unmarshal(data, &vr); err != nil {
		return Result{}, false, fmt.Errorf("groq response: %w", err)
	}
	return Result{Text: cleanText(vr), Language: LanguageCode(vr.Language), Duration: vr.Duration}, false, nil
}

// cleanText joins the segments Whisper believes contain speech. Silence makes
// Whisper hallucinate ("Продолжение следует...", "Thanks for watching"); the
// reference implementation drops segments with no_speech_prob > 0.6 together
// with avg_logprob < -1, and so do we.
func cleanText(vr verboseResponse) string {
	if len(vr.Segments) == 0 {
		return strings.TrimSpace(vr.Text)
	}
	var parts []string
	for _, s := range vr.Segments {
		if s.NoSpeechProb > 0.6 && s.AvgLogprob < -1.0 {
			continue
		}
		if t := strings.TrimSpace(s.Text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " ")
}

func apiErrorMessage(data []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &e) == nil && e.Error.Message != "" {
		return e.Error.Message
	}
	s := strings.TrimSpace(string(data))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

// redactKey makes sure an API key can never leak through an error string.
func redactKey(err error, key string) error {
	if key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, "[redacted]"))
}

var languageCodes = map[string]string{
	"russian": "ru", "english": "en", "ukrainian": "uk", "belarusian": "be", "german": "de",
	"french": "fr", "spanish": "es", "italian": "it", "portuguese": "pt", "polish": "pl",
	"dutch": "nl", "czech": "cs", "slovak": "sk", "bulgarian": "bg", "serbian": "sr",
	"croatian": "hr", "turkish": "tr", "arabic": "ar", "hebrew": "he", "hindi": "hi",
	"chinese": "zh", "japanese": "ja", "korean": "ko", "swedish": "sv", "norwegian": "no",
	"danish": "da", "finnish": "fi", "greek": "el", "hungarian": "hu", "romanian": "ro",
	"lithuanian": "lt", "latvian": "lv", "estonian": "et", "kazakh": "kk", "georgian": "ka",
	"armenian": "hy", "azerbaijani": "az", "uzbek": "uz", "tatar": "tt", "vietnamese": "vi",
	"thai": "th", "indonesian": "id", "persian": "fa", "catalan": "ca",
}

// LanguageCode maps Whisper's language name ("russian") to an ISO 639-1 code.
// Values that already look like a code are passed through; unknown names yield "".
func LanguageCode(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if c, ok := languageCodes[n]; ok {
		return c
	}
	if len(n) == 2 {
		return n
	}
	return ""
}
