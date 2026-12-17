package export_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/export"
	"kidra/internal/collab/export/exporttest"
	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
)

func canonSymbol(t *testing.T, library []byte, name string) string {
	t.Helper()
	form, err := canon.Symbol(library, name)
	if err != nil {
		t.Fatal(err)
	}
	return form.Hash
}

func canonFootprint(t *testing.T, footprint []byte) string {
	t.Helper()
	form, err := canon.Footprint(footprint)
	if err != nil {
		t.Fatal(err)
	}
	return form.Hash
}

func fixtureModels(f fixture) []dataform.FileRef {
	return []dataform.FileRef{
		{Role: "3d-model", Ref: "path:kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.wrl", Ext: "wrl"},
		{Role: "3d-model", Ref: "path:library:3dmodels/R_0603.step", Ext: "step", Redistributable: true},
		{Role: "3d-model", Ref: "path:private:" + sha(privateSTEP) + ".step", Ext: "step"},
	}
}

// UT-46 (and UT-20 for the in-memory sources): the exported folder's data hash equals
// the own version, for parts from each KiCad version's fixtures.
func TestUT46ExportedDataHashEqualsOwnVersion(t *testing.T) {
	for _, kicad := range []string{"kicad6-original", "kicad6", "kicad7", "kicad8", "kicad9"} {
		t.Run(kicad, func(t *testing.T) {
			f := newFixture(t, kicad)
			e := f.build(t, export.Options{})
			own := ownVersion(t, f, fixtureModels(f))
			if e.Part.Hash.Data != own {
				t.Errorf("part.json hash %s != own version %s", e.Part.Hash.Data, own)
			}
			folder, _ := writeAndCheck(t, e)
			if folder != own {
				t.Errorf("folder data hash %s != own version %s", folder, own)
			}
		})
	}
}

func TestExportContent(t *testing.T) {
	f := newFixture(t, "kicad9")
	e := f.build(t, export.Options{})
	p := e.Part
	if p.ID != testID || p.SymbolName != "8f3c1e2a5b7d" || p.Origin != testOrigin || len(p.Aliases) != 0 {
		t.Errorf("identity %+v", p)
	}
	if !strings.Contains(string(e.Symbol), `(symbol "8f3c1e2a5b7d"`) || !strings.Contains(string(e.Footprint), `(footprint "8f3c1e2a5b7d"`) {
		t.Errorf("not renamed:\n%s", e.Footprint[:200])
	}
	for _, text := range [][]byte{e.Symbol, e.Footprint} {
		if !strings.Contains(string(text), `(generator "kidra")`) {
			t.Error("missing Kidra header")
		}
	}
	if !strings.Contains(string(e.Symbol), "(version 20251024)") || !strings.Contains(string(e.Footprint), "(version 20260206)") {
		t.Error("format versions not KiCad 10's")
	}
	// 3D model paths stay as the library has them.
	for _, model := range []string{"${KICAD9_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603_1608Metric.wrl", "${KIDRA_3DMODEL_DIR}/R_0603.step"} {
		if !strings.Contains(string(e.Footprint), `(model "`+model+`"`) {
			t.Errorf("model path %s changed", model)
		}
	}
	names := []string{}
	for _, field := range p.KiCad.Fields {
		names = append(names, field.Name)
	}
	want := []string{"Value", "Footprint", "Datasheet", "Description", "ki_keywords", "Manufacturer",
		"Manufacturer Number", "Status", "Tolerance", "Mouser Number", "Datasheet URL"}
	if !slices.Equal(names, want) {
		t.Errorf("fields %v\nwant %v", names, want)
	}
	field := func(name string) partfile.Field {
		for _, f := range p.KiCad.Fields {
			if f.Name == name {
				return f
			}
		}
		return partfile.Field{}
	}
	if v := field("Value"); v.Value != "10k" || !v.Visible {
		t.Errorf("Value %+v", v)
	}
	if v := field("Footprint"); v.Value != "kidra-prj-fp:8f3c1e2a5b7d" || v.Visible {
		t.Errorf("Footprint %+v", v)
	}
	if v := field("Datasheet"); v.Value != "${KIPRJMOD}/.kidra/files/local/"+sha(datasheetPDF)+".pdf" {
		t.Errorf("Datasheet %+v", v)
	}
	// One stored file per hash, with its content; stock and URL-only entries have none.
	var paths []string
	for _, file := range e.Files {
		paths = append(paths, file.Path())
		if sha(string(file.Content)) != file.Hash {
			t.Errorf("%s: content hash", file.Path())
		}
	}
	wantPaths := []string{
		".kidra/files/local/" + sha(datasheetPDF) + ".pdf",
		".kidra/files/local/" + sha(privateSTEP) + ".step",
		".kidra/files/shared/" + sha(librarySTEP) + ".step",
		".kidra/files/shared/" + sha(photoPNG) + ".png",
	}
	slices.Sort(wantPaths)
	slices.Sort(paths)
	if !slices.Equal(paths, wantPaths) {
		t.Errorf("files %v\nwant %v", paths, wantPaths)
	}
}

