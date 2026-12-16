//go:build unix

package partfile

import (
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO in place of symbol.kicad_sym is reported, never opened (opening would block).
func TestValidateDoesNotOpenFIFO(t *testing.T) {
	dir := fixtureCopy(t, fixtureID)
	symbol := filepath.Join(dir, SymbolFileName)
	symlink(t, "/nonexistent", symbol) // remove the copied file
	if err := syscall.Unlink(symbol); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(symbol, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Read(dir)
		done <- err
	}()
	select {
	case err := <-done:
		var problemsErr *ProblemsError
		if !errors.As(err, &problemsErr) || !HasCode(problemsErr.Problems, CodeNotRegularFile) {
			t.Errorf("Read = %v; want %s", err, CodeNotRegularFile)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Read blocked on the FIFO")
	}
	if _, err := ReadRegular(symbol, MaxSymbolSize); !errors.Is(err, ErrNotRegular) {
		t.Errorf("ReadRegular = %v; want ErrNotRegular", err)
	}
}
