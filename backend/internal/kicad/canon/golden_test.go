package canon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures in testdata/kicad<N>/original come from KiCad's official symbol and
// footprint libraries at tag N.0.0 (see testdata/README.md); testdata/kicad<N>/upgraded
// holds the same files after `kicad-cli sym/fp upgrade --force` with KiCad 10.0.8.

var goldenVersions = []string{"kicad6", "kicad7", "kicad8", "kicad9"}

var goldenSymbols = []struct{ file, name string }{
	{"device.kicad_sym", "R"},
	{"device.kicad_sym", "C_Small"},
	{"opamp.kicad_sym", "LM2904"},
	{"opamp.kicad_sym", "LM358"}, // derived: (extends "LM2904")
}

var goldenFootprints = []string{"R_0603_1608Metric.kicad_mod", "SOT-23-5.kicad_mod"}

func readFixture(t *testing.T, parts ...string) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, parts...)...))
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// diffHint shows where two canonical texts start to differ.
func diffHint(a, b []byte) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	from := max(0, i-120)
	return "\n  original: …" + string(a[from:min(len(a), i+160)]) + "\n  upgraded: …" + string(b[from:min(len(b), i+160)])
}

// UT-05, UT-06, UT-07: a KiCad format upgrade keeps the canonical hash.
func TestGoldenUpgradeKeepsHash(t *testing.T) {
	for _, version := range goldenVersions {
		for _, symbol := range goldenSymbols {
			original, err := Symbol(readFixture(t, version, "original", symbol.file), symbol.name)
			if err != nil {
				t.Fatalf("%s %s: %v", version, symbol.name, err)
			}
			upgraded, err := Symbol(readFixture(t, version, "upgraded", symbol.file), symbol.name)
			if err != nil {
				t.Fatalf("%s %s upgraded: %v", version, symbol.name, err)
			}
			if original.Hash != upgraded.Hash {
				t.Errorf("%s symbol %s: hash changed on upgrade%s", version, symbol.name, diffHint(original.Text, upgraded.Text))
			}
		}
		for _, footprint := range goldenFootprints {
			original, err := Footprint(readFixture(t, version, "original", "fp.pretty", footprint))
			if err != nil {
				t.Fatalf("%s %s: %v", version, footprint, err)
			}
			upgraded, err := Footprint(readFixture(t, version, "upgraded", "fp.pretty", footprint))
			if err != nil {
				t.Fatalf("%s %s upgraded: %v", version, footprint, err)
			}
			if original.Hash != upgraded.Hash {
				t.Errorf("%s footprint %s: hash changed on upgrade%s", version, footprint, diffHint(original.Text, upgraded.Text))
			}
		}
	}
}

func TestCanonicalTextHasNoNames(t *testing.T) {
	form, err := Symbol(readFixture(t, "kicad6", "original", "opamp.kicad_sym"), "LM358")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"LM358", "LM2904"} {
		if strings.Contains(string(form.Text), name) {
			t.Errorf("canonical text contains %q", name)
		}
	}
}

// Rule 5 adds (body_styles demorgan) like kicad-cli's upgrade: a KiCad 6 De Morgan symbol
// and its KiCad 10 upgrade hash alike.
func TestGoldenDeMorganUpgradeKeepsHash(t *testing.T) {
	original, err := Symbol(readFixture(t, "demorgan", "original", "power.kicad_sym"), "PWR")
	if err != nil {
		t.Fatal(err)
	}
	upgraded, err := Symbol(readFixture(t, "demorgan", "upgraded", "power.kicad_sym"), "PWR")
	if err != nil {
		t.Fatal(err)
	}
	if original.Hash != upgraded.Hash {
		t.Errorf("hash changed on upgrade%s", diffHint(original.Text, upgraded.Text))
	}
	if !strings.Contains(string(original.Text), `("body_styles" "demorgan")`) {
		t.Error("body_styles not added")
	}
}
