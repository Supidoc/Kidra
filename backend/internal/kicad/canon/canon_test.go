package canon

import (
	"strings"
	"testing"

	"kidra/internal/kicad/sexpr"
)

// replaceOnce replaces old by new exactly once and fails the test if old isn't found once.
func replaceOnce(t *testing.T, content []byte, old, new string) []byte {
	t.Helper()
	if count := strings.Count(string(content), old); count != 1 {
		t.Fatalf("%q found %d times, want 1", old, count)
	}
	return []byte(strings.Replace(string(content), old, new, 1))
}

func symbolHash(t *testing.T, library []byte, name string) Form {
	t.Helper()
	form, err := Symbol(library, name)
	if err != nil {
		t.Fatal(err)
	}
	return form
}

func footprintHash(t *testing.T, module []byte) Form {
	t.Helper()
	form, err := Footprint(module)
	if err != nil {
		t.Fatal(err)
	}
	return form
}

func assertSame(t *testing.T, what string, a, b Form) {
	t.Helper()
	if a.Hash != b.Hash {
		t.Errorf("%s: hashes differ, want equal%s", what, diffHint(a.Text, b.Text))
	}
}

func assertDifferent(t *testing.T, what string, a, b Form) {
	t.Helper()
	if a.Hash == b.Hash {
		t.Errorf("%s: hashes equal, want different", what)
	}
}

func resistorFootprint(t *testing.T) []byte {
	return readFixture(t, "kicad9", "upgraded", "fp.pretty", "R_0603_1608Metric.kicad_mod")
}

func deviceLibrary(t *testing.T) []byte {
	return readFixture(t, "kicad9", "upgraded", "device.kicad_sym")
}

// UT-08: upgrading an already current file again keeps the hash.
func TestUpgradeTwiceKeepsHash(t *testing.T) {
	for _, footprint := range goldenFootprints {
		once := footprintHash(t, readFixture(t, "kicad9", "upgraded", "fp.pretty", footprint))
		twice := footprintHash(t, readFixture(t, "kicad9", "upgraded-twice", "fp.pretty", footprint))
		assertSame(t, footprint, once, twice)
	}
}

// UT-09: moving a line into a group changes the hash.
func TestGroupMembershipCounts(t *testing.T) {
	const module = `(footprint "X" (layer "F.Cu")
		(fp_line (start 0 0) (end 1 0) (stroke (width 0.1) (type solid)) (layer "F.SilkS") (uuid "aaaa"))
		(fp_line (start 0 1) (end 1 1) (stroke (width 0.1) (type solid)) (layer "F.SilkS") (uuid "bbbb"))
		(group "" (uuid "gggg") (members MEMBERS)))`
	first := footprintHash(t, []byte(strings.Replace(module, "MEMBERS", `"aaaa"`, 1)))
	second := footprintHash(t, []byte(strings.Replace(module, "MEMBERS", `"bbbb"`, 1)))
	assertDifferent(t, "line moved between groups", first, second)

	renamed := strings.NewReplacer("aaaa", "1111", "bbbb", "2222", "gggg", "3333").Replace(module)
	assertSame(t, "new uuids", first, footprintHash(t, []byte(strings.Replace(renamed, "MEMBERS", `"1111"`, 1))))
}

// UT-10: geometry and electrical changes change the hash.
func TestGeometryChangesCount(t *testing.T) {
	base := footprintHash(t, resistorFootprint(t))
	assertDifferent(t, "pad moved", base,
		footprintHash(t, replaceOnce(t, resistorFootprint(t), "(at -0.825 0)", "(at -0.85 0)")))
	assertDifferent(t, "pad size", base,
		footprintHash(t, replaceOnce(t, resistorFootprint(t), "(at 0.825 0)\n\t\t(size 0.8 0.95)", "(at 0.825 0)\n\t\t(size 0.9 0.95)")))

	symbol := symbolHash(t, deviceLibrary(t), "R")
	assertDifferent(t, "pin type", symbol,
		symbolHash(t, replaceOnce(t, deviceLibrary(t), "(pin passive line\n\t\t\t\t(at 0 3.81 270)", "(pin input line\n\t\t\t\t(at 0 3.81 270)"), "R"))
	extraPin := `(pin passive line (at 5.08 0 180) (length 2.54) (name "" (effects (font (size 1.27 1.27)))) (number "3" (effects (font (size 1.27 1.27)))))`
	assertDifferent(t, "added pin", symbol,
		symbolHash(t, replaceOnce(t, deviceLibrary(t), `(symbol "R_1_1"`, `(symbol "R_1_1" `+extraPin), "R"))
}

