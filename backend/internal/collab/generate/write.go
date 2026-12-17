package generate

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
// alone, and every file in the two output folders that no output names any more is
// deleted. Generating twice therefore leaves git status clean. It is the full
// regeneration of kidra project generate, run outside the write journal.
func Write(kicadDir string, outputs map[string][]byte) (Changes, error) {
	var changes Changes
	for _, name := range SortedPaths(outputs) {
		if err := checkOutputPath(name); err != nil {
			return changes, err
		}
		target := filepath.Join(kicadDir, filepath.FromSlash(name))
		current, err := os.ReadFile(target)
		if err == nil && bytes.Equal(current, outputs[name]) {
			continue
		}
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
		if err := os.Remove(filepath.Join(kicadDir, filepath.FromSlash(name))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return changes, err
		}
		changes.Deleted = append(changes.Deleted, name)
	}
	return changes, nil
}

// Stale returns the files in the two output folders of kicadDir that outputs doesn't
// name, sorted. Files elsewhere in .kidra/kicad/ are never touched.
func Stale(kicadDir string, outputs map[string][]byte) ([]string, error) {
	var stale []string
	for _, dir := range []string{SymbolDir, FootprintDir} {
		entries, err := os.ReadDir(filepath.Join(kicadDir, dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := dir + "/" + entry.Name()
			if entry.IsDir() || strings.HasPrefix(entry.Name(), ".kidra-") {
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
