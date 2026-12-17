package generate

import (
	"regexp"
	"strings"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/sexpr"
)

// keptProperties are symbol properties kept although no field names them: Reference, and
// ki_locked, which is no field but KiCad's flag for units that can't be swapped.
var keptProperties = map[string]bool{"reference": true, "ki_locked": true}

// applyFields rebuilds the symbol's properties from the part (in place): names and values
// from dataform.ExpectedFields (so a hand-edited field value never reaches KiCad), each
// field's visibility from kicad.fields (the builder's default for a field kicad.fields
// lacks). A field whose name matches an existing property (case-insensitive, as KiCad
// matches) replaces its text and hide and keeps position and effects; a new one is added
// at (at 0 0 0) with font size 1.27. Other properties are removed, except Reference and
// ki_locked. A hidden Kidra ID property holds the part id; in_bom and on_board follow
// kidra.excludeFromBom and kidra.excludeFromBoard.
func applyFields(symbol *sexpr.Node, p partfile.Part, hasFootprint bool) {
	visible := map[string]bool{}
	for _, field := range p.KiCad.Fields {
		visible[field.Name] = field.Visible
	}
	existing := map[string]*sexpr.Node{}
	var kept []*sexpr.Node
	insertAt := -1
	var rest []*sexpr.Node
	for _, child := range symbol.List {
		if sexpr.Head(child) != "property" {
			rest = append(rest, child)
			continue
		}
		if insertAt < 0 {
			insertAt = len(rest)
		}
		name := strings.ToLower(sexpr.Arg(child, 1))
		if _, seen := existing[name]; !seen {
			existing[name] = child
		}
		if keptProperties[name] {
			kept = append(kept, child)
		}
	}
	if insertAt < 0 {
		insertAt = firstIndex(rest, "symbol", len(rest))
	}

	var properties []*sexpr.Node
	reference := existing["reference"]
	if reference != nil {
		properties = append(properties, reference)
	}
	for _, field := range dataform.ExpectedFields(p, hasFootprint) {
		show, ok := visible[field.Name]
		if !ok {
			show = field.Visible
		}
		properties = append(properties, setProperty(existing[strings.ToLower(field.Name)], field.Name, field.Value, !show))
	}
	properties = append(properties, setProperty(existing[strings.ToLower(KidraIDField)], KidraIDField, p.ID, true))
	for _, property := range kept {
		if property != reference {
			properties = append(properties, property)
		}
	}

	list := make([]*sexpr.Node, 0, len(rest)+len(properties)+2)
	list = append(list, rest[:insertAt]...)
	list = append(list, properties...)
	list = append(list, rest[insertAt:]...)
	symbol.List = list

	setFlag(symbol, "in_bom", !p.Kidra.ExcludeFromBom)
	setFlag(symbol, "on_board", !p.Kidra.ExcludeFromBoard)
}

// setProperty returns the property with the name, text and hide set: the existing node
// (position and effects kept) or a new one at (at 0 0 0) with font size 1.27.
func setProperty(property *sexpr.Node, name, value string, hidden bool) *sexpr.Node {
	if property == nil {
		property = list(atom("property"), quoted(name), quoted(value),
			list(atom("at"), atom("0"), atom("0"), atom("0")),
			list(atom("effects"), list(atom("font"), list(atom("size"), atom("1.27"), atom("1.27")))))
	} else {
		property = clone(property)
		for len(property.List) < 3 {
			property.List = append(property.List, quoted(""))
		}
		property.List[1] = quoted(name)
		property.List[2] = quoted(value)
	}
	// Remove every hide: (hide …) on the property and hide inside its effects.
	removeHide(property)
	for _, effects := range sexpr.Children(property, "effects") {
		removeHide(effects)
	}
	if hidden {
		at := firstIndex(property.List, "effects", len(property.List))
		property.List = insert(property.List, at, list(atom("hide"), atom("yes")))
	}
	return property
}

