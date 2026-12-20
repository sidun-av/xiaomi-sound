package audio

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ALSA control names created by the softvol plugins of /data/spkd/asound.conf.
const (
	CtlMaster = "spk_master" // master volume, applied last before dmix (value 0 = mute, 1..255 = -60..0 dB)
	CtlPre    = "spk_pre"    // EQ headroom pre-amp (1..61 = -30..0 dB, 0.5 dB steps; 0 = mute!)
	CtlDuck   = "spk_duck"   // ducking of non-spkd sources (1..81 = -40..0 dB; 0 = mute!)
)

// Mixer sets ALSA controls through one persistent `amixer -s` process (cheap, serialised) and
// reads them with one-shot `amixer cget`.
type Mixer struct {
	Card string

	mu  sync.Mutex
	cmd *exec.Cmd
	in  io.WriteCloser
}

func NewMixer() *Mixer { return &Mixer{Card: "0"} }

func (m *Mixer) start() error {
	cmd := exec.Command("amixer", "-c", m.Card, "-s", "-q")
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	m.cmd, m.in = cmd, in
	go func() { cmd.Wait() }() // reap
	return nil
}

// Set writes an integer control (both channels).
func (m *Mixer) Set(name string, v int) error {
	line := fmt.Sprintf("cset name='%s' %d,%d\n", name, v, v)
	m.mu.Lock()
	defer m.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if m.in == nil {
			if err := m.start(); err != nil {
				return err
			}
		}
		if _, err := io.WriteString(m.in, line); err == nil {
			return nil
		}
		m.in.Close()
		m.in, m.cmd = nil, nil
	}
	return fmt.Errorf("amixer: cannot write control %s", name)
}

// Get reads the first channel of an integer control.
func (m *Mixer) Get(name string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "amixer", "-c", m.Card, "cget", "name="+name).Output()
	if err != nil {
		return 0, fmt.Errorf("amixer cget %s: %w", name, err)
	}
	for _, l := range bytes.Split(out, []byte("\n")) {
		s := strings.TrimSpace(string(l))
		if strings.HasPrefix(s, ": values=") {
			f := strings.Split(strings.TrimPrefix(s, ": values="), ",")
			return strconv.Atoi(strings.TrimSpace(f[0]))
		}
	}
	return 0, fmt.Errorf("amixer cget %s: no values in output", name)
}

func (m *Mixer) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.in != nil {
		m.in.Close()
		m.in = nil
	}
}

// EnsureControls opens the softvol chains once so that their user controls exist in the card
// (alsa-lib creates them when a pcm is opened). It never plays anything: aplay opens the pcm, reads
// zero bytes from /dev/null and exits (its non-zero exit status is expected and ignored). The caller
// verifies the result with Mixer.Get.
func EnsureControls(env []string, pcms ...string) {
	for _, p := range pcms {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, "aplay", "-q", "-D", p, "-t", "raw", "-f", "S16_LE", "-r", "48000", "-c", "2", "/dev/null")
		cmd.Env = env
		cmd.Run()
		cancel()
	}
}
