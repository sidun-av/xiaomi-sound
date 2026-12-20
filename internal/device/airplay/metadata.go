// Package airplay reads shairport-sync's metadata pipe and controls the AirPlay sender (DACP).
package airplay

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"math"
	"strconv"
	"strings"
	"sync"
)

// Item is one <item> of shairport-sync's metadata stream.
type Item struct {
	Type string // "core" (DAAP metadata) or "ssnc" (shairport's own)
	Code string // four characters, e.g. "minm"
	Data []byte
}

const maxItem = 6 << 20 // cover art can be a few MB

// Parser incrementally parses the XML-ish item stream. Feed it whatever the pipe returns.
type Parser struct {
	buf []byte
}

var (
	itemStart = []byte("<item>")
	itemEnd   = []byte("</item>")
)

// Feed appends bytes and returns every complete item found.
func (p *Parser) Feed(b []byte) []Item {
	p.buf = append(p.buf, b...)
	var items []Item
	for {
		s := bytes.Index(p.buf, itemStart)
		if s < 0 {
			// keep a possible partial "<item" tail
			if len(p.buf) > len(itemStart) {
				p.buf = append(p.buf[:0], p.buf[len(p.buf)-len(itemStart):]...)
			}
			return items
		}
		e := bytes.Index(p.buf[s:], itemEnd)
		if e < 0 {
			if len(p.buf)-s > maxItem {
				p.buf = p.buf[:0] // runaway item, resync
			} else if s > 0 {
				p.buf = append(p.buf[:0], p.buf[s:]...)
			}
			return items
		}
		raw := p.buf[s+len(itemStart) : s+e]
		if it, ok := parseItem(raw); ok {
			items = append(items, it)
		}
		p.buf = append(p.buf[:0], p.buf[s+e+len(itemEnd):]...)
	}
}

func tagValue(raw []byte, tag string) (string, bool) {
	open := []byte("<" + tag + ">")
	i := bytes.Index(raw, open)
	if i < 0 {
		return "", false
	}
	j := bytes.Index(raw[i+len(open):], []byte("</"+tag+">"))
	if j < 0 {
		return "", false
	}
	return string(raw[i+len(open) : i+len(open)+j]), true
}

func fourCC(h string) (string, bool) {
	b, err := hex.DecodeString(strings.TrimSpace(h))
	if err != nil || len(b) != 4 {
		return "", false
	}
	return string(b), true
}

func parseItem(raw []byte) (Item, bool) {
	th, ok1 := tagValue(raw, "type")
	ch, ok2 := tagValue(raw, "code")
	if !ok1 || !ok2 {
		return Item{}, false
	}
	t, ok1 := fourCC(th)
	c, ok2 := fourCC(ch)
	if !ok1 || !ok2 {
		return Item{}, false
	}
	it := Item{Type: t, Code: c}
	if i := bytes.Index(raw, []byte("<data encoding=\"base64\">")); i >= 0 {
		rest := raw[i+len("<data encoding=\"base64\">"):]
		if j := bytes.Index(rest, []byte("</data>")); j >= 0 {
			rest = rest[:j]
		}
		clean := make([]byte, 0, len(rest))
		for _, b := range rest {
			if b != '\n' && b != '\r' && b != ' ' && b != '\t' {
				clean = append(clean, b)
			}
		}
		if d, err := base64.StdEncoding.DecodeString(string(clean)); err == nil {
			it.Data = d
		} else if d, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(string(clean), "=")); err == nil {
			it.Data = d
		}
	}
	return it, true
}

// Info is the aggregated AirPlay state.
type Info struct {
	Active  bool
	Playing bool
	Title   string
	Artist  string
	Album   string
	Volume  int    // sender volume 0..100 (-1 unknown)
	Client  string // sender name
	// DACP remote control handles
	ClientIP string
	DACPID   string
	Remote   string // Active-Remote
	Cover    []byte // raw image bytes (JPEG or PNG)
	CoverID  string
}

// Tracker folds Items into Info.
type Tracker struct {
	mu     sync.Mutex
	info   Info
	notify func(Info, bool) // called with a copy and whether the cover changed
}

// NewTracker creates a tracker; notify is invoked (without the lock held) after every change.
func NewTracker(notify func(info Info, coverChanged bool)) *Tracker {
	return &Tracker{info: Info{Volume: -1}, notify: notify}
}

// Info returns a copy of the current state.
func (t *Tracker) Info() Info {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info
}

// ParseVolume converts shairport's pvol payload "airplay,volume,lowest,highest" (all dB, e.g.
// "-24.00,-34.20,-60.00,0.00" measured on the speaker) to the sender's slider position 0..100.
// Only the first field is used: AirPlay volume is -30 (bottom of the slider) .. 0 (top), -144 = mute.
// The other fields describe shairport's own attenuation range, which depends on its configuration.
// ok is false if the payload cannot be parsed.
func ParseVolume(s string) (int, bool) {
	f := strings.Split(strings.TrimSpace(s), ",")
	v, err := strconv.ParseFloat(strings.TrimSpace(f[0]), 64)
	if err != nil || len(f) < 2 {
		return 0, false
	}
	if v <= -144 {
		return 0, true
	}
	p := (v + 30) / 30 * 100
	return int(math.Min(math.Max(p, 0), 100) + 0.5), true
}

// CoverID is a short stable identifier of the image bytes.
func CoverID(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	h := fnv.New64a()
	h.Write(b)
	return fmt.Sprintf("%016x", h.Sum64())
}

// Handle folds one item into the state.
func (t *Tracker) Handle(it Item) {
	t.mu.Lock()
	changed, cover := false, false
	s := string(it.Data)
	set := func(dst *string, v string) {
		if *dst != v {
			*dst = v
			changed = true
		}
	}
	switch it.Type {
	case "ssnc":
		switch it.Code {
		case "pbeg", "pfls", "prsm", "pend", "paus":
			// handled below
		}
		switch it.Code {
		case "pbeg": // play session begin: forget the previous track
			t.info = Info{Active: true, Playing: true, Volume: t.info.Volume, Client: t.info.Client,
				ClientIP: t.info.ClientIP, DACPID: t.info.DACPID, Remote: t.info.Remote}
			changed, cover = true, true
		case "pend":
			t.info.Active, t.info.Playing = false, false
			t.info.Cover, t.info.CoverID = nil, ""
			t.info.Title, t.info.Artist, t.info.Album = "", "", ""
			changed, cover = true, true
		case "pfls", "paus":
			if t.info.Playing {
				t.info.Playing = false
				changed = true
			}
		case "prsm", "pffr":
			if !t.info.Playing || !t.info.Active {
				t.info.Playing, t.info.Active = true, true
				changed = true
			}
		case "pvol":
			if v, ok := ParseVolume(s); ok && v != t.info.Volume {
				t.info.Volume = v
				changed = true
			}
		case "snam":
			set(&t.info.Client, s)
		case "clip":
			set(&t.info.ClientIP, s)
		case "daid":
			set(&t.info.DACPID, s)
		case "acre":
			set(&t.info.Remote, s)
		case "PICT":
			id := CoverID(it.Data)
			if id != t.info.CoverID {
				t.info.Cover = it.Data
				t.info.CoverID = id
				changed, cover = true, true
			}
		}
	case "core":
		switch it.Code {
		case "minm":
			set(&t.info.Title, s)
		case "asar":
			set(&t.info.Artist, s)
		case "asal":
			set(&t.info.Album, s)
		}
	}
	info := t.info
	t.mu.Unlock()
	if changed && t.notify != nil {
		t.notify(info, cover)
	}
}
