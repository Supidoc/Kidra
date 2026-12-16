package relink

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"kidra/internal/kicad/schematic"
)

// UT-61: single-unit and multi-unit symbols with several instances; only the lib_ids,
// Footprint values and cache names change, no field is added.
func TestRelinkSingleAndMultiUnit(t *testing.T) {
	cases := []struct {
		name    string
		changes []Change
		placed  map[string]int
		// changed lines, as "old => new" with indentation trimmed
		want []string
	}{
		{
			name:    "single",
			changes: []Change{{From: rOwn, To: "kidra-prj:R10k", PartID: "p1"}},
			placed:  map[string]int{rOwn: 2},
			want: []string{
				`(symbol "` + rOwn + `" => (symbol "kidra-prj:R10k"`,
				`(symbol "` + rID + `_1_1" => (symbol "R10k_1_1"`,
				`(lib_id "` + rOwn + `") => (lib_id "kidra-prj:R10k")`,
				`(property "Footprint" "Kidra-fp:R_0603" => (property "Footprint" "kidra-prj-fp:R10k"`,
				`(lib_id "` + rOwn + `") => (lib_id "kidra-prj:R10k")`,
				`(property "Footprint" "Kidra-fp:R_0603" => (property "Footprint" "kidra-prj-fp:R10k"`,
			},
		},
		{
			name: "multi",
			changes: []Change{
				{From: dualOw, To: "kidra-prj:DualBuf", Footprint: "kidra-prj-fp:DualBuf_SOIC"},
				{From: rOwn, To: "kidra-prj:R10k"},
			},
			placed: map[string]int{dualOw: 3, rOwn: 1},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, project := setupRepo(t, c.name)
			sch := filepath.Join(project, c.name+".kicad_sch")
			before := readFile(t, sch)
			writer := &directWriter{}
			relinker := newFiles(writer, &sameNetlist{})
			plan, err := relinker.Plan(context.Background(), project, c.changes)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(plan.Placed, c.placed) {
				t.Errorf("placed = %v, want %v", plan.Placed, c.placed)
			}
			rel := "hw/" + c.name + "/" + c.name + ".kicad_sch"
			if plan.Files[rel] != HashContent(before) || plan.Root != rel || plan.Repo != repo && !sameDir(plan.Repo, repo) {
				t.Errorf("plan = %+v", plan)
			}
			if err := relinker.Apply(context.Background(), plan); err != nil {
				t.Fatal(err)
			}
			after := readFile(t, sch)
			lines := changedLines(t, before, after)
			if c.want != nil {
				sort.Strings(lines)
				sort.Strings(c.want)
				if !reflect.DeepEqual(lines, c.want) {
					t.Errorf("changed lines:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(c.want, "\n"))
				}
			}
			for _, line := range lines {
				if !strings.HasPrefix(line, "(lib_id ") && !strings.HasPrefix(line, `(property "Footprint" `) && !strings.HasPrefix(line, "(symbol ") {
					t.Errorf("unexpected change: %s", line)
				}
			}
			checkRelinked(t, before, after, c.changes)
		})
	}
}

func sameDir(a, b string) bool {
	ra, _ := filepath.EvalSymlinks(a)
	rb, _ := filepath.EvalSymlinks(b)
	return ra == rb
}

// checkRelinked parses both versions: same symbols in the same order with the same
// number of fields, every From replaced, cache units renamed.
func checkRelinked(t *testing.T, before, after []byte, changes []Change) {
	t.Helper()
	old, err := schematic.Parse("before", before)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := schematic.Parse("after", after)
	if err != nil {
		t.Fatal(err)
	}
	if len(old.Symbols) != len(updated.Symbols) {
		t.Fatalf("symbol count changed")
	}
	to := map[string]Change{}
	for _, change := range changes {
		to[change.From] = change
	}
	for i, placed := range updated.Symbols {
		previous := old.Symbols[i]
		if len(fields(old, previous)) != len(fields(updated, placed)) {
			t.Errorf("symbol %v: field count changed", placed.References)
		}
		change, relinked := to[previous.LibID]
		switch {
		case relinked && (placed.LibID != change.To || placed.Footprint != footprintFor(change)):
			t.Errorf("symbol %v = %s / %s", placed.References, placed.LibID, placed.Footprint)
		case !relinked && (placed.LibID != previous.LibID || placed.Footprint != previous.Footprint):
			t.Errorf("symbol %v changed although not relinked", placed.References)
		}
	}
	for _, entry := range updated.Cache {
		if _, stale := to[entry.Name]; stale {
			t.Errorf("cache still holds %s", entry.Name)
		}
		for _, unit := range entry.Units {
			if !strings.HasPrefix(unit.Name, item(entry.Name)+"_") {
				t.Errorf("cache %s has unit %s", entry.Name, unit.Name)
			}
		}
	}
}

