// Package canon builds the canonical form of a KiCad symbol or footprint: a normalised
// s-expression that is equal for two files exactly when they describe the same drawing,
// pins, pads and models. A KiCad re-save or format upgrade, renamed symbols, reordered items
// and new random UUIDs don't change it; property text doesn't either, because Kidra renders
// properties from the part's data. The form is built in memory and never written.
//
// The rules are the "canonical form version 1" of the project-sharing detailed design. A new
// rule means a new Version, because stored hashes must be recomputed.
package canon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"kidra/internal/kicad/sexpr"
)

// Version is the canonical form version. It is part of every stored hash's meaning.
const Version = 1

// Form is a canonical symbol or footprint.
type Form struct {
	Text []byte // canonical s-expression, never written to disk
	Hash string // sha256 hex of Text
}

// maxExtendsDepth limits derived-symbol chains (and breaks cycles).
const maxExtendsDepth = 16

// Symbol returns the canonical form of the symbol name in a .kicad_sym library. A derived
// symbol ((extends "Parent")) is flattened onto its parent first.
func Symbol(library []byte, name string) (Form, error) {
	root, err := sexpr.ParseOne(library)
	if err != nil {
		return Form{}, err
	}
	return LibrarySymbol(root, name)
}

// LibrarySymbol is Symbol for an already parsed (kicad_symbol_lib …), which it doesn't change.
func LibrarySymbol(library *sexpr.Node, name string) (Form, error) {
	if sexpr.Head(library) != "kicad_symbol_lib" {
		return Form{}, fmt.Errorf("not a symbol library: (%s …)", sexpr.Head(library))
	}
	symbols := map[string]*sexpr.Node{}
	for _, symbol := range sexpr.Children(library, "symbol") {
		symbols[sexpr.Arg(symbol, 1)] = symbol
	}
	flat, err := flatten(symbols, name, 0)
	if err != nil {
		return Form{}, err
	}
	return canonical(flat), nil
}

// SymbolNode returns the canonical form of an already parsed, flattened symbol, e.g. one
// from a schematic's symbol cache.
func SymbolNode(symbol *sexpr.Node) Form {
	return canonical(clone(symbol))
}

// Footprint returns the canonical form of a .kicad_mod file.
func Footprint(module []byte) (Form, error) {
	root, err := sexpr.ParseOne(module)
	if err != nil {
		return Form{}, err
	}
	return FootprintNode(root)
}

// FootprintNode is Footprint for an already parsed footprint, which it doesn't change.
func FootprintNode(root *sexpr.Node) (Form, error) {
	if head := sexpr.Head(root); head != "footprint" && head != "module" {
		return Form{}, fmt.Errorf("not a footprint: (%s …)", head)
	}
	return canonical(clone(root)), nil
}

// flatten returns a copy of the named symbol with every (extends …) resolved. The derived
// symbol keeps the parent's units, pins and graphics; its own properties and attributes
// replace the parent's.
func flatten(symbols map[string]*sexpr.Node, name string, depth int) (*sexpr.Node, error) {
	symbol, ok := symbols[name]
	if !ok {
		return nil, fmt.Errorf("symbol %q not found", name)
	}
	extends := sexpr.Children(symbol, "extends")
	if len(extends) == 0 {
		return clone(symbol), nil
	}
	if depth >= maxExtendsDepth {
		return nil, fmt.Errorf("symbol %q: extends chain too deep or cyclic", name)
	}
	parent, err := flatten(symbols, sexpr.Arg(extends[0], 1), depth+1)
	if err != nil {
		return nil, fmt.Errorf("symbol %q: %w", name, err)
	}

	own := map[string]bool{}
	var additions []*sexpr.Node
	for _, child := range symbol.List[2:] {
		head := sexpr.Head(child)
		if !child.IsList || head == "extends" {
			continue
		}
		if head != "property" {
			own[head] = true
		}
		additions = append(additions, clone(child))
	}
	result := &sexpr.Node{IsList: true, List: []*sexpr.Node{parent.List[0], atom(name)}}
	for _, child := range parent.List[2:] {
		head := sexpr.Head(child)
		if child.IsList && (head == "property" || own[head]) {
			continue
		}
		result.List = append(result.List, child)
	}
	result.List = append(result.List, additions...)
	return result, nil
}

