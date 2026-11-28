// Package tailer follows a log file across appends, rotation and truncation,
// and can resume from a saved (inode, offset) position.
package tailer

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	readBuf    = 64 << 10
	maxPending = 1 << 20
	pollEvery  = 2 * time.Second
)

type Tailer struct {
	path   string
	handle func(line []byte)
	log    *slog.Logger

	mu    sync.Mutex
	inode uint64
	off   int64 // offset just after the last complete line handled
}

// New creates a tailer. inode/off is the saved position (inode 0 = none:
// start at the current end of file).
func New(path string, inode uint64, off int64, handle func([]byte), log *slog.Logger) *Tailer {
	return &Tailer{path: path, handle: handle, log: log, inode: inode, off: off}
}

// State returns the position that is safe to resume from.
func (t *Tailer) State() (uint64, int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.inode, t.off
}

func (t *Tailer) setState(inode uint64, off int64) {
	t.mu.Lock()
	t.inode, t.off = inode, off
	t.mu.Unlock()
}

func inodeOf(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ino
	}
	return 0
}

// Run blocks until ctx is cancelled.
func (t *Tailer) Run(ctx context.Context) error {
	wake := make(chan struct{}, 1)
	if w, err := fsnotify.NewWatcher(); err == nil {
		defer w.Close()
		if err := w.Add(filepath.Dir(t.path)); err != nil {
			t.log.Warn("inotify watch failed, polling only", "err", err)
		} else {
			go func() {
				for {
					select {
					case _, ok := <-w.Events:
						if !ok {
							return
						}
						select {
						case wake <- struct{}{}:
						default:
						}
					case _, ok := <-w.Errors:
						if !ok {
							return
						}
					case <-ctx.Done():
						return
					}
				}
			}()
		}
	}

	var (
		f       *os.File
		pending []byte
		buf     = make([]byte, readBuf)
		first   = true // first open honours the saved position; later opens start at 0
	)
	defer func() {
		if f != nil {
			f.Close()
		}
	}()

	ticker := time.NewTicker(pollEvery)
	defer ticker.Stop()

	for {
		if f == nil {
			nf, err := os.Open(t.path)
			if err != nil {
				if !t.sleep(ctx, ticker, wake) {
					return nil
				}
				continue
			}
			fi, err := nf.Stat()
			if err != nil {
				nf.Close()
				continue
			}
			ino := inodeOf(fi)
			var start int64
			switch {
			case first:
				savedIno, savedOff := t.State()
				switch {
				case savedIno == 0:
					start = fi.Size() // no state: do not replay history
				case savedIno == ino && savedOff <= fi.Size():
					start = savedOff
				}
			}
			first = false
			if _, err := nf.Seek(start, io.SeekStart); err != nil {
				nf.Close()
				continue
			}
			f, pending = nf, pending[:0]
			t.setState(ino, start)
			t.log.Info("tailing", "file", t.path, "inode", ino, "offset", start)
		}

		// drain
		for {
			n, err := f.Read(buf)
			if n > 0 {
				pending = append(pending, buf[:n]...)
				consumed := 0
				for {
					nl := bytes.IndexByte(pending[consumed:], '\n')
					if nl < 0 {
						break
					}
					line := pending[consumed : consumed+nl]
					if len(line) > 0 && line[len(line)-1] == '\r' {
						line = line[:len(line)-1]
					}
					t.handle(line)
					consumed += nl + 1
				}
				if consumed > 0 {
					pending = append(pending[:0], pending[consumed:]...)
					ino, off := t.State()
					t.setState(ino, off+int64(consumed))
				}
				if len(pending) > maxPending { // pathological line: drop it
					ino, off := t.State()
					t.setState(ino, off+int64(len(pending)))
					pending = pending[:0]
				}
			}
			if err != nil || n == 0 {
				break
			}
		}

		// rotation / truncation checks
		if pfi, err := os.Stat(t.path); err == nil {
			curIno, curOff := t.State()
			if inodeOf(pfi) != curIno {
				f.Close()
				f = nil
				t.log.Info("log rotated", "file", t.path)
				continue
			}
			if pfi.Size() < curOff {
				t.log.Info("log truncated", "file", t.path)
				f.Seek(0, io.SeekStart)
				pending = pending[:0]
				t.setState(curIno, 0)
				continue
			}
		}

		if !t.sleep(ctx, ticker, wake) {
			return nil
		}
	}
}

func (t *Tailer) sleep(ctx context.Context, tk *time.Ticker, wake <-chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case <-tk.C:
	case <-wake:
	}
	return true
}
