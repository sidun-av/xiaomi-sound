package wyoming

import "fmt"

// Event type names (wyoming/{audio,asr,tts,info,ping,error}.py).
const (
	TypeDescribe = "describe"
	TypeInfo     = "info"

	TypeAudioStart = "audio-start"
	TypeAudioChunk = "audio-chunk"
	TypeAudioStop  = "audio-stop"

	TypeTranscribe   = "transcribe"
	TypeTranscript   = "transcript"
	TypeSynthesize   = "synthesize"
	TypeSynthStart   = "synthesize-start"
	TypeSynthChunk   = "synthesize-chunk"
	TypeSynthStop    = "synthesize-stop"
	TypeSynthStopped = "synthesize-stopped"

	TypePing  = "ping"
	TypePong  = "pong"
	TypeError = "error"

	TypeSelectProgram = "select-program"
)

// AudioFormat is the format triple carried by audio-start / audio-chunk.
type AudioFormat struct {
	Rate     int `json:"rate"`
	Width    int `json:"width"`
	Channels int `json:"channels"`
}

// Validate rejects formats that cannot describe PCM audio.
func (f AudioFormat) Validate() error {
	if f.Rate <= 0 || f.Rate > 384000 || f.Width < 1 || f.Width > 4 || f.Channels < 1 || f.Channels > 8 {
		return fmt.Errorf("invalid audio format rate=%d width=%d channels=%d", f.Rate, f.Width, f.Channels)
	}
	return nil
}

// AudioStart / AudioChunk / AudioStop data. timestamp is milliseconds.
type AudioStart struct {
	AudioFormat
	Timestamp *int64 `json:"timestamp,omitempty"`
}

type AudioChunk struct {
	AudioFormat
	Timestamp *int64 `json:"timestamp,omitempty"`
}

// Transcribe asks an ASR service to transcribe the audio that follows.
type Transcribe struct {
	Name     string `json:"name,omitempty"`
	Language string `json:"language,omitempty"`
}

// Transcript is the ASR result.
type Transcript struct {
	Text     string `json:"text"`
	Language string `json:"language,omitempty"`
}

// SynthesizeVoice selects a TTS voice.
type SynthesizeVoice struct {
	Name     string `json:"name,omitempty"`
	Language string `json:"language,omitempty"`
	Speaker  string `json:"speaker,omitempty"`
}

// Synthesize asks a TTS service to speak Text. SynthesizeStart carries the same
// voice/text_format fields for the streaming variant.
type Synthesize struct {
	Text       string           `json:"text"`
	Voice      *SynthesizeVoice `json:"voice,omitempty"`
	TextFormat string           `json:"text_format,omitempty"`
}

type SynthesizeStart struct {
	Voice      *SynthesizeVoice `json:"voice,omitempty"`
	TextFormat string           `json:"text_format,omitempty"`
}

type SynthesizeChunk struct {
	Text string `json:"text"`
}

// Error is sent instead of a result when the backend failed.
type Error struct {
	Text string `json:"text"`
	Code string `json:"code,omitempty"`
}

// Ping / Pong.
type Ping struct {
	Text string `json:"text,omitempty"`
}

// SelectProgram picks a program by name for the connection.
type SelectProgram struct {
	Name string `json:"name"`
}

// --- info -------------------------------------------------------------------

type Attribution struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Artifact is the common part of every program / model / voice entry. The
// Python reader requires name, attribution and installed; description and
// version are Optional there but always sent here.
type Artifact struct {
	Name        string      `json:"name"`
	Attribution Attribution `json:"attribution"`
	Installed   bool        `json:"installed"`
	Description string      `json:"description"`
	Version     string      `json:"version"`
}

type AsrModel struct {
	Artifact
	Languages []string `json:"languages"`
}

type AsrProgram struct {
	Artifact
	Models                      []AsrModel `json:"models"`
	SupportsTranscriptStreaming bool       `json:"supports_transcript_streaming"`
	RequiresExternalVAD         bool       `json:"requires_external_vad"`
	PrefersAutoGainEnabled      bool       `json:"prefers_auto_gain_enabled"`
	PrefersNoiseReductionOn     bool       `json:"prefers_noise_reduction_enabled"`
}

type TtsVoice struct {
	Artifact
	Languages []string `json:"languages"`
	Speakers  any      `json:"speakers"` // null: single speaker voices
}

type TtsProgram struct {
	Artifact
	Voices                    []TtsVoice `json:"voices"`
	SupportsSynthesizeStreams bool       `json:"supports_synthesize_streaming"`
}

// Info answers describe. Unused program kinds are sent as empty lists because
// the Python reader iterates every key.
type Info struct {
	Asr    []AsrProgram `json:"asr"`
	Tts    []TtsProgram `json:"tts"`
	Handle []any        `json:"handle"`
	Intent []any        `json:"intent"`
	Wake   []any        `json:"wake"`
	Mic    []any        `json:"mic"`
	Snd    []any        `json:"snd"`
}

// Normalize makes nil lists encode as [] instead of null.
func (i *Info) Normalize() {
	if i.Asr == nil {
		i.Asr = []AsrProgram{}
	}
	if i.Tts == nil {
		i.Tts = []TtsProgram{}
	}
	for _, p := range []*[]any{&i.Handle, &i.Intent, &i.Wake, &i.Mic, &i.Snd} {
		if *p == nil {
			*p = []any{}
		}
	}
}
