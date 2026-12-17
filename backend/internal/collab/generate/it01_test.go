package generate_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"kidra/internal/collab/export"
	"kidra/internal/collab/generate"
	"kidra/internal/kicad/libtable"
	"kidra/internal/kicad/sexpr"
)

// itParts exports every golden fixture symbol and footprint, from the files as KiCad 6, 7,
// 8 and 9 wrote them and from their KiCad 10 upgrades, plus a De Morgan symbol.
func itParts(t *testing.T) []export.Export {
	t.Helper()
	symbols := []struct{ file, name string }{
		{"device.kicad_sym", "R"}, {"device.kicad_sym", "C_Small"},
		{"opamp.kicad_sym", "LM2904"}, {"opamp.kicad_sym", "LM358"},
	}
	footprints := []string{"R_0603_1608Metric", "SOT-23-5"}
	var parts []export.Export
	n := 0
	for _, version := range []string{"kicad6", "kicad7", "kicad8", "kicad9"} {
		for _, which := range []string{"-original", ""} {
			for i, symbol := range symbols {
				n++
				parts = append(parts, exportPart(t, partSpec{
					id:    fmt.Sprintf("%08x-0000-4000-8000-000000000000", n),
					kicad: version + which, symbolLib: symbol.file, symbol: symbol.name,
					footprint: footprints[i%2],
				}))
			}
		}
	}
	demorgan, err := os.ReadFile(filepath.Join("..", "export", "testdata", "demorgan.kicad_sym"))
	if err != nil {
		t.Fatal(err)
	}
	parts = append(parts, exportPart(t, partSpec{id: "dddddddd-0000-4000-8000-000000000000", kicad: "kicad9",
		symbol: "NAND", footprint: "SOT-23-5", extraLib: string(demorgan)}))
	return parts
}

var kicadProblem = regexp.MustCompile(`(?i)error|warning|fail|could not|unable|invalid`)

// IT-01: the generated output of all fixtures loads in kicad-cli 10 without warnings:
// every symbol renders from the .kicad_symdir, every footprint from the .pretty.
func TestIT01GeneratedOutputLoadsInKiCad(t *testing.T) {
	cli, err := exec.LookPath("kicad-cli")
	if err != nil {
		t.Skip("kicad-cli not installed")
	}
	t.Setenv("KICAD_CONFIG_HOME", t.TempDir())
	// kicad-cli keeps its instance lock in TMPDIR; a shared one makes parallel runs warn.
	t.Setenv("TMPDIR", t.TempDir())
	kidra := project(t, itParts(t)...)
	kicad := filepath.Join(kidra, "kicad")
	outputs := generateDir(t, kidra)
	if _, err := generate.Write(kicad, outputs); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*1e9)
		defer cancel()
		output, err := exec.CommandContext(ctx, cli, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("kicad-cli %s: %v\n%s", strings.Join(args, " "), err, output)
		}
		if loc := kicadProblem.FindIndex(output); loc != nil {
			t.Errorf("kicad-cli %s reports a problem:\n%s", strings.Join(args, " "), output)
		}
	}
	symbols, footprints := 0, 0
	for _, name := range generate.SortedPaths(outputs) {
		base := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
		switch filepath.Dir(name) {
		case generate.SymbolDir:
			run("sym", "export", "svg", "-o", out, "-s", base, filepath.Join(kicad, generate.SymbolDir))
			symbols++
		case generate.FootprintDir:
			run("fp", "export", "svg", "-o", out, "--fp", base, filepath.Join(kicad, generate.FootprintDir))
			footprints++
		}
	}
	svgs, _ := filepath.Glob(filepath.Join(out, "*.svg"))
	if symbols != 33 || footprints != 33 || len(svgs) < symbols+footprints {
		t.Errorf("%d symbols, %d footprints, %d SVGs", symbols, footprints, len(svgs))
	}
}

// The generated libraries work in a KiCad project through the library table entries
// LibraryEntries adds: kicad-cli's ERC finds the symbol and footprint libraries and the
// placed symbol matches the library copy (no lib_symbol_issues, lib_symbol_mismatch or
// footprint_link_issues).
func TestIT01LibraryTablesInKiCadProject(t *testing.T) {
	cli, err := exec.LookPath("kicad-cli")
	if err != nil {
		t.Skip("kicad-cli not installed")
	}
	t.Setenv("KICAD_CONFIG_HOME", t.TempDir())
	// kicad-cli keeps its instance lock in TMPDIR; a shared one makes parallel runs warn.
	t.Setenv("TMPDIR", t.TempDir())
	parts := standardParts(t)
	kidra := project(t, parts...)
	projectDir := filepath.Dir(kidra)
	if _, err := generate.Write(filepath.Join(kidra, generate.KiCadDir), generateDir(t, kidra)); err != nil {
		t.Fatal(err)
	}
	for kind, entry := range generate.LibraryEntries() {
		table, _, err := libtable.Ensure(nil, kind, entry)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(projectDir, kind.FileName()), table, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	outputs := generateDir(t, kidra)
	sheet := "00000000-0000-4000-8000-0000000000ff"
	var cache, placed strings.Builder
	for i, part := range parts[:2] { // R and LM358, both with a footprint
		name := part.Part.SymbolName
		symbol := symbolOf(t, outputs[generate.SymbolPath(name)])
		symbol.List[1] = &sexpr.Node{Atom: generate.SymbolLibrary + ":" + name, Quoted: true}
		cache.Write(sexpr.Format(symbol))
		fmt.Fprintf(&placed, `(symbol (lib_id "kidra-prj:%s") (at %d 100 0) (unit 1) (exclude_from_sim no) (in_bom yes) (on_board yes) (dnp no)
  (uuid "00000000-0000-4000-8000-00000000000%d")
  (property "Reference" "U%d" (at %d 90 0) (effects (font (size 1.27 1.27))))
  (property "Value" "x" (at %d 110 0) (effects (font (size 1.27 1.27))))
  (property "Footprint" "kidra-prj-fp:%s" (at %d 100 0) (hide yes) (effects (font (size 1.27 1.27))))
  (instances (project "p" (path "/%s" (reference "U%d") (unit 1)))))
`, name, 50+50*i, i, i, 50+50*i, 50+50*i, name, 50+50*i, sheet, i)
	}
	schematic := fmt.Sprintf(`(kicad_sch (version 20250114) (generator "eeschema") (generator_version "9.0") (uuid "%s") (paper "A4")
(lib_symbols %s)
%s(sheet_instances (path "/" (page "1"))))
`, sheet, cache.String(), placed.String())
	sch := filepath.Join(projectDir, "p.kicad_sch")
	if err := os.WriteFile(sch, []byte(schematic), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "p.kicad_pro"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(projectDir, "erc.rpt")
	if output, err := exec.Command(cli, "sch", "erc", "-o", report, sch).CombinedOutput(); err != nil {
		t.Fatalf("kicad-cli sch erc: %v\n%s", err, output)
	}
	text, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []string{"lib_symbol_issues", "lib_symbol_mismatch", "footprint_link_issues"} {
		if strings.Contains(string(text), check) {
			t.Errorf("ERC reports %s:\n%s", check, text)
		}
	}
	if !strings.Contains(string(text), "pin_not_connected") {
		t.Errorf("ERC didn't check the placed symbols:\n%s", text)
	}
}
