// Package symlib parses KiCad symbol libraries (.kicad_sym).
package symlib

import (
	"fmt"
	"strings"

	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
)

// Library is one parsed .kicad_sym file.
type Library struct {
	Name     string
	FileName string
	Symbols  []Symbol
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

	symbolLibrary := &Library{
		Name:     strings.TrimSuffix(fileName, ".kicad_sym"),
		FileName: fileName,
		Symbols:  make([]Symbol, 0),
	}
	for _, info := range collectSymbolInfos(root) {
		symbol := Symbol{Name: info.name, Hash: info.hash, PinCount: info.pinCount}
		if form, err := canon.LibrarySymbol(root, info.name); err == nil {
			symbol.CanonicalHash = form.Hash
		}
		symbolLibrary.Symbols = append(symbolLibrary.Symbols, symbol)
	}

	return symbolLibrary, nil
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
			value.hash = sexpr.Hash(node, parentValue.hash)
		} else {
			value.hash = sexpr.Hash(node)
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
