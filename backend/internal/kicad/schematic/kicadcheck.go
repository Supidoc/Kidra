package schematic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// ProcessLister returns the names of the running processes (executable base names).
type ProcessLister func(ctx context.Context) ([]string, error)

// kicadProcesses are the programs that can hold a project or schematic open. kicad-cli is
// not among them: it opens files only for one command, and the relinker runs it itself.
var kicadProcesses = map[string]bool{"kicad": true, "eeschema": true, "pcbnew": true}

// ErrKiCadRunning refuses a relink while a KiCad program runs.
var ErrKiCadRunning = errors.New("KiCad is running; close KiCad and try again")

// ErrStaleLock refuses a relink while a lock file is left without a running KiCad.
var ErrStaleLock = errors.New("KiCad left a lock file although it is not running; open the project in KiCad once and close it again, then try again")

// KiCadState is what CheckKiCad found.
type KiCadState struct {
	// Running lists the KiCad processes found.
	Running []string
	// Locks lists the KiCad lock files of the project and its schematics.
	Locks []string
}

// Err is nil when the relinker may write. A running KiCad refuses (its lock files name
// only user and host, so a lock can't tell whether this KiCad holds it); a lock without a
// running KiCad refuses with the open-and-close hint.
func (s KiCadState) Err() error {
	if len(s.Running) > 0 {
		return fmt.Errorf("%w (found %s)", ErrKiCadRunning, strings.Join(s.Running, ", "))
	}
	if len(s.Locks) > 0 {
		return fmt.Errorf("%w (%s)", ErrStaleLock, strings.Join(s.Locks, ", "))
	}
	return nil
}

// LockFile is the lock KiCad writes beside a file it has open: ~<name>.lck.
func LockFile(path string) string {
	return filepath.Join(filepath.Dir(path), "~"+filepath.Base(path)+".lck")
}

// CheckKiCad looks for running KiCad programs (through list; SystemProcesses when nil)
// and for lock files of the project file and the given schematic files.
func CheckKiCad(ctx context.Context, projectFile string, schematics []string, list ProcessLister) (KiCadState, error) {
	if list == nil {
		list = SystemProcesses
	}
	names, err := list(ctx)
	if err != nil {
		return KiCadState{}, fmt.Errorf("listing processes: %w", err)
	}
	state := KiCadState{}
	seen := map[string]bool{}
	for _, name := range names {
		base := strings.ToLower(filepath.Base(strings.TrimSpace(name)))
		base = strings.TrimSuffix(base, ".exe")
		if kicadProcesses[base] && !seen[base] {
			seen[base] = true
			state.Running = append(state.Running, base)
		}
	}
	sort.Strings(state.Running)
	for _, path := range append([]string{projectFile}, schematics...) {
		if path == "" {
			continue
		}
		lock := LockFile(path)
		if _, err := os.Stat(lock); err == nil {
			state.Locks = append(state.Locks, lock)
		}
	}
	return state, nil
}

// SystemProcesses lists the running processes: /proc on Linux, ps on macOS and other
// Unix systems, tasklist on Windows.
func SystemProcesses(ctx context.Context) ([]string, error) {
	switch runtime.GOOS {
	case "linux":
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return nil, err
		}
		var names []string
		for _, entry := range entries {
			if !entry.IsDir() || strings.Trim(entry.Name(), "0123456789") != "" {
				continue
			}
			comm, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "comm"))
			if err != nil {
				continue // the process ended meanwhile
			}
			names = append(names, strings.TrimSpace(string(comm)))
		}
		return names, nil
	case "windows":
		out, err := exec.CommandContext(ctx, "tasklist", "/fo", "csv", "/nh").Output()
		if err != nil {
			return nil, err
		}
		var names []string
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, `"`) {
				if end := strings.Index(line[1:], `"`); end >= 0 {
					names = append(names, line[1:1+end])
				}
			}
		}
		return names, nil
	default:
		out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "comm=").Output()
		if err != nil {
			return nil, err
		}
		var names []string
		for _, line := range bytes.Split(out, []byte("\n")) {
			if name := strings.TrimSpace(string(line)); name != "" {
				names = append(names, name)
			}
		}
		return names, nil
	}
}
