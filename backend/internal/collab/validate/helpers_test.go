package validate_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/export"
	"kidra/internal/collab/export/exporttest"
	"kidra/internal/collab/generate"
	"kidra/internal/collab/partfile"
	"kidra/internal/collab/validate"
	"kidra/internal/gitrepo"
	"kidra/internal/kicad/libtable"
	"kidra/internal/library/modelsource"
)

func golden(t testing.TB, parts ...string) []byte {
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
	librarySTEP  = "ISO-10303-21; library R_0603"
)

// Ids of the standard test parts.
const (
	idR = "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90"
	idC = "c0ffee00-1111-4222-8333-444455556666"
)

type partSpec struct {
	id           string
	manufacturer string
	mpn          string
	aliases      []string
}

// exportPart exports a resistor with the real exporter: a stock-format KiCad 9 symbol and
// footprint, a shared library model, a local private model and a local datasheet.
func exportPart(t testing.TB, spec partSpec) export.Export {
	t.Helper()
	footprint := strings.TrimSpace(string(golden(t, "kicad9", "upgraded", "fp.pretty", "R_0603_1608Metric.kicad_mod")))
	footprint = footprint[:len(footprint)-1] +
		"\t(model \"${KIDRA_3DMODEL_DIR}/R_0603.step\")\n" +
		"\t(model \"${KIDRA_PRIVATE_3DMODELS}/" + sha(privateSTEP) + ".step\")\n)\n"
	lib := exporttest.Library{
		Symbols:    map[string][]byte{"Lib": golden(t, "kicad9", "upgraded", "device.kicad_sym")},
		Footprints: map[string][]byte{"Fp:R_0603": []byte(footprint)},
	}
	manufacturer := spec.manufacturer
	if manufacturer == "" {
		manufacturer = "Yageo"
	}
	own := export.OwnPart{
		Form: dataform.DataForm{V: dataform.Version, Kidra: partfile.Kidra{
			Category: "Resistors", Designator: "R", Description: "Resistor " + spec.mpn, Tags: []string{"smd"},
			Value: partfile.NumericValue(10000, "Ohm"), Manufacturer: manufacturer, MPN: spec.mpn, Status: "Active",
			Distributors: []partfile.Distributor{{Name: "Mouser", Number: "603-" + spec.mpn}},
		}},
		ValueText: "10k",
		Symbol:    export.Element{Library: "Lib", Name: "R"},
		Footprint: export.Element{Library: "Fp", Name: "R_0603"},
	}
	own.Form.Files = []dataform.FileRef{{Role: "datasheet", Ref: "sha256:" + sha(datasheetPDF), Ext: "pdf", Redistributable: true}}
	e, err := export.Build(context.Background(), own, export.Sources{
		Library:  lib,
		Models:   exporttest.Models{"3dmodels/R_0603.step": []byte(librarySTEP)},
		Storage:  exporttest.Storage{sha(datasheetPDF): []byte(datasheetPDF), sha(privateSTEP): []byte(privateSTEP)},
		Resolver: modelsource.Resolver{ModelDir: "3dmodels"},
	}, export.Options{ID: spec.id, Origin: "i-4f9a2c71e0b3"})
	if err != nil {
		t.Fatalf("export %s: %v", spec.id, err)
	}
	e.Part.Aliases = spec.aliases // aliases are in no hash
	return e
}

// writeProject writes a complete project into dir: the exported parts, the generated
// output, project.json and a schematic that places every part (and its aliases) and a
// stock resistor.
func writeProject(t testing.TB, dir, projectJSON string, exports ...export.Export) {
	t.Helper()
	kidra := filepath.Join(dir, ".kidra")
	var placed []string
	for _, e := range exports {
		if _, err := exporttest.WriteFolder(kidra, e); err != nil {
			t.Fatal(err)
		}
		placed = append(placed, generate.OutputNames(e.Part)...)
	}
	regenerate(t, dir)
	writeFile(t, filepath.Join(kidra, "project.json"), projectJSON)
	writeFile(t, filepath.Join(dir, "proj.kicad_pro"), "{}\n")
	for kind, entry := range generate.LibraryEntries() {
		table, _, err := libtable.Ensure(nil, kind, entry)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, kind.FileName()), string(table))
	}
	libIDs := []string{"Device:R"}
	for _, name := range placed {
		libIDs = append(libIDs, "kidra-prj:"+name)
	}
	writeFile(t, filepath.Join(dir, "proj.kicad_sch"), schematicText(libIDs...))
}

