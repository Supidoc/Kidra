package canon

import (
	"fmt"

	"kidra/internal/kicad/sexpr"
)

// The functions below expose the canonical form's flattening and legacy-syntax rule to
// the project exporter, so an exported symbol or footprint is converted by the same code
// that hashes it (detailed design, module 3, Exporter steps 3 and 4).

// FlattenSymbol returns a copy of the named symbol of a parsed (kicad_symbol_lib …) with
// every (extends …) resolved onto its parents, as the canonical form flattens it (rule 2).
// The library is not changed.
func FlattenSymbol(library *sexpr.Node, name string) (*sexpr.Node, error) {
	if sexpr.Head(library) != "kicad_symbol_lib" {
		return nil, fmt.Errorf("not a symbol library: (%s …)", sexpr.Head(library))
	}
	symbols := map[string]*sexpr.Node{}
	for _, symbol := range sexpr.Children(library, "symbol") {
		symbols[sexpr.Arg(symbol, 1)] = symbol
	}
	return flatten(symbols, name, 0)
}

// CurrentSyntax converts legacy syntax in a symbol or footprint tree to current syntax in
// place, with canonical-form rule 5: fp_text reference/value to properties, tstamp to
// uuid, bare flags to (flag yes), hide inside a property's effects moved to the property,
// bare (width w) to a stroke, (at x y) to (at x y 0), "~" pin names, numbers and Datasheet
// to "", a KiCad 5 module head to footprint, group ids to uuid, a model's at to offset,
// %R/%V to ${REFERENCE}/${VALUE}, footprint fill solid/none to yes/no. Applying it twice
// changes nothing more.
func CurrentSyntax(node *sexpr.Node) {
	legacySyntax(node, nil)
	addBodyStyles(node)
	moveEffectsHide(node)
}

// addBodyStyles is part of rule 5: a symbol with a unit of body style 2 (De Morgan) that
// declares no body styles gets (body_styles demorgan), as kicad-cli's upgrade adds it to
// KiCad 9 and older symbols. It goes after (power …) or else right after the name, where
// KiCad 10 writes it.
//
// A bare (power) becomes (power global), also as the upgrade writes it.
func addBodyStyles(symbol *sexpr.Node) {
	if sexpr.Head(symbol) != "symbol" {
		return
	}
	for _, power := range sexpr.Children(symbol, "power") {
		if len(power.List) == 1 {
			power.List = append(power.List, atom("global"))
		}
	}
	if len(sexpr.Children(symbol, "body_styles")) > 0 {
		return
	}
	demorgan := false
	for _, unit := range sexpr.Children(symbol, "symbol") {
		if match := unitSuffix.FindStringSubmatch(sexpr.Arg(unit, 1)); match != nil && match[2] == "2" {
			demorgan = true
		}
	}
	if !demorgan || len(symbol.List) < 2 {
		return
	}
	at := 2
	for i, child := range symbol.List {
		if i >= 2 && sexpr.Head(child) == "power" {
			at = i + 1
		}
	}
	styles := &sexpr.Node{IsList: true, List: []*sexpr.Node{atom("body_styles"), atom("demorgan")}}
	symbol.List = append(symbol.List[:at], append([]*sexpr.Node{styles}, symbol.List[at:]...)...)
}