func removeHide(node *sexpr.Node) {
	kept := node.List[:0]
	for i, child := range node.List {
		if i > 0 && (sexpr.Head(child) == "hide" || (!child.IsList && !child.Quoted && child.Atom == "hide")) {
			continue
		}
		kept = append(kept, child)
	}
	node.List = kept
}

// setFlag sets (name yes|no) on the symbol, adding it before the first property when
// missing.
func setFlag(symbol *sexpr.Node, name string, value bool) {
	text := "no"
	if value {
		text = "yes"
	}
	for _, child := range sexpr.Children(symbol, name) {
		child.List = []*sexpr.Node{atom(name), atom(text)}
		return
	}
	at := firstIndex(symbol.List, "property", -1)
	if at < 0 {
		at = firstIndex(symbol.List, "symbol", len(symbol.List))
	}
	symbol.List = insert(symbol.List, at, list(atom(name), atom(text)))
}

var unitSuffix = regexp.MustCompile(`_(\d+)_(\d+)$`)

// renamedSymbol returns a copy of the symbol named name, its unit sub-symbols
// <name>_<unit>_<style>.
func renamedSymbol(symbol *sexpr.Node, name string) *sexpr.Node {
	renamed := clone(symbol)
	RenameSymbol(renamed, name)
	return renamed
}

// RenameSymbol renames a symbol and its unit sub-symbols in place.
func RenameSymbol(symbol *sexpr.Node, name string) {
	if len(symbol.List) > 1 {
		symbol.List[1] = quoted(name)
	}
	for _, unit := range sexpr.Children(symbol, "symbol") {
		if len(unit.List) > 1 && !unit.List[1].IsList {
			if match := unitSuffix.FindStringSubmatch(unit.List[1].Atom); match != nil {
				unit.List[1] = quoted(name + "_" + match[1] + "_" + match[2])
			}
		}
	}
}

// SymbolLibraryFile prints a symbol library holding the one symbol, with Kidra's header.
func SymbolLibraryFile(symbol *sexpr.Node) []byte {
	return sexpr.Format(list(atom("kicad_symbol_lib"),
		list(atom("version"), atom(SymbolLibraryFormat)),
		list(atom("generator"), quoted(Generator)),
		list(atom("generator_version"), quoted(OutputVersion)),
		symbol))
}

// FootprintFile prints a copy of the footprint named name, with Kidra's header (version,
// generator and generator_version after the name; tedit dropped).
func FootprintFile(footprint *sexpr.Node, name string) []byte {
	root := clone(footprint)
	root.List[0] = atom("footprint")
	body := []*sexpr.Node{root.List[0], quoted(name),
		list(atom("version"), atom(FootprintFormat)),
		list(atom("generator"), quoted(Generator)),
		list(atom("generator_version"), quoted(OutputVersion))}
	for _, child := range root.List[2:] {
		switch sexpr.Head(child) {
		case "version", "generator", "generator_version", "tedit":
			continue
		}
		body = append(body, child)
	}
	root.List = body
	return sexpr.Format(root)
}

// ModelPath is the project path of a stored file: ${KIPRJMOD}/.kidra/files/<visibility>/<hash>.<ext>.
func ModelPath(file partfile.File) string {
	return "${KIPRJMOD}/" + dataform.FilesDir + "/" + file.Visibility + "/" + file.Hash + "." + file.Ext
}

func firstIndex(nodes []*sexpr.Node, head string, otherwise int) int {
	for i, node := range nodes {
		if i > 0 && sexpr.Head(node) == head {
			return i
		}
	}
	return otherwise
}

func insert(nodes []*sexpr.Node, at int, node *sexpr.Node) []*sexpr.Node {
	result := make([]*sexpr.Node, 0, len(nodes)+1)
	result = append(result, nodes[:at]...)
	result = append(result, node)
	return append(result, nodes[at:]...)
}

func atom(text string) *sexpr.Node   { return &sexpr.Node{Atom: text} }
func quoted(text string) *sexpr.Node { return &sexpr.Node{Atom: text, Quoted: true} }
func list(items ...*sexpr.Node) *sexpr.Node {
	return &sexpr.Node{IsList: true, List: items}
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