// canonical applies the rules to a symbol or footprint tree (which it may change).
func canonical(node *sexpr.Node) Form {
	dropMetadata(node)
	neutralNames(node)
	legacySyntax(node, nil)
	addBodyStyles(node)
	moveEffectsHide(node)
	dropDefaults(node, nil)
	keepProperties(node)
	numberModels(node)
	normaliseNumbers(node)
	dropUnreferencedUUIDs(node, referencedUUIDs(node))
	sortSets(node)
	renumberUUIDs(node)

	var text bytes.Buffer
	write(node, &text)
	sum := sha256.Sum256(text.Bytes())
	return Form{Text: text.Bytes(), Hash: hex.EncodeToString(sum[:])}
}

// Rule 3: metadata.
func dropMetadata(node *sexpr.Node) {
	removeChildren(node, func(child *sexpr.Node) bool {
		switch sexpr.Head(child) {
		case "version", "generator", "generator_version", "tedit":
			return true
		case "id":
			return sexpr.Head(node) == "property"
		}
		return false
	})
	eachList(node, dropMetadata)
}

var unitSuffix = regexp.MustCompile(`_(\d+)_(\d+)$`)

// Rule 4: neutral names for the element and its unit sub-symbols.
func neutralNames(root *sexpr.Node) {
	if len(root.List) > 1 {
		root.List[1] = atom("#")
	}
	for _, unit := range sexpr.Children(root, "symbol") {
		if len(unit.List) > 1 && !unit.List[1].IsList {
			if match := unitSuffix.FindStringSubmatch(unit.List[1].Atom); match != nil {
				unit.List[1] = atom("#_" + match[1] + "_" + match[2])
			}
		}
	}
}

var flags = map[string]bool{"hide": true, "bold": true, "italic": true, "locked": true}

// KiCad 5 text variables, replaced on upgrade.
var legacyTextVars = strings.NewReplacer("%R", "${REFERENCE}", "%V", "${VALUE}")

var widthToStroke = map[string]bool{
	"fp_line": true, "fp_rect": true, "fp_circle": true, "fp_arc": true, "fp_poly": true, "fp_curve": true,
}

// Rule 5: legacy syntax to current syntax.
func legacySyntax(node *sexpr.Node, parent *sexpr.Node) {
	head := sexpr.Head(node)
	switch {
	case head == "module" && parent == nil:
		node.List[0] = atom("footprint")
	case head == "fp_text" && (sexpr.Arg(node, 1) == "reference" || sexpr.Arg(node, 1) == "value"):
		node.List[0] = atom("property")
		node.List[1] = atom(map[string]string{"reference": "Reference", "value": "Value"}[sexpr.Arg(node, 1)])
	case head == "tstamp":
		node.List[0] = atom("uuid")
	case head == "id" && sexpr.Head(parent) == "group":
		node.List[0] = atom("uuid")
	case head == "at" && sexpr.Head(parent) == "model":
		node.List[0] = atom("offset")
	case head == "at" && len(node.List) == 3:
		node.List = append(node.List, atom("0"))
	case (head == "name" || head == "number") && sexpr.Head(parent) == "pin" && sexpr.Arg(node, 1) == "~":
		node.List[1] = &sexpr.Node{Atom: "", Quoted: true}
	case head == "property" && sexpr.Arg(node, 1) == "Datasheet" && sexpr.Arg(node, 2) == "~":
		node.List[2] = &sexpr.Node{Atom: "", Quoted: true}
	case head == "fp_text" && sexpr.Arg(node, 1) == "user" && len(node.List) > 2:
		node.List[2] = &sexpr.Node{Atom: legacyTextVars.Replace(node.List[2].Atom), Quoted: true}
	case head == "fill" && sexpr.Head(parent) != "" && strings.HasPrefix(sexpr.Head(parent), "fp_") && len(node.List) == 2:
		switch sexpr.Arg(node, 1) {
		case "solid":
			node.List[1] = atom("yes")
		case "none":
			node.List[1] = atom("no")
		}
	}

	for i := 1; i < len(node.List); i++ {
		child := node.List[i]
		if !child.IsList && !child.Quoted && flags[child.Atom] && head != child.Atom {
			node.List[i] = &sexpr.Node{IsList: true, List: []*sexpr.Node{atom(child.Atom), atom("yes")}}
		}
	}

	if widthToStroke[sexpr.Head(node)] && len(sexpr.Children(node, "stroke")) == 0 {
		for i, child := range node.List {
			if sexpr.Head(child) == "width" {
				node.List[i] = &sexpr.Node{IsList: true, List: []*sexpr.Node{
					atom("stroke"), child, {IsList: true, List: []*sexpr.Node{atom("type"), atom("solid")}},
				}}
			}
		}
	}

	for _, child := range node.List {
		if child.IsList {
			legacySyntax(child, node)
		}
	}
}