func fields(file *schematic.File, placed schematic.Placed) []string {
	text := string(file.Src[placed.Span.Start:placed.Span.End])
	return strings.Split(text, "(property ")
}

// UT-62: a copy under the new name exists already: the old copy is removed and the
// placed symbols point at the existing one.
func TestRelinkNewNameAlreadyCached(t *testing.T) {
	_, project := setupRepo(t, "existing")
	sch := filepath.Join(project, "existing.kicad_sch")
	before := readFile(t, sch)
	relinker := newFiles(&directWriter{}, &sameNetlist{})
	changes := []Change{{From: rOwn, To: "kidra-prj:R10k"}}
	plan, err := relinker.Plan(context.Background(), project, changes)
	if err != nil {
		t.Fatal(err)
	}
	if err := relinker.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	after := readFile(t, sch)
	file, err := schematic.Parse(sch, after)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range file.Cache {
		names = append(names, entry.Name)
	}
	if !reflect.DeepEqual(names, []string{"kidra-prj:R10k"}) {
		t.Errorf("cache = %v", names)
	}
	for _, placed := range file.Symbols {
		if placed.LibID != "kidra-prj:R10k" || placed.Footprint != "kidra-prj-fp:R10k" {
			t.Errorf("%v -> %s %s", placed.References, placed.LibID, placed.Footprint)
		}
	}
	// The removed entry takes its whole lines and nothing else: the existing copy is
	// unchanged byte for byte.
	old, _ := schematic.Parse(sch, before)
	var kept schematic.CacheEntry
	for _, entry := range old.Cache {
		if entry.Name == "kidra-prj:R10k" {
			kept = entry
		}
	}
	keptText := string(before[kept.Span.Start:kept.Span.End])
	if !strings.Contains(string(after), "\t\t"+keptText+"\n\t)") {
		t.Error("existing cache copy changed or lost its layout")
	}
	if strings.Contains(string(after), "\n\n") {
		t.Error("removal left an empty line")
	}
}

// UT-63: a sheet file used twice is changed once, both sheet instances relinked.
func TestRelinkHierarchySheetUsedTwice(t *testing.T) {
	_, project := setupRepo(t, "hier")
	writer := &directWriter{}
	relinker := newFiles(writer, &sameNetlist{})
	changes := []Change{{From: rOwn, To: "kidra-prj:R10k"}}
	plan, err := relinker.Plan(context.Background(), project, changes)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Placed[rOwn] != 3 { // R1 on the root, R10 and R20 through the sub sheet
		t.Errorf("placed = %v", plan.Placed)
	}
	if len(plan.Files) != 2 {
		t.Errorf("files = %v", plan.Files)
	}
	if err := relinker.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, target := range writer.targets {
		paths = append(paths, target.Path)
	}
	sort.Strings(paths)
	if !reflect.DeepEqual(paths, []string{"hw/hier/hier.kicad_sch", "hw/hier/sub.kicad_sch"}) {
		t.Errorf("targets = %v", paths)
	}
	sub, err := schematic.Load(filepath.Join(project, "sub.kicad_sch"))
	if err != nil {
		t.Fatal(err)
	}
	for _, placed := range sub.Symbols {
		if strings.HasPrefix(placed.References[0], "R") {
			if placed.LibID != "kidra-prj:R10k" || !reflect.DeepEqual(placed.References, []string{"R10", "R20"}) {
				t.Errorf("sub symbol = %s %v", placed.LibID, placed.References)
			}
		}
	}
}

