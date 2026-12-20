// Package tts implements text-to-speech on top of the Microsoft Edge read-aloud
// websocket endpoint (the one used by the edge-tts Python project) and the
// helper logic voicebridge needs around it: voice selection, SSML building and
// sentence splitting for streamed input.
// The protocol details follow rany2/edge-tts (LGPL-3.0); see THIRD_PARTY_NOTICES.md.
// This is an unofficial, undocumented Microsoft endpoint: use it at your own risk.
package tts

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

const (
	baseURL             = "speech.platform.bing.com/consumer/speech/synthesize/readaloud"
	chromiumFullVersion = "143.0.3650.75"
	chromiumMajor       = "143"
	secMSGECVersion     = "2-" + chromiumFullVersion
	maxTextBytes        = 4096 // per SSML request, as in edge-tts

	// DefaultOutputFormat is what the service is asked for. The read-aloud
	// endpoint rejects every raw/riff PCM format ("Unsupported Edge output
	// format", verified against the live service), so audio arrives as 24 kHz
	// mono MP3 and is decoded to PCM here (pure Go, see decode.go).
	DefaultOutputFormat = "audio-24khz-96kbitrate-mono-mp3"
)

// Format describes the PCM stream an output format produces.
type Format struct {
	Rate     int
	Width    int // bytes per sample
	Channels int
}

// FrameSize is the number of bytes per PCM frame.
func (f Format) FrameSize() int { return f.Width * f.Channels }

// outputFormats lists the service output formats that are both accepted by the
// endpoint and decodable here, with the PCM format they decode to.
var outputFormats = map[string]Format{
	"audio-24khz-48kbitrate-mono-mp3": {24000, 2, 1},
	"audio-24khz-96kbitrate-mono-mp3": {24000, 2, 1},
}

// FormatFor returns the PCM format a service output format decodes to.
func FormatFor(outputFormat string) (Format, error) {
	f, ok := outputFormats[outputFormat]
	if !ok {
		return Format{}, fmt.Errorf("unsupported output format %q (want audio-24khz-48kbitrate-mono-mp3 or audio-24khz-96kbitrate-mono-mp3)", outputFormat)
	}
	return f, nil
}

// Edge is a client for the Edge read-aloud TTS service. It is safe for
// concurrent use; every Synthesize call opens its own websocket.
type Edge struct {
	OutputFormat   string
	Rate           string // SSML prosody rate, e.g. "+0%"
	Pitch          string // e.g. "+0Hz"
	Volume         string // e.g. "+0%"
	ConnectTimeout time.Duration
	ReceiveTimeout time.Duration
	MaxRetries     int
	RetryDelay     time.Duration
	Log            *slog.Logger

	clock clock
	// WSURLForTest, when set, replaces the generated URL entirely (tests only).
	WSURLForTest string
}

// NewEdge returns a client with edge-tts-compatible defaults.
func NewEdge(log *slog.Logger) *Edge {
	if log == nil {
		log = slog.Default()
	}
	return &Edge{
		OutputFormat:   DefaultOutputFormat,
		Rate:           "+0%",
		Pitch:          "+0Hz",
		Volume:         "+0%",
		ConnectTimeout: 10 * time.Second,
		ReceiveTimeout: 20 * time.Second,
		MaxRetries:     2,
		RetryDelay:     300 * time.Millisecond,
		Log:            log,
	}
}

// Format returns the PCM format Synthesize emits.
func (e *Edge) Format() (Format, error) { return FormatFor(e.OutputFormat) }

func connectID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func muid() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return strings.ToUpper(hex.EncodeToString(b[:]))
}

// jsDate is the JavaScript-style date string the service expects.
func jsDate(t time.Time) string {
	return t.UTC().Format("Mon Jan 02 2006 15:04:05") + " GMT+0000 (Coordinated Universal Time)"
}

func (e *Edge) wsURL() string {
	if e.WSURLForTest != "" {
		return e.WSURLForTest
	}
	return "wss://" + baseURL + "/edge/v1?TrustedClientToken=" + TrustedClientToken +
		"&ConnectionId=" + connectID() +
		"&Sec-MS-GEC=" + GenerateSecMSGEC(e.clock.now()) +
		"&Sec-MS-GEC-Version=" + secMSGECVersion
}

