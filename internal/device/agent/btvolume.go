package agent

import (
	"bufio"
	"context"
	"io"
	"os"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

// Bluetooth volume = the speaker's volume, as on the stock firmware.
//
// A sender with AVRCP absolute volume (a Bluetooth source's remote) reaches the vendor mediaplayer
// (mibt -> mediaplayer), which logs `mi set volume, volume:N, media:a2dp` (N = 0..100). mediaplayer
// sends no ubus event and writes its stock softvol "mysoftvol" only while it plays itself, and
// polling it over ubus writes several syslog lines per call. So spkd follows the syslog file, which
// lives on tmpfs (reading it costs no flash writes), and makes N the master volume: the remote moves
// the one volume that the buttons and the panel move too.

const syslogFile = "/var/log/messages"

var btVolumeLine = regexp.MustCompile(`mediaplayer\[\d+\]: mi set volume, volume:(\d+), media:a2dp`)

// btVolumeSettle coalesces a remote held down (one line per step) into a few master changes, so the
// master.ctl/state.json writes stay few.
const btVolumeSettle = 200 * time.Millisecond

func (a *Agent) btVolumeLoop(ctx context.Context) {
	levels := make(chan int, 16)
	go a.applyBTVolume(ctx, levels)
	followLog(ctx, syslogFile, 300*time.Millisecond, func(line string) {
		if m := btVolumeLine.FindStringSubmatch(line); m != nil {
			if v, err := strconv.Atoi(m[1]); err == nil && v >= 0 && v <= 100 {
				select {
				case levels <- v:
				default:
				}
			}
		}
	})
}

func (a *Agent) applyBTVolume(ctx context.Context, levels <-chan int) {
	var t *time.Timer
	var tc <-chan time.Time
	last := -1
	for {
		select {
		case <-ctx.Done():
			return
		case v := <-levels:
			last = v
			if t == nil {
				t = time.NewTimer(btVolumeSettle)
				tc = t.C
			}
		case <-tc:
			t, tc = nil, nil
			a.mu.Lock()
			same := a.set.Volume == last && !a.set.Muted
			a.mu.Unlock()
			if !same {
				a.SetVolume(last, true)
			}
		}
	}
}

// followLog calls fn for every line appended to path from now on (like `tail -F`): it survives the
// file being rotated (new inode) or truncated, and polls with a plain stat, no process spawned.
func followLog(ctx context.Context, path string, every time.Duration, fn func(string)) {
	var f *os.File
	var ino uint64
	var off int64
	var r *bufio.Reader
	open := func(fromEnd bool) {
		if f != nil {
			f.Close()
			f = nil
		}
		nf, err := os.Open(path)
		if err != nil {
			return
		}
		st, err := nf.Stat()
		if err != nil {
			nf.Close()
			return
		}
		off = 0
		if fromEnd {
			off = st.Size()
		}
		if _, err := nf.Seek(off, io.SeekStart); err != nil {
			nf.Close()
			return
		}
		f, r = nf, bufio.NewReader(nf)
		if s, ok := st.Sys().(*syscall.Stat_t); ok {
			ino = uint64(s.Ino)
		}
	}
	open(true)
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	partial := ""
	for ctx.Err() == nil {
		if f != nil {
			for {
				s, err := r.ReadString('\n')
				off += int64(len(s))
				if err != nil {
					partial += s
					break
				}
				fn(partial + s[:len(s)-1])
				partial = ""
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		st, err := os.Stat(path)
		switch {
		case err != nil:
			continue
		case f == nil:
			open(false)
		default:
			if s, ok := st.Sys().(*syscall.Stat_t); ok && uint64(s.Ino) != ino {
				open(false) // rotated: the new file is read from its start
				partial = ""
			} else if st.Size() < off {
				open(false) // truncated
				partial = ""
			}
		}
	}
}
