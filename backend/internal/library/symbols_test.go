package library

import (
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

	libraries, duplicates, err := readSymbolLibraries(repo)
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
	if len(duplicates) != 1 || duplicates[0] != "Device.kicad_symdir" {
		t.Errorf("duplicates = %v", duplicates)
	}
}

func TestReadSymbolLibrariesWithoutSymbolsDir(t *testing.T) {
	libraries, duplicates, err := readSymbolLibraries(fstest.MapFS{})
	if err != nil || libraries != nil || duplicates != nil {
		t.Errorf("got %v, %v, %v", libraries, duplicates, err)
	}
}

func TestReadSymbolLibrariesBrokenSymdirFile(t *testing.T) {
	repo := fstest.MapFS{"symbols/Broken.kicad_symdir/A.kicad_sym": {Data: []byte(`(kicad_symbol_lib (symbol "A"`)}}
	if _, _, err := readSymbolLibraries(repo); err == nil {
		t.Error("no error for a broken file")
	}
}
