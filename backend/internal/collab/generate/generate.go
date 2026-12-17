// Package generate turns the project parts in .kidra/parts/ into the committed KiCad
// output in .kidra/kicad/: the symbol library kidra-prj.kicad_symdir (one file per symbol)
// and the footprint library kidra-prj.pretty (detailed design, module 3, Generator).
//
// Generate is a pure function of the files: it needs no instance, so kidra project
// generate, validate and CI run it offline, and its output is byte-identical on every
// machine and every Kidra release (OutputVersion changes only when the output bytes do).
package generate

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
)

// OutputVersion is written as generator_version into every output file. It changes only
// when the generator's output bytes change, never with the Kidra release, so outputs
// don't churn on updates and validate agrees between instances on different releases.
const OutputVersion = "1"

// Generator is the generator name in the file headers.
const Generator = "kidra"

// KiCad 10 file format versions, as kicad-cli 10.0.8 writes them (the canonical form's
// golden fixtures; TestFormatVersionsFromGoldenFixtures checks them).
const (
	SymbolLibraryFormat = "20251024"
	FootprintFormat     = "20260206"
)

// Library nicknames, folders and file names of the generated output.
const (
	SymbolLibrary    = "kidra-prj"
	FootprintLibrary = dataform.FootprintLibrary // "kidra-prj-fp"
	// SymbolDir and FootprintDir are relative to .kidra/kicad/.
	SymbolDir    = "kidra-prj.kicad_symdir"
	FootprintDir = "kidra-prj.pretty"
	// PartsDir and KiCadDir are relative to .kidra/.
	PartsDir = "parts"
	KiCadDir = "kicad"
)

// KidraIDField is the hidden symbol property that holds the project part id.
const KidraIDField = "Kidra ID"

// Generate returns every output file of the project parts under kidraDir (the .kidra
// folder), keyed by its path relative to .kidra/kicad/ with forward slashes. Parts are
// processed in folder-name order. A part folder the generator can't use stops only that
// part: the outputs of the others are returned together with a *PartsError naming each
// failed part. Two parts or aliases that want the same symbol name stop everything.
func Generate(kidraDir fs.FS) (map[string][]byte, error) {
	entries, err := fs.ReadDir(kidraDir, PartsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string][]byte{}, nil
	}
	if err != nil {
		return nil, err
	}
	outputs := map[string][]byte{}
	owner := map[string]string{} // symbol name → part id
	var failed PartsError
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		part, files, err := partOutputs(kidraDir, entry.Name())
		var partErr *PartError
		if errors.As(err, &partErr) {
			failed.Parts = append(failed.Parts, partErr)
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, name := range OutputNames(part) {
			if other, taken := owner[name]; taken {
				return nil, fmt.Errorf("parts %s and %s both use the symbol name %s", other, part.ID, name)
			}
			owner[name] = part.ID
		}
		for key, content := range files {
			outputs[key] = content
		}
	}
	if len(failed.Parts) > 0 {
		return outputs, &failed
	}
	return outputs, nil
}

// PartsError lists the part folders Generate skipped.
type PartsError struct {
	Parts []*PartError
}

func (e *PartsError) Error() string {
	messages := make([]string, len(e.Parts))
	for i, part := range e.Parts {
		messages[i] = part.Error()
	}
	return strings.Join(messages, "; ")
}

// Keep returns the output paths of the failed parts (as far as their part.json could be
// read): Write keeps them, so a broken part doesn't lose its committed outputs.
func (e *PartsError) Keep() []string {
	var keep []string
	for _, part := range e.Parts {
		keep = append(keep, part.Paths...)
	}
	return keep
}

// Part returns the output files of one part folder (.kidra/parts/<id>), including its
// alias outputs: what a push writes and commits besides the part folder.
func Part(kidraDir fs.FS, id string) (map[string][]byte, error) {
	_, files, err := partOutputs(kidraDir, id)
	return files, err
}

// OutputNames returns the symbol names a part's outputs use: its symbolName, then the
// symbol name of every alias.
func OutputNames(p partfile.Part) []string {
	names := []string{p.SymbolName}
	for _, alias := range p.Aliases {
		names = append(names, partfile.SymbolNameFor(alias))
	}
	return names
}

