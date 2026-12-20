// spkd is the on-device agent of the Xiaomi Smart Speaker Pro (OH2P): microphones, playback,
// volume, EQ, LEDs, buttons, AirPlay metadata and IR, served to the hub over a WebSocket.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // the speaker has no zoneinfo for the configured time zone

	"github.com/sidun-av/xiaomi-sound/internal/device/agent"
)

// rotatingLog appends to a file and rotates it to <file>.1 when it passes max bytes.
type rotatingLog struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func (r *rotatingLog) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return len(p), nil // never fail the daemon over logging
		}
		st, _ := f.Stat()
		r.f, r.size = f, st.Size()
	}
	if r.size+int64(len(p)) > r.max {
		r.f.Close()
		os.Rename(r.path, r.path+".1")
		f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			r.f = nil
			return len(p), nil
		}
		r.f, r.size = f, 0
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func main() {
	addr := flag.String("addr", "", "listen address (default :8770)")
	verbose := flag.Bool("v", false, "also log to stderr")
	keepLedd := flag.Bool("keep-ledd", false, "do not stop the vendor LED daemon and touchpad service")
	noHW := flag.Bool("nohw", false, "do not touch hardware (development)")
	logPath := flag.String("log", agent.LogFile, "log file")
	version := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *version {
		fmt.Println(agent.Version)
		return
	}
	// small heap: the speaker has 247 MB shared with the vendor stack
	debug.SetGCPercent(40)
	debug.SetMemoryLimit(14 << 20)

	var w io.Writer = &rotatingLog{path: *logPath, max: 1 << 20}
	if *verbose {
		w = io.MultiWriter(w, os.Stderr)
	}
	lg := log.New(w, "", log.LstdFlags|log.Lmicroseconds)
	a := agent.New(agent.Options{Addr: *addr, KeepLedd: *keepLedd, NoHardware: *noHW, Logf: lg.Printf})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	lg.Printf("spkd %s starting", agent.Version)
	if err := a.Run(ctx); err != nil {
		lg.Printf("spkd exited: %v", err)
		time.Sleep(200 * time.Millisecond)
		os.Exit(1)
	}
	lg.Printf("spkd stopped")
}