// regenerate runs the generator over the project's .kidra folder.
func regenerate(t testing.TB, dir string) {
	t.Helper()
	kidra := filepath.Join(dir, ".kidra")
	outputs, err := generate.Generate(os.DirFS(kidra))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(kidra, "kicad"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := generate.Write(filepath.Join(kidra, "kicad"), outputs); err != nil {
		t.Fatal(err)
	}
}

// schematicText is a minimal schematic placing one symbol per lib_id.
func schematicText(libIDs ...string) string {
	var b strings.Builder
	b.WriteString("(kicad_sch\n\t(version 20250114)\n\t(generator \"eeschema\")\n\t(lib_symbols)\n")
	for i, libID := range libIDs {
		fmt.Fprintf(&b, "\t(symbol\n\t\t(lib_id %q)\n\t\t(at 0 0 0)\n\t\t(unit 1)\n", libID)
		fmt.Fprintf(&b, "\t\t(property \"Reference\" \"X%d\" (at 0 0 0))\n", i+1)
		fmt.Fprintf(&b, "\t\t(instances (project \"proj\" (path \"/\" (reference \"X%d\") (unit 1))))\n\t)\n", i+1)
	}
	b.WriteString(")\n")
	return b.String()
}

func writeFile(t testing.TB, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// cleanProject writes the standard project: two parts, nothing to report.
func cleanProject(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	writeProject(t, dir, "{}\n",
		exportPart(t, partSpec{id: idR, mpn: "RC0603FR-0710KL"}),
		exportPart(t, partSpec{id: idC, mpn: "RC0603FR-0722KL"}))
	return dir
}

// sharedModel is the path of the standard parts' shared library model.
func sharedModel() string { return ".kidra/files/shared/" + sha(librarySTEP) + ".step" }

func codes(report validate.Report) []string {
	var list []string
	for _, finding := range report.Findings {
		list = append(list, finding.Code)
	}
	return list
}

// find returns the findings with the code.
func find(report validate.Report, code string) []validate.Finding {
	var found []validate.Finding
	for _, finding := range report.Findings {
		if finding.Code == code {
			found = append(found, finding)
		}
	}
	return found
}

func requireCode(t *testing.T, report validate.Report, code string, severity validate.Severity) validate.Finding {
	t.Helper()
	found := find(report, code)
	if len(found) == 0 {
		t.Fatalf("no %s finding; got %v", code, report.Findings)
	}
	if found[0].Severity != severity {
		t.Fatalf("%s is a %s, want %s", code, found[0].Severity, severity)
	}
	return found[0]
}

func requireNoCode(t *testing.T, report validate.Report, code ...string) {
	t.Helper()
	for _, finding := range report.Findings {
		if slices.Contains(code, finding.Code) {
			t.Fatalf("unexpected %v", finding)
		}
	}
}

func requireClean(t *testing.T, report validate.Report) {
	t.Helper()
	if len(report.Findings) != 0 {
		t.Fatalf("want no findings, got:\n%s", findingsText(report))
	}
}

func findingsText(report validate.Report) string {
	var lines []string
	for _, finding := range report.Findings {
		lines = append(lines, finding.String())
	}
	return strings.Join(lines, "\n")
}

type gitrepoGit = gitrepo.Git

func gitrepoLookup(t testing.TB) (*gitrepo.Git, error) { return gitrepo.LookupGit() }