// UT-47 (exporter side) and UT-103: the field builder's names and the collision suffixes.
func TestUT103FieldNameCollisions(t *testing.T) {
	f := newFixture(t, "kicad9")
	f.own.Form.Kidra.Ratings = []partfile.Rating{{Key: "Value", Value: "x"}, {Key: "footprint", Value: "y"}}
	e := f.build(t, export.Options{})
	var names []string
	for _, field := range e.Part.KiCad.Fields {
		names = append(names, field.Name)
	}
	for _, want := range []string{"Value (rating)", "footprint (rating)"} {
		if !slices.Contains(names, want) {
			t.Errorf("fields %v lack %q", names, want)
		}
	}
	writeAndCheck(t, e)
}

var unitName = regexp.MustCompile(`\(symbol "([^"]+)"`)

// UT-48: derived, multi-unit and De Morgan symbols: flattened, units renamed
// <symbolName>_<u>_<s>, canonical hash equal to the library symbol's.
func TestUT48SymbolsFlattenedAndRenamed(t *testing.T) {
	cases := []struct {
		name    string
		library []byte
		symbol  string
		units   []string
	}{
		{"derived", golden(t, "kicad9", "upgraded", "opamp.kicad_sym"), "LM358", []string{"_1_1", "_2_1", "_3_1"}},
		{"multi-unit", golden(t, "kicad9", "upgraded", "opamp.kicad_sym"), "LM2904", []string{"_1_1", "_2_1", "_3_1"}},
		{"de morgan", readTestdata(t, "demorgan.kicad_sym"), "NAND", []string{"_1_1", "_1_2"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := export.ConvertSymbol(c.library, c.symbol, "8f3c1e2a5b7d")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(out), "extends") {
				t.Error("not flattened")
			}
			if demorgan := strings.Contains(string(out), "(body_styles demorgan)"); demorgan != (c.name == "de morgan") {
				t.Errorf("body_styles demorgan written: %v", demorgan)
			}
			var names []string
			for _, match := range unitName.FindAllStringSubmatch(string(out), -1) {
				names = append(names, match[1])
			}
			want := []string{"8f3c1e2a5b7d"}
			for _, unit := range c.units {
				want = append(want, "8f3c1e2a5b7d"+unit)
			}
			if !slices.Equal(names, want) {
				t.Errorf("symbols %v, want %v", names, want)
			}
			if got, lib := canonSymbol(t, out, "8f3c1e2a5b7d"), canonSymbol(t, c.library, c.symbol); got != lib {
				t.Errorf("canonical hash changed")
			}
		})
	}
}

