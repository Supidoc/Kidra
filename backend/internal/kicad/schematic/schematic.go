// Package schematic reads KiCad schematics for the relinker: the sheet hierarchy, placed
// symbols and the lib_symbols cache, each with the byte offsets of the tokens a relink
// changes. It also reads symbol library tables and KiCad HTTP library files, and checks
// whether KiCad has a project open.
package schematic

import (
	"fmt"
	"os"
	"strconv"

	"kidra/internal/kicad/sexpr"
)

// Span is the byte range of a token in the source, [Start, End); for a quoted string
// the quotes are included.
type Span struct {
	Start, End int
}

// File is one parsed schematic file.
type File struct {
	// Path is the file's path as it was loaded.
	Path string
	Src  []byte
	Root *sexpr.Node
	// Symbols are the placed symbols, in file order.
	Symbols []Placed
	// Cache holds the lib_symbols entries, in file order.
	Cache []CacheEntry
	// Sheets are the sheet symbols on this sheet, in file order.
	Sheets []SheetRef
}

// Placed is a symbol placed on a sheet.
type Placed struct {
	LibID     string
	LibIDSpan Span
	// LibName is set when KiCad caches the symbol under another name than its lib_id
	// (a placed symbol whose cached copy differs from another one with the same lib_id).
	LibName string
	// Footprint is the value of the Footprint property; HasFootprint tells whether the
	// property exists at all.
	Footprint     string
	FootprintSpan Span
	HasFootprint  bool
	Unit          int
	// References lists the reference of every instance (one per sheet instance).
	References []string
	// Span covers the whole (symbol ...) list.
	Span Span
}

// CacheEntry is a symbol in lib_symbols.
type CacheEntry struct {
	Name     string
	NameSpan Span
	Units    []CacheUnit
	// Span covers the whole (symbol ...) list.
	Span Span
}

// CacheUnit is a unit sub-symbol of a cache entry, named <item>_<unit>_<body style>.
type CacheUnit struct {
	Name     string
	NameSpan Span
}

// SheetRef is a sheet symbol: a reference to another schematic file.
type SheetRef struct {
	Name string
	// File is the Sheetfile property as written, relative to the referencing file.
	File string
}

// Load reads and parses a schematic file.
func Load(path string) (*File, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, src)
}

// Parse parses schematic source; path is only recorded.
func Parse(path string, src []byte) (*File, error) {
	root, err := sexpr.ParseOne(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if sexpr.Head(root) != "kicad_sch" {
		return nil, fmt.Errorf("%s: not a KiCad schematic (starts with %q)", path, sexpr.Head(root))
	}
	file := &File{Path: path, Src: src, Root: root}
	for _, child := range root.List[1:] {
		if !child.IsList {
			continue
		}
		switch sexpr.Head(child) {
		case "lib_symbols":
			for _, entry := range sexpr.Children(child, "symbol") {
				if cached, ok := parseCacheEntry(entry); ok {
					file.Cache = append(file.Cache, cached)
				}
			}
		case "symbol":
			if placed, ok := parsePlaced(child); ok {
				file.Symbols = append(file.Symbols, placed)
			}
		case "sheet":
			sheet := SheetRef{}
			for _, property := range sexpr.Children(child, "property") {
				switch sexpr.Arg(property, 1) {
				case "Sheetname":
					sheet.Name = sexpr.Arg(property, 2)
				case "Sheetfile":
					sheet.File = sexpr.Arg(property, 2)
				}
			}
			if sheet.File != "" {
				file.Sheets = append(file.Sheets, sheet)
			}
		}
	}
	return file, nil
}

// stringArg returns the i-th element of a list when it is an atom, with its span.
func stringArg(node *sexpr.Node, index int) (string, Span, bool) {
	if node == nil || len(node.List) <= index || node.List[index].IsList {
		return "", Span{}, false
	}
	atom := node.List[index]
	return atom.Atom, Span{atom.Start, atom.End}, true
}

func parseCacheEntry(node *sexpr.Node) (CacheEntry, bool) {
	name, span, ok := stringArg(node, 1)
	if !ok {
		return CacheEntry{}, false
	}
	entry := CacheEntry{Name: name, NameSpan: span, Span: Span{node.Start, node.End}}
	for _, unit := range sexpr.Children(node, "symbol") {
		if unitName, unitSpan, ok := stringArg(unit, 1); ok {
			entry.Units = append(entry.Units, CacheUnit{Name: unitName, NameSpan: unitSpan})
		}
	}
	return entry, true
}

func parsePlaced(node *sexpr.Node) (Placed, bool) {
	libIDs := sexpr.Children(node, "lib_id")
	if len(libIDs) != 1 {
		return Placed{}, false
	}
	libID, span, ok := stringArg(libIDs[0], 1)
	if !ok {
		return Placed{}, false
	}
	placed := Placed{LibID: libID, LibIDSpan: span, Span: Span{node.Start, node.End}}
	if names := sexpr.Children(node, "lib_name"); len(names) == 1 {
		placed.LibName = sexpr.Arg(names[0], 1)
	}
	if units := sexpr.Children(node, "unit"); len(units) == 1 {
		placed.Unit, _ = strconv.Atoi(sexpr.Arg(units[0], 1))
	}
	for _, property := range sexpr.Children(node, "property") {
		if sexpr.Arg(property, 1) != "Footprint" {
			continue
		}
		if value, valueSpan, ok := stringArg(property, 2); ok {
			placed.Footprint, placed.FootprintSpan, placed.HasFootprint = value, valueSpan, true
		}
	}
	for _, instances := range sexpr.Children(node, "instances") {
		for _, project := range sexpr.Children(instances, "project") {
			for _, path := range sexpr.Children(project, "path") {
				for _, reference := range sexpr.Children(path, "reference") {
					placed.References = append(placed.References, sexpr.Arg(reference, 1))
				}
			}
		}
	}
	return placed, true
}

// CacheName is the name of the lib_symbols entry a placed symbol uses.
func (p Placed) CacheName() string {
	if p.LibName != "" {
		return p.LibName
	}
	return p.LibID
}
