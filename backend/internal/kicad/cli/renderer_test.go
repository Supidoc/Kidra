package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPickRenderedSvg(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"OpAmp_unit2.svg", "OpAmp_unit1.svg", "notes.txt"} {
		_ = os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644)
	}
	got, err := pickRenderedSvg(dir)
	if err != nil || filepath.Base(got) != "OpAmp_unit1.svg" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := pickRenderedSvg(t.TempDir()); err == nil {
		t.Error("expected error for empty dir")
	}
}
