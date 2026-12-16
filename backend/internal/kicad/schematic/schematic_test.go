package schematic

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	rID    = "3f6c2a1e-8b4d-4c7a-9e2f-1a2b3c4d5e6f"
	dualID = "7b1e9d24-5c3a-4f8e-a6b2-0c9d8e7f6a5b"
)

func fixture(parts ...string) string {
	return filepath.Join(append([]string{"testdata", "projects"}, parts...)...)
}

func TestParseMultiUnit(t *testing.T) {
	file, err := Load(fixture("multi", "multi.kicad_sch"))
	if err != nil {
		t.Fatal(err)
	}
	if len(file.Symbols) != 4 {
		t.Fatalf("got %d placed symbols, want 4", len(file.Symbols))
	}
	var u1b Placed
	for _, symbol := range file.Symbols {
		if symbol.Unit == 2 {
			u1b = symbol
		}
	}
	if u1b.LibID != "Kidra:"+dualID || u1b.Unit != 2 || !reflect.DeepEqual(u1b.References, []string{"U1"}) {
		t.Errorf("second symbol = %+v", u1b)
	}
	if !u1b.HasFootprint || u1b.Footprint != "Kidra-fp:SOIC-8" {
		t.Errorf("footprint = %q", u1b.Footprint)
	}
	if got := string(file.Src[u1b.LibIDSpan.Start:u1b.LibIDSpan.End]); got != `"Kidra:`+dualID+`"` {
		t.Errorf("lib_id span holds %s", got)
	}
	if got := string(file.Src[u1b.FootprintSpan.Start:u1b.FootprintSpan.End]); got != `"Kidra-fp:SOIC-8"` {
		t.Errorf("footprint span holds %s", got)
	}
	var dual *CacheEntry
	for i := range file.Cache {
		if file.Cache[i].Name == "Kidra:"+dualID {
			dual = &file.Cache[i]
		}
	}
	if dual == nil {
		t.Fatal("dual cache entry missing")
	}
	var units []string
	for _, unit := range dual.Units {
		units = append(units, unit.Name)
	}
	want := []string{dualID + "_0_1", dualID + "_1_1", dualID + "_2_1"}
	if !reflect.DeepEqual(units, want) {
		t.Errorf("units = %v, want %v", units, want)
	}
}

func TestLoadHierarchySheetUsedTwice(t *testing.T) {
	h, err := LoadHierarchy(fixture("hier", "hier.kicad_sch"))
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Files) != 2 {
		t.Fatalf("got %d files, want 2 (sub.kicad_sch once)", len(h.Files))
	}
	sub := h.Files[1]
	if filepath.Base(sub.Path) != "sub.kicad_sch" || h.Uses[sub.Path] != 2 || h.Uses[h.Root] != 1 {
		t.Errorf("uses = %v", h.Uses)
	}
	var refs [][]string
	for _, symbol := range sub.Symbols {
		refs = append(refs, symbol.References)
	}
	if !reflect.DeepEqual(refs, [][]string{{"C10", "C20"}, {"R10", "R20"}}) && !reflect.DeepEqual(refs, [][]string{{"R10", "R20"}, {"C10", "C20"}}) {
		t.Errorf("sub symbol references = %v", refs)
	}
}

func TestLoadHierarchyLoop(t *testing.T) {
	dir := t.TempDir()
	sheet := `(kicad_sch (version 20260306) (sheet (property "Sheetname" "x") (property "Sheetfile" "a.kicad_sch")))`
	if err := os.WriteFile(filepath.Join(dir, "a.kicad_sch"), []byte(sheet), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadHierarchy(filepath.Join(dir, "a.kicad_sch")); err == nil || !strings.Contains(err.Error(), "loops") {
		t.Errorf("err = %v", err)
	}
}

// UT-60: only the own instance's HTTP library nickname counts as a Kidra library.
func TestKidraNicknames(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, "project")
	libs := filepath.Join(dir, "libs")
	for _, d := range []string{project, libs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	httplib := func(root string) string {
		return `{"meta": {"version": 1.0}, "name": "x", "source": {"type": "REST_API", "root_url": "` + root + `", "api_version": "v1", "token": "secret"}}`
	}
	write(filepath.Join(libs, "own.kicad_httplib"), httplib("http://Kidra.example.com/kicad-api"))
	write(filepath.Join(libs, "other.kicad_httplib"), httplib("https://kidra.other.org/kicad-api"))
	write(filepath.Join(project, "team.kicad_httplib"), httplib("https://kidra.example.com/kicad-api/"))
	global := filepath.Join(dir, "sym-lib-table")
	write(global, `(sym_lib_table
	(version 7)
	(lib (name "Device") (type "KiCad") (uri "${KICAD10_SYMBOL_DIR}/Device.kicad_sym") (options "") (descr ""))
	(lib (name "Kidra") (type "HTTP") (uri "${LIBS}/own.kicad_httplib") (options "") (descr ""))
	(lib (name "Other") (type "HTTP") (uri "`+filepath.Join(libs, "other.kicad_httplib")+`") (options "") (descr ""))
	(lib (name "Shadowed") (type "HTTP") (uri "${LIBS}/own.kicad_httplib") (options "") (descr ""))
)
`)
	write(filepath.Join(project, "sym-lib-table"), `(sym_lib_table
	(version 7)
	(lib (name "Team") (type "HTTP") (uri "${KIPRJMOD}/team.kicad_httplib") (options "") (descr ""))
	(lib (name "Shadowed") (type "HTTP") (uri "`+filepath.Join(libs, "other.kicad_httplib")+`") (options "") (descr ""))
	(lib (name "Missing") (type "HTTP") (uri "${KIPRJMOD}/missing.kicad_httplib") (options "") (descr ""))
)
`)
	lookup := func(name string) (string, bool) {
		if name == "LIBS" {
			return libs, true
		}
		return "", false
	}
	got, err := KidraNicknames(global, project, "https://kidra.example.com", lookup)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"Kidra": true, "Team": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("nicknames = %v, want %v", got, want)
	}
}