func wsHeaders() http.Header {
	h := http.Header{}
	h.Set("Pragma", "no-cache")
	h.Set("Cache-Control", "no-cache")
	h.Set("Origin", "chrome-extension://jdiccldimpdaibmpdkjnbmckianbfold")
	h.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/"+
		chromiumMajor+".0.0.0 Safari/537.36 Edg/"+chromiumMajor+".0.0.0")
	h.Set("Accept-Language", "en-US,en;q=0.9")
	h.Set("Cookie", "muid="+muid()+";")
	return h
}

// sentenceBoundary must stay "true": with both boundary options off the service
// resets the connection for the ru-RU voices (verified live; en-US voices don't
// care). We ignore the resulting audio.metadata messages.
const sentenceBoundary = "true"

func speechConfig(outputFormat string, now time.Time) string {
	return "X-Timestamp:" + jsDate(now) + "\r\n" +
		"Content-Type:application/json; charset=utf-8\r\n" +
		"Path:speech.config\r\n\r\n" +
		`{"context":{"synthesis":{"audio":{"metadataoptions":{` +
		`"sentenceBoundaryEnabled":"` + sentenceBoundary + `","wordBoundaryEnabled":"false"},` +
		`"outputFormat":"` + outputFormat + `"}}}}` + "\r\n"
}

// voiceElementName converts "ru-RU-SvetlanaNeural" to the long form Edge expects:
// "Microsoft Server Speech Text to Speech Voice (ru-RU, SvetlanaNeural)".
// Names already in the long form are returned unchanged.
func voiceElementName(voice string) (string, error) {
	if strings.HasPrefix(voice, "Microsoft Server Speech Text to Speech Voice") {
		return voice, nil
	}
	parts := strings.Split(voice, "-")
	// lang-REGION-NameNeural, optionally lang-Script-REGION-NameNeural or
	// names containing a dash (e.g. zh-CN-liaoning-XiaobeiNeural).
	if len(parts) < 3 || !strings.HasSuffix(voice, "Neural") {
		return "", fmt.Errorf("invalid voice name %q", voice)
	}
	lang := parts[0]
	i := 1
	if len(parts[1]) == 4 { // script subtag, e.g. iu-Latn-CA-TaqqiqNeural
		lang += "-" + parts[1]
		i = 2
	}
	if i >= len(parts)-1 {
		return "", fmt.Errorf("invalid voice name %q", voice)
	}
	region := parts[i]
	name := strings.Join(parts[i+1:], "-")
	if idx := strings.Index(name, "-"); idx >= 0 {
		region += "-" + name[:idx]
		name = name[idx+1:]
	}
	return "Microsoft Server Speech Text to Speech Voice (" + lang + "-" + region + ", " + name + ")", nil
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// removeIncompatible replaces control characters the service rejects with spaces.
func removeIncompatible(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 0 && r <= 8) || r == 11 || r == 12 || (r >= 14 && r <= 31) {
			return ' '
		}
		return r
	}, s)
}

// BuildSSML wraps already XML-escaped text into the SSML document the service expects.
func BuildSSML(voice, rate, pitch, volume, escaped string) (string, error) {
	name, err := voiceElementName(voice)
	if err != nil {
		return "", err
	}
	return "<speak version='1.0' xmlns='http://www.w3.org/2001/10/synthesis' xml:lang='en-US'>" +
		"<voice name='" + name + "'>" +
		"<prosody pitch='" + pitch + "' rate='" + rate + "' volume='" + volume + "'>" +
		escaped +
		"</prosody></voice></speak>", nil
}

func ssmlRequest(requestID string, now time.Time, ssml string) string {
	return "X-RequestId:" + requestID + "\r\n" +
		"Content-Type:application/ssml+xml\r\n" +
		"X-Timestamp:" + jsDate(now) + "Z\r\n" + // sic: Microsoft Edge bug, mirrored by edge-tts
		"Path:ssml\r\n\r\n" + ssml
}

