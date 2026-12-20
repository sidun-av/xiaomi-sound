package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// opStats tracks one kind of operation (stt or tts) for /healthz.
type opStats struct {
	mu         sync.Mutex
	requests   int64
	errors     int64
	lastOK     time.Time
	lastErrAt  time.Time
	lastErr    string
	lastFirst  time.Duration // time to first result (STT: full latency; TTS: first audio chunk)
	lastTotal  time.Duration
	lastFailed bool
}

func (s *opStats) record(first, total time.Duration, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	if err != nil {
		s.errors++
		s.lastErrAt = time.Now()
		s.lastErr = err.Error()
		s.lastFailed = true
		return
	}
	s.lastOK = time.Now()
	s.lastFirst, s.lastTotal = first, total
	s.lastFailed = false
}

func ts(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

func (s *opStats) snapshot(configured bool) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]any{
		"configured": configured,
		"requests":   s.requests,
		"errors":     s.errors,
		"last_ok":    ts(s.lastOK),
	}
	if !s.lastOK.IsZero() {
		out["last_first_ms"] = s.lastFirst.Milliseconds()
		out["last_total_ms"] = s.lastTotal.Milliseconds()
	}
	if s.lastErr != "" {
		out["last_error"] = map[string]any{"at": ts(s.lastErrAt), "message": s.lastErr}
	}
	return out
}

func (s *opStats) failing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastFailed
}

// healthHandler serves /healthz: HTTP 200 whenever the process is up; the body
// says "degraded" if the most recent request to a backend failed (or the STT
// key is missing), so a monitor can alert without restarting the container.
func (h *Handler) healthHandler(started time.Time, conns func() int) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		sttOK := h.stt.Configured()
		degraded := !sttOK || h.sttStats.failing() || h.ttsStats.failing()
		status := "ok"
		if degraded {
			status = "degraded"
		}
		body := map[string]any{
			"status":      status,
			"version":     h.version,
			"uptime_s":    int64(time.Since(started).Seconds()),
			"connections": conns(),
			"stt":         h.sttStats.snapshot(sttOK),
			"tts":         h.ttsStats.snapshot(true),
		}
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(body)
	})
	return mux
}

// serveHealth runs the health HTTP server until ctx is done.
func serveHealth(ctx context.Context, addr string, handler http.Handler) (net.Addr, <-chan error, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 1)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	go func() {
		err := srv.Serve(l)
		if err == http.ErrServerClosed {
			err = nil
		}
		errc <- err
	}()
	return l.Addr(), errc, nil
}

// healthcheck implements `voicebridge -healthcheck` for container HEALTHCHECKs
// (the distroless image has no curl): exit 0 iff /healthz answers 200.
func healthcheck(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", resp.Status)
	}
	return nil
}
