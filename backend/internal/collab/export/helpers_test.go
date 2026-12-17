package export_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/export"
	"kidra/internal/collab/export/exporttest"
	"kidra/internal/collab/partfile"
	"kidra/internal/library/modelsource"
)

const (
	testID     = "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90"
	testOrigin = "i-4f9a2c71e0b3"
)

func golden(t *testing.T, parts ...string) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "kicad", "canon", "testdata"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func boolPtr(b bool) *bool { return &b }

const (
	datasheetPDF = "%PDF-1.4 datasheet"
	photoPNG     = "\x89PNG photo"
	privateSTEP  = "ISO-10303-21; private"
	librarySTEP  = "ISO-10303-21; library"
)

// fixture is a resistor whose footprint has a stock, a library and a private model, with
// a datasheet, an image and a URL-only app note.
type fixture struct {
	own     export.OwnPart
	sources export.Sources
}

// newFixture uses the KiCad version's upgraded library files, or with kicad "kicad6-original"
// the KiCad 6 files as KiCad 6 wrote them.
func newFixture(t *testing.T, kicad string) fixture {
	t.Helper()
	which := "upgraded"
	if version, ok := strings.CutSuffix(kicad, "-original"); ok {
		kicad, which = version, "original"
	}
	// KiCad 6's own library footprints still use the KiCad 5 format, which the exporter
	// refuses; the KiCad 6 format footprints are those of the 7.0 tag (version 20211014).
	fpKicad := kicad
	if kicad == "kicad6" && which == "original" {
		fpKicad = "kicad7"
	}
	footprint := strings.TrimSpace(string(golden(t, fpKicad, which, "fp.pretty", "R_0603_1608Metric.kicad_mod")))
	footprint = footprint[:len(footprint)-1] + // before the final ")"
		"\t(model \"${KIDRA_3DMODEL_DIR}/R_0603.step\")\n" +
		"\t(model \"${KIDRA_PRIVATE_3DMODELS}/" + sha(privateSTEP) + ".step\")\n)\n"
	lib := exporttest.Library{
		Symbols:    map[string][]byte{"Device": golden(t, kicad, which, "device.kicad_sym")},
		Footprints: map[string][]byte{"Resistor_SMD:R_0603_1608Metric": []byte(footprint)},
	}
	form := dataform.DataForm{V: dataform.Version, Kidra: partfile.Kidra{
		Category: "Resistors", Designator: "R", Description: "Thick film resistor", Tags: []string{"smd"},
		Value: partfile.NumericValue(10000, "Ohm"), Manufacturer: "Yageo", MPN: "RC0603FR-0710KL", Status: "Active",
		Ratings:       []partfile.Rating{{Key: "Tolerance", Value: "1%"}},
		Distributors:  []partfile.Distributor{{Name: "Mouser", Number: "603-RC0603FR-0710KL"}},
		FootprintName: "R_0603_1608Metric",
	}}
	form.Files = []dataform.FileRef{
		{Role: "datasheet", Ref: "sha256:" + sha(datasheetPDF), Ext: "pdf", SourceURL: "https://example.com/r.pdf"},
		{Role: "image", Ref: "sha256:" + sha(photoPNG), Ext: "png", Redistributable: true},
		{Role: "other", Ref: "url:https://example.com/note.pdf", SourceURL: "https://example.com/note.pdf"},
		{Role: "3d-model", Ref: "path:private:" + sha(privateSTEP) + ".step", Ext: "step"},
	}
	return fixture{
		own: export.OwnPart{Form: form, ValueText: "10k",
			Symbol:    export.Element{Library: "Device", Name: "R"},
			Footprint: export.Element{Library: "Resistor_SMD", Name: "R_0603_1608Metric"}},
		sources: export.Sources{
			Library:  lib,
			Models:   exporttest.Models{"3dmodels/R_0603.step": []byte(librarySTEP)},
			Storage:  exporttest.Storage{sha(datasheetPDF): []byte(datasheetPDF), sha(photoPNG): []byte(photoPNG), sha(privateSTEP): []byte(privateSTEP)},
			Resolver: modelsource.Resolver{ModelDir: "3dmodels"},
		},
	}
}

func (f fixture) build(t *testing.T, opt export.Options) export.Export {
	t.Helper()
	if opt.Existing == nil && opt.ID == "" {
		opt.ID, opt.Origin = testID, testOrigin
	}
	e, err := export.Build(context.Background(), f.own, f.sources, opt)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return e
}

// ownVersion is the own version of the fixture as ownform computes it: the data form
// with the library symbol's and footprint's canonical hashes and every footprint model.
func ownVersion(t *testing.T, f fixture, footprintModels []dataform.FileRef) string {
	t.Helper()
	form := f.own.Form
	form.Files = append(append([]dataform.FileRef(nil), form.Files...), footprintModels...)
	symbol, err := f.sources.Library.Symbol(f.own.Symbol.Library, f.own.Symbol.Name)
	if err != nil {
		t.Fatal(err)
	}
	form.Symbol = canonSymbol(t, symbol, f.own.Symbol.Name)
	if f.own.Footprint.Name != "" {
		footprint, err := f.sources.Library.Footprint(f.own.Footprint.Library, f.own.Footprint.Name)
		if err != nil {
			t.Fatal(err)
		}
		form.Footprint = canonFootprint(t, footprint)
	}
	version, err := dataform.DataHash(form)
	if err != nil {
		t.Fatal(err)
	}
	return version
}

// writeAndCheck writes the export into a temp .kidra folder, validates it as module 1
// does and returns the folder's data hash.
func writeAndCheck(t *testing.T, e export.Export) (string, string) {
	t.Helper()
	kidra := t.TempDir()
	dir, err := exporttest.WriteFolder(kidra, e)
	if err != nil {
		t.Fatal(err)
	}
	if problems := dataform.Validate(e.Part, dir); len(problems) > 0 {
		t.Fatalf("exported folder invalid: %v", problems)
	}
	form, err := dataform.FromPartFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := dataform.DataHash(form)
	if err != nil {
		t.Fatal(err)
	}
	return hash, kidra
}
