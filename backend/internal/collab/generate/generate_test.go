package generate_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kidra/internal/collab/export"
	"kidra/internal/collab/generate"
	"kidra/internal/collab/partfile"
	"kidra/internal/config"
	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
)

func generateDir(t *testing.T, kidra string) map[string][]byte {
	t.Helper()
	outputs, err := generate.Generate(os.DirFS(kidra))
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return outputs
}

func symbolOf(t *testing.T, library []byte) *sexpr.Node {
	t.Helper()
	root, err := sexpr.ParseOne(library)
	if err != nil {
		t.Fatal(err)
	}
	symbols := sexpr.Children(root, "symbol")
	if len(symbols) != 1 {
		t.Fatalf("%d symbols", len(symbols))
	}
	return symbols[0]
}

func property(symbol *sexpr.Node, name string) *sexpr.Node {
	for _, p := range sexpr.Children(symbol, "property") {
		if sexpr.Arg(p, 1) == name {
			return p
		}
	}
	return nil
}

func hidden(p *sexpr.Node) bool {
	for _, h := range sexpr.Children(p, "hide") {
		return sexpr.Arg(h, 1) == "yes"
	}
	return false
}

func TestFormatVersionsFromGoldenFixtures(t *testing.T) {
	sym, err := sexpr.ParseOne(golden(t, "kicad9", "upgraded", "device.kicad_sym"))
	if err != nil {
		t.Fatal(err)
	}
	fp, err := sexpr.ParseOne(golden(t, "kicad9", "upgraded", "fp.pretty", "R_0603_1608Metric.kicad_mod"))
	if err != nil {
		t.Fatal(err)
	}
	if got := sexpr.Arg(sexpr.Children(sym, "version")[0], 1); got != generate.SymbolLibraryFormat {
		t.Errorf("symbol library format %s, kicad-cli writes %s", generate.SymbolLibraryFormat, got)
	}
	if got := sexpr.Arg(sexpr.Children(fp, "version")[0], 1); got != generate.FootprintFormat {
		t.Errorf("footprint format %s, kicad-cli writes %s", generate.FootprintFormat, got)
	}
}

func TestGenerateOutputs(t *testing.T) {
	parts := standardParts(t)
	outputs := generateDir(t, project(t, parts...))
	want := []string{
		"kidra-prj.kicad_symdir/1a2b3c4d5e6f.kicad_sym", "kidra-prj.kicad_symdir/8f3c1e2a5b7d.kicad_sym",
		"kidra-prj.kicad_symdir/c0ffee001111.kicad_sym",
		"kidra-prj.pretty/1a2b3c4d5e6f.kicad_mod", "kidra-prj.pretty/8f3c1e2a5b7d.kicad_mod",
	}
	if got := generate.SortedPaths(outputs); !slices.Equal(got, want) {
		t.Fatalf("outputs %v\nwant %v", got, want)
	}
	symbol := symbolOf(t, outputs["kidra-prj.kicad_symdir/8f3c1e2a5b7d.kicad_sym"])
	if id := property(symbol, generate.KidraIDField); id == nil || sexpr.Arg(id, 2) != idR || !hidden(id) {
		t.Errorf("Kidra ID property missing, wrong or visible")
	}
	if fp := property(symbol, "Footprint"); fp == nil || sexpr.Arg(fp, 2) != "kidra-prj-fp:8f3c1e2a5b7d" {
		t.Error("Footprint property")
	}
	if v := property(symbol, "Value"); v == nil || sexpr.Arg(v, 2) != "R" || hidden(v) {
		t.Error("Value property")
	}
	for _, header := range []string{`(generator "kidra")`, `(generator_version "1")`} {
		for name, content := range outputs {
			if !strings.Contains(string(content), header) {
				t.Errorf("%s lacks %s", name, header)
			}
		}
	}
}

