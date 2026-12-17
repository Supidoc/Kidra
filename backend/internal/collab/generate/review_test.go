package generate_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"kidra/internal/collab/generate"
	"kidra/internal/collab/partfile"
)

// A part whose model has no files[] entry stops only that part: Generate returns the
// others' outputs and names the part, validate fails with the part named, and Write keeps
// the broken part's committed outputs.
func TestBrokenPartStopsOnlyItself(t *testing.T) {
	parts := standardParts(t)
	kidra := project(t, parts...)
	kicad := filepath.Join(kidra, "kicad")
	if _, err := generate.Write(kicad, generateDir(t, kidra)); err != nil {
		t.Fatal(err)
	}

	broken := parts[0]
	broken.Part.Files = slices.DeleteFunc(broken.Part.Files, func(f partfile.File) bool { return strings.HasPrefix(f.Source, "library:") })
	partJSON, err := partfile.Marshal(broken.Part)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kidra, "parts", idR, "part.json"), partJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	outputs, err := generate.Generate(os.DirFS(kidra))
	var failed *generate.PartsError
	if !errors.As(err, &failed) || len(failed.Parts) != 1 || failed.Parts[0].Folder != idR {
		t.Fatalf("err = %v", err)
	}
	if len(outputs) != 3 {
		t.Errorf("outputs of the other parts: %v", generate.SortedPaths(outputs))
	}
	changes, err := generate.Write(kicad, outputs, failed.Keep()...)
	if err != nil || len(changes.Deleted) != 0 {
		t.Errorf("write %+v %v", changes, err)
	}
	report, err := generate.Validate(kidra)
	if err != nil {
		t.Fatal(err)
	}
	if report.OK() || !partfile.HasCode(report.Parts[idR], generate.CodeGenerate) || len(report.Output) != 0 || report.Generate != nil {
		t.Errorf("report %+v", report)
	}
	if !strings.Contains(report.Error(), "part "+idR) {
		t.Errorf("message %q", report.Error())
	}
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks not available")
		}
		t.Fatal(err)
	}
}

// Symlinked folders are refused before anything is written or deleted; a symlinked file
// is never followed, compared or deleted.
func TestSymlinksRefused(t *testing.T) {
	t.Run("output folder", func(t *testing.T) {
		root := t.TempDir()
		victim := filepath.Join(root, "victim")
		if err := os.MkdirAll(victim, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(victim, "thesis.kicad_mod"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		kicad := filepath.Join(root, "proj", ".kidra", "kicad")
		if err := os.MkdirAll(kicad, 0o755); err != nil {
			t.Fatal(err)
		}
		symlink(t, victim, filepath.Join(kicad, generate.FootprintDir))
		if _, err := generate.Write(kicad, map[string][]byte{}); !errors.Is(err, generate.ErrNotFolder) {
			t.Errorf("write: %v", err)
		}
		if _, err := os.Stat(filepath.Join(victim, "thesis.kicad_mod")); err != nil {
			t.Errorf("victim file gone: %v", err)
		}
		if _, err := generate.Compare(kicad, nil); !errors.Is(err, generate.ErrNotFolder) {
			t.Errorf("compare: %v", err)
		}
	})
	t.Run("kicad and kidra folders", func(t *testing.T) {
		kidra := project(t, standardParts(t)...)
		elsewhere := t.TempDir()
		symlink(t, elsewhere, filepath.Join(kidra, "kicad"))
		if _, err := generate.Write(filepath.Join(kidra, "kicad"), generateDir(t, kidra)); !errors.Is(err, generate.ErrNotFolder) {
			t.Errorf("write: %v", err)
		}
		if _, err := generate.Validate(kidra); !errors.Is(err, generate.ErrNotFolder) {
			t.Errorf("validate: %v", err)
		}
		link := filepath.Join(t.TempDir(), ".kidra")
		symlink(t, kidra, link)
		if _, err := generate.Validate(link); !errors.Is(err, generate.ErrNotFolder) {
			t.Errorf("validate through a symlinked .kidra: %v", err)
		}
		if _, err := generate.Stale(filepath.Join(link, "kicad"), nil); !errors.Is(err, generate.ErrNotFolder) {
			t.Errorf("stale: %v", err)
		}
	})
	t.Run("files", func(t *testing.T) {
		kidra := project(t, standardParts(t)...)
		kicad := filepath.Join(kidra, "kicad")
		outputs := generateDir(t, kidra)
		if _, err := generate.Write(kicad, outputs); err != nil {
			t.Fatal(err)
		}
		victim := filepath.Join(t.TempDir(), "victim.kicad_sym")
		if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(kicad, filepath.FromSlash(generate.SymbolPath("8f3c1e2a5b7d")))
		if err := os.Remove(output); err != nil {
			t.Fatal(err)
		}
		symlink(t, victim, output)
		symlink(t, victim, filepath.Join(kicad, generate.SymbolDir, "stray.kicad_sym"))
		diffs, err := generate.Compare(kicad, outputs)
		want := []generate.OutputDiff{{Path: generate.SymbolPath("8f3c1e2a5b7d"), Kind: generate.DiffChanged}}
		if err != nil || !slices.Equal(diffs, want) {
			t.Errorf("compare %+v %v", diffs, err)
		}
		changes, err := generate.Write(kicad, outputs)
		if err != nil || len(changes.Deleted) != 0 || !slices.Equal(changes.Written, []string{generate.SymbolPath("8f3c1e2a5b7d")}) {
			t.Errorf("write %+v %v", changes, err)
		}
		if content, _ := os.ReadFile(victim); string(content) != "keep me" {
			t.Error("write followed the symlink")
		}
		if info, err := os.Lstat(output); err != nil || !info.Mode().IsRegular() {
			t.Error("symlinked output not replaced by a regular file")
		}
		if _, err := os.Lstat(filepath.Join(kicad, generate.SymbolDir, "stray.kicad_sym")); err != nil {
			t.Error("a symlink was deleted")
		}
	})
}

// Only Kidra's own temp files (.kidra-*.tmp) are skipped: a hand-added .kidra-x.kicad_sym
// is reported as extra and deleted.
func TestKidraPrefixedFilesNotSkipped(t *testing.T) {
	kidra := project(t, standardParts(t)...)
	kicad := filepath.Join(kidra, "kicad")
	if _, err := generate.Write(kicad, generateDir(t, kidra)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".kidra-x.kicad_sym", ".kidra-123.tmp", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(kicad, generate.SymbolDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	report, err := generate.Validate(kidra)
	want := []generate.OutputDiff{{Path: generate.SymbolDir + "/.kidra-x.kicad_sym", Kind: generate.DiffExtra}}
	if err != nil || !slices.Equal(report.Output, want) {
		t.Errorf("report %+v %v", report.Output, err)
	}
	changes, err := generate.Write(kicad, generateDir(t, kidra))
	if err != nil || !slices.Equal(changes.Deleted, []string{generate.SymbolDir + "/.kidra-x.kicad_sym"}) {
		t.Errorf("write %+v %v", changes, err)
	}
}
