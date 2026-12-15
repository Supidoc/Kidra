// Package symlib parses KiCad symbol libraries: a .kicad_sym file, or a .kicad_symdir
// directory (KiCad 10) that holds one .kicad_sym file per symbol.
package symlib

import (
	"fmt"
	"strings"

	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
)

// Library is one parsed .kicad_sym file or .kicad_symdir directory.
type Library struct {
	Name     string
	FileName string // file or directory name inside symbols/
	Symbols  []Symbol
}

// File is one file of a .kicad_symdir.
type File struct {
	Name    string
	Content []byte
}

// Symbol is one top-level symbol of a library.
type Symbol struct {
	Name          string
	Hash          string // render hash: changes with anything that changes the preview
	CanonicalHash string // canon hash (see package canon); "" if the symbol can't be resolved
	PinCount      int
}

// Parse parses the content of one .kicad_sym file.
func Parse(fileName string, fileContent []byte) (*Library, error) {
	root, err := sexpr.ParseOne(fileContent)
	if err != nil {
		return nil, fmt.Errorf("parse symbol library file %q: %w", fileName, err)
	}
	if sexpr.Head(root) != "kicad_symbol_lib" {
		return nil, fmt.Errorf("invalid symbol library file: %s", fileName)
	}
	return newLibrary(strings.TrimSuffix(fileName, ".kicad_sym"), fileName, root), nil
}

// ParseDir parses the .kicad_sym files of one .kicad_symdir. Their symbols form one
// library, so a derived symbol finds its parent in another file. Symbols are kept in file
// order; callers pass the files sorted by name.
func ParseDir(dirName string, files []File) (*Library, error) {
	root := &sexpr.Node{IsList: true, List: []*sexpr.Node{{Atom: "kicad_symbol_lib"}}}
	for _, file := range files {
		fileRoot, err := sexpr.ParseOne(file.Content)
		if err != nil {
			return nil, fmt.Errorf("parse symbol file %s/%s: %w", dirName, file.Name, err)
		}
		if sexpr.Head(fileRoot) != "kicad_symbol_lib" {
			return nil, fmt.Errorf("invalid symbol file: %s/%s", dirName, file.Name)
		}
		root.List = append(root.List, sexpr.Children(fileRoot, "symbol")...)
	}
	return newLibrary(strings.TrimSuffix(dirName, ".kicad_symdir"), dirName, root), nil
}

// newLibrary collects the symbols of a parsed (kicad_symbol_lib …) root.
func newLibrary(name, fileName string, root *sexpr.Node) *Library {
	library := &Library{Name: name, FileName: fileName, Symbols: make([]Symbol, 0)}
	for _, info := range collectSymbolInfos(root) {
		symbol := Symbol{Name: info.name, Hash: info.hash, PinCount: info.pinCount}
		if form, err := canon.LibrarySymbol(root, info.name); err == nil {
			symbol.CanonicalHash = form.Hash
		}
		library.Symbols = append(library.Symbols, symbol)
	}
	return library
}

// symbolExtends returns the parent name of a derived symbol ((extends "Parent")), or "".
func symbolExtends(symbol *sexpr.Node) string {
	for _, extends := range sexpr.Children(symbol, "extends") {
		return sexpr.Arg(extends, 1)
	}
	return ""
}

// symbolPinNumbers collects the unique pin numbers of a symbol, including the
// pins defined in its unit sub-symbols ((symbol "X_1_1" ...)).
func symbolPinNumbers(symbol *sexpr.Node) map[string]struct{} {
	pins := make(map[string]struct{})
	var walk func(node *sexpr.Node)
	walk = func(node *sexpr.Node) {
		if node == nil || !node.IsList {
			return
		}
		if sexpr.Head(node) == "pin" {
			for _, number := range sexpr.Children(node, "number") {
				if value := strings.TrimSpace(sexpr.Arg(number, 1)); value != "" {
					pins[value] = struct{}{}
				}
			}
			return
		}
		for _, child := range node.List {
			walk(child)
		}
	}
	walk(symbol)
	return pins
}

// previewVersion is mixed into the render hash. Bump it when the way previews are made
// changes, so every stored preview is rendered again.
// 2: SVGs are fitted to their drawing (cli.FitSVG).
const previewVersion = "preview-2"

// symbolInfo is what the symbol parser extracts per top-level symbol.
type symbolInfo struct {
	name     string
	hash     string
	pinCount int
}

// collectSymbolInfos extracts name, hash and pin count for every top-level symbol of
// a parsed library root ((kicad_symbol_lib ...)). Derived symbols ((extends ...))
// inherit the pins of their parent and mix its hash into their own, so a change to
// the parent re-renders the child. Unknown parents give 0 pins.
func collectSymbolInfos(library *sexpr.Node) []symbolInfo {
	nodes := make(map[string]*sexpr.Node)
	var order []string
	for _, item := range sexpr.Children(library, "symbol") {
		name := sexpr.Arg(item, 1)
		if name == "" {
			continue
		}
		if _, exists := nodes[name]; !exists {
			order = append(order, name)
		}
		nodes[name] = item
	}

	type resolved struct {
		hash string
		pins map[string]struct{}
	}
	cache := make(map[string]resolved)
	var resolve func(name string, depth int) resolved
	resolve = func(name string, depth int) resolved {
		if value, ok := cache[name]; ok {
			return value
		}
		node, ok := nodes[name]
		if !ok || depth > 16 {
			return resolved{}
		}
		value := resolved{pins: symbolPinNumbers(node)}
		if parent := symbolExtends(node); parent != "" && parent != name {
			parentValue := resolve(parent, depth+1)
			if len(value.pins) == 0 {
				value.pins = parentValue.pins
			}
			value.hash = sexpr.Hash(node, previewVersion, parentValue.hash)
		} else {
			value.hash = sexpr.Hash(node, previewVersion)
		}
		cache[name] = value
		return value
	}

	infos := make([]symbolInfo, 0, len(order))
	for _, name := range order {
		value := resolve(name, 0)
		infos = append(infos, symbolInfo{name: name, hash: value.hash, pinCount: len(value.pins)})
	}
	return infos
}
