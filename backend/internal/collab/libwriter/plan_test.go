package libwriter

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"kidra/internal/kicad/symlib"
)

func TestKiCadFormatVersions(t *testing.T) {
	lib := kicadSymLib(t, rawSymbol("A", "A", "0"))
	if v, err := fileVersion([]byte(lib)); err != nil || v != SymbolLibVersion {
		t.Fatalf("kicad-cli writes symbol libraries as %q (%v), SymbolLibVersion is %s", v, err, SymbolLibVersion)
	}
	fp := kicadFootprint(t, strings.Replace(rawFootprint("F", "-1"), "(version 20260206)", "(version 20211014)", 1))
	if v, err := fileVersion([]byte(fp)); err != nil || v != FootprintVersion {
		t.Fatalf("kicad-cli writes footprints as %q (%v), FootprintVersion is %s", v, err, FootprintVersion)
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"LM317/A:B":       "LM317_A_B",
		` a\b*c?d"e<f>g|`: `a_b_c_d_e_f_g_`,
		"R\t1\x00":        "R_1_",
		"TO-220-3":        "TO-220-3",
		"name. . ":        "name",
		"con":             "con_",
		"NUL.step":        "NUL_.step",
		"Com7":            "Com7_",
		"lpt1.a.b":        "lpt1_.a.b",
		"COM0":            "COM0",
		"CONN":            "CONN",
		"AUXILIARY":       "AUXILIARY",
	} {
		if got := CleanName(in); got != want {
			t.Errorf("CleanName(%q) = %q, want %q", in, got, want)
		}
	}
}

// UT-68: pulled symbol and footprint identical to library entries, but renamed and
// re-saved: linked, nothing written.
func TestUT68IdenticalLinked(t *testing.T) {
	footprint := kicadFootprint(t, rawFootprint("TO-220_own", "-1", "${KICAD10_3DMODEL_DIR}/Package_TO_SOT_THT.3dshapes/TO-220-3_Vertical.step"))
	root := newRepo(t, map[string]string{
		"symbols/Regulators.kicad_sym":              kicadSymLib(t, rawSymbol("LM317_own", "LM317 own", "0"), rawSymbol("Other", "Other", "2.54")),
		"footprints/TO.pretty/TO-220_own.kicad_mod": footprint,
	})
	s := newService(t, root)
	plan := mustPlan(t, s, item("m1", "LM317", "TO-220"))
	if got := plan.Identical["m1"]; got != (Link{Symbol: "Regulators:LM317_own", Footprint: "TO:TO-220_own"}) {
		t.Fatalf("identical = %+v", got)
	}
	if d := plan.Decisions["m1"]; d.SymbolTarget != "" || d.FootprintTarget != "" {
		t.Fatalf("decision = %+v, want links only", d)
	}
	head := git(t, root, "rev-parse", "HEAD")
	result := mustApply(t, s, plan)
	if result.Commit != "" || git(t, root, "rev-parse", "HEAD") != head || git(t, root, "status", "--porcelain") != "" {
		t.Fatalf("something was written: %+v", result)
	}
	if e := result.Entries["m1"]; e.Symbol != "Regulators:LM317_own" || e.SymbolWritten || e.FootprintWritten || e.SymbolHash == "" {
		t.Fatalf("entries = %+v", e)
	}
}