// UT-64: merging duplicates kidra-prj:A into kidra-prj:B follows the same rules.
func TestRelinkMergeDuplicates(t *testing.T) {
	// existing holds kidra-prj:R10k; turn the own part into a second project part A.
	src := readFile(t, filepath.Join(fixtures, "existing", "existing.kicad_sch"))
	text := strings.ReplaceAll(string(src), rOwn, "kidra-prj:A")
	text = strings.ReplaceAll(text, rID+"_1_1", "A_1_1")
	text = strings.ReplaceAll(text, "Kidra-fp:R_0603", "kidra-prj-fp:A")
	file, err := schematic.Parse("merge.kicad_sch", []byte(text))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("target cached", func(t *testing.T) {
		out, counts, err := Rewrite(file, []Change{{From: "kidra-prj:A", To: "kidra-prj:R10k"}})
		if err != nil {
			t.Fatal(err)
		}
		if counts["kidra-prj:A"] != 1 {
			t.Errorf("counts = %v", counts)
		}
		merged, err := schematic.Parse("merged", out)
		if err != nil {
			t.Fatal(err)
		}
		if len(merged.Cache) != 1 || merged.Cache[0].Name != "kidra-prj:R10k" {
			t.Errorf("cache = %+v", merged.Cache)
		}
		for _, placed := range merged.Symbols {
			if placed.LibID != "kidra-prj:R10k" || placed.Footprint != "kidra-prj-fp:R10k" {
				t.Errorf("%v = %s %s", placed.References, placed.LibID, placed.Footprint)
			}
		}
	})

	t.Run("target not cached", func(t *testing.T) {
		out, _, err := Rewrite(file, []Change{{From: "kidra-prj:R10k", To: "kidra-prj:Res"}})
		if err != nil {
			t.Fatal(err)
		}
		lines := changedLines(t, []byte(text), out)
		want := []string{
			`(symbol "kidra-prj:R10k" => (symbol "kidra-prj:Res"`,
			`(symbol "R10k_1_1" => (symbol "Res_1_1"`,
			`(lib_id "kidra-prj:R10k") => (lib_id "kidra-prj:Res")`,
			`(property "Footprint" "kidra-prj-fp:R10k" => (property "Footprint" "kidra-prj-fp:Res"`,
		}
		if !reflect.DeepEqual(lines, want) {
			t.Errorf("changed lines:\n%s", strings.Join(lines, "\n"))
		}
	})
}

func TestRewriteTwoSourcesOneTarget(t *testing.T) {
	src := readFile(t, filepath.Join(fixtures, "single", "single.kicad_sch"))
	text := strings.Replace(string(src), `(lib_id "`+rOwn+`")`, `(lib_id "Other:`+rID+`")`, 1)
	file, err := schematic.Parse("x", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	out, counts, err := Rewrite(file, []Change{{From: rOwn, To: "kidra-prj:R"}, {From: "Other:" + rID, To: "kidra-prj:R"}})
	if err != nil {
		t.Fatal(err)
	}
	if counts[rOwn] != 1 || counts["Other:"+rID] != 1 {
		t.Errorf("counts = %v", counts)
	}
	if n := strings.Count(string(out), `(lib_id "kidra-prj:R")`); n != 2 {
		t.Errorf("%d symbols relinked", n)
	}
}

func TestCheckChanges(t *testing.T) {
	bad := [][]Change{
		nil,
		{{From: rOwn, To: "Kidra:x"}},
		{{From: rOwn, To: "kidra-prj:"}},
		{{From: "noColon", To: "kidra-prj:A"}},
		{{From: "kidra-prj:A", To: "kidra-prj:A"}},
		{{From: rOwn, To: "kidra-prj:A"}, {From: rOwn, To: "kidra-prj:B"}},
		{{From: rOwn, To: "kidra-prj:A"}, {From: "kidra-prj:A", To: "kidra-prj:B"}},
	}
	for _, changes := range bad {
		if err := checkChanges(changes); err == nil {
			t.Errorf("accepted %+v", changes)
		}
	}
}

// UT-65: a schematic changed between plan and apply refuses; nothing is written.
func TestApplyRefusesChangedSchematic(t *testing.T) {
	repo, project := setupRepo(t, "hier")
	writer := &directWriter{}
	netlist := &sameNetlist{}
	relinker := newFiles(writer, netlist)
	plan, err := relinker.Plan(context.Background(), project, []Change{{From: rOwn, To: "kidra-prj:R10k"}})
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(project, "sub.kicad_sch")
	edited := strings.Replace(string(readFile(t, sub)), `"100n"`, `"220n"`, 1)
	if err := os.WriteFile(sub, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	root := readFile(t, filepath.Join(project, "hier.kicad_sch"))
	err = relinker.Apply(context.Background(), plan)
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v", err)
	}
	if writer.calls != 0 || len(netlist.seen) != 0 {
		t.Error("checks went on after the hash mismatch")
	}
	if string(readFile(t, sub)) != edited || string(readFile(t, filepath.Join(project, "hier.kicad_sch"))) != string(root) {
		t.Error("files changed")
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "kidra", "backup")); err == nil {
		t.Error("a backup was made")
	}
}

