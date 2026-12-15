package symlib

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sampleSymbolLib = `(kicad_symbol_lib
	(version 20231120)
	(generator "kicad_symbol_editor")
	(symbol "R"
		(pin_numbers hide)
		(property "Reference" "R" (at 2.032 0 90))
		(symbol "R_0_1"
			(rectangle (start -1.016 -2.54) (end 1.016 2.54) (stroke (width 0.254) (type default)) (fill (type none)))
		)
		(symbol "R_1_1"
			(pin passive line (at 0 3.81 270) (length 1.27) (name "~" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27)))))
			(pin passive line (at 0 -3.81 90) (length 1.27) (name "~" (effects (font (size 1.27 1.27)))) (number "2" (effects (font (size 1.27 1.27)))))
		)
	)
	(symbol "OpAmp_Dual"
		(symbol "OpAmp_Dual_1_1"
			(pin input line (at -7.62 2.54 0) (length 2.54) (name "+" (effects (font (size 1.27 1.27)))) (number "3" (effects (font (size 1.27 1.27)))))
			(pin output line (at 7.62 0 180) (length 2.54) (name "~" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27)))))
		)
		(symbol "OpAmp_Dual_2_1"
			(pin input line (at -7.62 2.54 0) (length 2.54) (name "+" (effects (font (size 1.27 1.27)))) (number "5" (effects (font (size 1.27 1.27)))))
		)
		(symbol "OpAmp_Dual_3_1"
			(pin power_in line (at -2.54 -7.62 90) (length 3.81) (name "V-" (effects (font (size 1.27 1.27)))) (number "4" (effects (font (size 1.27 1.27)))))
			(pin power_in line (at -2.54 7.62 270) (length 3.81) (name "V+" (effects (font (size 1.27 1.27)))) (number "8" (effects (font (size 1.27 1.27)))))
		)
		(symbol "OpAmp_Dual_3_2"
			(pin power_in line (at -2.54 -7.62 90) (length 3.81) (name "V-" (effects (font (size 1.27 1.27)))) (number "4" (effects (font (size 1.27 1.27)))))
		)
	)
	(symbol "R_Small" (extends "R")
		(property "Reference" "R" (at 0 0 0))
	)
	(symbol "Orphan" (extends "DoesNotExist"))
)
`

func symbolsByName(t *testing.T, content string) map[string]Symbol {
	t.Helper()
	library, err := Parse("passive.kicad_sym", []byte(content))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if library.Name != "passive" {
		t.Fatalf("library name = %q", library.Name)
	}
	result := make(map[string]Symbol)
	for _, symbol := range library.Symbols {
		result[symbol.Name] = symbol
	}
	return result
}

func TestSymbolPinCounts(t *testing.T) {
	symbols := symbolsByName(t, sampleSymbolLib)
	if len(symbols) != 4 {
		t.Fatalf("expected 4 top-level symbols, got %d: %v", len(symbols), symbols)
	}
	cases := map[string]int{"R": 2, "OpAmp_Dual": 5, "R_Small": 2, "Orphan": 0}
	for name, want := range cases {
		if got := symbols[name].PinCount; got != want {
			t.Errorf("%s pinCount = %d, want %d", name, got, want)
		}
		if len(symbols[name].Hash) != 64 {
			t.Errorf("%s hash %q is not a sha256 hex", name, symbols[name].Hash)
		}
		if name != "Orphan" && len(symbols[name].CanonicalHash) != 64 {
			t.Errorf("%s canonical hash %q is not a sha256 hex", name, symbols[name].CanonicalHash)
		}
	}
}

func TestSymbolHashStability(t *testing.T) {
	original := symbolsByName(t, sampleSymbolLib)

	// Whitespace-only changes keep every hash.
	reformatted := symbolsByName(t, "\n"+strings.ReplaceAll(sampleSymbolLib, "\t", "    "))
	for name, symbol := range original {
		if reformatted[name].Hash != symbol.Hash {
			t.Errorf("%s hash changed on reformat", name)
		}
	}

	// Changing R changes R and the derived R_Small, but not OpAmp_Dual.
	changed := symbolsByName(t, strings.ReplaceAll(sampleSymbolLib, "(width 0.254)", "(width 0.3)"))
	if changed["R"].Hash == original["R"].Hash {
		t.Error("R hash did not change")
	}
	if changed["R_Small"].Hash == original["R_Small"].Hash {
		t.Error("R_Small hash did not change with its parent")
	}
	if changed["OpAmp_Dual"].Hash != original["OpAmp_Dual"].Hash {
		t.Error("OpAmp_Dual hash changed although it did not")
	}
	if changed["R_Small"].CanonicalHash == original["R_Small"].CanonicalHash {
		t.Error("R_Small canonical hash did not change with its parent")
	}
}

func readSymdir(t *testing.T, dir string) []File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []File
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, File{Name: entry.Name(), Content: content})
	}
	return files
}

// A .kicad_symdir written by KiCad gives the same symbols and hashes as the same library
// in one file; the derived LM358 finds its parent in another file.
func TestParseDirMatchesSingleFile(t *testing.T) {
	content, err := os.ReadFile(filepath.Join("testdata", "Opamp.kicad_sym"))
	if err != nil {
		t.Fatal(err)
	}
	single, err := Parse("Opamp.kicad_sym", content)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := ParseDir("Opamp.kicad_symdir", readSymdir(t, filepath.Join("testdata", "Opamp.kicad_symdir")))
	if err != nil {
		t.Fatal(err)
	}
	if dir.Name != "Opamp" || dir.FileName != "Opamp.kicad_symdir" {
		t.Errorf("name = %q, file name = %q", dir.Name, dir.FileName)
	}
	if len(dir.Symbols) != 2 || len(single.Symbols) != 2 {
		t.Fatalf("symbols: dir %v, single %v", dir.Symbols, single.Symbols)
	}
	byName := map[string]Symbol{}
	for _, symbol := range single.Symbols {
		byName[symbol.Name] = symbol
	}
	for _, symbol := range dir.Symbols {
		want := byName[symbol.Name]
		if symbol != want {
			t.Errorf("%s: dir %+v, single file %+v", symbol.Name, symbol, want)
		}
		if symbol.PinCount != 8 || symbol.CanonicalHash == "" {
			t.Errorf("%s: pinCount %d, canonical hash %q", symbol.Name, symbol.PinCount, symbol.CanonicalHash)
		}
	}
}

func TestParseDirErrors(t *testing.T) {
	if _, err := ParseDir("X.kicad_symdir", []File{{Name: "A.kicad_sym", Content: []byte(`(kicad_symbol_lib (symbol "A"`)}}); err == nil {
		t.Error("broken file: no error")
	}
	if _, err := ParseDir("X.kicad_symdir", []File{{Name: "A.kicad_sym", Content: []byte(`(footprint "A")`)}}); err == nil {
		t.Error("wrong head: no error")
	}
	empty, err := ParseDir("Empty.kicad_symdir", nil)
	if err != nil || empty.Name != "Empty" || len(empty.Symbols) != 0 {
		t.Errorf("empty dir: %+v, %v", empty, err)
	}
}
