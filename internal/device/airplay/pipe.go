package airplay

import (
	"context"
	"io"
	"os"
	"time"
)

// DefaultPipe is where shairport-sync writes its metadata.
const DefaultPipe = "/tmp/shairport-sync-metadata"

// ReadPipe keeps the metadata FIFO open (so shairport never blocks on a missing reader), parses
// it and feeds the tracker until ctx is cancelled. It reopens the FIFO when shairport restarts.
func ReadPipe(ctx context.Context, path string, t *Tracker, logf func(string, ...any)) {
	buf := make([]byte, 32<<10)
	for ctx.Err() == nil {
		f, err := os.OpenFile(path, os.O_RDONLY, 0) // blocks until a writer appears
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		go func() { <-ctx.Done(); f.Close() }()
		var p Parser
		for {
			n, err := f.Read(buf)
			for _, it := range p.Feed(buf[:n]) {
				t.Handle(it)
			}
			if err != nil {
				if err != io.EOF && logf != nil {
					logf("airplay metadata read: %v", err)
				}
				break
			}
		}
		f.Close()
		time.Sleep(500 * time.Millisecond)
	}
}