// UT-14 style: the generated symbol, with its baked-in fields, has the library symbol's
// canonical hash; the generated footprint, with rewritten model paths, the library
// footprint's.
func TestGeneratedKeepsCanonicalHash(t *testing.T) {
	outputs := generateDir(t, project(t, standardParts(t)...))
	cases := []struct {
		output, kicad, file, name string
	}{
		{"8f3c1e2a5b7d", "kicad9/upgraded", "device.kicad_sym", "R"},
		{"1a2b3c4d5e6f", "kicad8/upgraded", "opamp.kicad_sym", "LM358"},
		{"c0ffee001111", "kicad6/original", "device.kicad_sym", "C_Small"},
	}
	for _, c := range cases {
		generated, err := canon.Symbol(outputs["kidra-prj.kicad_symdir/"+c.output+".kicad_sym"], c.output)
		if err != nil {
			t.Fatal(err)
		}
		dir := strings.Split(c.kicad, "/")
		library, err := canon.Symbol(golden(t, dir[0], dir[1], c.file), c.name)
		if err != nil {
			t.Fatal(err)
		}
		if generated.Hash != library.Hash {
			t.Errorf("%s: canonical hash of the generated symbol differs from the library's", c.name)
		}
	}
	for output, fixture := range map[string]string{"8f3c1e2a5b7d": "kicad9", "1a2b3c4d5e6f": "kicad8"} {
		name := map[string]string{"kicad9": "R_0603_1608Metric", "kicad8": "SOT-23-5"}[fixture]
		library := strings.TrimSpace(string(golden(t, fixture, "upgraded", "fp.pretty", name+".kicad_mod")))
		library = library[:len(library)-1] + "(model \"${KIDRA_3DMODEL_DIR}/x.step\" (offset (xyz 0 0 1))) (model \"x\"))"
		want, err := canon.Footprint([]byte(library))
		if err != nil {
			t.Fatal(err)
		}
		got, err := canon.Footprint(outputs["kidra-prj.pretty/"+output+".kicad_mod"])
		if err != nil {
			t.Fatal(err)
		}
		if got.Hash != want.Hash {
			t.Errorf("%s: footprint canonical hash differs", name)
		}
	}
}

