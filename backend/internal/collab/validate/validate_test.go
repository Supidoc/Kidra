package validate_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"kidra/internal/collab/partfile"
	"kidra/internal/collab/validate"
)

func TestCleanProject(t *testing.T) {
	dir := cleanProject(t)
	report := validate.Run(os.DirFS(dir), validate.Options{})
	requireClean(t, report)
	if report.ExitCode() != 0 {
		t.Fatalf("exit code %d", report.ExitCode())
	}
	data, err := json.Marshal(report)
	if err != nil || string(data) != `{"findings":[]}` {
		t.Fatalf("JSON %s, %v", data, err)
	}
}

func TestReportJSONAndExitCode(t *testing.T) {
	report := validate.Report{Findings: []validate.Finding{
		{Severity: validate.SeverityWarning, Path: "a", Code: "w", Message: "m"},
	}}
	if report.ExitCode() != 0 {
		t.Fatal("warnings only must exit 0")
	}
	report.Findings = append(report.Findings, validate.Finding{Severity: validate.SeverityError, Path: ".kidra/parts/" + idR + "/part.json", Code: "e", Message: "m"})
	if report.ExitCode() != 1 {
		t.Fatal("an error must exit 1")
	}
	data, _ := json.Marshal(report)
	want := `{"findings":[{"severity":"warning","path":"a","code":"w","message":"m"},{"severity":"error","path":".kidra/parts/` + idR + `/part.json","code":"e","message":"m"}]}`
	if string(data) != want {
		t.Fatalf("JSON %s", data)
	}
	if got := report.InvalidParts(); !slices.Equal(got, []string{idR}) {
		t.Fatalf("invalid parts %v", got)
	}
}

// pathCodes are the codes of checks 1 and 2; UT-118 expects nothing else.
var pathCodes = []string{
	validate.CodeSymlink, validate.CodeAbsolutePath, validate.CodePathTraversal, validate.CodeExecutable,
	validate.CodeWindowsName, validate.CodeWindowsReservedName, validate.CodeNotRegular, validate.CodeUnmerged,
	validate.CodeCaseCollision, validate.CodeSymbolNameCollision, validate.CodeReadError,
}

// UT-118: a symlink, "..", an executable file, CON.json, a trailing dot and two part
// folders differing only in case each fail with their own code before any part is
// parsed (no finding of a later check).
func TestUT118PathChecks(t *testing.T) {
	partDir := ".kidra/parts/" + idR
	cases := []struct {
		name  string
		code  string
		setup func(t *testing.T, dir string) (validate.Options, func() validate.Report)
	}{
		{"symlink", validate.CodeSymlink, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			if runtime.GOOS == "windows" {
				t.Skip("symlinks need privileges on Windows")
			}
			target := filepath.Join(dir, partDir, "footprint.kicad_mod")
			if err := os.Remove(target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/etc/passwd", target); err != nil {
				t.Fatal(err)
			}
			return validate.Options{}, nil
		}},
		{"dot-dot", validate.CodePathTraversal, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			fsys := fstest.MapFS{
				".kidra/project.json":           {Data: []byte("{}")},
				".kidra/parts/../outside.json":  {Data: []byte("{}")},
				".kidra/parts/" + idR + "/x.js": {Data: []byte("{}")},
			}
			return validate.Options{}, func() validate.Report { return validate.Run(fsys, validate.Options{}) }
		}},
		{"dot-dot in git", validate.CodePathTraversal, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			return validate.Options{Modes: validate.Modes{".kidra/parts/../../etc/passwd": validate.ModeRegular}}, nil
		}},
		{"absolute in git", validate.CodeAbsolutePath, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			return validate.Options{Modes: validate.Modes{`C:\kidra\part.json`: validate.ModeRegular}}, nil
		}},
		{"executable", validate.CodeExecutable, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			return validate.Options{Modes: validate.Modes{partDir + "/part.json": validate.ModeExecutable}}, nil
		}},
		{"CON.json", validate.CodeWindowsReservedName, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			writeFile(t, filepath.Join(dir, partDir, "CON.json"), "{}")
			return validate.Options{}, nil
		}},
		{"trailing dot", validate.CodeWindowsName, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			if runtime.GOOS == "windows" {
				t.Skip("Windows can't create the file")
			}
			writeFile(t, filepath.Join(dir, ".kidra/files/shared/notes."), "x")
			return validate.Options{}, nil
		}},
		{"case", validate.CodeCaseCollision, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			upper := filepath.Join(dir, ".kidra/parts", strings.ToUpper(idR))
			if err := os.Rename(filepath.Join(dir, ".kidra/parts", idC), upper); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, partDir)); err != nil {
				t.Skip("case-insensitive file system")
			}
			return validate.Options{}, nil
		}},
		{"case in git", validate.CodeCaseCollision, func(t *testing.T, dir string) (validate.Options, func() validate.Report) {
			return validate.Options{Modes: validate.Modes{
				partDir + "/part.json": validate.ModeRegular,
				partDir + "/PART.json": validate.ModeRegular,
			}}, nil
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := cleanProject(t)
			opt, run := c.setup(t, dir)
			if run == nil {
				run = func() validate.Report { return validate.Run(os.DirFS(dir), opt) }
			}
			report := run()
			requireCode(t, report, c.code, validate.SeverityError)
			for _, finding := range report.Findings {
				if !slices.Contains(pathCodes, finding.Code) {
					t.Fatalf("a later check ran: %v", finding)
				}
			}
			if report.ExitCode() != 1 {
				t.Fatal("exit code must be 1")
			}
		})
	}
}

