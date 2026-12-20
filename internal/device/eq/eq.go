// Package eq controls the 10-band software equaliser (alsaequal + caps Eq10 LADSPA) that sits in
// every playback chain. alsaequal keeps its controls in a small memory-mapped file that each
// running pcm instance reads continuously, so writing floats into that file changes the sound live
// for all streams (AirPlay, our own playback, Bluetooth) without touching any process.
package eq

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
)

const (
	Bands    = 10
	FilePath = "/data/eq/eq.bin"

	headerSize = 24
	recordSize = 72
	// MinDB/MaxDB is the range exposed to users (the plugin itself accepts -48..+24).
	MinDB = -12.0
	MaxDB = 12.0
)

// File is the alsaequal controls file.
type File struct {
	Path string
	mu   sync.Mutex
}

func NewFile(path string) *File { return &File{Path: path} }

// Layout (little endian, found by inspecting the file written by alsaequal 0.6 for Eq10 stereo):
//
//	0   u32 total size (824)
//	4   u32 magic/version (0x6ed)
//	8   u32 channels (2)
//	12  u32 number of bands (10)
//	16  u32 10, 20  u32 11   (plugin id / port counts, untouched)
//	24  band records, 72 bytes each: u32 band index, then float32 gain in dB per channel
const (
	offChannels = 8
	offBands    = 12
)

func (f *File) check(b []byte) (channels int, err error) {
	if len(b) < headerSize+Bands*recordSize {
		return 0, fmt.Errorf("eq: %s too short (%d bytes)", f.Path, len(b))
	}
	channels = int(binary.LittleEndian.Uint32(b[offChannels:]))
	if channels < 1 || channels > 8 || binary.LittleEndian.Uint32(b[offBands:]) != Bands {
		return 0, fmt.Errorf("eq: %s: unexpected header (channels=%d bands=%d)", f.Path, channels, binary.LittleEndian.Uint32(b[offBands:]))
	}
	for i := 0; i < Bands; i++ {
		if binary.LittleEndian.Uint32(b[headerSize+i*recordSize:]) != uint32(i) {
			return 0, fmt.Errorf("eq: %s: band record %d has wrong index", f.Path, i)
		}
	}
	return channels, nil
}

// Get returns the raw plugin gains (dB, first channel).
func (f *File) Get() ([Bands]float64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [Bands]float64
	b, err := os.ReadFile(f.Path)
	if err != nil {
		return out, err
	}
	if _, err := f.check(b); err != nil {
		return out, err
	}
	for i := 0; i < Bands; i++ {
		out[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(b[headerSize+i*recordSize+4:])))
	}
	return out, nil
}

// Set writes raw plugin gains (dB) for all channels in place. Pcm instances see the change within
// one period (about 10 ms).
func (f *File) Set(db [Bands]float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	fh, err := os.OpenFile(f.Path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer fh.Close()
	hdr := make([]byte, headerSize+Bands*recordSize)
	if _, err := fh.ReadAt(hdr, 0); err != nil {
		return err
	}
	channels, err := f.check(hdr)
	if err != nil {
		return err
	}
	var rec [4]byte
	for i := 0; i < Bands; i++ {
		v := db[i]
		if v < -48 {
			v = -48
		}
		if v > 24 {
			v = 24
		}
		binary.LittleEndian.PutUint32(rec[:], math.Float32bits(float32(v)))
		for ch := 0; ch < channels; ch++ {
			if _, err := fh.WriteAt(rec[:], int64(headerSize+i*recordSize+4+4*ch)); err != nil {
				return err
			}
		}
	}
	return nil
}

// Validate clamps and checks user supplied band gains.
func Validate(bands []float64) ([Bands]float64, error) {
	var out [Bands]float64
	if len(bands) != Bands {
		return out, fmt.Errorf("eq: need %d bands, got %d", Bands, len(bands))
	}
	for i, v := range bands {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return out, errors.New("eq: band value is not a number")
		}
		out[i] = math.Max(MinDB, math.Min(MaxDB, v))
	}
	return out, nil
}