// Rule 5, last part: hide inside a property's or text's effects moves to the property.
func moveEffectsHide(node *sexpr.Node) {
	if head := sexpr.Head(node); head == "property" || head == "fp_text" {
		for _, effects := range sexpr.Children(node, "effects") {
			var hides []*sexpr.Node
			removeChildren(effects, func(child *sexpr.Node) bool {
				if sexpr.Head(child) == "hide" {
					hides = append(hides, child)
					return true
				}
				return false
			})
			if len(hides) > 0 && len(sexpr.Children(node, "hide")) == 0 {
				node.List = append(node.List, hides[0])
			}
		}
	}
	eachList(node, moveEffectsHide)
}

var defaults = map[string]string{
	"exclude_from_sim":                  "no",
	"in_pos_files":                      "yes",
	"duplicate_pin_numbers_are_jumpers": "no",
	"duplicate_pad_numbers_are_jumpers": "no",
	"show_name":                         "no",
	"do_not_autoplace":                  "no",
	"embedded_fonts":                    "no",
	"hide":                              "no",
}

// Rule 6: defaults.
func dropDefaults(node *sexpr.Node, parent *sexpr.Node) {
	removeChildren(node, func(child *sexpr.Node) bool {
		head := sexpr.Head(child)
		if value, ok := defaults[head]; ok && len(child.List) == 2 && sexpr.Arg(child, 1) == value {
			return true
		}
		return head == "color" && sexpr.Head(node) == "stroke" && atomsEqual(child.List[1:], "0", "0", "0", "0")
	})
	for _, child := range node.List {
		if child.IsList {
			dropDefaults(child, node)
		}
	}
}

// Rule 7: only Reference and Value properties stay, with only position, layer and effects;
// in_bom and on_board go. Everything else is rendered from the part's data. ki_locked ("units
// not interchangeable") is part of the symbol itself: only its presence counts, so it stays
// as a bare (property "ki_locked").
func keepProperties(root *sexpr.Node) {
	removeChildren(root, func(child *sexpr.Node) bool {
		switch sexpr.Head(child) {
		case "in_bom", "on_board":
			return true
		case "property":
			name := sexpr.Arg(child, 1)
			return name != "Reference" && name != "Value" && name != "ki_locked"
		}
		return false
	})
	for _, property := range sexpr.Children(root, "property") {
		if sexpr.Arg(property, 1) == "ki_locked" {
			property.List = property.List[:2]
			continue
		}
		kept := []*sexpr.Node{property.List[0], property.List[1]}
		for _, child := range property.List[2:] {
			switch sexpr.Head(child) {
			case "at", "layer", "effects":
				kept = append(kept, child)
			}
		}
		property.List = kept
	}
}

// Rule 8: 3D model paths become model#1, model#2 … (the path is hashed through files[]).
func numberModels(root *sexpr.Node) {
	for i, model := range sexpr.Children(root, "model") {
		if len(model.List) > 1 {
			model.List[1] = atom(fmt.Sprintf("model#%d", i+1))
		}
	}
}

var number = regexp.MustCompile(`^[-+]?(\d+\.?\d*|\.\d+)([eE][-+]?\d+)?$`)

// Rule 10 (applied before sorting): unquoted numbers in their shortest decimal form.
func normaliseNumbers(node *sexpr.Node) {
	for i, child := range node.List {
		if child.IsList {
			normaliseNumbers(child)
			continue
		}
		if i == 0 || child.Quoted || !number.MatchString(child.Atom) {
			continue
		}
		value, err := strconv.ParseFloat(child.Atom, 64)
		if err != nil {
			continue
		}
		if value == 0 {
			value = 0 // -0 → 0
		}
		node.List[i] = atom(strconv.FormatFloat(value, 'f', -1, 64))
	}
}

// referencedUUIDs returns the UUIDs listed in group members.
func referencedUUIDs(node *sexpr.Node) map[string]bool {
	referenced := map[string]bool{}
	var walk func(*sexpr.Node)
	walk = func(n *sexpr.Node) {
		if sexpr.Head(n) == "members" {
			for _, member := range n.List[1:] {
				if !member.IsList {
					referenced[member.Atom] = true
				}
			}
		}
		eachList(n, walk)
	}
	walk(node)
	return referenced
}

