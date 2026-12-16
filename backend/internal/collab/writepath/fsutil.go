package writepath

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// renameTimeout bounds the retries of a rename blocked by another program (Windows:
// a file open without share-delete in KiCad, a virus scanner or an indexer).
const renameTimeout = 5 * time.Second

// writeFileSync writes data to a new file and syncs it to disk.
func writeFileSync(name string, data []byte, exec bool) error {
	perm := os.FileMode(0o644)
	if exec {
		perm = 0o755
	}
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chmod(name, perm) // exact mode, whatever the umask
}

// renameRetry renames src over dst, retrying with backoff while another program holds
// dst (only ever on Windows) for up to renameTimeout.
func renameRetry(src, dst string) error {
	deadline := time.Now().Add(renameTimeout)
	wait := 10 * time.Millisecond
	for {
		err := os.Rename(src, dst)
		if err == nil || !renameRetryable(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(wait)
		if wait < 500*time.Millisecond {
			wait *= 2
		}
	}
}

// moveFile renames src over dst. When they lie on different file systems (a linked
// worktree whose git dir is elsewhere), src is first copied to spill, a temp file
// beside dst, which is then renamed.
func moveFile(src, dst, spill string) error {
	err := renameRetry(src, dst)
	if err == nil || !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if err := copyFileSync(src, spill); err != nil {
		_ = os.Remove(spill)
		return err
	}
	if err := renameRetry(spill, dst); err != nil {
		_ = os.Remove(spill)
		return err
	}
	return os.Remove(src)
}

func copyFileSync(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, fi.Mode().Perm())
}

// WriteFileAtomic replaces the file at name by an atomic rename of a synced temp file
// in the same folder, in any git state and without a journal. It is for the writes
// outside the journal: kidra project generate and fetched local files.
func WriteFileAtomic(name string, data []byte, exec bool) error {
	dir := filepath.Dir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".kidra-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	f.Close()
	if err := writeFileSync(tmp, data, exec); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := renameRetry(tmp, name); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}
