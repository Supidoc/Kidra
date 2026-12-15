// Package fplib parses KiCad footprint libraries (.pretty folders of .kicad_mod files).
package fplib

import (
	"fmt"
	"io/fs"
	"path"
	"strings"

	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
)

// Library is one parsed .pretty folder.
type Library struct {
	Name       string
	DirName    string
	Footprints []Footprint
}

// Footprint is one parsed .kicad_mod file.
type Footprint struct {
	Name          string
	FileStem      string // KiCad identifies footprints in a .pretty by file name
	Hash          string // render hash: changes with anything that changes the preview
	CanonicalHash string // canon hash (see package canon)
	PadCount      int
	Model3D       string
}

// ParseLibrary parses every .kicad_mod in footprints/<dirName>.
func ParseLibrary(repoFS fs.FS, dirName string) (*Library, error) {
	library := &Library{
		Name:    strings.TrimSuffix(dirName, ".pretty"),
		DirName: dirName,
	}
	entries, err := fs.ReadDir(repoFS, path.Join("footprints", dirName))
	if err != nil {
		return nil, fmt.Errorf("read footprint library %q: %w", dirName, err)
	}

	for _, entry := range entries {
		if entry.IsDir() || path.Ext(entry.Name()) != ".kicad_mod" {
			continue
		}
		content, err := fs.ReadFile(repoFS, path.Join("footprints", dirName, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read footprint file %q: %w", entry.Name(), err)
		}
		footprint, err := ParseFootprint(entry.Name(), content)
		if err != nil {
			return nil, fmt.Errorf("parse footprint %q: %w", entry.Name(), err)
		}
		library.Footprints = append(library.Footprints, *footprint)
	}

	return library, nil
}

// ParseFootprint parses the content of one .kicad_mod file.
func ParseFootprint(fileName string, content []byte) (*Footprint, error) {
	root, err := sexpr.ParseOne(content)
	if err != nil {
		return nil, fmt.Errorf("parse footprint file: %w", err)
	}
	// "module" is the pre-KiCad-6 head; still accepted by KiCad.
	head := sexpr.Head(root)
	name := sexpr.Arg(root, 1)
	if (head != "footprint" && head != "module") || name == "" {
		return nil, fmt.Errorf("invalid footprint file: %s", fileName)
	}

	form, err := canon.FootprintNode(root)
	if err != nil {
		return nil, fmt.Errorf("canonical form of %s: %w", fileName, err)
	}
	return &Footprint{
		Name:          name,
		FileStem:      strings.TrimSuffix(fileName, ".kicad_mod"),
		Hash:          sexpr.Hash(root),
		CanonicalHash: form.Hash,
		PadCount:      footprintPadCount(root),
		Model3D:       footprintModel(root),
	}, nil
}

// footprintPadCount counts the unique, non-empty pad numbers of a footprint.
func footprintPadCount(footprint *sexpr.Node) int {
	pads := make(map[string]struct{})
	for _, pad := range sexpr.Children(footprint, "pad") {
		number := strings.TrimSpace(sexpr.Arg(pad, 1))
		if number == "" {
			continue
		}
		pads[number] = struct{}{}
	}
	return len(pads)
}

// footprintModel returns the path of the first (model "...") of a footprint, or "".
func footprintModel(footprint *sexpr.Node) string {
	for _, model := range sexpr.Children(footprint, "model") {
		if path := sexpr.Arg(model, 1); path != "" {
			return path
		}
	}
	return ""
}
