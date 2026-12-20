package agent

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/sidun-av/xiaomi-sound/internal/device/audio"
	"github.com/sidun-av/xiaomi-sound/internal/device/eq"
	"github.com/sidun-av/xiaomi-sound/internal/device/sys"
	"github.com/sidun-av/xiaomi-sound/internal/link"
)

// effectiveLevel is the master level actually applied (night cap, mute).
func (a *Agent) effectiveLevel() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.set.Muted {
		return 0
	}
	l := a.set.Volume
	if a.night && a.set.NightVolumeMax > 0 && l > a.set.NightVolumeMax {
		l = a.set.NightVolumeMax
	}
	return l
}

// masterTarget is the master control value for the current settings.
func (a *Agent) masterTarget() int { return audio.MasterCtlValue(a.effectiveLevel()) }

func (a *Agent) applyMaster() {
	if a.ampHold.Load() {
		return
	}
	a.master.To(a.masterTarget())
	a.writeMasterCtl()
}

// writeMasterCtl records the control value for the boot script (prep-audio.sh), which sets it
// before AirPlay starts so a freshly created softvol control never plays at 0 dB.
func (a *Agent) writeMasterCtl() {
	v := a.masterTarget()
	if v == a.lastMasterCtl {
		return // volume buttons repeat: don't rewrite the same value to flash
	}
	if atomicWrite(MasterCtl, []byte(strconv.Itoa(v)+"\n")) == nil {
		a.lastMasterCtl = v
	}
}

// SetVolume sets the master level 0..100. unmute also clears the mute flag.
func (a *Agent) SetVolume(level int, unmute bool) {
	if level < 0 {
		level = 0
	}
	if level > 100 {
		level = 100
	}
	a.mu.Lock()
	a.set.Volume = level
	if unmute && level > 0 {
		a.set.Muted = false
	}
	a.mu.Unlock()
	a.applyMaster()
	a.leds.ShowVolume(level)
	a.store.Save()
	a.markDirty()
}

func (a *Agent) SetMute(on bool) {
	a.mu.Lock()
	a.set.Muted = on
	a.mu.Unlock()
	a.applyMaster()
	a.store.Save()
	a.markDirty()
}

func (a *Agent) volumeStep() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.set.VolumeStep > 0 {
		return a.set.VolumeStep
	}
	return 5
}

// ---------------------------------------------------------------- EQ

// applyEq writes the band gains to the equaliser file and adjusts the pre-amp headroom.
func (a *Agent) applyEq(bands []float64) error {
	var user [eq.Bands]float64
	copy(user[:], bands)
	raw := eq.Compensate(user)
	if err := a.eqf.Set(raw); err != nil {
		return err
	}
	// A boost can push peaks past full scale: give up exactly the predicted headroom before the EQ.
	a.pre.To(audio.PreCtlValue(-eq.PeakBoost(raw)))
	return nil
}

func (a *Agent) SetEq(bands []float64) error {
	v, err := eq.Validate(bands)
	if err != nil {
		return err
	}
	if err := a.applyEq(v[:]); err != nil {
		return err
	}
	a.mu.Lock()
	a.set.Eq = append([]float64(nil), v[:]...)
	a.mu.Unlock()
	a.store.Save()
	a.markDirty()
	return nil
}

// ---------------------------------------------------------------- amplifier preset

const dspIndex = "/sys/bus/i2c/devices/4-002c/dsp_config_index"

// SetAmpPreset switches the ACM8625P DSP preset through the vendor service (which also persists it
// in /data/etc/sound.cfg), fading the master down around the switch so the reload does not pop.
func (a *Agent) SetAmpPreset(idx int) error {
	if idx < 0 || idx >= len(AmpPresets) {
		return fmt.Errorf("amp.preset: index %d out of range 0..%d", idx, len(AmpPresets)-1)
	}
	a.ampMu.Lock()
	defer a.ampMu.Unlock()
	if readAmpPreset() == idx {
		return nil
	}
	a.ampHold.Store(true)
	defer func() {
		a.ampHold.Store(false)
		a.applyMaster()
		a.markDirty()
	}()
	if a.effectiveLevel() > 0 {
		a.master.To(0)
		time.Sleep(200 * time.Millisecond)
	}
	_, err := sys.Ubus("sound_effect", "set_effect_status", map[string]int{"effect": idx})
	if err != nil || readAmpPreset() != idx { // fall back to the kernel interface directly
		if werr := os.WriteFile(dspIndex, []byte(strconv.Itoa(idx)), 0o644); werr != nil && err != nil {
			return fmt.Errorf("amp.preset: %v / %v", err, werr)
		}
	}
	time.Sleep(120 * time.Millisecond)
	if got := readAmpPreset(); got != idx {
		return fmt.Errorf("amp.preset: driver reports %d after switching to %d", got, idx)
	}
	return nil
}

// ---------------------------------------------------------------- ducking

func (a *Agent) duckFactor() float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.set.DuckFactor > 0 && a.set.DuckFactor < 1 {
		return a.set.DuckFactor
	}
	return 0.3
}

// onDuckChange is called by the player when ducking streams start/stop.
func (a *Agent) onDuckChange(on bool) {
	a.mu.Lock()
	if a.duckTimer != nil {
		a.duckTimer.Stop()
		a.duckTimer = nil
	}
	if on {
		a.duckOn = true
		a.mu.Unlock()
		a.duck.To(audio.DuckCtlValue(a.duckFactor()))
		return
	}
	// restore a moment after the last announcement so back-to-back replies do not pump the music
	a.duckTimer = time.AfterFunc(400*time.Millisecond, func() {
		a.mu.Lock()
		a.duckOn = false
		a.duckTimer = nil
		a.mu.Unlock()
		a.duck.To(audio.DuckCtlValue(1))
	})
	a.mu.Unlock()
}

func (a *Agent) onPlayDone(id string) {
	a.emit(link.EvPlayDone, link.PlayArgs{StreamID: id})
}