// legacySyntax returns the legacy constructs left in a converted file.
func legacySyntax(t *testing.T, text []byte) []string {
	t.Helper()
	root, err := sexpr.ParseOne(text)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	var walk func(node, parent *sexpr.Node)
	walk = func(node, parent *sexpr.Node) {
		head := sexpr.Head(node)
		switch {
		case head == "module", head == "tstamp", head == "tedit":
			found = append(found, head)
		case head == "id" && sexpr.Head(parent) == "property":
			found = append(found, "property id")
		case head == "fp_text" && (sexpr.Arg(node, 1) == "reference" || sexpr.Arg(node, 1) == "value"):
			found = append(found, "fp_text "+sexpr.Arg(node, 1))
		case head == "width" && strings.HasPrefix(sexpr.Head(parent), "fp_"):
			found = append(found, "bare width")
		case head == "at" && len(node.List) == 3 && sexpr.Head(parent) != "pad":
			found = append(found, "at without angle")
		}
		for i, child := range node.List {
			if !child.IsList && i > 0 && !child.Quoted && (child.Atom == "hide" || child.Atom == "locked") {
				found = append(found, "bare "+child.Atom)
			}
			if child.IsList {
				walk(child, node)
			}
		}
		if (head == "name" || head == "number") && sexpr.Arg(node, 1) == "~" {
			found = append(found, "~ "+head)
		}
	}
	walk(root, nil)
	return found
}

// UT-49: KiCad 6 symbols and footprints come out in current syntax with an unchanged
// canonical hash.
func TestUT49KiCad6InputCurrentSyntax(t *testing.T) {
	for _, symbol := range []struct{ file, name string }{{"device.kicad_sym", "R"}, {"device.kicad_sym", "C_Small"}, {"opamp.kicad_sym", "LM358"}} {
		library := golden(t, "kicad6", "original", symbol.file)
		out, err := export.ConvertSymbol(library, symbol.name, "8f3c1e2a5b7d")
		if err != nil {
			t.Fatal(err)
		}
		if left := legacySyntax(t, out); len(left) > 0 {
			t.Errorf("%s: legacy syntax left: %v", symbol.name, left)
		}
		if canonSymbol(t, out, "8f3c1e2a5b7d") != canonSymbol(t, library, symbol.name) {
			t.Errorf("%s: canonical hash changed", symbol.name)
		}
	}
	for _, name := range []string{"R_0603_1608Metric.kicad_mod", "SOT-23-5.kicad_mod"} {
		module := golden(t, "kicad7", "original", "fp.pretty", name) // KiCad 6 format (20211014)
		out, models, err := export.ConvertFootprint(module, "8f3c1e2a5b7d")
		if err != nil {
			t.Fatal(err)
		}
		if left := legacySyntax(t, out); len(left) > 0 {
			t.Errorf("%s: legacy syntax left: %v", name, left)
		}
		if len(models) != 1 || !strings.HasPrefix(models[0], "${KICAD6_3DMODEL_DIR}/") {
			t.Errorf("%s: models %v", name, models)
		}
		if canonFootprint(t, out) != canonFootprint(t, module) {
			t.Errorf("%s: canonical hash changed", name)
		}
		// Converting the output again changes nothing.
		again, _, err := export.ConvertFootprint(out, "8f3c1e2a5b7d")
		if err != nil || string(again) != string(out) {
			t.Errorf("%s: second conversion changed the output", name)
		}
	}
}

