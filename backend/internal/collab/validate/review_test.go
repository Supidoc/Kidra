package validate_test

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"kidra/internal/collab/validate"
)

func workTree(t *testing.T, project string) validate.Report {
	t.Helper()
	g, err := gitrepoLookup(t)
	if err != nil {
		t.Skip(err)
	}
	source, err := validate.WorkTree(context.Background(), g, project)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	return validate.Run(source.FS, source.Options())
}

// Review 1: schematics are never read through a symlink, and no content of a file that
// isn't a schematic reaches a message.
func TestSchematicSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	_, _, project := gitRepo(t)
	root := filepath.Join(project, "proj.kicad_sch")

	// The root sheet links to /dev/zero: refused, never read.
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/zero", root); err != nil {
		t.Fatal(err)
	}
	report := workTree(t, project)
	if f := requireCode(t, report, validate.CodeSchematicNotRegular, validate.SeverityError); f.Path != "proj.kicad_sch" {
		t.Fatal(f)
	}

	// A sheet links to a file outside the project; another sheet is a non-schematic in
	// the project. Neither's content is quoted.
	outside := filepath.Join(t.TempDir(), "secret.kicad_sch")
	writeFile(t, outside, "(topsecret_outside_atom)\n")
	writeFile(t, filepath.Join(project, "inside.kicad_sch"), "(topsecret_inside_atom)\n")
	if err := os.Symlink(outside, filepath.Join(project, "linked.kicad_sch")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, sheets(schematicText("Device:R"), "linked.kicad_sch", "inside.kicad_sch", "../escape.kicad_sch"))
	report = workTree(t, project)
	for _, f := range report.Findings {
		if strings.Contains(f.Message, "topsecret") {
			t.Fatalf("content leaked: %v", f)
		}
	}
	if f := requireCode(t, report, validate.CodeSchematicNotRegular, validate.SeverityError); f.Path != "linked.kicad_sch" {
		t.Fatal(f)
	}
	if got := find(report, validate.CodeSchematicUnreadable); len(got) != 2 {
		t.Fatalf("findings:\n%s", findingsText(report))
	}
}

// sheets adds sheet symbols for the files to a schematic.
func sheets(schematic string, files ...string) string {
	var b strings.Builder
	for i, file := range files {
		fmt.Fprintf(&b, ` (sheet (property "Sheetname" "s%d") (property "Sheetfile" %q))`, i, file)
	}
	return strings.Replace(schematic, "(lib_symbols)", "(lib_symbols)"+b.String(), 1)
}

// Review 3: a broken sheet reference skips only that sheet.
func TestBrokenSheetKeepsOthers(t *testing.T) {
	dir := cleanProject(t)
	writeFile(t, filepath.Join(dir, "proj.kicad_sch"), sheets(schematicText("Device:R", "kidra-prj:8f3c1e2a5b7d"), "missing.kicad_sch", "good.kicad_sch"))
	writeFile(t, filepath.Join(dir, "good.kicad_sch"), schematicText("kidra-prj:c0ffee001111", "kidra-prj:ffffffffffff"))
	report := validate.Run(os.DirFS(dir), validate.Options{})
	if f := requireCode(t, report, validate.CodeSchematicUnreadable, validate.SeverityWarning); f.Path != "missing.kicad_sch" || !strings.Contains(f.Message, "proj.kicad_sch") {
		t.Fatal(f)
	}
	if f := requireCode(t, report, validate.CodeUnknownProjectPart, validate.SeverityError); f.Path != "good.kicad_sch" {
		t.Fatal(f)
	}
}

// Review 2: only a canonical Git LFS pointer counts as one; anything else is hashed.
func TestLFSPointerCanonical(t *testing.T) {
	oid := sha(librarySTEP)
	ext := "ext-0-foo sha256:" + strings.Repeat("a", 64) + "\n"
	canonical := lfsPointer(oid, len(librarySTEP))
	version, rest, _ := strings.Cut(canonical, "\n")
	for name, c := range map[string]struct {
		content string
		code    string
	}{
		"canonical":          {canonical, validate.CodeLFSPointer},
		"with extension":     {version + "\n" + ext + rest, validate.CodeLFSPointer},
		"extra line":         {canonical + "payload stuff\n", validate.CodeSharedFileHash},
		"line in between":    {version + "\npayload\n" + rest, validate.CodeSharedFileHash},
		"no final newline":   {strings.TrimSuffix(canonical, "\n"), validate.CodeSharedFileHash},
		"size leading zero":  {strings.Replace(canonical, "size ", "size 0", 1), validate.CodeSharedFileHash},
		"oid and size order": {version + "\nsize 28\noid sha256:" + oid + "\n", validate.CodeSharedFileHash},
	} {
		t.Run(name, func(t *testing.T) {
			dir := cleanProject(t)
			writeFile(t, filepath.Join(dir, sharedModel()), c.content)
			report := validate.Run(os.DirFS(dir), validate.Options{})
			requireCode(t, report, c.code, map[bool]validate.Severity{true: validate.SeverityWarning, false: validate.SeverityError}[c.code == validate.CodeLFSPointer])
		})
	}
}

