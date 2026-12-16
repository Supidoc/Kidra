//go:build unix

package dataform

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"kidra/internal/collab/partfile"
)

// A FIFO in place of footprint.kicad_mod is reported and never opened: Validate doesn't
// block.
func TestFIFOFootprintDoesNotBlock(t *testing.T) {
	dir := writeFolder(t, testPart(), nil)
	footprint := filepath.Join(dir, partfile.FootprintFileName)
	if err := os.Remove(footprint); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(footprint, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	part, err := partfile.Decode(mustRead(t, filepath.Join(dir, partfile.FileName)))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []partfile.Problem, 1)
	go func() { done <- Validate(part, dir) }()
	select {
	case problems := <-done:
		if !partfile.HasCode(problems, partfile.CodeNotRegularFile) {
			t.Errorf("problems %v; want %s", problems, partfile.CodeNotRegularFile)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Validate blocked on the FIFO")
	}
}
