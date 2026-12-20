package agent

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestFollowLogAppendRotateTruncate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "messages")
	if err := os.WriteFile(p, []byte("old line before start\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go followLog(ctx, p, 10*time.Millisecond, func(s string) { mu.Lock(); got = append(got, s); mu.Unlock() })
	time.Sleep(50 * time.Millisecond)
	appendTo := func(s string) {
		f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
		f.WriteString(s)
		f.Close()
	}
	appendTo("a\nb")
	time.Sleep(50 * time.Millisecond)
	appendTo("c\n")
	time.Sleep(50 * time.Millisecond)
	os.Rename(p, p+".1") // rotation: new file
	os.WriteFile(p, []byte("d\n"), 0o644)
	time.Sleep(50 * time.Millisecond)
	os.WriteFile(p, []byte("e\n"), 0o644) // truncate in place, smaller than before? same size: append more
	appendTo("f\n")
	time.Sleep(80 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	want := []string{"a", "bc", "d"}
	if len(got) < 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("got %q", got)
	}
}

func TestBTVolumeLine(t *testing.T) {
	m := btVolumeLine.FindStringSubmatch("Dec 20 04:25:09.776343 OH2P mediaplayer[1682]: mi set volume, volume:56, media:a2dp, beep:0, lednum:12, tts:0")
	if m == nil || m[1] != "56" {
		t.Fatalf("no match: %v", m)
	}
	if btVolumeLine.MatchString("OH2P mediaplayer[1682]: mi set volume, volume:56, media:mediaplayer, beep:0") {
		t.Fatal("only a2dp volume moves the master")
	}
}
