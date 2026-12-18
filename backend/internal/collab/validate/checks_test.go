package validate_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kidra/internal/collab/validate"
)

func TestCleanProjectHasContent(t *testing.T) {
	dir := cleanProject(t)
	for _, name := range []string{
		sharedModel(),
		".kidra/files/local/" + sha(datasheetPDF) + ".pdf",
		".kidra/files/local/" + sha(privateSTEP) + ".step",
		".kidra/parts/" + idR + "/footprint.kicad_mod",
		".kidra/kicad/kidra-prj.kicad_symdir/8f3c1e2a5b7d.kicad_sym",
		".kidra/kicad/kidra-prj.pretty/8f3c1e2a5b7d.kicad_mod",
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

// UT-119: a shared file at 79 %, 81 % and 101 % of sharedFileLimit: pass, warning, error.
func TestUT119SharedFileLimit(t *testing.T) {
	size, err := os.Stat(filepath.Join(cleanProject(t), sharedModel()))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		percent int64
		code    string
		sev     validate.Severity
	}{{79, "", ""}, {81, validate.CodeSharedFileNearLimit, validate.SeverityWarning}, {101, validate.CodeSharedFileTooLarge, validate.SeverityError}} {
		t.Run(fmt.Sprint(c.percent), func(t *testing.T) {
			dir := cleanProject(t)
			limit := size.Size() * 100 / c.percent
			writeFile(t, filepath.Join(dir, ".kidra/project.json"), fmt.Sprintf(`{"sharedFileLimit": %d}`, limit))
			report := validate.Run(os.DirFS(dir), validate.Options{})
			if c.code == "" {
				requireClean(t, report)
				return
			}
			finding := requireCode(t, report, c.code, c.sev)
			if finding.Path != sharedModel() || len(report.Findings) != 1 {
				t.Fatalf("findings %v", report.Findings)
			}
		})
	}
}

// UT-120: a shared file not named by its hash, not listed, listed only as local, or
// listed only as not redistributable: each fails.
func TestUT120SharedFiles(t *testing.T) {
	cases := []struct {
		name, file, content, code string
	}{
		{"not named by its hash", sha("other") + ".step", "content", validate.CodeSharedFileHash},
		{"bad name", "model.step", "content", validate.CodeSharedFileName},
		{"not listed", sha("unlisted") + ".step", "unlisted", validate.CodeSharedFileUnlisted},
		{"listed only as local", sha(datasheetPDF) + ".pdf", datasheetPDF, validate.CodeSharedFileListedLocal},
		{"not redistributable", sha(privateSTEP) + ".step", privateSTEP, validate.CodeSharedFileNotRedistributable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := cleanProject(t)
			writeFile(t, filepath.Join(dir, ".kidra/files/shared", c.file), c.content)
			report := validate.Run(os.DirFS(dir), validate.Options{})
			finding := requireCode(t, report, c.code, validate.SeverityError)
			if finding.Path != ".kidra/files/shared/"+c.file {
				t.Fatalf("path %s", finding.Path)
			}
		})
	}

	t.Run("missing shared file", func(t *testing.T) {
		dir := cleanProject(t)
		if err := os.Remove(filepath.Join(dir, sharedModel())); err != nil {
			t.Fatal(err)
		}
		report := validate.Run(os.DirFS(dir), validate.Options{})
		if got := find(report, validate.CodeSharedFileMissing); len(got) != 2 {
			t.Fatalf("want both parts reported, got %v", report.Findings)
		}
	})
}

// The agent's half of check 5: a shared file whose hash is a private model fails.
func TestPrivateModelHook(t *testing.T) {
	dir := cleanProject(t)
	private := sha(librarySTEP)
	report := validate.Run(os.DirFS(dir), validate.Options{PrivateModel: func(hash string) bool { return hash == private }})
	finding := requireCode(t, report, validate.CodePrivateModel, validate.SeverityError)
	if finding.Path != sharedModel() || len(report.Findings) != 1 {
		t.Fatalf("findings %v", report.Findings)
	}
	requireClean(t, validate.Run(os.DirFS(dir), validate.Options{PrivateModel: func(string) bool { return false }}))
}

func lfsPointer(oid string, size int) string {
	return fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", oid, size)
}

// UT-125: a clone without Git LFS: a shared model that is a pointer whose oid matches
// its name is reported missing (warning); a pointer whose oid doesn't fails.
func TestUT125LFSPointers(t *testing.T) {
	dir := cleanProject(t)
	writeFile(t, filepath.Join(dir, sharedModel()), lfsPointer(sha(librarySTEP), len(librarySTEP)))
	report := validate.Run(os.DirFS(dir), validate.Options{})
	finding := requireCode(t, report, validate.CodeLFSPointer, validate.SeverityWarning)
	if finding.Path != sharedModel() || len(report.Findings) != 1 || report.ExitCode() != 0 {
		t.Fatalf("findings %v", report.Findings)
	}

	writeFile(t, filepath.Join(dir, sharedModel()), lfsPointer(sha("something else"), 14))
	report = validate.Run(os.DirFS(dir), validate.Options{})
	finding = requireCode(t, report, validate.CodeSharedFileHash, validate.SeverityError)
	if finding.Path != sharedModel() {
		t.Fatalf("findings %v", report.Findings)
	}
	requireNoCode(t, report, validate.CodeLFSPointer)

	// The size check uses the size the pointer names.
	writeFile(t, filepath.Join(dir, sharedModel()), lfsPointer(sha(librarySTEP), 2000))
	writeFile(t, filepath.Join(dir, ".kidra/project.json"), `{"sharedFileLimit": 1000}`)
	report = validate.Run(os.DirFS(dir), validate.Options{})
	requireCode(t, report, validate.CodeSharedFileTooLarge, validate.SeverityError)
}