// UT-11: renaming a symbol with its unit sub-symbols keeps the hash.
func TestRenameKeepsHash(t *testing.T) {
	renamed := strings.NewReplacer(`(symbol "R"`, `(symbol "R_Kidra"`, `(symbol "R_0_1"`, `(symbol "R_Kidra_0_1"`, `(symbol "R_1_1"`, `(symbol "R_Kidra_1_1"`).
		Replace(string(deviceLibrary(t)))
	assertSame(t, "renamed", symbolHash(t, deviceLibrary(t), "R"), symbolHash(t, []byte(renamed), "R_Kidra"))

	opamp := readFixture(t, "kicad9", "upgraded", "opamp.kicad_sym")
	units := strings.NewReplacer(`(symbol "LM2904`, `(symbol "OPA_X`, `(extends "LM2904")`, `(extends "OPA_X")`).Replace(string(opamp))
	assertSame(t, "renamed with units", symbolHash(t, opamp, "LM2904"), symbolHash(t, []byte(units), "OPA_X"))
	assertSame(t, "renamed parent", symbolHash(t, opamp, "LM358"), symbolHash(t, []byte(units), "LM358"))
}

// UT-12: property text doesn't count, the Reference position does.
func TestProperties(t *testing.T) {
	base := symbolHash(t, deviceLibrary(t), "R")
	lib := replaceOnce(t, deviceLibrary(t), `(property "Value" "R"`, `(property "Value" "4k7"`)
	assertSame(t, "value text", base, symbolHash(t, lib, "R"))
	manufacturer := `(property "Manufacturer" "Yageo" (at 0 0 0) (effects (font (size 1.27 1.27)) (hide yes)))`
	lib = replaceOnce(t, deviceLibrary(t), `(property "Value" "R"`, manufacturer+` (property "Value" "R"`)
	assertSame(t, "manufacturer added", base, symbolHash(t, lib, "R"))

	fp := footprintHash(t, resistorFootprint(t))
	assertDifferent(t, "reference moved", fp,
		footprintHash(t, replaceOnce(t, resistorFootprint(t), "(at 0 -1.43 0)", "(at 0 -1.5 0)")))
	assertSame(t, "value text", fp,
		footprintHash(t, replaceOnce(t, resistorFootprint(t), `(property "Value" "R_0603_1608Metric"`, `(property "Value" "10k"`)))
}

// UT-13: a derived symbol equals a hand-flattened copy.
func TestDerivedEqualsFlattened(t *testing.T) {
	opamp := readFixture(t, "kicad9", "upgraded", "opamp.kicad_sym")
	root, err := sexpr.ParseOne(opamp)
	if err != nil {
		t.Fatal(err)
	}
	var parent, derived *sexpr.Node
	for _, symbol := range sexpr.Children(root, "symbol") {
		switch sexpr.Arg(symbol, 1) {
		case "LM2904":
			parent = symbol
		case "LM358":
			derived = symbol
		}
	}
	flat := &sexpr.Node{IsList: true}
	for _, child := range derived.List {
		if sexpr.Head(child) != "extends" {
			flat.List = append(flat.List, child)
		}
	}
	for _, child := range parent.List[2:] {
		if sexpr.Head(child) == "symbol" {
			unit := *child
			unit.List = append([]*sexpr.Node{child.List[0], {Atom: strings.Replace(child.List[1].Atom, "LM2904", "LM358", 1)}}, child.List[2:]...)
			flat.List = append(flat.List, &unit)
		} else if sexpr.Head(child) != "property" && len(sexpr.Children(derived, sexpr.Head(child))) == 0 {
			flat.List = append(flat.List, child)
		}
	}
	var text strings.Builder
	text.WriteString(`(kicad_symbol_lib `)
	sexpr.Text(flat, &text)
	text.WriteString(`)`)

	assertSame(t, "flattened", symbolHash(t, opamp, "LM358"), symbolHash(t, []byte(text.String()), "LM358"))
	assertSame(t, "SymbolNode", symbolHash(t, opamp, "LM358"), SymbolNode(flat))
}

// UT-14: a generated project symbol with baked fields equals the library symbol.
func TestBakedFieldsKeepHash(t *testing.T) {
	baked := strings.NewReplacer(
		`(property "Value" "R"`, `(property "Value" "10k"`,
		`(property "Footprint" ""`, `(property "Footprint" "kidra:R_0603_1608Metric"`,
		`(property "Datasheet" "~"`, `(property "Datasheet" "https://example.com/r.pdf"`,
	).Replace(string(deviceLibrary(t)))
	baked = strings.Replace(baked, `(property "Value" "10k"`,
		`(property "kidra_id" "0b7c5e1e-0000-4000-8000-000000000000" (at 0 0 0) (effects (hide yes))) (property "MPN" "RC0603" (at 0 0 0) (effects (hide yes))) (property "Value" "10k"`, 1)
	assertSame(t, "baked", symbolHash(t, deviceLibrary(t), "R"), symbolHash(t, []byte(baked), "R"))
}

