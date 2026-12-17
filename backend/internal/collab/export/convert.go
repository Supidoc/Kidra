package export

import (
	"fmt"

	"kidra/internal/collab/generate"
	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
)

// ConvertSymbol returns the symbol.kicad_sym of a part folder from a library file: the
// symbol name flattened onto its parents (extends), converted to current syntax with the
// canonical form's rule 5, renamed to symbolName (unit sub-symbols
// <symbolName>_<unit>_<style>), in a library file with KiCad 10's format version.
// Properties stay as the library has them; the generator overrides them.
func ConvertSymbol(library []byte, name, symbolName string) ([]byte, error) {
	root, err := sexpr.ParseOne(library)
	if err != nil {
		return nil, err
	}
	symbol, err := canon.FlattenSymbol(root, name)
	if err != nil {
		return nil, err
	}
	currentSyntax(symbol)
	generate.RenameSymbol(symbol, symbolName)
	return generate.SymbolLibraryFile(symbol), nil
}

// ConvertFootprint returns the footprint.kicad_mod of a part folder: the footprint
// converted to current syntax, renamed to symbolName, with KiCad 10's format version.
// 3D model paths stay as the library has them; models lists them in order.
func ConvertFootprint(module []byte, symbolName string) (footprint []byte, models []string, err error) {
	root, err := sexpr.ParseOne(module)
	if err != nil {
		return nil, nil, err
	}
	if head := sexpr.Head(root); head != "footprint" && head != "module" {
		return nil, nil, fmt.Errorf("not a footprint: (%s …)", head)
	}
	currentSyntax(root)
	return generate.FootprintFile(root, symbolName), modelPaths(root), nil
}

// currentSyntax converts in place: canonical-form rule 5, property (id n) removed (KiCad 10
// writes none), and string arguments quoted as KiCad 10 quotes them.
func currentSyntax(node *sexpr.Node) {
	canon.CurrentSyntax(node)
	dropPropertyIDs(node)
	quoteStrings(node)
}

func dropPropertyIDs(node *sexpr.Node) {
	if sexpr.Head(node) == "property" {
		kept := node.List[:0]
		for i, child := range node.List {
			if i > 0 && sexpr.Head(child) == "id" {
				continue
			}
			kept = append(kept, child)
		}
		node.List = kept
	}
	for _, child := range node.List {
		if child.IsList {
			dropPropertyIDs(child)
		}
	}
}

// stringArgs are the argument positions KiCad 10 writes as quoted strings; -1 means every
// argument. Legacy files (KiCad 5 footprints) write many of them bare.
var stringArgs = map[string][]int{
	"symbol": {1}, "footprint": {1}, "extends": {1}, "property": {1, 2}, "fp_text": {2},
	"pad": {1}, "model": {1}, "descr": {1}, "tags": {1}, "layer": {1}, "layers": {-1},
	"uuid": {1}, "generator": {1}, "generator_version": {1}, "group": {1}, "members": {-1},
	"face": {1}, "text": {1}, "pinfunction": {1}, "pintype": {1},
}

// quoteStrings marks the string arguments of known lists as quoted. Pin names and numbers
// ((name …), (number …) inside a pin) are strings too.
func quoteStrings(node *sexpr.Node) {
	quoteArgs(node, stringArgs[sexpr.Head(node)])
	for _, child := range node.List {
		if !child.IsList {
			continue
		}
		if head := sexpr.Head(child); (head == "name" || head == "number") && sexpr.Head(node) == "pin" {
			quoteArgs(child, []int{1})
		}
		quoteStrings(child)
	}
}

func quoteArgs(node *sexpr.Node, positions []int) {
	for _, position := range positions {
		for i := 1; i < len(node.List); i++ {
			if (position == -1 || position == i) && !node.List[i].IsList {
				node.List[i].Quoted = true
			}
		}
	}
}
