package tailer

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type sink struct {
	mu    sync.Mutex
	lines []string
}

func (s *sink) add(b []byte) { s.mu.Lock(); s.lines = append(s.lines, string(b)); s.mu.Unlock() }
func (s *sink) get() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

func waitFor(t *testing.T, s *sink, n int) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if len(s.get()) >= n {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("want %d lines, got %v", n, s.get())
}

func appendTo(t *testing.T, p, data string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(data)
	f.Close()
}

func TestTailRotateTruncateResume(t *testing.T) {
	p := filepath.Join(t.TempDir(), "box.log")
	appendTo(t, p, "old1\nold2\n")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	s := &sink{}
	tl := New(p, 0, 0, s.add, log)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { tl.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)

	appendTo(t, p, "a\nb")   // partial line
	appendTo(t, p, "c\nd\n") // completes "bc"
	waitFor(t, s, 3)
	if g := s.get(); g[0] != "a" || g[1] != "bc" || g[2] != "d" {
		t.Fatalf("no history replay expected, got %v", g)
	}

	// rotate
	os.Rename(p, p+".1")
	appendTo(t, p, "r1\n")
	waitFor(t, s, 4)

	// truncate
	os.Truncate(p, 0)
	time.Sleep(100 * time.Millisecond)
	appendTo(t, p, "t1\n")
	waitFor(t, s, 5)

	cancel()
	<-done
	ino, off := tl.State()

	// resume: only lines written while we were down are delivered
	appendTo(t, p, "down1\n")
	s2 := &sink{}
	tl2 := New(p, ino, off, s2.add, log)
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { tl2.Run(ctx2); close(done2) }()
	waitFor(t, s2, 1)
	cancel2()
	<-done2
	if g := s2.get(); len(g) != 1 || g[0] != "down1" {
		t.Fatalf("resume got %v", g)
	}
}