// UT-69: target saved by KiCad 9; saved by a newer KiCad: refused with reason.
func TestUT69VersionRefused(t *testing.T) {
	current := kicadSymLib(t, rawSymbol("A", "A", "1.27"))
	old := strings.Replace(current, "(version "+SymbolLibVersion+")", "(version 20241209)", 1)
	newer := strings.Replace(current, "(version "+SymbolLibVersion+")", "(version 20991231)", 1)
	root := newRepo(t, map[string]string{"symbols/Old.kicad_sym": old, "symbols/Newer.kicad_sym": newer})
	s := newService(t, root)
	for lib, want := range map[string]string{"Old": "older KiCad", "Newer": "newer KiCad"} {
		it := item("m1", "LM317", "TO-220")
		it.DefaultSymbolLibrary = lib
		plan := mustPlan(t, s, it)
		if reason := plan.Refused["symbols/"+lib+".kicad_sym"]; !strings.Contains(reason, want) {
			t.Errorf("%s: refused = %q, want %q", lib, reason, want)
		}
		if d := plan.Decisions["m1"]; d.SymbolTarget != ImportLibrary {
			t.Errorf("%s: target = %q, want the import library", lib, d.SymbolTarget)
		}
		// Picked explicitly in the dialog: a problem.
		plan.Decisions["m1"] = Decision{SymbolTarget: lib, SymbolName: "LM317", FootprintTarget: ImportLibrary, FootprintName: "TO-220"}
		if _, err := s.Apply(context.Background(), plan); err == nil {
			t.Fatalf("%s: apply succeeded", lib)
		}
		replanned, err := s.plan(context.Background(), root, plan.Items, plan.Decisions)
		if err != nil {
			t.Fatal(err)
		}
		if replanned.plan.OK() || !strings.Contains(strings.Join(replanned.plan.Problems["m1"], ";"), want) {
			t.Errorf("%s: problems = %v", lib, replanned.plan.Problems)
		}
	}
}

// UT-70: target whose test re-save isn't byte-identical: refused; import library offered.
func TestUT70OrderRefused(t *testing.T) {
	a := kicadSymLib(t, rawSymbol("A", "A", "1.27"))
	b := kicadSymLib(t, rawSymbol("B", "B", "2.54"))
	// B before A: KiCad saves symbols sorted, so a re-save reorders this file.
	unsorted := strings.Replace(a, "\t(symbol \"A\"", symbolBlock(t, b, "B")+"\t(symbol \"A\"", 1)
	root := newRepo(t, map[string]string{"symbols/Device.kicad_sym": unsorted})
	s := newService(t, root)
	it := item("m1", "LM317", "TO-220")
	it.DefaultSymbolLibrary = "Device"
	plan := mustPlan(t, s, it)
	if !strings.Contains(plan.Refused["symbols/Device.kicad_sym"], "order") {
		t.Fatalf("refused = %v", plan.Refused)
	}
	if plan.Decisions["m1"].SymbolTarget != ImportLibrary || !plan.OK() {
		t.Fatalf("decision = %+v, problems %v", plan.Decisions["m1"], plan.Problems)
	}
	// The check is cached by blob id: a second plan doesn't run kicad-cli again.
	s.config.KiCadCLI = "/nonexistent/kicad-cli"
	if again := mustPlan(t, s, it); again.Refused["symbols/Device.kicad_sym"] != plan.Refused["symbols/Device.kicad_sym"] {
		t.Fatalf("cached refusal differs: %v", again.Refused)
	}
}

// The stock Device library, where installed, is refused the same way.
func TestUT70StockDevice(t *testing.T) {
	stock, err := os.ReadFile("/usr/share/kicad/symbols/Device.kicad_sym")
	if err != nil {
		t.Skip("no stock Device.kicad_sym")
	}
	root := newRepo(t, map[string]string{"symbols/Device.kicad_sym": string(stock)})
	s := newService(t, root)
	reason, err := s.checkSymbolFile(context.Background(), stock)
	if err != nil {
		t.Fatal(err)
	}
	if reason == "" {
		t.Skip("this KiCad's stock Device library is in KiCad order")
	}
}

// symbolBlock returns the text of a top-level symbol of a formatted library, with its
// leading tab and trailing newline.
func symbolBlock(t *testing.T, lib, name string) string {
	t.Helper()
	start := strings.Index(lib, "\t(symbol \""+name+"\"")
	if start < 0 {
		t.Fatalf("symbol %s not found", name)
	}
	end := strings.Index(lib[start:], "\n\t)\n")
	return lib[start : start+end+4]
}

