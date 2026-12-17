package generate

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"kidra/internal/collab/writepath"
)

// Changes lists what Write changed, as paths relative to .kidra/kicad/.
type Changes struct {
	Written []string
	Deleted []string
}

// Write brings kicadDir (the .kidra/kicad folder) in line with outputs: each output that
// differs from the file on disk is written by an atomic rename, an unchanged one is left
// alone, and every regular output file in the two output folders that no output names
// any more is deleted, except the paths in keep (the outputs of parts Generate skipped,
// PartsError.Keep). Generating twice therefore leaves git status clean. It is the full
// regeneration of kidra project generate, run outside the write journal.
//
// .kidra, .kidra/kicad and the output folders must be real folders: a symlink or a file
// in their place is refused before anything is written.
func Write(kicadDir string, outputs map[string][]byte, keep ...string) (Changes, error) {
	var changes Changes
	if err := checkFolders(kicadDir); err != nil {
		return changes, err
	}
	for _, name := range SortedPaths(outputs) {
		if err := checkOutputPath(name); err != nil {
			return changes, err
		}
		target := filepath.Join(kicadDir, filepath.FromSlash(name))
		if info, err := os.Lstat(target); err == nil && info.Mode().IsRegular() {
			if current, err := os.ReadFile(target); err == nil && bytes.Equal(current, outputs[name]) {
				continue
			}
		}
		// A symlink in an output's place is replaced by the rename, never followed.
		if err := writepath.WriteFileAtomic(target, outputs[name], false); err != nil {
			return changes, err
		}
		changes.Written = append(changes.Written, name)
	}
	stale, err := Stale(kicadDir, outputs)
	if err != nil {
		return changes, err
	}
	for _, name := range stale {
		if slices.Contains(keep, name) {
			continue
		}
		if err := os.Remove(filepath.Join(kicadDir, filepath.FromSlash(name))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return changes, err
		}
		changes.Deleted = append(changes.Deleted, name)
	}
	return changes, nil
}

// tempFile matches writepath.WriteFileAtomic's temp files.
var tempFile = regexp.MustCompile(`^\.kidra-.*\.tmp$`)

// Stale returns the regular output files (*.kicad_sym in the symbol folder, *.kicad_mod in
// the footprint folder) of kicadDir that outputs doesn't name, sorted. Symlinks, folders,
// other files and Kidra's own temp files are never listed.
func Stale(kicadDir string, outputs map[string][]byte) ([]string, error) {
	if err := checkFolders(kicadDir); err != nil {
		return nil, err
	}
	return staleFS(os.DirFS(kicadDir), outputs)
}

func staleFS(kicadFS fs.FS, outputs map[string][]byte) ([]string, error) {
	var stale []string
	for _, dir := range []string{SymbolDir, FootprintDir} {
		entries, err := fs.ReadDir(kicadFS, dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := dir + "/" + entry.Name()
			if !entry.Type().IsRegular() || tempFile.MatchString(entry.Name()) || checkOutputPath(name) != nil {
				continue
			}
			if _, ok := outputs[name]; !ok {
				stale = append(stale, name)
			}
		}
	}
	slices.Sort(stale)
	return stale, nil
}

// checkFoldersFS refuses a symlink or non-folder at an output folder of kicadFS.
func checkFoldersFS(kicadFS fs.FS) error {
	for _, dir := range []string{SymbolDir, FootprintDir} {
		info, err := fs.Lstat(kicadFS, dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case !info.IsDir():
			return fmt.Errorf("%s: %w", dir, ErrNotFolder)
		}
	}
	return nil
}

// checkFolders refuses a symlink or non-folder at .kidra (the parent of kicadDir),
// .kidra/kicad or one of the output folders. Missing folders below .kidra are fine.
func checkFolders(kicadDir string) error {
	if err := checkFolder(filepath.Dir(kicadDir), true); err != nil {
		return err
	}
	for _, dir := range []string{kicadDir, filepath.Join(kicadDir, SymbolDir), filepath.Join(kicadDir, FootprintDir)} {
		if err := checkFolder(dir, false); err != nil {
			return err
		}
	}
	return nil
}

// ErrNotFolder: a symlink or a file where Kidra expects a folder.
var ErrNotFolder = errors.New("not a real folder (a symlink or a file)")

func checkFolder(dir string, mustExist bool) error {
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist) && !mustExist:
		return nil
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s: %w", dir, ErrNotFolder)
	}
	return nil
}

// checkOutputPath accepts only <SymbolDir>/<name>.kicad_sym and <FootprintDir>/<name>.kicad_mod.
func checkOutputPath(name string) error {
	dir, file, ok := strings.Cut(name, "/")
	valid := ok && file != "" && !strings.ContainsAny(file, `/\`) && file != "." && file != ".." &&
		((dir == SymbolDir && strings.HasSuffix(file, ".kicad_sym")) || (dir == FootprintDir && strings.HasSuffix(file, ".kicad_mod")))
	if !valid {
		return &os.PathError{Op: "write", Path: name, Err: fs.ErrInvalid}
	}
	return nil
}
