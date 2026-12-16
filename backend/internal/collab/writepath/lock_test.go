package writepath

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestLockHelper is the process that is killed while holding the lock (UT-112).
func TestLockHelper(t *testing.T) {
	name := os.Getenv("WRITEPATH_LOCK_HELPER")
	if name == "" {
		t.Skip("helper process only")
	}
	if _, err := acquireLock(context.Background(), name); err != nil {
		os.Exit(2)
	}
	os.Stdout.WriteString("locked\n")
	time.Sleep(time.Minute)
	os.Exit(0)
}

// UT-112: an agent killed while holding the lock; then two agents start writes at the
// same time.
func TestUT112Lock(t *testing.T) {
	name := filepath.Join(t.TempDir(), "kidra", "lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelper$")
	cmd.Env = append(os.Environ(), "WRITEPATH_LOCK_HELPER="+name)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "locked\n" {
		t.Fatalf("helper: %q %v", line, err)
	}
	// Held by the helper: not available.
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	if _, err := acquireLock(short, name); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock not held by helper: %v", err)
	}
	cancel()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()

	// Free at once after the kill.
	start := time.Now()
	quick, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	first, err := acquireLock(quick, name)
	if err != nil {
		t.Fatalf("lock not free after kill: %v", err)
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("took %s", time.Since(start))
	}
	first.release()

	// Two at the same time: exactly one gets it, the other waits for the release.
	var mu sync.Mutex
	holders, maxHolders := 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := acquireLock(context.Background(), name)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			holders++
			if holders > maxHolders {
				maxHolders = holders
			}
			mu.Unlock()
			time.Sleep(150 * time.Millisecond)
			mu.Lock()
			holders--
			mu.Unlock()
			l.release()
		}()
	}
	wg.Wait()
	if maxHolders != 1 {
		t.Fatalf("%d holders at once", maxHolders)
	}
}

// Two writes on one worktree run one after the other: the second sees the first's
// commit and is refused for the stale head.
func TestConcurrentWritesSerialised(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = (&Writer{Instance: "inst-1"}).Write(ctx, agentRequest(dir, h))
		}(i)
	}
	wg.Wait()
	ok, ref := 0, 0
	for _, err := range errs {
		var r *RefusedError
		switch {
		case err == nil:
			ok++
		case errors.As(err, &r):
			ref++
		default:
			t.Fatalf("unexpected %v", err)
		}
	}
	if ok != 1 || ref != 1 {
		t.Fatalf("ok %d refused %d", ok, ref)
	}
	assertAgentDone(t, dir, h)
}
