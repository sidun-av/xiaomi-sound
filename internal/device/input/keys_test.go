package input

import (
	"encoding/binary"
	"testing"
)

func ev(size int, typ, code uint16, val int32) []byte {
	b := make([]byte, size)
	binary.LittleEndian.PutUint16(b[size-8:], typ)
	binary.LittleEndian.PutUint16(b[size-6:], code)
	binary.LittleEndian.PutUint32(b[size-4:], uint32(val))
	return b
}

func TestParse(t *testing.T) {
	for _, size := range []int{16, 24} {
		var raw []byte
		raw = append(raw, ev(size, 1, 0x8b, 1)...) // vol+ press
		raw = append(raw, ev(size, 0, 0, 0)...)    // SYN
		raw = append(raw, ev(size, 1, 0x8b, 2)...) // repeat
		raw = append(raw, ev(size, 1, 0x8b, 0)...) // release
		raw = append(raw, ev(size, 1, 0x72, 1)...) // play press
		raw = append(raw, ev(size, 1, 0x66, 1)...) // mute press
		raw = append(raw, ev(size, 1, 0x73, 1)...) // vol- press
		raw = append(raw, ev(size, 1, 0x30, 1)...) // unknown key
		got := Parse(raw, size)
		want := []Event{{"vol_up", "press"}, {"vol_up", "repeat"}, {"vol_up", "release"}, {"play", "press"}, {"mic", "press"}, {"vol_down", "press"}}
		if len(got) != len(want) {
			t.Fatalf("size %d: got %v", size, got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("size %d event %d: got %v want %v", size, i, got[i], want[i])
			}
		}
	}
}
