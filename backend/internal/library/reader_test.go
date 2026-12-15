package library

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"kidra/internal/gitrepo"
	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/symlib"
)

const (
	symlibTestdata = "../kicad/symlib/testdata"
	fpTestdata     = "../kicad/canon/testdata/kicad9/original/fp.pretty"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func copyFile(t *testing.T, from string, to string) []byte {
	t.Helper()
	content, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	writeRepoFile(t, to, content)
	return content
}

func writeRepoFile(t *testing.T, to string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// libraryRepo is a committed library repository with symbols/Opamp.kicad_sym,
// symbols/Dir.kicad_symdir (the same symbols, one file each) and footprints/fp.pretty.
func libraryRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runGit(t, repo, "init", "--quiet", "--initial-branch=main")
	runGit(t, repo, "config", "user.name", "test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "commit.gpgsign", "false")
	copyFile(t, filepath.Join(symlibTestdata, "Opamp.kicad_sym"), filepath.Join(repo, "symbols", "Opamp.kicad_sym"))
	for _, name := range []string{"LM2904.kicad_sym", "LM358.kicad_sym"} {
		copyFile(t, filepath.Join(symlibTestdata, "Opamp.kicad_symdir", name), filepath.Join(repo, "symbols", "Dir.kicad_symdir", name))
	}
	for _, name := range []string{"R_0603_1608Metric.kicad_mod", "SOT-23-5.kicad_mod"} {
		copyFile(t, filepath.Join(fpTestdata, name), filepath.Join(repo, "footprints", "fp.pretty", name))
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "--quiet", "-m", "library")
	return repo
}

func readers(t *testing.T, repo string) (LibraryReader, LibraryReader) {
	t.Helper()
	manager, err := gitrepo.NewStandalone(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	return NewWorkingTreeReader(manager), NewCommittedReader(manager)
}

func TestLibraryReaderSymbols(t *testing.T) {
	repo := libraryRepo(t)
	working, committed := readers(t, repo)

	dirFiles := []symlib.File{}
	for _, name := range []string{"LM2904.kicad_sym", "LM358.kicad_sym"} {
		content, _ := os.ReadFile(filepath.Join(repo, "symbols", "Dir.kicad_symdir", name))
		dirFiles = append(dirFiles, symlib.File{Name: name, Content: content})
	}
	parsedDir, err := symlib.ParseDir("Dir.kicad_symdir", dirFiles)
	if err != nil {
		t.Fatal(err)
	}
	wantHash := map[string]string{}
	for _, symbol := range parsedDir.Symbols {
		wantHash[symbol.Name] = symbol.CanonicalHash
	}
	opamp, _ := os.ReadFile(filepath.Join(repo, "symbols", "Opamp.kicad_sym"))

	for readerName, reader := range map[string]LibraryReader{"working tree": working, "committed": committed} {
		// A .kicad_sym library comes back whole.
		for _, name := range []string{"LM2904", "LM358"} {
			got, err := reader.Symbol("Opamp", name)
			if err != nil || !bytes.Equal(got, opamp) {
				t.Errorf("%s: Opamp:%s = %d bytes, %v; want the file", readerName, name, len(got), err)
			}
		}

		// A symdir symbol without parent is its file.
		got, err := reader.Symbol("Dir", "LM2904")
		if err != nil || !bytes.Equal(got, dirFiles[0].Content) {
			t.Errorf("%s: Dir:LM2904 = %v; want its file", readerName, err)
		}

		// A derived symdir symbol gets its parent first and canonicalises like the sync does.
		got, err = reader.Symbol("Dir", "LM358")
		if err != nil {
			t.Fatalf("%s: Dir:LM358: %v", readerName, err)
		}
		parent, child := bytes.Index(got, []byte(`(symbol "LM2904"`)), bytes.Index(got, []byte(`(symbol "LM358"`))
		if parent < 0 || child < 0 || parent > child {
			t.Errorf("%s: Dir:LM358: parent at %d, symbol at %d", readerName, parent, child)
		}
		form, err := canon.Symbol(got, "LM358")
		if err != nil || form.Hash != wantHash["LM358"] {
			t.Errorf("%s: canon.Symbol(Dir:LM358) = %s, %v; want %s", readerName, form.Hash, err, wantHash["LM358"])
		}
		reparsed, err := symlib.Parse("Dir.kicad_sym", got)
		if err != nil || len(reparsed.Symbols) != 2 {
			t.Errorf("%s: Dir:LM358 is not a two-symbol library: %v", readerName, err)
		}

		for _, missing := range [][2]string{{"Opamp", "Nope"}, {"Dir", "Nope"}, {"Nope", "LM358"}, {"../symbols/Opamp", "LM358"}, {"Dir", "../LM358"}} {
			if _, err := reader.Symbol(missing[0], missing[1]); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: Symbol(%q, %q) = %v; want not found", readerName, missing[0], missing[1], err)
			}
		}
	}
}

func TestLibraryReaderFootprints(t *testing.T) {
	repo := libraryRepo(t)
	working, committed := readers(t, repo)
	want, _ := os.ReadFile(filepath.Join(fpTestdata, "SOT-23-5.kicad_mod"))
	for readerName, reader := range map[string]LibraryReader{"working tree": working, "committed": committed} {
		got, err := reader.Footprint("fp", "SOT-23-5")
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: fp:SOT-23-5 = %v; want the file", readerName, err)
		}
		for _, missing := range [][2]string{{"fp", "Nope"}, {"nope", "SOT-23-5"}, {"..", "x"}, {"fp", "../fp.pretty/SOT-23-5"}} {
			if _, err := reader.Footprint(missing[0], missing[1]); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: Footprint(%q, %q) = %v; want not found", readerName, missing[0], missing[1], err)
			}
		}
	}
}

// Uncommitted edits are visible in the working tree only.
func TestCommittedReaderIgnoresUncommittedEdits(t *testing.T) {
	repo := libraryRepo(t)
	working, committed := readers(t, repo)
	original, _ := os.ReadFile(filepath.Join(repo, "footprints", "fp.pretty", "SOT-23-5.kicad_mod"))
	edited := append(bytes.Clone(original), []byte("\n")...)
	writeRepoFile(t, filepath.Join(repo, "footprints", "fp.pretty", "SOT-23-5.kicad_mod"), edited)
	// A symbol whose file name isn't its name (KiCad escapes some characters).
	writeRepoFile(t, filepath.Join(repo, "symbols", "Dir.kicad_symdir", "A{slash}B.kicad_sym"),
		[]byte("(kicad_symbol_lib (version 20251024)\n\t(symbol \"A/B\" (extends \"LM2904\"))\n)\n"))

	if got, _ := working.Footprint("fp", "SOT-23-5"); !bytes.Equal(got, edited) {
		t.Error("working tree reader doesn't see the edit")
	}
	if got, _ := committed.Footprint("fp", "SOT-23-5"); !bytes.Equal(got, original) {
		t.Error("committed reader sees the uncommitted edit")
	}

	got, err := working.Symbol("Dir", "A/B")
	if err != nil {
		t.Fatalf("working tree Dir:A/B: %v", err)
	}
	if _, err := canon.Symbol(got, "A/B"); err != nil {
		t.Errorf("canon.Symbol(Dir:A/B): %v", err)
	}
	if _, err := committed.Symbol("Dir", "A/B"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("committed Dir:A/B = %v; want not found", err)
	}
}