// UT-71: insert into a sorted library: the diff is the new symbol only.
func TestUT71InsertSorted(t *testing.T) {
	root := newRepo(t, map[string]string{
		"symbols/Regulators.kicad_sym": kicadSymLib(t, rawSymbol("A", "A", "1.27"), rawSymbol("C", "C", "2.54")),
	})
	s := newService(t, root)
	it := item("m1", "B", "TO-220")
	it.DefaultSymbolLibrary = "Regulators"
	plan := mustPlan(t, s, it)
	if d := plan.Decisions["m1"]; d.SymbolTarget != "Regulators" || d.SymbolName != "B" {
		t.Fatalf("decision = %+v (refused %v)", d, plan.Refused)
	}
	plan.Project = "Board"
	result := mustApply(t, s, plan)
	if result.Commit == "" {
		t.Fatal("no commit")
	}
	if msg := git(t, root, "log", "-1", "--format=%s"); msg != "kidra: import B from Board" {
		t.Fatalf("message = %q", msg)
	}
	numstat := git(t, root, "diff", "--numstat", "HEAD~1", "HEAD", "--", "symbols/Regulators.kicad_sym")
	if fields := strings.Fields(numstat); len(fields) < 2 || fields[1] != "0" || fields[0] == "0" {
		t.Fatalf("numstat = %q, want additions only", numstat)
	}
	lib, err := symlib.Parse("Regulators.kicad_sym", []byte(readFile(t, root, "symbols/Regulators.kicad_sym")))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, symbol := range lib.Symbols {
		names = append(names, symbol.Name)
	}
	if strings.Join(names, ",") != "A,B,C" {
		t.Fatalf("symbols = %v", names)
	}
	added := git(t, root, "diff", "HEAD~1", "HEAD", "--", "symbols/Regulators.kicad_sym")
	if strings.Contains(added, "Manufacturer") || strings.Contains(added, "kidra-prj-fp") || !strings.Contains(added, `(property "Value" "B"`) {
		t.Fatalf("new symbol keeps project fields or lacks Value = name:\n%s", added)
	}
	if !strings.Contains(added, `(symbol "B_1_1"`) || strings.Contains(added, partSymbolName) {
		t.Fatalf("units not renamed:\n%s", added)
	}
	if e := result.Entries["m1"]; e.Symbol != "Regulators:B" || !e.SymbolWritten || e.SymbolHash != lib.Symbols[1].CanonicalHash {
		t.Fatalf("entry = %+v", e)
	}
}

// UT-72: insert into the import symdir and a .pretty: one new file each, others
// untouched.
func TestUT72ImportSymdirAndPretty(t *testing.T) {
	root := newRepo(t, map[string]string{
		"symbols/kidra-imports.kicad_symdir/X.kicad_sym": kicadSymLib(t, rawSymbol("X", "X", "1.27")),
		"footprints/kidra-imports.pretty/Y.kicad_mod":    kicadFootprint(t, rawFootprint("Y", "-3")),
	})
	s := newService(t, root)
	plan := mustPlan(t, s, item("m1", "LM317", "TO-220"))
	if d := plan.Decisions["m1"]; d.SymbolTarget != ImportLibrary || d.FootprintTarget != ImportLibrary || d.SymbolName != "LM317" || d.FootprintName != "TO-220" {
		t.Fatalf("decision = %+v", d)
	}
	mustApply(t, s, plan)
	got := strings.Join(changedFiles(t, root), "\n")
	want := "A\tfootprints/kidra-imports.pretty/TO-220.kicad_mod\nA\tsymbols/kidra-imports.kicad_symdir/LM317.kicad_sym"
	if got != want {
		t.Fatalf("changed:\n%s\nwant:\n%s", got, want)
	}
	fp := readFile(t, root, "footprints/kidra-imports.pretty/TO-220.kicad_mod")
	if !strings.Contains(fp, `(footprint "TO-220"`) || !strings.Contains(fp, "${KICAD10_3DMODEL_DIR}/Package_TO_SOT_THT.3dshapes/TO-220-3_Vertical.step") {
		t.Fatalf("footprint:\n%s", fp)
	}
}

// A new import library is created by the first import.
func TestImportLibraryCreated(t *testing.T) {
	root := newRepo(t, nil)
	s := newService(t, root)
	mustApply(t, s, mustPlan(t, s, item("m1", "LM317", "TO-220")))
	got := strings.Join(changedFiles(t, root), "\n")
	if got != "A\tfootprints/kidra-imports.pretty/TO-220.kicad_mod\nA\tsymbols/kidra-imports.kicad_symdir/LM317.kicad_sym" {
		t.Fatalf("changed:\n%s", got)
	}
}