func TestWindowsNames(t *testing.T) {
	for name, code := range map[string]string{
		"a<b.json": validate.CodeWindowsName, "a?.json": validate.CodeWindowsName, "a\\b": validate.CodeWindowsName,
		"tab\t.json": validate.CodeWindowsName, "x ": validate.CodeWindowsName,
		"nul": validate.CodeWindowsReservedName, "com7.txt": validate.CodeWindowsReservedName, "LPT1.tar.gz": validate.CodeWindowsReservedName,
	} {
		fsys := fstest.MapFS{".kidra/project.json": {Data: []byte("{}")}, ".kidra/files/local/" + name: {Data: []byte("x")}}
		report := validate.Run(fsys, validate.Options{})
		if len(find(report, code)) == 0 {
			t.Errorf("%q: no %s in %v", name, code, report.Findings)
		}
	}
	for _, name := range []string{"console.json", "com0.txt", "COM10", "a.b.c"} {
		fsys := fstest.MapFS{".kidra/project.json": {Data: []byte("{}")}, ".kidra/files/local/" + name: {Data: []byte("x")}}
		report := validate.Run(fsys, validate.Options{})
		requireNoCode(t, report, validate.CodeWindowsName, validate.CodeWindowsReservedName)
	}
}

func TestNotAKidraProject(t *testing.T) {
	report := validate.Run(fstest.MapFS{"a.kicad_sch": {Data: []byte("(kicad_sch)")}}, validate.Options{})
	requireCode(t, report, validate.CodeNotKidraProject, validate.SeverityError)
}

func TestUnmergedInIndex(t *testing.T) {
	dir := cleanProject(t)
	report := validate.Run(os.DirFS(dir), validate.Options{Unmerged: []string{".kidra/parts/" + idR + "/part.json", "proj.kicad_sch"}})
	if got := find(report, validate.CodeUnmerged); len(got) != 1 {
		t.Fatalf("want one unmerged finding (only under .kidra), got %v", got)
	}
}

func TestProjectFile(t *testing.T) {
	dir := cleanProject(t)
	writeFile(t, filepath.Join(dir, ".kidra/project.json"), `{"sharedFileLimit": -1, "fileVisibilityDefaults": {"image": "public"}}`)
	report := validate.Run(os.DirFS(dir), validate.Options{})
	if got := find(report, validate.CodeBadProjectFile); len(got) != 2 {
		t.Fatalf("want two project file findings, got %v", report.Findings)
	}
	if err := os.Remove(filepath.Join(dir, ".kidra/project.json")); err != nil {
		t.Fatal(err)
	}
	report = validate.Run(os.DirFS(dir), validate.Options{})
	requireCode(t, report, validate.CodeMissingProjectFile, validate.SeverityError)

	project, problems := partfile.DecodeProject([]byte(`{"sharedFileLimit": 1000, "allowedLibraries": ["MyLib"], "other": 1}`))
	if len(problems) != 0 || project.Limit() != 1000 || !slices.Equal(project.AllowedLibraries, []string{"MyLib"}) {
		t.Fatalf("%+v %v", project, problems)
	}
	if (partfile.Project{}).Limit() != 25<<20 {
		t.Fatal("default limit")
	}
}