// Review 6: alias symbol name collisions fail at the parts involved; the other parts'
// outputs are still compared.
func TestAliasCollisions(t *testing.T) {
	third := "d0d0d0d0-1111-4222-8333-444455556666"
	for name, c := range map[string]struct {
		aliases []string
		invalid []string
	}{
		"own symbol name": {[]string{idR[:13] + "4fff-8fff-ffffffffffff"}, []string{idR}},
		"twice":           {[]string{"aaaaaaaa-1111-4222-8333-444455556666", "aaaaaaaa-1111-4fff-8fff-ffffffffffff"}, []string{idR}},
		"other part":      {[]string{idC[:13] + "4fff-8fff-ffffffffffff"}, []string{idR, idC}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeProject(t, dir, "{}",
				exportPart(t, partSpec{id: idR, mpn: "A"}),
				exportPart(t, partSpec{id: idC, mpn: "B"}),
				exportPart(t, partSpec{id: third, mpn: "C"}))
			partJSON := filepath.Join(dir, ".kidra/parts", idR, "part.json")
			content, err := os.ReadFile(partJSON)
			if err != nil {
				t.Fatal(err)
			}
			quoted := make([]string, len(c.aliases))
			for i, alias := range c.aliases {
				quoted[i] = `"` + alias + `"`
			}
			writeFile(t, partJSON, strings.Replace(string(content), `"aliases": []`, `"aliases": [`+strings.Join(quoted, ", ")+`]`, 1))
			output := ".kidra/kicad/kidra-prj.kicad_symdir/d0d0d0d01111.kicad_sym"
			writeFile(t, filepath.Join(dir, output), "(kicad_symbol_lib)\n")

			report := validate.Run(os.DirFS(dir), validate.Options{})
			requireCode(t, report, validate.CodeSymbolNameCollision, validate.SeverityError)
			requireNoCode(t, report, validate.CodeGenerateFailed)
			if got := report.InvalidParts(); !slices.Equal(got, c.invalid) {
				t.Fatalf("invalid %v\n%s", got, findingsText(report))
			}
			if f := requireCode(t, report, validate.CodeOutputChanged, validate.SeverityError); f.Path != output {
				t.Fatal(f)
			}
			if len(find(report, validate.CodeOutputChanged)) != 1 || report.Has(validate.CodeOutputExtra) || report.Has(validate.CodeOutputMissing) {
				t.Fatalf("findings:\n%s", findingsText(report))
			}
		})
	}
}

// Review 7: more names Windows refuses, and names that aren't UTF-8.
func TestWindowsNamesMore(t *testing.T) {
	for name, code := range map[string]string{
		"COM¹": validate.CodeWindowsReservedName, "lpt³.txt": validate.CodeWindowsReservedName,
		"CONIN$": validate.CodeWindowsReservedName, "conout$.json": validate.CodeWindowsReservedName,
		"bad\xff.json": validate.CodeWindowsName,
	} {
		fsys := fstest.MapFS{".kidra/project.json": {Data: []byte("{}")}, ".kidra/files/local/" + name: {Data: []byte("x")}}
		if report := validate.Run(fsys, validate.Options{}); len(find(report, code)) == 0 {
			t.Errorf("%q: no %s in %v", name, code, report.Findings)
		}
	}
}

// Review 8: a gitlink under .kidra is reported once.
func TestGitlinkOnce(t *testing.T) {
	g, repo, project := gitRepo(t)
	git(t, repo, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",board/.kidra/files/sub")
	source, err := validate.Staged(context.Background(), g, project)
	if err != nil {
		t.Fatal(err)
	}
	report := validate.Run(source.FS, source.Options())
	if got := find(report, validate.CodeNotRegular); len(got) != 1 {
		t.Fatalf("findings:\n%s", findingsText(report))
	}
}

