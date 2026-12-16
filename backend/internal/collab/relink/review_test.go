package relink

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// useAbsoluteSheetfile makes hier.kicad_sch reference sub.kicad_sch by absolute path.
func useAbsoluteSheetfile(t *testing.T, project string) {
	t.Helper()
	root := filepath.Join(project, "hier.kicad_sch")
	sub := filepath.Join(project, "sub.kicad_sch")
	text := strings.ReplaceAll(string(readFile(t, root)), `"Sheetfile" "sub.kicad_sch"`, `"Sheetfile" `+quoteForTest(sub))
	if err := os.WriteFile(root, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func quoteForTest(s string) string { return `"` + strings.ReplaceAll(s, `\`, `\\`) + `"` }

// An absolute Sheetfile is refused by Plan and by Apply: the netlist check's temp copy
// would load the real sheet for both netlists.
func TestAbsoluteSheetfileRefused(t *testing.T) {
	repo, project := setupRepo(t, "hier")
	useAbsoluteSheetfile(t, project)
	writer := &directWriter{}
	relinker := newFiles(writer, &sameNetlist{})
	changes := []Change{{From: rOwn, To: "kidra-prj:R10k"}}
	_, err := relinker.Plan(context.Background(), project, changes)
	if !errors.Is(err, ErrAbsoluteSheet) || !strings.Contains(err.Error(), "relative to the project") {
		t.Fatalf("plan: err = %v", err)
	}
	plan := Plan{Repo: repo, Project: "hw/hier/hier.kicad_pro", Root: "hw/hier/hier.kicad_sch", Changes: changes, Files: map[string]string{}}
	for _, name := range []string{"hier.kicad_sch", "sub.kicad_sch"} {
		plan.Files["hw/hier/"+name] = HashContent(readFile(t, filepath.Join(project, name)))
	}
	if err := relinker.Apply(context.Background(), plan); !errors.Is(err, ErrAbsoluteSheet) {
		t.Errorf("apply: err = %v", err)
	}
	if writer.calls != 0 {
		t.Error("written")
	}
}

// IT: with a relative Sheetfile the real netlist check catches a circuit change; with an
// absolute one the relink is refused before the check could be fooled.
func TestIT02AbsoluteSheetfileCannotHideCircuitChange(t *testing.T) {
	runner := kicadCLI(t)
	isolateKiCad(t)
	for _, absolute := range []bool{false, true} {
		_, project := setupRepo(t, "hier")
		sub := filepath.Join(project, "sub.kicad_sch")
		// Turn Device:C into a project part kidra-prj:C with other pin types; relinking
		// the resistor onto it changes the circuit.
		text := strings.ReplaceAll(string(readFile(t, sub)), `"Device:C"`, `"kidra-prj:C"`)
		i := strings.Index(text, `(symbol "kidra-prj:C"`)
		j := strings.Index(text, `(symbol "Kidra:`)
		text = text[:i] + strings.ReplaceAll(text[i:j], "(pin passive", "(pin power_in") + text[j:]
		if err := os.WriteFile(sub, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if absolute {
			useAbsoluteSheetfile(t, project)
		}
		before := map[string]string{}
		for _, name := range []string{"hier.kicad_sch", "sub.kicad_sch"} {
			before[name] = string(readFile(t, filepath.Join(project, name)))
		}
		writer := &directWriter{}
		relinker := &Files{Writer: writer, Netlist: runner, Processes: noProcesses}
		changes := []Change{{From: rOwn, To: "kidra-prj:C"}}
		plan, err := relinker.Plan(context.Background(), project, changes)
		if absolute {
			if !errors.Is(err, ErrAbsoluteSheet) {
				t.Errorf("absolute: plan err = %v", err)
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			if err := relinker.Apply(context.Background(), plan); !errors.Is(err, ErrCircuitChanged) {
				t.Errorf("relative: apply err = %v", err)
			}
		}
		if writer.calls != 0 {
			t.Errorf("absolute=%v: written", absolute)
		}
		for name, content := range before {
			if string(readFile(t, filepath.Join(project, name))) != content {
				t.Errorf("absolute=%v: %s changed", absolute, name)
			}
		}
	}
}

// A Sheetfile with backslashes (written on Windows) is followed, relinked, and its bytes
// stay as they were.
func TestRelinkBackslashSheetfile(t *testing.T) {
	_, project := setupRepo(t, "hier")
	root := filepath.Join(project, "hier.kicad_sch")
	text := strings.ReplaceAll(string(readFile(t, root)), `"Sheetfile" "sub.kicad_sch"`, `"Sheetfile" ".\\sub.kicad_sch"`)
	if err := os.WriteFile(root, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	var runner NetlistRunner = &sameNetlist{}
	if real, err := NewKiCadCLI(); err == nil {
		isolateKiCad(t)
		runner = real
	}
	relinker := &Files{Writer: &directWriter{}, Netlist: runner, Processes: noProcesses}
	plan, err := relinker.Plan(context.Background(), project, []Change{{From: rOwn, To: "kidra-prj:R10k"}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Placed[rOwn] != 3 || len(plan.Files) != 2 {
		t.Errorf("plan = %+v", plan)
	}
	if err := relinker.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	after := string(readFile(t, root))
	if strings.Count(after, `"Sheetfile" ".\\sub.kicad_sch"`) != 2 {
		t.Error("Sheetfile bytes changed")
	}
	if !strings.Contains(string(readFile(t, filepath.Join(project, "sub.kicad_sch"))), `(lib_id "kidra-prj:R10k")`) {
		t.Error("sub sheet not relinked")
	}
}

// touchingNetlist changes a file while the netlist check runs.
type touchingNetlist struct {
	sameNetlist
	path string
}

func (n *touchingNetlist) Netlist(ctx context.Context, schematic string) ([]byte, error) {
	if strings.Contains(schematic, "/new/") {
		data, err := os.ReadFile(n.path)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(n.path, append(data, '\n'), 0o644); err != nil {
			return nil, err
		}
	}
	return n.sameNetlist.Netlist(ctx, schematic)
}

// Every planned file is re-hashed right before writing, also one without edits.
func TestApplyRehashesUnchangedFiles(t *testing.T) {
	repo, project := setupRepo(t, "hier")
	root := filepath.Join(project, "hier.kicad_sch") // no Device:C on the root sheet
	writer := &directWriter{}
	relinker := newFiles(writer, &touchingNetlist{path: root})
	plan, err := relinker.Plan(context.Background(), project, []Change{{From: "Device:C", To: "kidra-prj:C"}})
	if err != nil {
		t.Fatal(err)
	}
	err = relinker.Apply(context.Background(), plan)
	if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "hier.kicad_sch") {
		t.Fatalf("err = %v", err)
	}
	if writer.calls != 0 {
		t.Error("written")
	}
	entries, _ := os.ReadDir(filepath.Join(repo, ".git", "kidra", "backup"))
	if len(entries) != 0 {
		t.Errorf("%d backups left", len(entries))
	}
}
