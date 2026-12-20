package audio

import (
	"context"
	"math"
	"sync"
	"time"
)

// Master volume curve. The user-visible level is 0..100; the master softvol control spans
// -60..0 dB in 255 steps (see device/spkd/asound.conf). The curve dB(L) = -60 * (1 - L/100)^1.6 is a
// close match to the stock Xiaomi volume table (about -19 dB at 52, -6 dB at 76, 0 dB at 100) while
// giving finer steps at the quiet end than a straight line in dB would.
const (
	masterMinDB = -60.0
	masterSteps = 255 // ctl values 1..255 (0 is mute)
	curveExp    = 1.6
	preMinDB    = -30.0
	preSteps    = 60
	duckMinDB   = -40.0
	duckSteps   = 81
)

// MasterDB converts a 0..100 level to dB; level 0 is -Inf.
func MasterDB(level int) float64 {
	if level <= 0 {
		return math.Inf(-1)
	}
	if level >= 100 {
		return 0
	}
	return masterMinDB * math.Pow(1-float64(level)/100, curveExp)
}

// MasterCtlValue is the master control value (0 = mute) for a level 0..100. The softvol control
// is linear in dB: value v (1..255) is v*60/255 - 60 dB (measured, docs/device-notes.md).
func MasterCtlValue(level int) int {
	if level <= 0 {
		return 0
	}
	v := int(math.Round((MasterDB(level) - masterMinDB) / -masterMinDB * masterSteps))
	return min(max(v, 1), masterSteps)
}

// PreCtlValue returns the EQ headroom pre-amp control value for an attenuation in dB (<= 0).
// The pre-amp softvol has values 0..60: 0 is mute, v >= 1 is v*0.5 - 30 dB (60 = 0 dB); we never
// ask for mute here, the floor is -29.5 dB.
func PreCtlValue(db float64) int {
	db = math.Min(math.Max(db, preMinDB), 0)
	return max(int(math.Round((db-preMinDB)/-preMinDB*preSteps)), 1)
}

// DuckCtlValue returns the duck control value for an amplitude factor in (0,1]. The control has
// values 0..81 (0 = mute, v >= 1 is v*40/81 - 40 dB); the floor here is -39.5 dB, never mute.
func DuckCtlValue(factor float64) int {
	if factor >= 1 {
		return duckSteps
	}
	db := math.Max(20*math.Log10(math.Max(factor, 0.001)), duckMinDB)
	return max(int(math.Round((db-duckMinDB)/-duckMinDB*duckSteps)), 1)
}

// Ramper moves one ALSA control towards a target value in small steps so changes do not click.
type Ramper struct {
	mixer *Mixer
	ctl   string
	up    int           // max increase per tick
	down  int           // max decrease per tick
	tick  time.Duration // tick period

	mu     sync.Mutex
	cur    int
	target int
	known  bool
	wake   chan struct{}
}

// NewRamper creates a ramper; Run must be started by the caller. up/down are the largest control
// steps per tick when raising/lowering the value.
func NewRamper(m *Mixer, ctl string, up, down int, tick time.Duration) *Ramper {
	return &Ramper{mixer: m, ctl: ctl, up: up, down: down, tick: tick, wake: make(chan struct{}, 1)}
}

// Jump sets the value immediately (also tells the ramper what the hardware currently holds).
func (r *Ramper) Jump(v int) error {
	r.mu.Lock()
	r.cur, r.target, r.known = v, v, true
	r.mu.Unlock()
	return r.mixer.Set(r.ctl, v)
}

// To starts a ramp to v.
func (r *Ramper) To(v int) {
	r.mu.Lock()
	r.target = v
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Value returns the target value.
func (r *Ramper) Value() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.target
}

// Run applies pending ramps until ctx is cancelled.
func (r *Ramper) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		}
		for {
			r.mu.Lock()
			if !r.known {
				r.cur, r.known = r.target, true
				cur := r.cur
				r.mu.Unlock()
				r.mixer.Set(r.ctl, cur)
				break
			}
			if r.cur == r.target {
				r.mu.Unlock()
				break
			}
			d := r.target - r.cur
			if d > r.up {
				d = r.up
			} else if d < -r.down {
				d = -r.down
			}
			r.cur += d
			cur := r.cur
			r.mu.Unlock()
			r.mixer.Set(r.ctl, cur)
			select {
			case <-ctx.Done():
				return
			case <-time.After(r.tick):
			}
		}
	}
}
