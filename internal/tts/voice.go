package tts

import (
	"strings"
	"unicode"
)

// Defaults for the automatic voice choice.
const (
	DefaultVoiceRU = "ru-RU-SvetlanaNeural"
	DefaultVoiceEN = "en-US-AvaNeural"

	// AutoVoice is the pseudo voice name advertised first in the Wyoming info.
	// Home Assistant always passes the first voice of the pipeline language as
	// an explicit voice, so "auto" has to be a real, selectable entry for the
	// script-based choice to apply.
	AutoVoice = "auto"
)

// Default fallbacks, tried in order when the preferred voice fails on a text
// (see Speaker). The multilingual en-US voices speak Russian, which is what
// rescues the sentences the ru-RU voices fail on.
var (
	DefaultFallbackRU = []string{"en-US-AvaMultilingualNeural", "en-US-EmmaMultilingualNeural", "ru-RU-DmitryNeural"}
	DefaultFallbackEN = []string{"en-US-EmmaNeural"}
)

// Voices picks an Edge voice (and its fallbacks) for a request.
type Voices struct {
	RU         string   // used for text containing Cyrillic
	EN         string   // used for everything else
	FallbackRU []string // tried after a ru-* voice failed
	FallbackEN []string // tried after any other voice failed
}

// NewVoices fills empty voices with the defaults and uses the default
// fallbacks; set the Fallback fields afterwards to override them.
func NewVoices(ru, en string) Voices {
	if ru == "" {
		ru = DefaultVoiceRU
	}
	if en == "" {
		en = DefaultVoiceEN
	}
	return Voices{RU: ru, EN: en, FallbackRU: DefaultFallbackRU, FallbackEN: DefaultFallbackEN}
}

// ValidVoice reports whether name looks like an Edge voice name
// ("ru-RU-SvetlanaNeural" or the long "Microsoft Server Speech ..." form).
func ValidVoice(name string) bool {
	_, err := voiceElementName(name)
	return err == nil
}

// HasCyrillic reports whether s contains at least one Cyrillic letter.
func HasCyrillic(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cyrillic, r) {
			return true
		}
	}
	return false
}

func hasLetters(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// Pick returns the voice to use. requested is the voice name sent by the
// client ("" and "auto" mean automatic), langHint is the optional language
// field of the request ("ru", "ru-RU", "en-US", ...). A concrete Edge voice
// name from the client always wins, even if the text is in another script.
// Automatic choice: any Cyrillic letter selects the Russian voice, otherwise
// the English one; text without letters (digits, punctuation) follows langHint.
func (v Voices) Pick(requested, langHint, text string) string {
	return v.pick(requested, langHint, text)
}

// Candidates returns the voices to try for a request: the Pick result first,
// then the fallbacks for its language (de-duplicated).
func (v Voices) Candidates(requested, langHint, text string) []string {
	first := v.pick(requested, langHint, text)
	fb := v.FallbackEN
	if strings.HasPrefix(strings.ToLower(first), "ru-") {
		fb = v.FallbackRU
	}
	out := []string{first}
	for _, f := range fb {
		dup := false
		for _, o := range out {
			if o == f {
				dup = true
			}
		}
		if !dup {
			out = append(out, f)
		}
	}
	return out
}

func (v Voices) pick(requested, langHint, text string) string {
	req := strings.TrimSpace(requested)
	if req != "" && !strings.EqualFold(req, AutoVoice) {
		if _, err := voiceElementName(req); err == nil {
			return req
		}
		// Unknown name (e.g. left over from another TTS engine): fall through.
	}
	if HasCyrillic(text) {
		return v.RU
	}
	if !hasLetters(text) && strings.HasPrefix(strings.ToLower(langHint), "ru") {
		return v.RU
	}
	return v.EN
}