// splitByBytes splits text into chunks of at most limit bytes on newline/space
// boundaries without cutting UTF-8 sequences or XML entities (port of
// edge_tts.text.split_text_by_byte_length).
func splitByBytes(text []byte, limit int) [][]byte {
	var out [][]byte
	start := 0
	for len(text)-start > limit {
		window := text[start : start+limit]
		split := bytes.LastIndexByte(window, '\n')
		if split < 0 {
			split = bytes.LastIndexByte(window, ' ')
		}
		if split < 0 {
			split = len(window)
			for split > 0 && !utf8.Valid(window[:split]) {
				split--
			}
		}
		for split > 0 {
			amp := bytes.LastIndexByte(window[:split], '&')
			if amp < 0 || bytes.IndexByte(window[amp:split], ';') >= 0 {
				break
			}
			split = amp
		}
		if split <= 0 {
			split = limit // pathological; avoid an infinite loop
		}
		if chunk := bytes.TrimSpace(window[:split]); len(chunk) > 0 {
			out = append(out, chunk)
		}
		start += split
	}
	if rest := bytes.TrimSpace(text[start:]); len(rest) > 0 {
		out = append(out, rest)
	}
	return out
}

// ErrNoAudio is returned when the service finishes a turn without audio.
var ErrNoAudio = errors.New("edge tts: no audio received (voice cannot speak this text or is unavailable)")

// ErrClosedBeforeAudio means the service dropped the connection after accepting
// the request but before sending any audio. For the ru-RU voices this happens
// deterministically for a subset of texts (verified with the reference
// edge-tts client too), so retrying the same voice is pointless; the Speaker
// falls back to another voice instead.
var ErrClosedBeforeAudio = errors.New("edge tts: connection closed before any audio")

// textSpecific reports whether err says "this voice cannot do this text" rather
// than "the network or credentials are broken".
func textSpecific(err error) bool {
	return errors.Is(err, ErrNoAudio) || errors.Is(err, ErrClosedBeforeAudio)
}

var markdownStripper = strings.NewReplacer("*", "", "`", "", "~", "")

// PrepareText cleans text for synthesis and returns XML-escaped pieces of at
// most 4096 bytes each (the per-request limit). Markdown emphasis characters
// are dropped; control characters the service rejects become spaces.
func PrepareText(text string) ([]string, error) {
	text = markdownStripper.Replace(removeIncompatible(text))
	if strings.TrimSpace(text) == "" {
		return nil, ErrNoAudio
	}
	var out []string
	for _, c := range splitByBytes([]byte(xmlEscaper.Replace(text)), maxTextBytes) {
		out = append(out, string(c))
	}
	if len(out) == 0 {
		return nil, ErrNoAudio
	}
	return out, nil
}

// Synthesize speaks text with one Edge voice (e.g. "ru-RU-SvetlanaNeural")
// and calls emit with decoded PCM (24 kHz, 16-bit, mono; see Format) as it
// arrives. Every emitted slice is a whole number of PCM frames and is only valid
// during the call. Use Speaker for voice fallback.
func (e *Edge) Synthesize(ctx context.Context, text, voice string, emit func(pcm []byte) error) error {
	pieces, err := PrepareText(text)
	if err != nil {
		return err
	}
	for _, piece := range pieces {
		if err := e.SynthesizeEscaped(ctx, piece, voice, emit); err != nil {
			return err
		}
	}
	return nil
}

// SynthesizeEscaped speaks one prepared piece (see PrepareText) with one request.
func (e *Edge) SynthesizeEscaped(ctx context.Context, escaped, voice string, emit func(pcm []byte) error) error {
	if _, err := e.Format(); err != nil {
		return err
	}
	ssml, err := BuildSSML(voice, e.Rate, e.Pitch, e.Volume, escaped)
	if err != nil {
		return err
	}
	return e.synthesizeSSML(ctx, ssml, emit)
}

func (e *Edge) synthesizeSSML(ctx context.Context, ssml string, emit func([]byte) error) error {
	skewRetried := false
	retries := 0
	for {
		emitted := false
		err := e.attempt(ctx, ssml, func(p []byte) error {
			emitted = true
			return emit(p)
		})
		if err == nil {
			return nil
		}
		var hs *handshakeError
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.As(err, &hs) && hs.status == http.StatusForbidden && !skewRetried:
			skewRetried = true
			if !hs.date.IsZero() {
				e.clock.adjust(hs.date)
				e.Log.Warn("edge tts handshake rejected (403), adjusted clock skew", "server_date", hs.date)
			}
			continue
		case !emitted && retries < e.MaxRetries && retryable(err):
			select {
			case <-time.After(e.RetryDelay << retries):
			case <-ctx.Done():
				return ctx.Err()
			}
			retries++
			e.Log.Warn("edge tts retry", "attempt", retries, "err", err)
			continue
		}
		return err
	}
}