// UT-73: names with / and :; name taken: cleaned; refused in the plan.
func TestUT73Names(t *testing.T) {
	root := newRepo(t, map[string]string{
		"symbols/kidra-imports.kicad_symdir/LM317_A_B.kicad_sym": kicadSymLib(t, rawSymbol("LM317_A_B", "x", "1.27")),
	})
	s := newService(t, root)
	plan := mustPlan(t, s, item("m1", "LM317/A:B", "TO:220/3"))
	d := plan.Decisions["m1"]
	if d.SymbolName != "LM317_A_B" || d.FootprintName != "TO_220_3" {
		t.Fatalf("names = %q, %q", d.SymbolName, d.FootprintName)
	}
	if plan.OK() || !strings.Contains(strings.Join(plan.Problems["m1"], ";"), `"LM317_A_B" is taken`) {
		t.Fatalf("problems = %v", plan.Problems)
	}
	var problems *ProblemsError
	if _, err := s.Apply(context.Background(), plan); !errors.As(err, &problems) {
		t.Fatalf("apply err = %v", err)
	}
	// The member renames it in the dialog.
	plan.Decisions["m1"] = Decision{SymbolTarget: ImportLibrary, SymbolName: "LM317_A_B_2", FootprintTarget: ImportLibrary, FootprintName: "TO_220_3"}
	plan.Problems = nil
	mustApply(t, s, plan)
	if _, err := os.Stat(root + "/symbols/kidra-imports.kicad_symdir/LM317_A_B_2.kicad_sym"); err != nil {
		t.Fatal(err)
	}
}

// Two items of one pull may not claim the same name.
func TestNameClaimedTwice(t *testing.T) {
	root := newRepo(t, nil)
	s := newService(t, root)
	a, b := item("m1", "LM317", "TO-220"), item("m2", "lm317", "TO-220")
	b.Symbol = []byte(rawSymbolLib(rawSymbol(partSymbolName, "x", "5.08")))
	b.Footprint = []byte(rawFootprint(partSymbolName, "-4"))
	b.Files = nil
	plan := mustPlan(t, s, a, b)
	if len(plan.Problems["m2"]) != 2 || len(plan.Problems["m1"]) != 0 {
		t.Fatalf("problems = %v", plan.Problems)
	}
}

// While KiCad runs, a target other than the import library needs the member's
// confirmation (standalone).
func TestConfirmUnsaved(t *testing.T) {
	root := newRepo(t, map[string]string{
		"symbols/Regulators.kicad_sym": kicadSymLib(t, rawSymbol("A", "A", "1.27")),
	})
	s := newService(t, root, func(c *Config) { c.KiCadRunning = func(context.Context) bool { return true } })
	it := item("m1", "LM317", "TO-220")
	it.DefaultSymbolLibrary = "Regulators"
	plan := mustPlan(t, s, it)
	if strings.Join(plan.ConfirmUnsaved, ",") != "symbols/Regulators.kicad_sym" {
		t.Fatalf("confirm = %v", plan.ConfirmUnsaved)
	}
	if _, err := s.Apply(context.Background(), plan); !errors.Is(err, ErrNotConfirmed) {
		t.Fatalf("err = %v", err)
	}
	plan.Confirmed = true
	mustApply(t, s, plan)
}

func TestNoKiCadCLI(t *testing.T) {
	needGit(t)
	if _, err := exec.LookPath("kicad-cli"); err != nil {
		t.Skip("kicad-cli not installed")
	}
	root := newRepo(t, nil)
	s := newService(t, root, func(c *Config) { c.KiCadCLI = "/nonexistent/kicad-cli" })
	plan := mustPlan(t, s, item("m1", "LM317", "TO-220"))
	if _, err := s.Apply(context.Background(), plan); err == nil {
		t.Fatal("apply without kicad-cli succeeded")
	}
	if git(t, root, "status", "--porcelain") != "" {
		t.Fatal("files written")
	}
}
