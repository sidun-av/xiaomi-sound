package tts

import (
	"strings"
	"unicode"
)

// Splitter cuts streamed text into sentences so each can be synthesized as soon
// as it is complete. A sentence ends at . ! ? or an ellipsis followed by
// whitespace (closing quotes/brackets after the mark stay with the sentence),
// or at a line break. The final fragment of a stream is returned by Flush.
type Splitter struct {
	buf []rune
}

func isTerminator(r rune) bool { return r == '.' || r == '!' || r == '?' || r == '…' }

func isCloser(r rune) bool {
	switch r {
	case '"', '\'', '»', '”', '’', ')', ']', '}':
		return true
	}
	return false
}

// Push appends text and returns the sentences completed by it.
func (s *Splitter) Push(text string) []string {
	s.buf = append(s.buf, []rune(text)...)
	var out []string
	start := 0
	i := 0
	for i < len(s.buf) {
		r := s.buf[i]
		switch {
		case r == '\n':
			if sent := cleanSentence(s.buf[start:i]); sent != "" {
				out = append(out, sent)
			}
			i++
			start = i
		case isTerminator(r):
			j := i + 1
			for j < len(s.buf) && (isTerminator(s.buf[j])) {
				j++
			}
			for j < len(s.buf) && isCloser(s.buf[j]) {
				j++
			}
			if j >= len(s.buf) {
				// Cannot tell yet ("3." may become "3.5"); wait for more text.
				i = len(s.buf)
				continue
			}
			if unicode.IsSpace(s.buf[j]) {
				if sent := cleanSentence(s.buf[start:j]); sent != "" {
					out = append(out, sent)
				}
				start = j
			}
			i = j
		default:
			i++
		}
	}
	s.buf = append(s.buf[:0], s.buf[start:]...)
	return out
}

// Flush returns whatever is left (possibly "") and resets the splitter.
func (s *Splitter) Flush() string {
	rest := cleanSentence(s.buf)
	s.buf = s.buf[:0]
	return rest
}

// cleanSentence trims a candidate and drops it if nothing speakable remains.
func cleanSentence(r []rune) string {
	t := strings.TrimSpace(string(r))
	for _, c := range t {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			return t
		}
	}
	return ""
}