// attempt runs one websocket turn and decodes its MP3 stream to PCM on the fly.
func (e *Edge) attempt(ctx context.Context, ssml string, emit func([]byte) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	turnErr := make(chan error, 1)
	go func() {
		err := e.turn(ctx, ssml, func(b []byte) error {
			_, werr := pw.Write(b)
			return werr
		})
		pw.CloseWithError(err) // nil -> io.EOF for the decoder
		turnErr <- err
	}()
	decErr := decodeMP3(pr, emit)
	pr.CloseWithError(decErr) // unblock the writer if the decoder gave up early
	if err := <-turnErr; err != nil {
		return err // network/service error is the root cause
	}
	return decErr
}

type handshakeError struct {
	status int
	date   time.Time
	err    error
}

func (h *handshakeError) Error() string {
	return fmt.Sprintf("edge tts handshake: status %d: %v", h.status, h.err)
}
func (h *handshakeError) Unwrap() error { return h.err }

// retryable: only transport-level failures (dial errors, 5xx) are worth the
// same request again; a text-specific failure will repeat deterministically.
func retryable(err error) bool {
	if textSpecific(err) {
		return false
	}
	var hs *handshakeError
	if errors.As(err, &hs) {
		return hs.status == 0 || hs.status >= 500
	}
	return true
}

// turn runs one SSML request over a fresh websocket.
func (e *Edge) turn(ctx context.Context, ssml string, emit func([]byte) error) error {
	dctx, cancel := context.WithTimeout(ctx, e.ConnectTimeout)
	conn, resp, err := websocket.Dial(dctx, e.wsURL(), &websocket.DialOptions{HTTPHeader: wsHeaders()})
	cancel()
	if err != nil {
		he := &handshakeError{err: err}
		if resp != nil {
			he.status = resp.StatusCode
			if d, perr := http.ParseTime(resp.Header.Get("Date")); perr == nil {
				he.date = d
			}
		}
		return he
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4 << 20)

	now := time.Now()
	if err := conn.Write(ctx, websocket.MessageText, []byte(speechConfig(e.OutputFormat, now))); err != nil {
		return fmt.Errorf("edge tts: send config: %w", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(ssmlRequest(connectID(), now, ssml))); err != nil {
		return fmt.Errorf("edge tts: send ssml: %w", err)
	}

	audio := false
	for {
		rctx, rcancel := context.WithTimeout(ctx, e.ReceiveTimeout)
		typ, data, err := conn.Read(rctx)
		rcancel()
		if err != nil {
			if audio {
				return fmt.Errorf("edge tts: connection lost mid-audio (audio is truncated): %w", err)
			}
			return fmt.Errorf("%w: %v", ErrClosedBeforeAudio, err)
		}
		switch typ {
		case websocket.MessageText:
			path := headerValue(data, "Path")
			switch path {
			case "turn.end":
				if !audio {
					return ErrNoAudio
				}
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return nil
			case "turn.start", "response", "audio.metadata":
			default:
				return fmt.Errorf("edge tts: unknown path %q", path)
			}
		case websocket.MessageBinary:
			if len(data) < 2 {
				return errors.New("edge tts: short binary message")
			}
			hl := int(binary.BigEndian.Uint16(data))
			if 2+hl > len(data) {
				return errors.New("edge tts: binary header longer than message")
			}
			if headerValue(data[2:2+hl], "Path") != "audio" {
				return errors.New("edge tts: binary message with a path other than audio")
			}
			payload := data[2+hl:]
			if len(payload) == 0 {
				continue // end-of-stream marker
			}
			audio = true
			if err := emit(payload); err != nil {
				return err
			}
		}
	}
}

// headerValue extracts one header from a CRLF-separated header block (up to the
// first blank line for text messages).
func headerValue(msg []byte, key string) string {
	if i := bytes.Index(msg, []byte("\r\n\r\n")); i >= 0 {
		msg = msg[:i]
	}
	prefix := key + ":"
	for _, line := range strings.Split(string(msg), "\r\n") {
		if strings.HasPrefix(line, prefix) {
			return line[len(prefix):]
		}
	}
	return ""
}
