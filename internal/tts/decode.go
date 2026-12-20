package tts

import (
	"errors"
	"fmt"
	"io"

	mp3 "github.com/hajimehoshi/go-mp3"
)

// decodeMP3 decodes a (possibly still arriving) 24 kHz mono MP3 stream from r
// and calls emit with 16-bit little-endian mono PCM, one MP3 frame (24 ms) at a
// time, so the first audio leaves as soon as the first frames are in.
//
// go-mp3 always produces 16-bit stereo; for a mono source both channels are
// identical, so the left channel is kept.
func decodeMP3(r io.Reader, emit func(pcm []byte) error) error {
	d, err := mp3.NewDecoder(r)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil // empty stream; the caller decides whether that is an error
		}
		return fmt.Errorf("edge tts: mp3 decode: %w", err)
	}
	if d.SampleRate() != 24000 {
		return fmt.Errorf("edge tts: unexpected mp3 sample rate %d (want 24000)", d.SampleRate())
	}
	stereo := make([]byte, 4*1152)
	mono := make([]byte, 2*1152)
	for {
		n, err := d.Read(stereo)
		n -= n % 4
		if n > 0 {
			m := 0
			for i := 0; i < n; i += 4 {
				mono[m] = stereo[i]
				mono[m+1] = stereo[i+1]
				m += 2
			}
			if eerr := emit(mono[:m]); eerr != nil {
				return eerr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("edge tts: mp3 decode: %w", err)
		}
	}
}