// UUIDs nothing refers to carry no meaning; KiCad adds random ones on upgrade.
func dropUnreferencedUUIDs(node *sexpr.Node, referenced map[string]bool) {
	removeChildren(node, func(child *sexpr.Node) bool {
		return sexpr.Head(child) == "uuid" && !referenced[sexpr.Arg(child, 1)]
	})
	eachList(node, func(child *sexpr.Node) { dropUnreferencedUUIDs(child, referenced) })
}

// Rule 9: sets are sorted. Atoms of layers; sub-lists of every list except pts, by their
// text with UUID values blanked; children are sorted first, so keys are canonical.
func sortSets(node *sexpr.Node) {
	eachList(node, sortSets)
	head := sexpr.Head(node)
	if head == "layers" {
		atoms := node.List[1:]
		slices.SortStableFunc(atoms, func(a, b *sexpr.Node) int { return strings.Compare(a.Atom, b.Atom) })
		return
	}
	if head == "pts" {
		return
	}
	var slots []int
	var lists []*sexpr.Node
	for i, child := range node.List {
		if child.IsList {
			slots = append(slots, i)
			lists = append(lists, child)
		}
	}
	keys := map[*sexpr.Node]string{}
	for _, list := range lists {
		var key bytes.Buffer
		writeBlanked(list, &key)
		keys[list] = key.String()
	}
	slices.SortStableFunc(lists, func(a, b *sexpr.Node) int { return strings.Compare(keys[a], keys[b]) })
	for i, slot := range slots {
		node.List[slot] = lists[i]
	}
}

// Rule 10: UUIDs become #1, #2 … in order of first appearance; group members follow.
func renumberUUIDs(root *sexpr.Node) {
	numbers := map[string]string{}
	var assign func(*sexpr.Node)
	assign = func(n *sexpr.Node) {
		if sexpr.Head(n) == "uuid" && len(n.List) > 1 {
			value := n.List[1].Atom
			if _, ok := numbers[value]; !ok {
				numbers[value] = fmt.Sprintf("#%d", len(numbers)+1)
			}
			n.List[1] = atom(numbers[value])
		}
		eachList(n, assign)
	}
	assign(root)

	var members func(*sexpr.Node)
	members = func(n *sexpr.Node) {
		if sexpr.Head(n) == "members" {
			for i, member := range n.List[1:] {
				if mapped, ok := numbers[member.Atom]; ok {
					n.List[i+1] = atom(mapped)
				} else {
					n.List[i+1] = atom("#?")
				}
			}
			refs := n.List[1:]
			slices.SortFunc(refs, func(a, b *sexpr.Node) int { return strings.Compare(a.Atom, b.Atom) })
		}
		eachList(n, members)
	}
	members(root)
}

// Rule 11: (head arg …) with single spaces, every atom a JSON string.
func write(node *sexpr.Node, out *bytes.Buffer) {
	writeNode(node, out, false)
}

func writeBlanked(node *sexpr.Node, out *bytes.Buffer) {
	writeNode(node, out, true)
}

func writeNode(node *sexpr.Node, out *bytes.Buffer, blankUUIDs bool) {
	if !node.IsList {
		out.Write(jsonString(node.Atom))
		return
	}
	out.WriteByte('(')
	isUUID := sexpr.Head(node) == "uuid"
	for i, child := range node.List {
		if i > 0 {
			out.WriteByte(' ')
		}
		if blankUUIDs && isUUID && i == 1 {
			out.WriteString(`""`)
			continue
		}
		writeNode(child, out, blankUUIDs)
	}
	out.WriteByte(')')
}

func jsonString(s string) []byte {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(s) // a string always encodes
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func atom(text string) *sexpr.Node { return &sexpr.Node{Atom: text} }

func atomsEqual(nodes []*sexpr.Node, values ...string) bool {
	if len(nodes) != len(values) {
		return false
	}
	for i, node := range nodes {
		if node.IsList || node.Atom != values[i] {
			return false
		}
	}
	return true
}

func eachList(node *sexpr.Node, fn func(*sexpr.Node)) {
	for _, child := range node.List {
		if child.IsList {
			fn(child)
		}
	}
}

func removeChildren(node *sexpr.Node, remove func(*sexpr.Node) bool) {
	kept := node.List[:0]
	for i, child := range node.List {
		if i > 0 && child.IsList && remove(child) {
			continue
		}
		kept = append(kept, child)
	}
	node.List = kept
}

func clone(node *sexpr.Node) *sexpr.Node {
	copied := *node
	if node.IsList {
		copied.List = make([]*sexpr.Node, len(node.List))
		for i, child := range node.List {
			copied.List[i] = clone(child)
		}
	}
	return &copied
}
