package agent

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	_ "image/png"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/device/airplay"
	"github.com/sidun-av/xiaomi-sound/internal/device/input"
	"github.com/sidun-av/xiaomi-sound/internal/device/sys"
	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// ---------------------------------------------------------------- buttons

// onKey handles a top-button event locally and forwards it to the hub.
func (a *Agent) onKey(e input.Event) {
	if e.Action != "repeat" {
		a.emit(link.EvButton, link.ButtonEvent{Key: e.Key, Action: e.Action})
	}
	switch e.Key {
	case "vol_up", "vol_down":
		step := a.volumeStep()
		if e.Key == "vol_down" {
			step = -step
		}
		switch e.Action {
		case "press":
			a.volRepeat = time.Now()
		case "repeat":
			if time.Since(a.volRepeat) < 120*time.Millisecond {
				return
			}
			a.volRepeat = time.Now()
		default:
			return
		}
		a.mu.Lock()
		level := a.set.Volume
		a.mu.Unlock()
		a.SetVolume(level+step, step > 0)
	case "mic":
		if e.Action == "press" {
			a.mu.Lock()
			on := !a.set.MicMuted
			a.mu.Unlock()
			a.SetMicMute(on)
		}
	case "play":
		if e.Action == "press" {
			go a.playPause()
		}
	}
}

// playPause toggles whatever is playing: AirPlay via DACP, else the Bluetooth source via AVRCP.
func (a *Agent) playPause() {
	if info := a.air.Info(); info.Active {
		if err := airplay.Control(info, "playpause"); err != nil {
			a.logf("play button: %v", err)
		}
		return
	}
	a.mu.Lock()
	connected := a.bt.Connected
	a.mu.Unlock()
	if connected {
		if _, err := sys.Ubus("mibt", "play", map[string]string{"action": "toggle"}); err != nil {
			a.logf("play button (bluetooth): %v", err)
		}
	}
}

// ---------------------------------------------------------------- AirPlay metadata

// toJPEG returns the cover as JPEG (converting PNG), cached by cover id.
func (a *Agent) toJPEG(info airplay.Info) []byte {
	a.coverMu.Lock()
	defer a.coverMu.Unlock()
	if info.CoverID == "" || len(info.Cover) == 0 {
		return nil
	}
	if a.coverID == info.CoverID {
		return a.coverJPEG
	}
	out := info.Cover
	if !(len(out) > 2 && out[0] == 0xff && out[1] == 0xd8) { // not JPEG: decode and re-encode
		if img, _, err := image.Decode(bytes.NewReader(out)); err == nil {
			var buf bytes.Buffer
			if jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}) == nil {
				out = buf.Bytes()
			}
		}
	}
	a.coverID, a.coverJPEG = info.CoverID, out
	return out
}

func (a *Agent) airplayState(withCover bool) link.AirPlay {
	info := a.air.Info()
	ap := link.AirPlay{
		Active: info.Active, Playing: info.Playing && info.Active,
		Title: info.Title, Artist: info.Artist, Album: info.Album,
		CoverID: info.CoverID, Volume: max(info.Volume, 0), ClientName: info.Client,
	}
	if withCover && info.CoverID != "" {
		if j := a.toJPEG(info); len(j) > 0 {
			ap.CoverB64 = base64.StdEncoding.EncodeToString(j)
		}
	}
	return ap
}

// onAirPlay is called by the tracker on every change; events are coalesced to ~6/s and carry the
// cover only when it changed since the last event the hub got.
func (a *Agent) onAirPlay(info airplay.Info, coverChanged bool) {
	a.markDirty()
	if a.airPending.Swap(true) {
		return
	}
	time.AfterFunc(150*time.Millisecond, func() {
		a.airPending.Store(false)
		h := a.hub.Load()
		if h == nil {
			return
		}
		cur := a.air.Info()
		a.coverMu.Lock()
		withCover := cur.CoverID != "" && cur.CoverID != a.coverSent
		if withCover {
			a.coverSent = cur.CoverID
		}
		a.coverMu.Unlock()
		a.emitTo(h, link.EvAirPlay, a.airplayState(withCover))
	})
}

// sendAirPlayFull gives a freshly connected hub the current track including the cover.
func (a *Agent) sendAirPlayFull(h *hubConn) {
	ap := a.airplayState(true)
	a.coverMu.Lock()
	a.coverSent = ap.CoverID
	a.coverMu.Unlock()
	if ap.Active || ap.Title != "" {
		a.emitTo(h, link.EvAirPlay, ap)
	}
}
