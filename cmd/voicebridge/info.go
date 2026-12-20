package main

import (
	"github.com/sidun-av/xiaomi-sound/internal/tts"
	"github.com/sidun-av/xiaomi-sound/internal/wyoming"
)

const repoURL = "https://github.com/sidun-av/xiaomi-sound"

// Names HA shows for the two entities (stt.<name>, tts.<name>).
const (
	asrProgramName = "groq-whisper"
	ttsProgramName = "edge-tts"
)

type voiceSpec struct {
	name, label string
	languages   []string
}

// edgeVoices is the curated list advertised to Home Assistant (all names exist
// in the Edge voice list). "auto" is added in front by buildInfo.
var edgeVoices = []voiceSpec{
	{"ru-RU-DmitryNeural", "Edge Dmitry (ru-RU)", []string{"ru-RU", "ru"}},
	{"ru-RU-SvetlanaNeural", "Edge Svetlana (ru-RU)", []string{"ru-RU", "ru"}},
	{"en-US-AriaNeural", "Edge Aria (en-US)", []string{"en-US", "en"}},
	{"en-US-AvaNeural", "Edge Ava (en-US)", []string{"en-US", "en"}},
	{"en-US-AndrewNeural", "Edge Andrew (en-US)", []string{"en-US", "en"}},
	{"en-US-EmmaNeural", "Edge Emma (en-US)", []string{"en-US", "en"}},
	{"en-US-BrianNeural", "Edge Brian (en-US)", []string{"en-US", "en"}},
	{"en-US-JennyNeural", "Edge Jenny (en-US)", []string{"en-US", "en"}},
	{"en-US-GuyNeural", "Edge Guy (en-US)", []string{"en-US", "en"}},
	{"en-GB-SoniaNeural", "Edge Sonia (en-GB)", []string{"en-GB"}},
	{"en-GB-RyanNeural", "Edge Ryan (en-GB)", []string{"en-GB"}},
	{"en-IE-EmilyNeural", "Edge Emily (en-IE)", []string{"en-IE"}},
	{"en-IE-ConnorNeural", "Edge Connor (en-IE)", []string{"en-IE"}},
}

// buildInfo returns the answer to `describe`.
//
// ASR: one program, one model. Whisper auto-detects the language, so the model
// lists the languages the household speaks; the "language" Home Assistant sends
// in `transcribe` is ignored on purpose. requires_external_vad stays true so HA
// cuts the utterance (audio-stop) itself.
//
// TTS: the first voice for every language is "auto" (picked by the script of
// the text), because HA always sends the first voice of the pipeline language
// explicitly; the label sorts before the real voices ("Auto" < "Edge ...").
func buildInfo(cfg Config, version string) wyoming.Info {
	asrArt := wyoming.Artifact{
		Name:        asrProgramName,
		Attribution: wyoming.Attribution{Name: "Groq", URL: "https://console.groq.com/docs/speech-to-text"},
		Installed:   true,
		Description: "Groq Whisper (" + cfg.STTModel + "), language auto-detected",
		Version:     version,
	}
	model := wyoming.AsrModel{
		Artifact: wyoming.Artifact{
			Name:        cfg.STTModel,
			Attribution: wyoming.Attribution{Name: "OpenAI", URL: "https://github.com/openai/whisper"},
			Installed:   true,
			Description: "Whisper large v3 turbo, auto language detection",
			Version:     version,
		},
		Languages: []string{"ru", "en"},
	}
	asr := wyoming.AsrProgram{
		Artifact:                    asrArt,
		Models:                      []wyoming.AsrModel{model},
		SupportsTranscriptStreaming: false,
		RequiresExternalVAD:         true,
		PrefersAutoGainEnabled:      true,
		PrefersNoiseReductionOn:     false,
	}

	ttsAttr := wyoming.Attribution{Name: "Microsoft Edge read-aloud", URL: "https://github.com/rany2/edge-tts"}
	mkVoice := func(name, label, desc string, langs []string) wyoming.TtsVoice {
		return wyoming.TtsVoice{
			Artifact: wyoming.Artifact{
				Name: name, Attribution: ttsAttr, Installed: true, Description: label, Version: desc,
			},
			Languages: langs,
		}
	}
	voices := []wyoming.TtsVoice{
		mkVoice(tts.AutoVoice, "Auto (by script of the text)", version,
			[]string{"ru-RU", "ru", "en-US", "en", "en-GB", "en-IE"}),
	}
	for _, v := range edgeVoices {
		voices = append(voices, mkVoice(v.name, v.label, version, v.languages))
	}
	ttsProg := wyoming.TtsProgram{
		Artifact: wyoming.Artifact{
			Name:        ttsProgramName,
			Attribution: ttsAttr,
			Installed:   true,
			Description: "Microsoft Edge neural voices (ru/en), voice chosen by text script",
			Version:     version,
		},
		Voices:                    voices,
		SupportsSynthesizeStreams: cfg.TTSStreaming,
	}

	info := wyoming.Info{Asr: []wyoming.AsrProgram{asr}, Tts: []wyoming.TtsProgram{ttsProg}}
	info.Normalize()
	return info
}
