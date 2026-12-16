package writepath

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// processStart is recorded in the lock file for diagnostics.
var processStart = time.Now()

// fileLock is the worktree's write lock, an operating-system lock on
// <git dir>/kidra/lock. The system releases it when the process ends, also on a
// crash or kill, so a stale lock never has to be taken over.
type fileLock struct{ f *os.File }

func acquireLock(ctx context.Context, name string) (*fileLock, error) {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	wait := 5 * time.Millisecond
	for {
		ok, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", name, err)
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("waiting for write lock %s: %w", name, ctx.Err())
		case <-time.After(wait):
		}
		if wait < 100*time.Millisecond {
			wait *= 2
		}
	}
	// Diagnostics only; the lock itself is what counts.
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(fmt.Sprintf("pid %d started %s\n", os.Getpid(), processStart.UTC().Format(time.RFC3339))), 0)
	}
	return &fileLock{f: f}, nil
}

func (l *fileLock) release() {
	_ = unlock(l.f)
	_ = l.f.Close()
}