// UT-15: the model path doesn't count, its transform does.
func TestModelTransform(t *testing.T) {
	base := footprintHash(t, resistorFootprint(t))
	moved := replaceOnce(t, resistorFootprint(t), `"${KICAD9_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603_1608Metric.wrl"`,
		`"${KIPRJMOD}/.kidra/files/0b7c5e1e-0000-4000-8000-000000000000/R_0603.step"`)
	assertSame(t, "model path", base, footprintHash(t, moved))
	rotated := replaceOnce(t, resistorFootprint(t), "(rotate\n\t\t\t(xyz 0 0 0)", "(rotate\n\t\t\t(xyz 0 0 90)")
	assertDifferent(t, "model rotation", base, footprintHash(t, rotated))
}

// UT-16: number spelling, layer order and quoting don't count.
func TestSpelling(t *testing.T) {
	const module = `(footprint "X" (layer "F.Cu")
		(pad "1" smd rect (at AT) (size 1.270 0.5) (layers LAYERS)))`
	spell := func(at, layers string) Form {
		return footprintHash(t, []byte(strings.NewReplacer("AT", at, "LAYERS", layers).Replace(module)))
	}
	base := spell("-0 1.27", `"F.Cu" "F.Mask" "F.Paste"`)
	assertSame(t, "number spelling", base, spell("0 1.2700 0", `"F.Cu" "F.Mask" "F.Paste"`))
	assertSame(t, "layer order", base, spell("0 1.27", `"F.Paste" "F.Cu" "F.Mask"`))
	assertSame(t, "quoting", base, spell("0 1.27", `F.Cu F.Mask F.Paste`))
	assertDifferent(t, "real change", base, spell("0 1.28", `"F.Cu" "F.Mask" "F.Paste"`))
}

// UT-17: polygon point order counts.
func TestPolygonOrder(t *testing.T) {
	const module = `(footprint "X" (layer "F.Cu")
		(fp_poly (pts PTS) (stroke (width 0.1) (type solid)) (fill yes) (layer "F.SilkS")))`
	poly := func(pts string) Form { return footprintHash(t, []byte(strings.Replace(module, "PTS", pts, 1))) }
	assertDifferent(t, "points reordered",
		poly(`(xy 0 0) (xy 1 0) (xy 1 1) (xy 0 1)`),
		poly(`(xy 0 0) (xy 1 1) (xy 1 0) (xy 0 1)`))
}

func TestErrors(t *testing.T) {
	if _, err := Symbol(deviceLibrary(t), "missing"); err == nil {
		t.Error("missing symbol: no error")
	}
	if _, err := Footprint(deviceLibrary(t)); err == nil {
		t.Error("library as footprint: no error")
	}
	cyclic := `(kicad_symbol_lib (symbol "A" (extends "B")) (symbol "B" (extends "A")))`
	if _, err := Symbol([]byte(cyclic), "A"); err == nil {
		t.Error("cyclic extends: no error")
	}
}

// ki_locked ("units not interchangeable") counts by its presence only.
func TestUnitLockingCounts(t *testing.T) {
	locked := readFixture(t, "kicad9", "upgraded", "opamp.kicad_sym")
	block := "\t\t(property \"ki_locked\" \"\"\n\t\t\t(at 0 0 0)\n\t\t\t(show_name no)\n\t\t\t(do_not_autoplace no)\n\t\t\t(effects\n\t\t\t\t(font\n\t\t\t\t\t(size 1.27 1.27)\n\t\t\t\t)\n\t\t\t)\n\t\t)\n"
	unlocked := replaceOnce(t, locked, block, "")
	assertDifferent(t, "unit locking removed", symbolHash(t, locked, "LM2904"), symbolHash(t, unlocked, "LM2904"))
	moved := replaceOnce(t, locked, "(property \"ki_locked\" \"\"\n\t\t\t(at 0 0 0)", "(property \"ki_locked\" \"\"\n\t\t\t(at 5.08 2.54 90)")
	assertSame(t, "ki_locked moved", symbolHash(t, locked, "LM2904"), symbolHash(t, moved, "LM2904"))
}
