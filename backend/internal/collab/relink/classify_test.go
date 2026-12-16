package relink

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"kidra/internal/kicad/schematic"
)

func TestClassify(t *testing.T) {
	kidra := map[string]bool{"Kidra": true}
	cases := map[string]Kind{
		rOwn:                            KindOwn,
		"kidra-prj:R10k":                KindProject,
		"Kidra:R10k":                    KindOther, // item is not a part id
		"Kidra:" + strings.ToUpper(rID): KindOther,
		"OtherKidra:" + rID:             KindOther, // not this instance
		"Device:R":                      KindOther,
		"R":                             KindOther,
	}
	for libID, want := range cases {
		if got := Classify(libID, kidra); got != want {
			t.Errorf("Classify(%q) = %v, want %v", libID, got, want)
		}
	}
	if id, ok := OwnPartID(rOwn, kidra); !ok || id != rID {
		t.Errorf("OwnPartID = %q %v", id, ok)
	}
}

// UT-67: a lib_id from a library that is neither stock nor allowed gives a warning
// naming the symbol.
func TestLibraryWarnings(t *testing.T) {
	h, err := schematic.LoadHierarchy(filepath.Join(fixtures, "hier", "hier.kicad_sch"))
	if err != nil {
		t.Fatal(err)
	}
	kidra := map[string]bool{"Kidra": true}

	if got := LibraryWarnings(h.Files, kidra, map[string]bool{"Device": true}); len(got) != 0 {
		t.Errorf("warnings with Device allowed: %+v", got)
	}

	got := LibraryWarnings(h.Files, kidra, map[string]bool{"power": true})
	if len(got) != 1 {
		t.Fatalf("got %d warnings, want 1: %+v", len(got), got)
	}
	w := got[0]
	if w.LibID != "Device:C" || !reflect.DeepEqual(w.References, []string{"C10", "C20"}) || filepath.Base(w.File) != "sub.kicad_sch" {
		t.Errorf("warning = %+v", w)
	}
	if !strings.Contains(w.Message, "C10, C20") || !strings.Contains(w.Message, `"Device"`) {
		t.Errorf("message = %q", w.Message)
	}

	// The Kidra library of another instance is not adoptable and warns too.
	got = LibraryWarnings(h.Files, map[string]bool{}, map[string]bool{"Device": true})
	if len(got) != 2 {
		t.Errorf("got %d warnings for a foreign Kidra library, want 2", len(got))
	}
}

func TestCompareNetlists(t *testing.T) {
	base := `<export version="E"><design><date>1</date></design><components>
<comp ref="R1"><value>10k</value><footprint>Kidra-fp:R_0603</footprint><fields><field name="Footprint">Kidra-fp:R_0603</field><field name="Datasheet"/></fields><libsource lib="Kidra" part="x" description=""/><tstamps>a</tstamps></comp>
</components><libparts><libpart lib="Kidra" part="x"/></libparts>
<nets><net code="1" name="/A"><node ref="R1" pin="1" pintype="passive"/></net><net code="2" name="/B"><node ref="R1" pin="2" pintype="passive"/></net></nets></export>`
	relinked := strings.NewReplacer(`<footprint>Kidra-fp:R_0603</footprint>`, `<footprint>kidra-prj-fp:R</footprint>`,
		`<field name="Footprint">Kidra-fp:R_0603</field>`, `<field name="Footprint">kidra-prj-fp:R</field>`,
		`lib="Kidra" part="x"`, `lib="kidra-prj" part="R"`,
		`<date>1</date>`, `<date>2</date>`,
		`code="1" name="/A"`, `code="9" name="/A"`).Replace(base)
	if err := CompareNetlists([]byte(base), []byte(relinked)); err != nil {
		t.Errorf("relinked netlist differs: %v", err)
	}
	for name, changed := range map[string]string{
		"value":     strings.Replace(relinked, "<value>10k</value>", "<value>1k</value>", 1),
		"reference": strings.ReplaceAll(relinked, `ref="R1"`, `ref="R2"`),
		"net":       strings.Replace(relinked, `name="/B"`, `name="/C"`, 1),
		"pin":       strings.Replace(relinked, `pin="2"`, `pin="3"`, 1),
		"field":     strings.Replace(relinked, `<field name="Datasheet"/>`, `<field name="Datasheet">x</field>`, 1),
	} {
		err := CompareNetlists([]byte(base), []byte(changed))
		if !errors.Is(err, ErrCircuitChanged) {
			t.Errorf("%s change not found: %v", name, err)
		}
	}
}