// UT-50: a push onto an existing part keeps id, symbolName, origin, aliases and the
// project's field and file visibilities, and replaces the data.
func TestUT50PushKeepsVisibilities(t *testing.T) {
	f := newFixture(t, "kicad9")
	first := f.build(t, export.Options{})

	existing := first.Part
	existing.Origin = "i-000000000001"
	existing.Aliases = []string{"11111111-2222-4333-8444-555555555555"}
	for i := range existing.KiCad.Fields {
		switch existing.KiCad.Fields[i].Name {
		case "Value":
			existing.KiCad.Fields[i].Visible = false
		case "Manufacturer":
			existing.KiCad.Fields[i].Visible = true
		}
	}
	for i := range existing.Files {
		if existing.Files[i].Role == partfile.RoleImage {
			existing.Files[i].Visibility = partfile.VisibilityLocal
		}
	}

	f.own.Form.Kidra.Description = "Thick film resistor, automotive"
	f.own.Form.Kidra.Manufacturer = "YAGEO"
	e := f.build(t, export.Options{Existing: &existing})
	p := e.Part
	if p.ID != existing.ID || p.SymbolName != existing.SymbolName || p.Origin != "i-000000000001" || !slices.Equal(p.Aliases, existing.Aliases) {
		t.Errorf("identity not kept: %+v", p)
	}
	if p.Kidra.Description != "Thick film resistor, automotive" || p.Kidra.Manufacturer != "YAGEO" {
		t.Errorf("data not replaced: %+v", p.Kidra)
	}
	for _, field := range p.KiCad.Fields {
		switch field.Name {
		case "Value":
			if field.Visible {
				t.Error("Value visibility not kept")
			}
		case "Manufacturer":
			if !field.Visible || field.Value != "YAGEO" {
				t.Errorf("Manufacturer %+v", field)
			}
		}
	}
	for _, file := range p.Files {
		if file.Role == partfile.RoleImage && file.Visibility != partfile.VisibilityLocal {
			t.Errorf("image visibility not kept: %+v", file)
		}
	}
	if p.Hash.Display == first.Part.Hash.Display || p.Hash.Data == first.Part.Hash.Data {
		t.Error("hashes not recomputed")
	}
	writeAndCheck(t, e)
}

// UT-51: a partial push of two keys changes only those; the others that differ are held
// back.
func TestUT51PartialPush(t *testing.T) {
	f := newFixture(t, "kicad9")
	first := f.build(t, export.Options{})
	existing := first.Part

	f.own.Form.Kidra.Description = "new description"
	f.own.Form.Kidra.MPN = "NEW-MPN"
	f.own.Form.Kidra.Manufacturer = "Other"
	f.own.Form.Kidra.Tags = []string{"smd", "new"}
	e := f.build(t, export.Options{Existing: &existing, Fields: []string{"description", "mpn"},
		ExistingSymbol: first.Symbol, ExistingFootprint: first.Footprint})
	k := e.Part.Kidra
	if k.Description != "new description" || k.MPN != "NEW-MPN" {
		t.Errorf("sent keys not changed: %+v", k)
	}
	if k.Manufacturer != "Yageo" || !slices.Equal(k.Tags, []string{"smd"}) {
		t.Errorf("held-back keys changed: %+v", k)
	}
	if !slices.Equal(e.HeldBack, []string{"manufacturer", "tags"}) {
		t.Errorf("held back %v", e.HeldBack)
	}
	if string(e.Symbol) != string(first.Symbol) || string(e.Footprint) != string(first.Footprint) {
		t.Error("symbol or footprint changed")
	}
	writeAndCheck(t, e)

	if _, err := export.Build(context.Background(), f.own, f.sources, export.Options{Existing: &existing, Fields: []string{"colour"}}); err == nil {
		t.Error("unknown key accepted")
	}
}

