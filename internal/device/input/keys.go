// Package input reads the speaker's four top buttons from the gpio_keypad evdev device.
package input

import (
	"context"
	"encoding/binary"
	"os"
	"strconv"
	"sync"
	"time"
)

// DefaultDevice is the gpio_keypad input node (/proc/bus/input/devices: "gpio_keypad").
const DefaultDevice = "/dev/input/event0"

// Key codes as defined in the device tree (/proc/device-tree/gpio_keypad: key_name "mute","vol+",
// "play","vol-" with key_code 0x66, 0x8b, 0x72, 0x73). The kernel names (KEY_HOME, KEY_MENU,
// KEY_VOLUMEDOWN, KEY_VOLUMEUP) are just arbitrary numbers the vendor picked - do not trust them.
var keyNames = map[uint16]string{
	0x66: "mic",      // "mute": the microphone mute button
	0x8b: "vol_up",   // "vol+"
	0x72: "play",     // "play"
	0x73: "vol_down", // "vol-"
}

// KeyName returns the logical key for an evdev code ("" if unknown).
func KeyName(code uint16) string { return keyNames[code] }

// Event is a decoded press/release/repeat.
type Event struct {
	Key    string
	Action string // press|long|release|repeat
}

// LongPress is how long a key must be held to count as a long press.
const LongPress = 800 * time.Millisecond

// eventSize is sizeof(struct input_event) for this process: a 32-bit process on the 64-bit kernel
// gets the compat layout (8-byte timeval) = 16 bytes, a 64-bit process gets 24.
var eventSize = 8 + 2*strconv.IntSize/8

// Parse decodes raw evdev bytes into key events, ignoring everything but EV_KEY.
func Parse(b []byte, size int) []Event {
	var out []Event
	for len(b) >= size {
		ev := b[size-8:]
		typ := binary.LittleEndian.Uint16(ev[0:])
		code := binary.LittleEndian.Uint16(ev[2:])
		val := int32(binary.LittleEndian.Uint32(ev[4:]))
		b = b[size:]
		if typ != 1 { // EV_KEY
			continue
		}
		name := keyNames[code]
		if name == "" {
			continue
		}
		switch val {
		case 1:
			out = append(out, Event{name, "press"})
		case 0:
			out = append(out, Event{name, "release"})
		case 2:
			out = append(out, Event{name, "repeat"})
		}
	}
	return out
}

// Run reads the device until ctx is done, calling fn for each event. Long presses are synthesised.
func Run(ctx context.Context, path string, fn func(Event), logf func(string, ...any)) {
	var mu sync.Mutex
	timers := map[string]*time.Timer{}
	handle := func(e Event) {
		mu.Lock()
		switch e.Action {
		case "press":
			key := e.Key
			if t := timers[key]; t != nil {
				t.Stop()
			}
			timers[key] = time.AfterFunc(LongPress, func() { fn(Event{key, "long"}) })
		case "release":
			if t := timers[e.Key]; t != nil {
				t.Stop()
				delete(timers, e.Key)
			}
		}
		mu.Unlock()
		fn(e)
	}
	buf := make([]byte, eventSize*32)
	for ctx.Err() == nil {
		f, err := os.Open(path)
		if err != nil {
			if logf != nil {
				logf("buttons: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		go func() { <-ctx.Done(); f.Close() }()
		for {
			n, err := f.Read(buf)
			for _, e := range Parse(buf[:n], eventSize) {
				handle(e)
			}
			if err != nil {
				break
			}
		}
		f.Close()
		time.Sleep(time.Second)
	}
}