// UT-66 at the relinker: a running KiCad and a stale lock both refuse before anything else.
func TestApplyRefusesWhileKiCadOpen(t *testing.T) {
	_, project := setupRepo(t, "single")
	writer := &directWriter{}
	relinker := newFiles(writer, &sameNetlist{})
	plan, err := relinker.Plan(context.Background(), project, []Change{{From: rOwn, To: "kidra-prj:R10k"}})
	if err != nil {
		t.Fatal(err)
	}
	relinker.Processes = func(context.Context) ([]string, error) { return []string{"systemd", "eeschema"}, nil }
	if err := relinker.Apply(context.Background(), plan); !errors.Is(err, schematic.ErrKiCadRunning) {
		t.Errorf("KiCad running: err = %v", err)
	}
	relinker.Processes = noProcesses
	lock := schematic.LockFile(filepath.Join(project, "single.kicad_pro"))
	if err := os.WriteFile(lock, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = relinker.Apply(context.Background(), plan)
	if !errors.Is(err, schematic.ErrStaleLock) || !strings.Contains(err.Error(), "open the project in KiCad once and close it again") {
		t.Errorf("stale lock: err = %v", err)
	}
	if writer.calls != 0 {
		t.Error("written although KiCad was open")
	}
}

func TestApplyRefusesWhenKiCadCannotLoad(t *testing.T) {
	_, project := setupRepo(t, "single")
	sch := filepath.Join(project, "single.kicad_sch")
	before := readFile(t, sch)
	writer := &directWriter{}
	relinker := newFiles(writer, &sameNetlist{fail: "/new/"})
	plan, err := relinker.Plan(context.Background(), project, []Change{{From: rOwn, To: "kidra-prj:R10k"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := relinker.Apply(context.Background(), plan); err == nil || !strings.Contains(err.Error(), "netlist check (new schematic)") {
		t.Errorf("err = %v", err)
	}
	if writer.calls != 0 || string(readFile(t, sch)) != string(before) {
		t.Error("written although the netlist check failed")
	}
}

func TestApplyKeepsLastBackups(t *testing.T) {
	repo, project := setupRepo(t, "single")
	sch := filepath.Join(project, "single.kicad_sch")
	relinker := newFiles(&directWriter{}, &sameNetlist{})
	relinker.KeepBackups = 2
	steps := []Change{
		{From: rOwn, To: "kidra-prj:A"},
		{From: "kidra-prj:A", To: "kidra-prj:B"},
		{From: "kidra-prj:B", To: "kidra-prj:C"},
	}
	var contents [][]byte
	for _, change := range steps {
		contents = append(contents, readFile(t, sch))
		plan, err := relinker.Plan(context.Background(), project, []Change{change})
		if err != nil {
			t.Fatal(err)
		}
		if err := relinker.Apply(context.Background(), plan); err != nil {
			t.Fatal(err)
		}
	}
	backups := filepath.Join(repo, ".git", "kidra", "backup")
	entries, err := os.ReadDir(backups)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("%d backups kept, want 2", len(entries))
	}
	for i, entry := range entries {
		got := readFile(t, filepath.Join(backups, entry.Name(), "hw", "single", "single.kicad_sch"))
		if string(got) != string(contents[i+1]) {
			t.Errorf("backup %s holds the wrong content", entry.Name())
		}
	}
	if out := string(readFile(t, sch)); !strings.Contains(out, `(lib_id "kidra-prj:C")`) {
		t.Error("last relink missing")
	}
}

func TestPlanNeedsGitRepository(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(fixtures, "single")
	for _, name := range []string{"single.kicad_pro", "single.kicad_sch"} {
		if err := writeFile(filepath.Join(dir, name), readFile(t, filepath.Join(src, name))); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(dir))
	if _, err := newFiles(&directWriter{}, &sameNetlist{}).Plan(context.Background(), dir, []Change{{From: rOwn, To: "kidra-prj:R"}}); err == nil {
		t.Error("planned outside a git repository")
	}
}