// UT-53: generating twice gives the same bytes, also from a checkout with CRLF line
// endings (Windows, core.autocrlf).
func TestUT53Deterministic(t *testing.T) {
	kidra := project(t, standardParts(t)...)
	first := generateDir(t, kidra)
	second := generateDir(t, kidra)
	err := filepath.WalkDir(filepath.Join(kidra, "parts"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(path, bytes.ReplaceAll(content, []byte("\n"), []byte("\r\n")), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	crlf := generateDir(t, kidra)
	for name, content := range first {
		if !bytes.Equal(content, second[name]) || !bytes.Equal(content, crlf[name]) {
			t.Errorf("%s differs between runs", name)
		}
		if bytes.Contains(content, []byte("\r")) || !bytes.HasSuffix(content, []byte(")\n")) {
			t.Errorf("%s: line endings", name)
		}
	}
	if len(crlf) != len(first) {
		t.Error("different file sets")
	}
}

// UT-107: two Kidra builds that differ only in their release write the same bytes.
func TestUT107ReleaseNotInOutput(t *testing.T) {
	kidra := project(t, standardParts(t)...)
	saved := config.Version
	t.Cleanup(func() { config.Version = saved })
	config.Version = "v0.3.0"
	a := generateDir(t, kidra)
	config.Version = "v9.9.9"
	b := generateDir(t, kidra)
	for name := range a {
		if !bytes.Equal(a[name], b[name]) {
			t.Errorf("%s depends on the release", name)
		}
		if strings.Contains(string(a[name]), "v0.3.0") {
			t.Errorf("%s contains the release", name)
		}
	}
}

// UT-54: field overrides, with the owner's rule that nothing outside the data hash is
// copied. Reference and Value keep the library's position and effects (hashed); every
// other field, also one the library has moved, is generated hidden at 0 0 0 with font
// size 1.27; a property no field names is removed.
func TestUT54FieldOverrides(t *testing.T) {
	library := `(kicad_symbol_lib (version 20251024) (generator "kicad_symbol_editor")
  (symbol "X" (in_bom yes) (on_board yes)
    (property "Reference" "U" (at 0 2.54 0) (effects (font (size 1.27 1.27))))
    (property "Value" "X" (at 0 -2.54 0) (effects (font (size 1.27 1.27)) (hide yes)))
    (property "manufacturer" "old" (at 7.62 5.08 90) (effects (font (size 2 2)) (justify left)))
    (property "Obsolete Field" "gone" (at 1 1 0) (effects (font (size 1.27 1.27)) (hide yes)))
    (property "ki_fp_filters" "R_*" (at 0 0 0) (effects (font (size 1.27 1.27)) (hide yes)))
    (symbol "X_1_1" (rectangle (start -2 2) (end 2 -2) (stroke (width 0.254) (type default)) (fill (type none)))
      (pin passive line (at -5.08 0 0) (length 3.08) (name "~" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27))))))
  )
)
`
	e := exportPart(t, partSpec{id: idR, kicad: "kicad9", symbol: "X", extraLib: library,
		ratings: []partfile.Rating{{Key: "Power", Value: "0.1W"}}})
	outputs := generateDir(t, project(t, e))
	symbol := symbolOf(t, outputs["kidra-prj.kicad_symdir/8f3c1e2a5b7d.kicad_sym"])

	manufacturer := property(symbol, "Manufacturer")
	if manufacturer == nil {
		t.Fatal("Manufacturer missing")
	}
	var at, font strings.Builder
	sexpr.Text(sexpr.Children(manufacturer, "at")[0], &at)
	sexpr.Text(sexpr.Children(manufacturer, "effects")[0], &font)
	if at.String() != `("at" "0" "0" "0")` || font.String() != `("effects" ("font" ("size" "1.27" "1.27")))` || sexpr.Arg(manufacturer, 2) != "ACME" || !hidden(manufacturer) {
		t.Errorf("library-moved field: %s %s %q hidden=%v", at.String(), font.String(), sexpr.Arg(manufacturer, 2), hidden(manufacturer))
	}
	value := property(symbol, "Value")
	at.Reset()
	sexpr.Text(sexpr.Children(value, "at")[0], &at)
	if at.String() != `("at" "0" "-2.54" "0")` {
		t.Errorf("Value position not kept: %s", at.String())
	}
	if reference := property(symbol, "Reference"); reference == nil || sexpr.Arg(reference, 2) != "U" {
		t.Error("Reference text not the designator")
	}
	power := property(symbol, "Power")
	if power == nil {
		t.Fatal("new field missing")
	}
	at.Reset()
	sexpr.Text(sexpr.Children(power, "at")[0], &at)
	if at.String() != `("at" "0" "0" "0")` || !hidden(power) || sexpr.Arg(power, 2) != "0.1W" {
		t.Errorf("new field %s hidden=%v", at.String(), hidden(power))
	}
	for _, gone := range []string{"Obsolete Field", "ki_fp_filters", "manufacturer"} {
		if property(symbol, gone) != nil {
			t.Errorf("%s not removed", gone)
		}
	}
	if v := property(symbol, "Value"); v == nil || hidden(v) {
		t.Error("Value not shown as kicad.fields says")
	}
	if property(symbol, "Reference") == nil {
		t.Error("Reference removed")
	}
}

// in_bom and on_board follow kidra.exclude*; visibility follows kicad.fields.
func TestFlagsAndVisibility(t *testing.T) {
	e := exportPart(t, partSpec{id: idR, kicad: "kicad9", symbolLib: "device.kicad_sym", symbol: "R"})
	e.Part.Kidra.ExcludeFromBom = true
	for i := range e.Part.KiCad.Fields {
		if e.Part.KiCad.Fields[i].Name == "Manufacturer" {
			e.Part.KiCad.Fields[i].Visible = true
		}
	}
	outputs := generateDir(t, project(t, e))
	text := string(outputs["kidra-prj.kicad_symdir/8f3c1e2a5b7d.kicad_sym"])
	if !strings.Contains(text, "(in_bom no)") || !strings.Contains(text, "(on_board yes)") {
		t.Error("in_bom/on_board")
	}
	if hidden(property(symbolOf(t, []byte(text)), "Manufacturer")) {
		t.Error("Manufacturer should be visible")
	}
}

// UT-55: model paths of shared, local and stock models.
func TestUT55ModelPaths(t *testing.T) {
	e := exportPart(t, partSpec{id: idR, kicad: "kicad9", symbolLib: "device.kicad_sym", symbol: "R", footprint: "R_0603_1608Metric"})
	outputs := generateDir(t, project(t, e))
	root, err := sexpr.ParseOne(outputs["kidra-prj.pretty/8f3c1e2a5b7d.kicad_mod"])
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, model := range sexpr.Children(root, "model") {
		paths = append(paths, sexpr.Arg(model, 1))
	}
	want := []string{
		"${KICAD9_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603_1608Metric.wrl",
		"${KIPRJMOD}/.kidra/files/shared/" + sha(librarySTEP+"R_0603_1608Metric") + ".step",
		"${KIPRJMOD}/.kidra/files/local/" + sha(privateSTEP) + ".step",
	}
	if !slices.Equal(paths, want) {
		t.Errorf("model paths %v\nwant %v", paths, want)
	}
}

// A model path normalised with another instance's model folder still finds its entry.
func TestModelPathOtherModelFolder(t *testing.T) {
	e := exportPart(t, partSpec{id: idR, kicad: "kicad9", symbolLib: "device.kicad_sym", symbol: "R", footprint: "R_0603_1608Metric"})
	for i := range e.Part.Files {
		e.Part.Files[i].Source = strings.Replace(e.Part.Files[i].Source, "library:3dmodels/", "library:lib/models/", 1)
	}
	outputs := generateDir(t, project(t, e))
	if !strings.Contains(string(outputs["kidra-prj.pretty/8f3c1e2a5b7d.kicad_mod"]), "/.kidra/files/shared/") {
		t.Error("library model not rewritten")
	}

	e.Part.Files = slices.DeleteFunc(e.Part.Files, func(f partfile.File) bool { return strings.HasPrefix(f.Source, "library:") })
	if _, err := generate.Generate(os.DirFS(project(t, e))); err == nil || !strings.Contains(err.Error(), "R_0603_1608Metric.step") {
		t.Errorf("model without entry: %v", err)
	}
}

// UT-56 and the write side: a removed part's two outputs are deleted, others untouched;
// a second write changes nothing.
func TestUT56RemovedPartOutputsDeleted(t *testing.T) {
	kidra := project(t, standardParts(t)...)
	kicad := filepath.Join(kidra, "kicad")
	changes, err := generate.Write(kicad, generateDir(t, kidra))
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Written) != 5 || len(changes.Deleted) != 0 {
		t.Errorf("first write %+v", changes)
	}
	other := filepath.Join(kicad, "kidra-prj.pretty", "8f3c1e2a5b7d.kicad_mod")
	before, _ := os.Stat(other)

	if changes, err = generate.Write(kicad, generateDir(t, kidra)); err != nil || len(changes.Written)+len(changes.Deleted) != 0 {
		t.Errorf("second write %+v %v", changes, err)
	}

	if err := os.RemoveAll(filepath.Join(kidra, "parts", idOpamp)); err != nil {
		t.Fatal(err)
	}
	changes, err = generate.Write(kicad, generateDir(t, kidra))
	if err != nil {
		t.Fatal(err)
	}
	wantDeleted := []string{"kidra-prj.kicad_symdir/1a2b3c4d5e6f.kicad_sym", "kidra-prj.pretty/1a2b3c4d5e6f.kicad_mod"}
	if !slices.Equal(changes.Deleted, wantDeleted) || len(changes.Written) != 0 {
		t.Errorf("changes %+v", changes)
	}
	after, _ := os.Stat(other)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("an unchanged output was rewritten")
	}
}

// UT-58: validate fails on a hand-edited output and names the file; a missing and an extra
// file are listed too.
func TestUT58ValidateFindsHandEdit(t *testing.T) {
	kidra := project(t, standardParts(t)...)
	kicad := filepath.Join(kidra, "kicad")
	if _, err := generate.Write(kicad, generateDir(t, kidra)); err != nil {
		t.Fatal(err)
	}
	report, err := generate.Validate(kidra)
	if err != nil || !report.OK() {
		t.Fatalf("fresh output: %v %s", err, report.Error())
	}

	edited := filepath.Join(kicad, "kidra-prj.kicad_symdir", "8f3c1e2a5b7d.kicad_sym")
	content, _ := os.ReadFile(edited)
	if err := os.WriteFile(edited, bytes.Replace(content, []byte(`"ACME"`), []byte(`"Other"`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(kicad, "kidra-prj.pretty", "1a2b3c4d5e6f.kicad_mod")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kicad, "kidra-prj.pretty", "stray.kicad_mod"), []byte("(footprint \"x\")\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err = generate.Validate(kidra)
	if err != nil {
		t.Fatal(err)
	}
	want := []generate.OutputDiff{
		{Path: "kidra-prj.kicad_symdir/8f3c1e2a5b7d.kicad_sym", Kind: generate.DiffChanged},
		{Path: "kidra-prj.pretty/1a2b3c4d5e6f.kicad_mod", Kind: generate.DiffMissing},
		{Path: "kidra-prj.pretty/stray.kicad_mod", Kind: generate.DiffExtra},
	}
	if report.OK() || !slices.Equal(report.Output, want) {
		t.Errorf("report %+v", report.Output)
	}
	if msg := report.Error(); !strings.Contains(msg, "8f3c1e2a5b7d.kicad_sym") || !strings.Contains(msg, generate.Hint) {
		t.Errorf("message %q", msg)
	}
}

// Validate checks the part folders too: a hand-edited field value is caught.
func TestValidateChecksParts(t *testing.T) {
	parts := standardParts(t)
	parts[0].Part.KiCad.Fields[0].Value = "hand edit" // Value text is free; edit Manufacturer
	for i, field := range parts[0].Part.KiCad.Fields {
		if field.Name == "Manufacturer" {
			parts[0].Part.KiCad.Fields[i].Value = "Edited"
		}
	}
	kidra := project(t, parts...)
	if _, err := generate.Write(filepath.Join(kidra, "kicad"), generateDir(t, kidra)); err != nil {
		t.Fatal(err)
	}
	report, err := generate.Validate(kidra)
	if err != nil {
		t.Fatal(err)
	}
	problems := report.Parts[idR]
	if !partfile.HasCode(problems, partfile.CodeFieldsMismatch) {
		t.Errorf("problems %v", problems)
	}
}

// UT-104: two aliases give three symbol and three footprint files; removing one alias
// deletes its files.
func TestUT104Aliases(t *testing.T) {
	e := exportPart(t, partSpec{id: idR, kicad: "kicad9", symbolLib: "device.kicad_sym", symbol: "R", footprint: "R_0603_1608Metric"})
	e.Part.Aliases = []string{idAliasA, idAliasB}
	kidra := project(t, e)
	kicad := filepath.Join(kidra, "kicad")
	if _, err := generate.Write(kicad, generateDir(t, kidra)); err != nil {
		t.Fatal(err)
	}
	outputs := generateDir(t, kidra)
	if len(outputs) != 6 {
		t.Fatalf("outputs %v", generate.SortedPaths(outputs))
	}
	alias := symbolOf(t, outputs["kidra-prj.kicad_symdir/aaaaaaaa1111.kicad_sym"])
	if sexpr.Arg(alias, 1) != "aaaaaaaa1111" || sexpr.Arg(sexpr.Children(alias, "symbol")[0], 1) != "aaaaaaaa1111_0_1" {
		t.Error("alias symbol not renamed with its units")
	}
	if id := property(alias, generate.KidraIDField); id == nil || sexpr.Arg(id, 2) != idR {
		t.Error("alias Kidra ID")
	}
	if !strings.Contains(string(outputs["kidra-prj.pretty/bbbbbbbb1111.kicad_mod"]), `(footprint "bbbbbbbb1111"`) {
		t.Error("alias footprint not renamed")
	}
	unused, err := generate.UnusedAliases(os.DirFS(kidra), map[string]bool{"aaaaaaaa1111": true})
	if err != nil || !slices.Equal(unused, []string{"bbbbbbbb1111"}) {
		t.Errorf("unused aliases %v %v", unused, err)
	}

	e.Part.Aliases = []string{idAliasA}
	partJSON, err := partfile.Marshal(e.Part)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kidra, "parts", idR, "part.json"), partJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	changes, err := generate.Write(kicad, generateDir(t, kidra))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"kidra-prj.kicad_symdir/bbbbbbbb1111.kicad_sym", "kidra-prj.pretty/bbbbbbbb1111.kicad_mod"}
	if !slices.Equal(changes.Deleted, want) {
		t.Errorf("deleted %v", changes.Deleted)
	}
}

func TestGenerateErrors(t *testing.T) {
	e := exportPart(t, partSpec{id: idR, kicad: "kicad9", symbolLib: "device.kicad_sym", symbol: "R"})
	other := exportPart(t, partSpec{id: "8f3c1e2a-5b7d-4c90-9e21-000000000000", kicad: "kicad9", symbolLib: "device.kicad_sym", symbol: "R"})
	if _, err := generate.Generate(os.DirFS(project(t, e, other))); err == nil || !strings.Contains(err.Error(), "8f3c1e2a5b7d") {
		t.Errorf("symbol name collision: %v", err)
	}
	if outputs, err := generate.Generate(os.DirFS(t.TempDir())); err != nil || len(outputs) != 0 {
		t.Errorf("no parts: %v %v", outputs, err)
	}
	if _, err := generate.Write(t.TempDir(), map[string][]byte{"../x.kicad_sym": nil}); err == nil {
		t.Error("path outside the output folders accepted")
	}
}

var _ = export.Keys

// Only what the data hash covers reaches the output: a hand edit of the Reference text or
// of another field's position, font or attributes in symbol.kicad_sym changes neither the
// generated output nor the part's data hash, so validate stays meaningful. A hashed edit
// (the Reference position) does change the output.
func TestUnhashedSymbolEditsDontReachOutput(t *testing.T) {
	e := exportPart(t, partSpec{id: idR, kicad: "kicad9", symbolLib: "device.kicad_sym", symbol: "R", footprint: "R_0603_1608Metric"})
	kidra := project(t, e)
	before := generateDir(t, kidra)
	symbolFile := filepath.Join(kidra, "parts", idR, "symbol.kicad_sym")
	original, err := os.ReadFile(symbolFile)
	if err != nil {
		t.Fatal(err)
	}
	edits := map[string]func(string) string{
		"Reference text": func(s string) string {
			return strings.Replace(s, `(property "Reference" "R"`, `(property "Reference" "XYZ"`, 1)
		},
		"Description position and font": func(s string) string {
			i := strings.Index(s, `(property "Description"`)
			return s[:i] + strings.Replace(strings.Replace(s[i:], "(at 0 0 0)", "(at 12.7 -5.08 90)", 1), "(size 1.27 1.27)", "(size 3 3)", 1)
		},
		"extra attributes on Footprint": func(s string) string {
			return strings.Replace(s, `(property "Footprint" ""`, `(property "Footprint" "" (show_name yes) (do_not_autoplace yes)`, 1)
		},
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			edited := edit(string(original))
			if edited == string(original) {
				t.Fatal("edit didn't apply")
			}
			if err := os.WriteFile(symbolFile, []byte(edited), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.WriteFile(symbolFile, original, 0o644) })
			after := generateDir(t, kidra)
			for path, content := range before {
				if !bytes.Equal(content, after[path]) {
					t.Errorf("%s changed", path)
				}
			}
			if report, err := generate.Validate(kidra); err != nil || report.Parts[idR] != nil {
				t.Errorf("the edit is outside the data hash, yet validate reports %v %v", report.Parts[idR], err)
			}
		})
	}
	moved := strings.Replace(string(original), `(at 2.032 0 90)`, `(at 5.08 0 90)`, 1)
	if moved == string(original) {
		t.Fatal("Reference position not found")
	}
	if err := os.WriteFile(symbolFile, []byte(moved), 0o644); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(generateDir(t, kidra)[generate.SymbolPath("8f3c1e2a5b7d")], before[generate.SymbolPath("8f3c1e2a5b7d")]) {
		t.Error("moving Reference (hashed) didn't change the output")
	}
}
