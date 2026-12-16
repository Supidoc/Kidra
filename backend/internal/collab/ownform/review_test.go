package ownform

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"kidra/internal/collab/partfile"
)

// A URL-only 3d-model attachment gives no files entry: part.json can't hold it (a 3D
// model is always a file), so the own version could never match.
func TestURLOnlyModelAttachmentSkipped(t *testing.T) {
	app := migratedApp(t)
	opts := options(t, libraryRepo(t), true)
	s := seed(t, app, false)
	before := version(t, app, s, opts)
	urlModel := newRecord(t, app, "attachments", map[string]any{"name": "Vendor model", "kind": "3d-model",
		"url": "https://vendor.test/r.step"})
	s.part.Set("attachments", append(s.part.GetStringSlice("attachments"), urlModel.Id))
	if err := app.SaveNoValidate(s.part); err != nil {
		t.Fatal(err)
	}
	if after := version(t, app, s, opts); after != before {
		t.Error("a URL-only 3D model changed the own version")
	}
	part, _ := app.FindRecordById("parts", s.part.Id)
	form, err := DataForm(app, part, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range form.Files {
		if strings.Contains(file.Ref, "vendor.test") {
			t.Errorf("URL-only model in the data form: %+v", file)
		}
	}
}

// The datasheet relation is the one datasheet; other attachments of kind datasheet are
// role other.
func TestOneDatasheetRole(t *testing.T) {
	app := migratedApp(t)
	opts := options(t, libraryRepo(t), true)
	s := seed(t, app, false)
	extra := newRecord(t, app, "attachments", map[string]any{"name": "Old datasheet", "kind": "datasheet",
		"url": "https://www.yageo.com/old.pdf"})
	s.part.Set("attachments", append(s.part.GetStringSlice("attachments"), extra.Id))
	if err := app.SaveNoValidate(s.part); err != nil {
		t.Fatal(err)
	}
	part, _ := app.FindRecordById("parts", s.part.Id)
	form, err := DataForm(app, part, opts)
	if err != nil {
		t.Fatal(err)
	}
	datasheets := 0
	for _, file := range form.Files {
		if file.Role == partfile.RoleDatasheet {
			datasheets++
			if file.Ref != "sha256:"+sha(datasheetContent) {
				t.Errorf("datasheet %+v; want the datasheet relation", file)
			}
		}
		if file.Ref == "url:https://www.yageo.com/old.pdf" && file.Role != partfile.RoleOther {
			t.Errorf("second datasheet-kind attachment has role %q; want other", file.Role)
		}
	}
	if datasheets != 1 {
		t.Errorf("%d datasheet entries; want 1", datasheets)
	}
}

// A unit set without a base unit: the value is still scaled by the factor, the unit is
// named after the set, so 4.7 k and 0.0047 M give the same value and version.
func TestUnitSetWithoutBaseUnit(t *testing.T) {
	app := migratedApp(t)
	opts := options(t, libraryRepo(t), true)
	s := seed(t, app, false)
	set := newRecord(t, app, "unitSets", map[string]any{"name": "Resistance (k/M)"})
	kilo := newRecord(t, app, "units", map[string]any{"name": "kOhm", "factor": 1000, "symbolLetter": "k", "unitSet": set.Id})
	mega := newRecord(t, app, "units", map[string]any{"name": "MOhm", "factor": 1e6, "symbolLetter": "M", "unitSet": set.Id})

	valueWith := func(value float64, unitID string) (partfile.Value, string) {
		t.Helper()
		s.part.Set("valueSi", value)
		s.part.Set("unit", unitID)
		if err := app.SaveNoValidate(s.part); err != nil {
			t.Fatal(err)
		}
		part, _ := app.FindRecordById("parts", s.part.Id)
		form, err := DataForm(app, part, opts)
		if err != nil {
			t.Fatal(err)
		}
		return form.Kidra.Value, version(t, app, s, opts)
	}
	kiloValue, kiloVersion := valueWith(4.7, kilo.Id)
	megaValue, megaVersion := valueWith(0.0047, mega.Id)
	if want := partfile.NumericValue(4700, "Resistance (k/M)"); kiloValue != want || megaValue != want {
		t.Errorf("values %+v, %+v; want %+v", kiloValue, megaValue, want)
	}
	if kiloVersion != megaVersion {
		t.Error("4.7 k and 0.0047 M give different versions")
	}

	// Without a set name, the unit's own name.
	set.Set("name", "")
	if err := app.SaveNoValidate(set); err != nil {
		t.Fatal(err)
	}
	if value, _ := valueWith(4.7, kilo.Id); value != partfile.NumericValue(4700, "kOhm") {
		t.Errorf("value %+v; want 4700 kOhm", value)
	}
}

// Owner's decision: a versioned ${KICAD<n>_3DMODEL_DIR} path is kicad-stock: whether or
// not the file is in the library repository; adding it there changes nothing.
func TestStockModelPathIgnoresRepositoryFiles(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	opts := options(t, repo, true)
	s := seed(t, app, false)
	const stockRef = "path:kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.wrl"
	check := func() string {
		t.Helper()
		part, _ := app.FindRecordById("parts", s.part.Id)
		form, err := DataForm(app, part, opts)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, file := range form.Files {
			found = found || file.Ref == stockRef
			if strings.Contains(file.Ref, "R_0603_1608Metric.wrl") && file.Ref != stockRef {
				t.Errorf("stock model as %q", file.Ref)
			}
		}
		if !found {
			t.Errorf("no %s entry", stockRef)
		}
		return version(t, app, s, opts)
	}
	before := check()
	writeFile(t, filepath.Join(repo, "3dmodels", "Resistor_SMD.3dshapes", "R_0603_1608Metric.wrl"), "#VRML V2.0 utf8\n")
	commitAll(t, repo, "stock model copied into the repository")
	if check() != before {
		t.Error("a stock model file in the repository changed the own version")
	}
}

// From the review's brute force: a value typed in one unit and the same value typed in
// another unit (factors 10^-12 … 10^9) round to the same SI value.
func TestRoundSignificantAcrossUnits(t *testing.T) {
	exponents := []int{-12, -9, -6, -3, 0, 3, 6, 9}
	parse := func(s string) float64 {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	bad, total := 0, 0
	for m := 1; m < 2000; m += 7 {
		for _, e1 := range exponents {
			for _, e2 := range exponents {
				for d := -6; d <= 0; d++ {
					d2 := d + e1 - e2
					if d2 < -12 || d2 > 9 {
						continue
					}
					total++
					a := roundSignificant(parse(fmt.Sprintf("%de%d", m, d)) * parse(fmt.Sprintf("1e%d", e1)))
					b := roundSignificant(parse(fmt.Sprintf("%de%d", m, d2)) * parse(fmt.Sprintf("1e%d", e2)))
					if a != b {
						bad++
						if bad < 5 {
							t.Errorf("%de%d × 1e%d = %v but %de%d × 1e%d = %v", m, d, e1, a, m, d2, e2, b)
						}
					}
				}
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d of %d pairs differ", bad, total)
	}
}