// SymbolPath and FootprintPath return the output paths (relative to .kidra/kicad/) of a
// symbol name.
func SymbolPath(name string) string    { return SymbolDir + "/" + name + ".kicad_sym" }
func FootprintPath(name string) string { return FootprintDir + "/" + name + ".kicad_mod" }

// PartPaths returns the output paths of a part, footprint paths only when hasFootprint.
func PartPaths(p partfile.Part, hasFootprint bool) []string {
	var paths []string
	for _, name := range OutputNames(p) {
		paths = append(paths, SymbolPath(name))
		if hasFootprint {
			paths = append(paths, FootprintPath(name))
		}
	}
	return paths
}

// PartError is a part folder the generator can't use.
type PartError struct {
	Folder string
	Err    error
	// Paths are the output paths the part would have, when its part.json was readable.
	Paths []string
}

func (e *PartError) Error() string { return "part " + e.Folder + ": " + e.Err.Error() }
func (e *PartError) Unwrap() error { return e.Err }

func partOutputs(kidraDir fs.FS, folder string) (partfile.Part, map[string][]byte, error) {
	var paths []string
	fail := func(err error) (partfile.Part, map[string][]byte, error) {
		return partfile.Part{}, nil, &PartError{Folder: folder, Err: err, Paths: paths}
	}
	dir := path.Join(PartsDir, folder)
	data, err := readLimited(kidraDir, path.Join(dir, partfile.FileName), partfile.MaxPartSize)
	if err != nil {
		return fail(err)
	}
	part, err := partfile.Decode(data)
	if err != nil {
		return fail(err)
	}
	if problems := partfile.Validate(part, ""); len(problems) > 0 {
		return fail(&partfile.ProblemsError{Problems: problems})
	}
	if part.ID != folder {
		return fail(fmt.Errorf("folder name differs from id %s", part.ID))
	}
	paths = PartPaths(part, true)

	symbolText, err := readLimited(kidraDir, path.Join(dir, partfile.SymbolFileName), partfile.MaxSymbolSize)
	if err != nil {
		return fail(err)
	}
	symbol, err := partSymbol(symbolText, part.SymbolName)
	if err != nil {
		return fail(fmt.Errorf("%s: %w", partfile.SymbolFileName, err))
	}

	var footprint *sexpr.Node
	footprintText, err := readLimited(kidraDir, path.Join(dir, partfile.FootprintFileName), partfile.MaxFootprintSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fail(err)
	case len(bytes.TrimSpace(footprintText)) > 0:
		if footprint, err = sexpr.ParseOne(footprintText); err != nil {
			return fail(fmt.Errorf("%s: %w", partfile.FootprintFileName, err))
		}
		if head := sexpr.Head(footprint); head != "footprint" && head != "module" {
			return fail(fmt.Errorf("%s: not a footprint: (%s …)", partfile.FootprintFileName, head))
		}
		if err := rewriteModels(footprint, part.Files); err != nil {
			return fail(fmt.Errorf("%s: %w", partfile.FootprintFileName, err))
		}
	}

	applyFields(symbol, part, footprint != nil)
	files := map[string][]byte{}
	for _, name := range OutputNames(part) {
		files[SymbolPath(name)] = SymbolLibraryFile(renamedSymbol(symbol, name))
		if footprint != nil {
			files[FootprintPath(name)] = FootprintFile(footprint, name)
		}
	}
	return part, files, nil
}

// partSymbol returns the part's symbol, flattened if it still extends a parent.
func partSymbol(text []byte, name string) (*sexpr.Node, error) {
	library, err := sexpr.ParseOne(text)
	if err != nil {
		return nil, err
	}
	return canon.FlattenSymbol(library, name)
}

func readLimited(fsys fs.FS, name string, limit int64) ([]byte, error) {
	info, err := fs.Stat(fsys, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path.Base(name), partfile.ErrNotRegular)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s: %w", path.Base(name), partfile.ErrTooLarge)
	}
	return fs.ReadFile(fsys, name)
}

// SortedPaths returns the keys of an output map, sorted.
func SortedPaths(outputs map[string][]byte) []string {
	paths := make([]string, 0, len(outputs))
	for p := range outputs {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	return paths
}
