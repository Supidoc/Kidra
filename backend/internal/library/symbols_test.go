package library

import (
	"slices"
	"testing"
	"testing/fstest"
)

func symbolFile(names ...string) *fstest.MapFile {
	content := "(kicad_symbol_lib (version 20251024)"
	for _, name := range names {
		content += ` (symbol "` + name + `" (property "Reference" "U" (at 0 0 0)))`
	}
	return &fstest.MapFile{Data: []byte(content + ")")}
}

func TestReadSymbolLibraries(t *testing.T) {
	repo := fstest.MapFS{
		"symbols/Device.kicad_sym":                symbolFile("R", "C"),
		"symbols/Kidra.kicad_symdir/A.kicad_sym":  symbolFile("A"),
		"symbols/Kidra.kicad_symdir/B.kicad_sym":  symbolFile("B"),
		"symbols/Kidra.kicad_symdir/notes.txt":    {Data: []byte("ignored")},
		"symbols/Device.kicad_symdir/X.kicad_sym": symbolFile("X"), // same name as Device.kicad_sym
		"symbols/Empty.kicad_symdir/.keep":        {},
		"symbols/readme.md":                       {Data: []byte("ignored")},
		"symbols/Other/nested.kicad_sym":          symbolFile("N"), // plain directory: ignored
		"footprints/Ignored.pretty/X.kicad_mod":   {Data: []byte(`(footprint "X")`)},
	}

	libraries, issues, err := readSymbolLibraries(repo)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, library := range libraries {
		for _, symbol := range library.Symbols {
			got[library.FileName] = append(got[library.FileName], symbol.Name)
		}
		if _, ok := got[library.FileName]; !ok {
			got[library.FileName] = nil
		}
	}
	want := map[string][]string{
		"Device.kicad_sym":   {"R", "C"},
		"Kidra.kicad_symdir": {"A", "B"},
		"Empty.kicad_symdir": nil,
	}
	if len(got) != len(want) {
		t.Fatalf("libraries = %v, want %v", got, want)
	}
	for fileName, symbols := range want {
		if len(got[fileName]) != len(symbols) {
			t.Errorf("%s: symbols %v, want %v", fileName, got[fileName], symbols)
			continue
		}
		for i := range symbols {
			if got[fileName][i] != symbols[i] {
				t.Errorf("%s: symbols %v, want %v", fileName, got[fileName], symbols)
			}
		}
	}
	if len(issues.duplicates) != 1 || issues.duplicates[0] != "Device.kicad_symdir" {
		t.Errorf("duplicates = %v", issues.duplicates)
	}
}

func TestReadSymbolLibrariesWithoutSymbolsDir(t *testing.T) {
	libraries, issues, err := readSymbolLibraries(fstest.MapFS{})
	if err != nil || libraries != nil || len(issues.duplicates) != 0 || len(issues.failures) != 0 {
		t.Errorf("got %v, %v, %v", libraries, issues, err)
	}
}

func TestReadSymbolLibrariesSkipsBrokenLibrary(t *testing.T) {
	repo := fstest.MapFS{
		"symbols/Broken.kicad_symdir/A.kicad_sym": {Data: []byte(`(kicad_symbol_lib (symbol "A"`)},
		"symbols/Bad.kicad_sym":                   {Data: []byte(`(((`)},
		"symbols/Good.kicad_sym":                  symbolFile("G"),
	}
	libraries, issues, err := readSymbolLibraries(repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(libraries) != 1 || libraries[0].Name != "Good" {
		t.Errorf("libraries = %v, want only Good", libraries)
	}
	var paths []string
	for _, failure := range issues.failures {
		paths = append(paths, failure.path+"="+failure.name)
	}
	want := []string{"symbols/Bad.kicad_sym=Bad", "symbols/Broken.kicad_symdir=Broken"}
	if !slices.Equal(paths, want) {
		t.Errorf("failures = %v, want %v", paths, want)
	}
}
