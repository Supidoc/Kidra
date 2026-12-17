package generate_test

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

func golden(t *testing.T, parts ...string) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "kicad", "canon", "testdata"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

const (
	datasheetPDF = "%PDF-1.4 datasheet"
	privateSTEP  = "ISO-10303-21; private"
	librarySTEP  = "ISO-10303-21; library"
)

// partSpec describes a test part exported from the canonical form's golden fixtures.
type partSpec struct {
	id        string
	kicad     string // kicad6 … kicad9; with "-original" the files as that KiCad wrote them
	symbolLib string // device.kicad_sym or opamp.kicad_sym
	symbol    string
	footprint string // "" = no footprint
	ratings   []partfile.Rating
	extraLib  string // replaces the symbol library text when set
}

func specLibrary(t *testing.T, spec partSpec) (string, string) {
	kicad, which := spec.kicad, "upgraded"
	if version, ok := strings.CutSuffix(kicad, "-original"); ok {
		kicad, which = version, "original"
	}
	return kicad, which
}

// exportPart builds a part with the exporter: a stock model from the fixture footprint,
// plus a shared library model and a local private model, and a local datasheet.
func exportPart(t *testing.T, spec partSpec) export.Export {
	t.Helper()
	kicad, which := specLibrary(t, spec)
	symbolLibrary := []byte(spec.extraLib)
	if spec.extraLib == "" {
		symbolLibrary = golden(t, kicad, which, spec.symbolLib)
	}
	lib := exporttest.Library{Symbols: map[string][]byte{"Lib": symbolLibrary}, Footprints: map[string][]byte{}}
	own := export.OwnPart{
		Form: dataform.DataForm{V: dataform.Version, Kidra: partfile.Kidra{
			Category: "Test", Designator: "U", Description: "Test part " + spec.symbol, Tags: []string{"test"},
			Value: partfile.RawValue(spec.symbol), Manufacturer: "ACME", MPN: "MPN-" + spec.symbol, Status: "Active",
			Ratings: spec.ratings, Distributors: []partfile.Distributor{{Name: "Mouser", Number: "123"}},
		}},
		ValueText: spec.symbol,
		Symbol:    export.Element{Library: "Lib", Name: spec.symbol},
	}
	own.Form.Files = []dataform.FileRef{{Role: "datasheet", Ref: "sha256:" + sha(datasheetPDF), Ext: "pdf"}}
	if spec.footprint != "" {
		// KiCad 6's own library footprints still use the KiCad 5 format, which the exporter
		// refuses; the KiCad 6 format footprints are those of the 7.0 tag (version 20211014).
		fpKicad := kicad
		if kicad == "kicad6" && which == "original" {
			fpKicad = "kicad7"
		}
		footprint := strings.TrimSpace(string(golden(t, fpKicad, which, "fp.pretty", spec.footprint+".kicad_mod")))
		footprint = footprint[:len(footprint)-1] +
			"\t(model \"${KIDRA_3DMODEL_DIR}/" + spec.footprint + ".step\" (offset (xyz 0 0 1)))\n" +
			"\t(model \"${KIDRA_PRIVATE_3DMODELS}/" + sha(privateSTEP) + ".step\")\n)\n"
		lib.Footprints["Fp:"+spec.footprint] = []byte(footprint)
		own.Footprint = export.Element{Library: "Fp", Name: spec.footprint}
	}
	e, err := export.Build(context.Background(), own, export.Sources{
		Library:  lib,
		Models:   exporttest.Models{"3dmodels/" + spec.footprint + ".step": []byte(librarySTEP + spec.footprint)},
		Storage:  exporttest.Storage{sha(datasheetPDF): []byte(datasheetPDF), sha(privateSTEP): []byte(privateSTEP)},
		Resolver: modelsource.Resolver{ModelDir: "3dmodels"},
	}, export.Options{ID: spec.id, Origin: "i-4f9a2c71e0b3"})
	if err != nil {
		t.Fatalf("export %s: %v", spec.symbol, err)
	}
	return e
}

// project writes the parts into a new .kidra folder and returns its path.
func project(t *testing.T, exports ...export.Export) string {
	t.Helper()
	kidra := filepath.Join(t.TempDir(), ".kidra")
	for _, e := range exports {
		if _, err := exporttest.WriteFolder(kidra, e); err != nil {
			t.Fatal(err)
		}
	}
	return kidra
}

var (
	idR      = "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90"
	idOpamp  = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	idC      = "c0ffee00-1111-4222-8333-444455556666"
	idAliasA = "aaaaaaaa-1111-4222-8333-444455556666"
	idAliasB = "bbbbbbbb-1111-4222-8333-444455556666"
)

func standardParts(t *testing.T) []export.Export {
	return []export.Export{
		exportPart(t, partSpec{id: idR, kicad: "kicad9", symbolLib: "device.kicad_sym", symbol: "R", footprint: "R_0603_1608Metric"}),
		exportPart(t, partSpec{id: idOpamp, kicad: "kicad8", symbolLib: "opamp.kicad_sym", symbol: "LM358", footprint: "SOT-23-5"}),
		exportPart(t, partSpec{id: idC, kicad: "kicad6-original", symbolLib: "device.kicad_sym", symbol: "C_Small"}),
	}
}