// UT-52: visibility and model handling by source.
func TestUT52FilesBySource(t *testing.T) {
	t.Run("not redistributable datasheet is local", func(t *testing.T) {
		f := newFixture(t, "kicad9")
		e := f.build(t, export.Options{Defaults: map[string]string{"datasheet": "shared"}, Visibility: map[string]string{"sha256:" + sha(datasheetPDF): "shared"}})
		for _, file := range e.Part.Files {
			if file.Role == partfile.RoleDatasheet && file.Visibility != partfile.VisibilityLocal {
				t.Errorf("datasheet %+v", file)
			}
		}
	})
	t.Run("LFS pointer model stops the export", func(t *testing.T) {
		f := newFixture(t, "kicad9")
		f.sources.Models = exporttest.Models{"3dmodels/R_0603.step": []byte("version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 3\n")}
		_, err := export.Build(context.Background(), f.own, f.sources, export.Options{ID: testID, Origin: testOrigin})
		if !errors.Is(err, export.ErrModelNotReadable) || !strings.Contains(err.Error(), "${KIDRA_3DMODEL_DIR}/R_0603.step") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("missing library model stops the export", func(t *testing.T) {
		f := newFixture(t, "kicad9")
		f.sources.Models = exporttest.Models{}
		_, err := export.Build(context.Background(), f.own, f.sources, export.Options{ID: testID, Origin: testOrigin})
		if !errors.Is(err, export.ErrModelNotReadable) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("stock model not copied, path kept", func(t *testing.T) {
		f := newFixture(t, "kicad9")
		e := f.build(t, export.Options{})
		stock := partfile.File{Role: "3d-model", Source: "kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.wrl"}
		if !slices.Contains(e.Part.Files, stock) {
			t.Errorf("files %+v lack %+v", e.Part.Files, stock)
		}
		for _, file := range e.Files {
			if file.Ext == "wrl" {
				t.Error("stock model copied")
			}
		}
		if !strings.Contains(string(e.Footprint), "${KICAD9_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603_1608Metric.wrl") {
			t.Error("stock path changed")
		}
	})
	t.Run("private model local, from storage", func(t *testing.T) {
		f := newFixture(t, "kicad9")
		e := f.build(t, export.Options{Defaults: map[string]string{"3d-model": "shared"}})
		found := false
		for _, file := range e.Files {
			if file.Hash == sha(privateSTEP) {
				found = true
				if file.Visibility != partfile.VisibilityLocal || string(file.Content) != privateSTEP {
					t.Errorf("private model %+v", file)
				}
			}
		}
		if !found {
			t.Error("private model not listed")
		}
		delete(f.sources.Storage.(exporttest.Storage), sha(privateSTEP))
		if _, err := export.Build(context.Background(), f.own, f.sources, export.Options{ID: testID, Origin: testOrigin}); !errors.Is(err, export.ErrModelNotReadable) {
			t.Errorf("missing private model: %v", err)
		}
	})
	t.Run("model in the Downloads folder stops the export", func(t *testing.T) {
		f := newFixture(t, "kicad9")
		lib := f.sources.Library.(exporttest.Library)
		key := "Resistor_SMD:R_0603_1608Metric"
		lib.Footprints[key] = []byte(strings.Replace(string(lib.Footprints[key]), "${KIDRA_3DMODEL_DIR}/R_0603.step", "/home/me/Downloads/R_0603.step", 1))
		_, err := export.Build(context.Background(), f.own, f.sources, export.Options{ID: testID, Origin: testOrigin})
		if !errors.Is(err, export.ErrModelOutsideLibrary) || !strings.Contains(err.Error(), "/home/me/Downloads/R_0603.step") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("extension off the allowlist stops the export", func(t *testing.T) {
		f := newFixture(t, "kicad9")
		f.own.Form.Files[1].Ext = "svg"
		_, err := export.Build(context.Background(), f.own, f.sources, export.Options{ID: testID, Origin: testOrigin})
		if !errors.Is(err, export.ErrExtension) {
			t.Errorf("err = %v", err)
		}
	})
}

// UT-106: new files with project defaults datasheet = local, image = shared.
func TestUT106NewFilesUseProjectDefaults(t *testing.T) {
	f := newFixture(t, "kicad9")
	f.own.Form.Files[0].Redistributable = true // datasheet
	f.own.Form.Files = append(f.own.Form.Files, dataform.FileRef{Role: "image", Ref: "sha256:" + sha("closed image"), Ext: "jpg"})
	f.sources.Storage.(exporttest.Storage)[sha("closed image")] = []byte("closed image")
	e := f.build(t, export.Options{Defaults: map[string]string{"datasheet": "local", "image": "shared"}})
	got := map[string]string{}
	for _, file := range e.Part.Files {
		got[file.Hash] = file.Visibility
	}
	if got[sha(datasheetPDF)] != "local" || got[sha(photoPNG)] != "shared" || got[sha("closed image")] != "local" {
		t.Errorf("visibilities %v", got)
	}
	writeAndCheck(t, e)
}

func TestNewPartGetsUUID(t *testing.T) {
	f := newFixture(t, "kicad9")
	e, err := export.Build(context.Background(), f.own, f.sources, export.Options{Origin: testOrigin})
	if err != nil {
		t.Fatal(err)
	}
	if !partfile.IsUUIDv4(e.Part.ID) || e.Part.SymbolName != partfile.SymbolNameFor(e.Part.ID) {
		t.Errorf("id %q symbolName %q", e.Part.ID, e.Part.SymbolName)
	}
	root, err := sexpr.ParseOne(e.Symbol)
	if err != nil || sexpr.Arg(sexpr.Children(root, "symbol")[0], 1) != e.Part.SymbolName {
		t.Errorf("symbol name: %v", err)
	}
}

// The same content in two roles (the datasheet also attached as other) stays two entries,
// each with its own flags, as the data form keeps them: the export's kd1 is the own
// version.
func TestSameContentInTwoRoles(t *testing.T) {
	f := newFixture(t, "kicad9")
	f.own.Form.Files = append(f.own.Form.Files,
		dataform.FileRef{Role: "other", Ref: "sha256:" + sha(datasheetPDF), Ext: "pdf", Redistributable: true})
	e := f.build(t, export.Options{})
	got, _ := writeAndCheck(t, e)
	if want := ownVersion(t, f, fixtureModels(f)); got != want || e.Part.Hash.Data != want {
		t.Errorf("export %s != own %s", got, want)
	}
	roles := map[string]bool{}
	for _, file := range e.Part.Files {
		if file.Hash == sha(datasheetPDF) {
			roles[file.Role] = *file.Redistributable
		}
	}
	if len(roles) != 2 || roles["datasheet"] || !roles["other"] {
		t.Errorf("entries of the shared content: %v", roles)
	}
}

// Footprints and symbol libraries older than KiCad 6 (a KiCad 5 module, a missing or
// lower version) are refused with a message naming library and element and asking to
// save them in KiCad first; nothing is converted.
func TestBeforeKiCad6Refused(t *testing.T) {
	footprints := map[string][]byte{
		"KiCad 5 module (reviewer's K5)":       readTestdata(t, "kicad5/K5.kicad_mod"),
		"KiCad 5 module with model (V)":        readTestdata(t, "kicad5/V.kicad_mod"),
		"footprint without version":            []byte(`(footprint "X" (layer "F.Cu") (pad "1" smd rect (at 0 0) (size 1 1) (layers "F.Cu")))`),
		"footprint with a pre-KiCad 6 version": []byte(`(footprint "X" (version 20201220) (layer "F.Cu") (pad "1" smd rect (at 0 0) (size 1 1) (layers "F.Cu")))`),
	}
	for name, module := range footprints {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "kicad9")
			f.sources.Library.(exporttest.Library).Footprints["Resistor_SMD:R_0603_1608Metric"] = module
			_, err := export.Build(context.Background(), f.own, f.sources, export.Options{ID: testID, Origin: testOrigin})
			if !errors.Is(err, export.ErrBeforeKiCad6) || !strings.Contains(err.Error(), "footprint Resistor_SMD:R_0603_1608Metric") ||
				!strings.Contains(err.Error(), "open it in KiCad and save it") {
				t.Errorf("err = %v", err)
			}
		})
	}
	t.Run("symbol library before KiCad 6", func(t *testing.T) {
		f := newFixture(t, "kicad9")
		old := strings.Replace(string(golden(t, "kicad6", "original", "device.kicad_sym")), "(version 20211014)", "(version 20200827)", 1)
		f.sources.Library.(exporttest.Library).Symbols["Device"] = []byte(old)
		_, err := export.Build(context.Background(), f.own, f.sources, export.Options{ID: testID, Origin: testOrigin})
		if !errors.Is(err, export.ErrBeforeKiCad6) || !strings.Contains(err.Error(), "symbol Device:R") {
			t.Errorf("err = %v", err)
		}
	})
}