func TestDuplicates(t *testing.T) {
	dir := t.TempDir()
	ids := []string{idR, idC, "d0d0d0d0-1111-4222-8333-444455556666", "e0e0e0e0-1111-4222-8333-444455556666", "f0f0f0f0-1111-4222-8333-444455556666"}
	writeProject(t, dir, "{}",
		exportPart(t, partSpec{id: ids[0], manufacturer: "Yageo", mpn: "RC0603FR-0710KL"}),
		exportPart(t, partSpec{id: ids[1], manufacturer: "YAGEO", mpn: "rc0603fr-0710kl"}),
		exportPart(t, partSpec{id: ids[2], manufacturer: "Vishay", mpn: "RC0603FR-0710KL"}),
		exportPart(t, partSpec{id: ids[3], manufacturer: "Yageo", mpn: ""}),
		exportPart(t, partSpec{id: ids[4], manufacturer: "Yageo", mpn: ""}),
	)
	report := validate.Run(os.DirFS(dir), validate.Options{})
	found := find(report, validate.CodeDuplicatePart)
	if len(found) != 2 || len(report.Findings) != 2 {
		t.Fatalf("findings:\n%s", findingsText(report))
	}
	for i, finding := range found {
		if finding.Path != ".kidra/parts/"+ids[i]+"/part.json" || !strings.Contains(finding.Message, ids[1-i]) {
			t.Fatalf("finding %v", finding)
		}
	}
}

func TestConflictMarkers(t *testing.T) {
	dir := cleanProject(t)
	name := filepath.Join(dir, ".kidra/parts", idR, "footprint.kicad_mod")
	content, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, name, "<<<<<<< HEAD\n"+string(content)+"=======\n"+string(content)+">>>>>>> theirs\n")
	report := validate.Run(os.DirFS(dir), validate.Options{})
	finding := requireCode(t, report, validate.CodeConflictMarker, validate.SeverityError)
	if finding.Path != ".kidra/parts/"+idR+"/footprint.kicad_mod" || !strings.Contains(finding.Message, "line 1") {
		t.Fatalf("finding %v", finding)
	}
	// Only the broken part is Invalid; its outputs aren't judged again.
	if got := report.InvalidParts(); len(got) != 1 || got[0] != idR {
		t.Fatalf("invalid parts %v\n%s", got, findingsText(report))
	}
	requireNoCode(t, report, validate.CodeOutputChanged, validate.CodeGenerate)
}

func TestPartProblems(t *testing.T) {
	dir := cleanProject(t)
	name := filepath.Join(dir, ".kidra/parts", idR, "part.json")
	content, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, name, strings.Replace(string(content), `"Resistors"`, `"Capacitors"`, 1))
	report := validate.Run(os.DirFS(dir), validate.Options{})
	finding := requireCode(t, report, "data-hash-mismatch", validate.SeverityError)
	if finding.Path != ".kidra/parts/"+idR+"/part.json" || !strings.HasPrefix(finding.Message, "hash.data: ") {
		t.Fatalf("finding %v", finding)
	}

	writeFile(t, name, strings.Replace(string(content), `"format": 1`, `"format": 2`, 1))
	report = validate.Run(os.DirFS(dir), validate.Options{})
	requireCode(t, report, "unknown-format", validate.SeverityError)

	writeFile(t, name, string(content))
	writeFile(t, filepath.Join(dir, ".kidra/parts", idR, "symbol.kicad_sym"), strings.Repeat(" ", 1<<20+1))
	report = validate.Run(os.DirFS(dir), validate.Options{})
	if got := find(report, validate.CodeTooLarge); len(got) != 1 {
		t.Fatalf("want one too-large finding:\n%s", findingsText(report))
	}
}