// Review 10: the 80 % warning doesn't overflow with huge limits.
func TestSharedLimitNoOverflow(t *testing.T) {
	for _, c := range []struct {
		size int64
		code string
	}{{math.MaxInt64 / 10 * 9, validate.CodeSharedFileNearLimit}, {math.MaxInt64 / 10 * 7, ""}} {
		dir := cleanProject(t)
		writeFile(t, filepath.Join(dir, ".kidra/project.json"), fmt.Sprintf(`{"sharedFileLimit": %d}`, int64(math.MaxInt64)))
		writeFile(t, filepath.Join(dir, sharedModel()), fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", sha(librarySTEP), c.size))
		report := validate.Run(os.DirFS(dir), validate.Options{})
		if got := report.Has(validate.CodeSharedFileNearLimit); got != (c.code != "") || report.Has(validate.CodeSharedFileTooLarge) {
			t.Fatalf("size %d:\n%s", c.size, findingsText(report))
		}
	}
}

// Owner decision 4: a local file in git fails; one only on disk is fine; other stray
// entries under .kidra warn.
func TestLocalAndUnexpectedEntries(t *testing.T) {
	g, _, project := gitRepo(t)
	local := ".kidra/files/local/" + sha(datasheetPDF) + ".pdf"
	requireNoCode(t, workTree(t, project), validate.CodeLocalFileCommitted)

	git(t, project, "add", "-f", local)
	for _, load := range []func(context.Context, *gitrepoGit, string) (validate.Source, error){validate.Staged, validate.WorkTree} {
		source, err := load(context.Background(), g, project)
		if err != nil {
			t.Fatal(err)
		}
		report := validate.Run(source.FS, source.Options())
		source.Close()
		if f := requireCode(t, report, validate.CodeLocalFileCommitted, validate.SeverityError); f.Path != local {
			t.Fatal(f)
		}
	}

	dir := cleanProject(t)
	for _, name := range []string{
		".kidra/notes.txt", ".kidra/parts/" + idR + "/notes.txt", ".kidra/parts/" + idR + "/extra/a.txt",
		".kidra/parts/" + idR + "/extra/b.txt", ".kidra/kicad/readme.md", ".kidra/kicad/kidra-prj.pretty/x.txt",
		".kidra/files/other/x", ".kidra/parts/stray.json",
	} {
		writeFile(t, filepath.Join(dir, name), "x")
	}
	writeFile(t, filepath.Join(dir, ".kidra/.gitignore"), "files/local/\n")
	report := validate.Run(os.DirFS(dir), validate.Options{})
	var paths []string
	for _, f := range find(report, validate.CodeUnexpectedEntry) {
		if f.Severity != validate.SeverityWarning {
			t.Fatal(f)
		}
		paths = append(paths, f.Path)
	}
	want := []string{".kidra/files/other", ".kidra/kicad/kidra-prj.pretty/x.txt", ".kidra/kicad/readme.md", ".kidra/notes.txt",
		".kidra/parts/" + idR + "/extra", ".kidra/parts/" + idR + "/notes.txt", ".kidra/parts/stray.json"}
	if !slices.Equal(paths, want) || report.HasErrors() {
		t.Fatalf("got %v\n%s", paths, findingsText(report))
	}
}

// Owner decision 5: the project's library tables must point kidra-prj and kidra-prj-fp
// at the generated libraries.
func TestLibraryTables(t *testing.T) {
	good := "(sym_lib_table\r\n  (version 7)\r\n  (lib (name \"Mine\")(type \"KiCad\")(uri \"x\")(options \"\")(descr \"\"))\r\n" +
		"  (lib (name \"kidra-prj\")(type \"KiCad\")(uri \"${KIPRJMOD}/.kidra/kicad/kidra-prj.kicad_symdir\")(options \"\")(descr \"\"))\r\n)\r\n"
	cases := []struct {
		name, table, code string
		sev               validate.Severity
	}{
		{"CRLF", good, "", ""},
		{"no entry", "(sym_lib_table (version 7))\n", validate.CodeLibraryTableMissing, validate.SeverityWarning},
		{"other uri", strings.Replace(good, "${KIPRJMOD}/.kidra/kicad/kidra-prj.kicad_symdir", "${KIPRJMOD}/elsewhere", 1), validate.CodeLibraryTableEntry, validate.SeverityError},
		{"other type", strings.Replace(good, `(type "KiCad")(uri "${`, `(type "Legacy")(uri "${`, 1), validate.CodeLibraryTableEntry, validate.SeverityError},
		{"disabled", strings.Replace(good, `(descr ""))`+"\r\n)", `(descr "")(disabled))`+"\r\n)", 1), validate.CodeLibraryTableEntry, validate.SeverityError},
		{"twice", strings.Replace(good, "\r\n)\r\n", "\r\n"+good[strings.Index(good, "  (lib (name \"kidra-prj\")"):], 1), validate.CodeLibraryTableEntry, validate.SeverityError},
		{"not a table", "(kicad_sch (topsecret))\n", validate.CodeLibraryTableInvalid, validate.SeverityError},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := cleanProject(t)
			writeFile(t, filepath.Join(dir, "sym-lib-table"), c.table)
			report := validate.Run(os.DirFS(dir), validate.Options{})
			if c.code == "" {
				requireClean(t, report)
				return
			}
			f := requireCode(t, report, c.code, c.sev)
			if f.Path != "sym-lib-table" || strings.Contains(f.Message, "topsecret") || len(report.Findings) != 1 {
				t.Fatalf("findings:\n%s", findingsText(report))
			}
		})
	}

	dir := cleanProject(t)
	if err := os.Remove(filepath.Join(dir, "fp-lib-table")); err != nil {
		t.Fatal(err)
	}
	report := validate.Run(os.DirFS(dir), validate.Options{})
	if f := requireCode(t, report, validate.CodeLibraryTableMissing, validate.SeverityWarning); f.Path != "fp-lib-table" {
		t.Fatal(f)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("/dev/zero", filepath.Join(dir, "fp-lib-table")); err != nil {
			t.Fatal(err)
		}
		report = validate.Run(os.DirFS(dir), validate.Options{})
		requireCode(t, report, validate.CodeLibraryTableInvalid, validate.SeverityError)
	}
}
