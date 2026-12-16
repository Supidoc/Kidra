package relink

import (
	"context"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func kicadCLI(t *testing.T) *KiCadCLI {
	t.Helper()
	runner, err := NewKiCadCLI()
	if err != nil {
		t.Skipf("kicad-cli not installed: %v", err)
	}
	return runner
}

// isolateKiCad points KiCad's config at an empty folder, so the member's global library
// tables (and HTTP libraries) don't take part in the test.
func isolateKiCad(t *testing.T) {
	t.Helper()
	t.Setenv("KICAD_CONFIG_HOME", t.TempDir())
}

// IT-02: relink the fixture projects with the real kicad-cli 10 netlist check; the
// netlists are equal except libsource and footprint, and KiCad loads the result.
func TestIT02RelinkFixtureProjects(t *testing.T) {
	runner := kicadCLI(t)
	isolateKiCad(t)
	cases := []struct {
		name    string
		changes []Change
	}{
		{"single", []Change{{From: rOwn, To: "kidra-prj:R10k"}}},
		{"multi", []Change{{From: rOwn, To: "kidra-prj:R10k"}, {From: dualOw, To: "kidra-prj:DualBuf"}}},
		{"hier", []Change{{From: rOwn, To: "kidra-prj:R10k"}}},
		{"existing", []Change{{From: rOwn, To: "kidra-prj:R10k"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, project := setupRepo(t, c.name)
			root := filepath.Join(project, c.name+".kicad_sch")
			before, err := runner.Netlist(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			writer := &directWriter{}
			relinker := &Files{Writer: writer, Netlist: runner, Processes: noProcesses}
			plan, err := relinker.Plan(context.Background(), project, c.changes)
			if err != nil {
				t.Fatal(err)
			}
			if err := relinker.Apply(context.Background(), plan); err != nil {
				t.Fatal(err)
			}
			if writer.calls != 1 {
				t.Fatalf("write path called %d times", writer.calls)
			}

			// KiCad loads the result in place, and only libsource and footprint changed.
			after, err := runner.Netlist(context.Background(), root)
			if err != nil {
				t.Fatalf("KiCad can't load the relinked schematic: %v", err)
			}
			if err := CompareNetlists(before, after); err != nil {
				t.Fatal(err)
			}
			if string(before) == string(after) {
				t.Fatal("netlist did not change at all")
			}
			from := map[string]Change{}
			for _, change := range c.changes {
				from[change.From] = change
			}
			for _, comp := range components(t, after) {
				if comp.Lib == "Kidra" {
					t.Errorf("%s still comes from the own library", comp.Ref)
				}
				if comp.Lib == ProjectNickname && !strings.HasPrefix(comp.Footprint, ProjectFootprintNickname+":") {
					t.Errorf("%s footprint %s", comp.Ref, comp.Footprint)
				}
			}
			for _, comp := range components(t, before) {
				change, relinked := from[comp.Lib+":"+comp.Part]
				if !relinked {
					continue
				}
				for _, now := range components(t, after) {
					if now.Ref == comp.Ref && (now.Lib+":"+now.Part != change.To || now.Footprint != footprintFor(change)) {
						t.Errorf("%s now %s:%s / %s", comp.Ref, now.Lib, now.Part, now.Footprint)
					}
				}
			}
		})
	}
}

// KiCad refuses a schematic whose cached unit names don't match the cache entry; the
// netlist runner reports it as a load error, so such a relink would write nothing.
func TestIT02KiCadRefusesMismatchedUnitNames(t *testing.T) {
	runner := kicadCLI(t)
	isolateKiCad(t)
	_, project := setupRepo(t, "single")
	sch := filepath.Join(project, "single.kicad_sch")
	text := strings.ReplaceAll(string(readFile(t, sch)), rOwn, "kidra-prj:R10k") // units not renamed
	if err := os.WriteFile(sch, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Netlist(context.Background(), sch); err == nil {
		t.Error("kicad-cli loaded a schematic with mismatched unit names")
	}
}

type component struct {
	Ref       string `xml:"ref,attr"`
	Footprint string `xml:"footprint"`
	Lib       string
	Part      string
}

func components(t *testing.T, netlist []byte) []component {
	t.Helper()
	var doc struct {
		Components []struct {
			component
			Libsource struct {
				Lib  string `xml:"lib,attr"`
				Part string `xml:"part,attr"`
			} `xml:"libsource"`
		} `xml:"components>comp"`
	}
	if err := xml.Unmarshal(netlist, &doc); err != nil {
		t.Fatal(err)
	}
	var out []component
	for _, comp := range doc.Components {
		c := comp.component
		c.Lib, c.Part = comp.Libsource.Lib, comp.Libsource.Part
		out = append(out, c)
	}
	if len(out) == 0 {
		t.Fatal("netlist without components")
	}
	return out
}