// UT-58 through the assembled validate: a hand-edited output file fails and is named.
func TestOutputChecks(t *testing.T) {
	dir := cleanProject(t)
	output := ".kidra/kicad/kidra-prj.kicad_symdir/8f3c1e2a5b7d.kicad_sym"
	writeFile(t, filepath.Join(dir, output), "(kicad_symbol_lib)\n")
	writeFile(t, filepath.Join(dir, ".kidra/kicad/kidra-prj.pretty/000000000000.kicad_mod"), "(footprint)\n")
	if err := os.Remove(filepath.Join(dir, ".kidra/kicad/kidra-prj.pretty/c0ffee001111.kicad_mod")); err != nil {
		t.Fatal(err)
	}
	report := validate.Run(os.DirFS(dir), validate.Options{})
	if requireCode(t, report, validate.CodeOutputChanged, validate.SeverityError).Path != output {
		t.Fatal(report.Findings)
	}
	requireCode(t, report, validate.CodeOutputExtra, validate.SeverityError)
	requireCode(t, report, validate.CodeOutputMissing, validate.SeverityError)
	if !strings.Contains(report.Findings[0].Message, "kidra project generate") {
		t.Fatal(report.Findings[0])
	}
}

func TestUnusedAlias(t *testing.T) {
	dir := t.TempDir()
	alias := "aaaaaaaa-1111-4222-8333-444455556666"
	writeProject(t, dir, "{}", exportPart(t, partSpec{id: idR, mpn: "X", aliases: []string{alias}}))
	requireClean(t, validate.Run(os.DirFS(dir), validate.Options{}))
	writeFile(t, filepath.Join(dir, "proj.kicad_sch"), schematicText("kidra-prj:8f3c1e2a5b7d"))
	report := validate.Run(os.DirFS(dir), validate.Options{})
	finding := requireCode(t, report, validate.CodeUnusedAlias, validate.SeverityWarning)
	if !strings.Contains(finding.Message, alias) || len(report.Findings) != 1 {
		t.Fatalf("findings %v", report.Findings)
	}
}

// Check 8 and UT-67.
func TestSchematicChecks(t *testing.T) {
	dir := cleanProject(t)
	own := "Kidra:3f6c2a1e-8b4d-4c7a-9e2f-1a2b3c4d5e6f"
	writeFile(t, filepath.Join(dir, "proj.kicad_sch"), schematicText(
		"Device:R", "power:GND", "kidra-prj:8f3c1e2a5b7d", "kidra-prj:c0ffee001111",
		"kidra-prj:0123456789ab", own, "MyLib:Thing", "Allowed:Thing"))
	writeFile(t, filepath.Join(dir, ".kidra/project.json"), `{"allowedLibraries": ["Allowed"]}`)
	report := validate.Run(os.DirFS(dir), validate.Options{})
	if f := requireCode(t, report, validate.CodeUnknownProjectPart, validate.SeverityError); !strings.Contains(f.Message, "X5") || f.Path != "proj.kicad_sch" {
		t.Fatal(f)
	}
	if f := requireCode(t, report, validate.CodeOwnLibraryPart, validate.SeverityWarning); !strings.Contains(f.Message, own) {
		t.Fatal(f)
	}
	notAllowed := find(report, validate.CodeLibraryNotAllowed)
	if len(notAllowed) != 1 || !strings.Contains(notAllowed[0].Message, "MyLib:Thing") || notAllowed[0].Severity != validate.SeverityWarning {
		t.Fatalf("findings:\n%s", findingsText(report))
	}
	if len(report.Findings) != 3 {
		t.Fatalf("findings:\n%s", findingsText(report))
	}

	// The CLI's own Kidra nicknames replace the part id guess.
	report = validate.Run(os.DirFS(dir), validate.Options{KidraLibraries: map[string]bool{"Other": true}})
	requireNoCode(t, report, validate.CodeOwnLibraryPart)
	if len(find(report, validate.CodeLibraryNotAllowed)) != 2 {
		t.Fatalf("findings:\n%s", findingsText(report))
	}
}

func TestHierarchicalSchematic(t *testing.T) {
	dir := cleanProject(t)
	root := strings.Replace(schematicText("Device:R"), "(lib_symbols)",
		`(lib_symbols) (sheet (property "Sheetname" "sub") (property "Sheetfile" "sheets\\sub.kicad_sch"))`, 1)
	writeFile(t, filepath.Join(dir, "proj.kicad_sch"), root)
	writeFile(t, filepath.Join(dir, "sheets/sub.kicad_sch"), schematicText("kidra-prj:8f3c1e2a5b7d", "kidra-prj:c0ffee001111", "kidra-prj:ffffffffffff"))
	report := validate.Run(os.DirFS(dir), validate.Options{})
	if f := requireCode(t, report, validate.CodeUnknownProjectPart, validate.SeverityError); f.Path != "sheets/sub.kicad_sch" {
		t.Fatal(f)
	}

	writeFile(t, filepath.Join(dir, "proj.kicad_sch"), strings.Replace(root, `sheets\\sub`, `/abs/sub`, 1))
	report = validate.Run(os.DirFS(dir), validate.Options{})
	requireCode(t, report, validate.CodeSchematicUnreadable, validate.SeverityWarning)

	if err := os.Remove(filepath.Join(dir, "proj.kicad_pro")); err != nil {
		t.Fatal(err)
	}
	report = validate.Run(os.DirFS(dir), validate.Options{})
	requireCode(t, report, validate.CodeNoSchematic, validate.SeverityWarning)
}