func TestIsOwnInstance(t *testing.T) {
	cases := []struct {
		root, instance string
		want           bool
	}{
		{"https://kidra.example.com/kicad-api", "https://kidra.example.com/", true},
		{"http://kidra.example.com:80/kicad-api/", "https://kidra.example.com", true},
		{"https://kidra.example.com:8090/kicad-api", "https://kidra.example.com", false},
		{"https://kidra.example.com/other", "https://kidra.example.com", false},
		{"https://example.com/kidra/kicad-api", "https://example.com/kidra", true},
		{"not a url", "https://kidra.example.com", false},
	}
	for _, c := range cases {
		if got := IsOwnInstance(c.root, c.instance); got != c.want {
			t.Errorf("IsOwnInstance(%q, %q) = %v", c.root, c.instance, got)
		}
	}
}

// UT-66: a running KiCad refuses; a lock without KiCad refuses with the open-and-close hint.
func TestCheckKiCad(t *testing.T) {
	dir := t.TempDir()
	pro := filepath.Join(dir, "p.kicad_pro")
	sch := filepath.Join(dir, "p.kicad_sch")
	lister := func(names ...string) ProcessLister {
		return func(context.Context) ([]string, error) { return names, nil }
	}
	ctx := context.Background()

	state, err := CheckKiCad(ctx, pro, []string{sch}, lister("bash", "kicad-cli", "kidra"))
	if err != nil || state.Err() != nil {
		t.Fatalf("clean state refused: %v %v", err, state.Err())
	}

	state, _ = CheckKiCad(ctx, pro, []string{sch}, lister("bash", "/Applications/KiCad/KiCad.app/Contents/MacOS/kicad", "EESCHEMA.EXE"))
	if !errors.Is(state.Err(), ErrKiCadRunning) || !reflect.DeepEqual(state.Running, []string{"eeschema", "kicad"}) {
		t.Errorf("running KiCad: %+v, %v", state, state.Err())
	}

	if err := os.WriteFile(LockFile(sch), []byte(`{"hostname":"h","username":"u"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	state, _ = CheckKiCad(ctx, pro, []string{sch}, lister("bash"))
	err = state.Err()
	if !errors.Is(err, ErrStaleLock) || !strings.Contains(err.Error(), "open the project in KiCad once and close it again") {
		t.Errorf("stale lock: %v", err)
	}
	if filepath.Base(state.Locks[0]) != "~p.kicad_sch.lck" {
		t.Errorf("locks = %v", state.Locks)
	}
}

func TestSystemProcessesListsSomething(t *testing.T) {
	names, err := SystemProcesses(context.Background())
	if err != nil {
		t.Skipf("process listing not available: %v", err)
	}
	if len(names) == 0 {
		t.Error("no processes listed")
	}
}

// A Sheetfile written on Windows with backslashes loads on every platform.
func TestLoadHierarchyBackslashSheetfile(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"hier.kicad_sch", "sub.kicad_sch"} {
		data, err := os.ReadFile(fixture("hier", name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "hier.kicad_sch" {
			data = []byte(strings.ReplaceAll(string(data), `"Sheetfile" "sub.kicad_sch"`, `"Sheetfile" ".\\sub.kicad_sch"`))
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h, err := LoadHierarchy(filepath.Join(dir, "hier.kicad_sch"))
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Files) != 2 || h.Uses[filepath.Join(dir, "sub.kicad_sch")] != 2 {
		t.Errorf("files = %d, uses = %v", len(h.Files), h.Uses)
	}
	if h.Files[0].Sheets[0].File != `.\sub.kicad_sch` {
		t.Errorf("stored Sheetfile = %q", h.Files[0].Sheets[0].File)
	}
}

func TestIsAbsSheetPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/home/u/p/sub.kicad_sch":    true,
		`C:\p\sub.kicad_sch`:         true,
		"c:/p/sub.kicad_sch":         true,
		`\\server\share\s.kicad_sch`: true,
		"//server/share/s.kicad_sch": true,
		"sub.kicad_sch":              false,
		`s\sub.kicad_sch`:            false,
		"../shared/sub.kicad_sch":    false,
		"C.kicad_sch":                false,
	} {
		if got := IsAbsSheetPath(path); got != want {
			t.Errorf("IsAbsSheetPath(%q) = %v", path, got)
		}
	}
}
