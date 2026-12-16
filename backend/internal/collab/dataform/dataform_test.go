package dataform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kidra/internal/collab/partfile"
	"kidra/internal/library/modelsource"
)

const (
	testID         = "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90"
	testSymbolName = "8f3c1e2a5b7d"
	datasheetHash  = "4be1c0e6a0b3a1f1f5a0e1d6c7b8a9f0e1d2c3b4a5968778695a4b3c2d1e0f9a"
)

func symbolFile(name string) string {
	return `(kicad_symbol_lib (version 20241209) (generator "kidra")
  (symbol "` + name + `" (in_bom yes) (on_board yes)
    (property "Reference" "R" (at 0 0 0) (effects (font (size 1.27 1.27))))
    (property "Value" "10k" (at 0 -2.54 0) (effects (font (size 1.27 1.27))))
    (property "Manufacturer" "Yageo" (at 0 0 0) (effects (font (size 1.27 1.27)) (hide yes)))
    (symbol "` + name + `_1_1"
      (rectangle (start -1 2) (end 1 -2) (stroke (width 0.254) (type default)) (fill (type none)))
      (pin passive line (at 0 3.81 270) (length 1.27) (name "~" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27)))))
      (pin passive line (at 0 -3.81 90) (length 1.27) (name "~" (effects (font (size 1.27 1.27)))) (number "2" (effects (font (size 1.27 1.27)))))
    )
  )
)
`
}

const footprintFile = `(footprint "R_0603_1608Metric" (version 20241229) (generator "pcbnew") (layer "F.Cu")
  (property "Reference" "REF**" (at 0 -1.43 0) (layer "F.SilkS") (effects (font (size 1 1) (thickness 0.15))))
  (property "Value" "R" (at 0 1.43 0) (layer "F.Fab") (effects (font (size 1 1) (thickness 0.15))))
  (attr smd)
  (pad "1" smd roundrect (at -0.825 0) (size 0.8 0.95) (layers "F.Cu" "F.Paste" "F.Mask") (roundrect_rratio 0.25))
  (pad "2" smd roundrect (at 0.825 0) (size 0.8 0.95) (layers "F.Cu" "F.Paste" "F.Mask") (roundrect_rratio 0.25))
  (model "${KIPRJMOD}/.kidra/files/shared/r.step" (offset (xyz 0 0 0)) (scale (xyz 1 1 1)) (rotate (xyz 0 0 0)))
)
`

func boolPtr(b bool) *bool { return &b }

// testPart is a complete part; writeFolder fills its fields and hashes.
func testPart() partfile.Part {
	return partfile.Part{
		Format:     partfile.Format,
		ID:         testID,
		SymbolName: testSymbolName,
		Origin:     "i-4f9a2c71e0b3",
		Aliases:    []string{},
		Kidra: partfile.Kidra{
			Category:      "Resistors",
			Designator:    "R",
			Description:   "Thick film resistor 10k 1% 0603",
			Tags:          []string{"smd"},
			Value:         partfile.NumericValue(10000, "Ohm"),
			Manufacturer:  "Yageo",
			MPN:           "RC0603FR-0710KL",
			Status:        "Active",
			Ratings:       []partfile.Rating{{Key: "Tolerance", Value: "1%"}},
			Distributors:  []partfile.Distributor{{Name: "Mouser", Number: "603-RC0603FR-0710KL"}},
			FootprintName: "R_0603_1608Metric",
		},
		Files: []partfile.File{
			{Role: partfile.RoleDatasheet, Hash: datasheetHash, Ext: "pdf", Visibility: partfile.VisibilityLocal,
				Redistributable: boolPtr(false), SourceURL: "https://www.yageo.com/r.pdf"},
			{Role: partfile.Role3DModel, Source: "kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.step"},
		},
	}
}

// writeFolder writes the part folder <tmp>/<id> with generated fields and correct hashes.
// fields, when given, adjusts the generated fields before the hashes are computed.
func writeFolder(t *testing.T, p partfile.Part, fields func([]partfile.Field)) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), p.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(partfile.SymbolFileName, symbolFile(p.SymbolName))
	write(partfile.FootprintFileName, footprintFile)
	p.KiCad.Fields = nil
	p.KiCad.Fields = append(p.KiCad.Fields, partfile.Field{Name: "Value", Value: "10k", Visible: true})
	for _, field := range ExpectedFields(p, true) {
		if field.Name != "Value" {
			p.KiCad.Fields = append(p.KiCad.Fields, partfile.Field{Name: field.Name, Value: field.Value, Visible: field.Visible})
		}
	}
	if fields != nil {
		fields(p.KiCad.Fields)
	}
	form, err := FromPart(p, dir)
	if err != nil {
		t.Fatal(err)
	}
	if p.Hash.Data, err = DataHash(form); err != nil {
		t.Fatal(err)
	}
	p.Hash.Display = DisplayHash(p)
	data, err := partfile.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	write(partfile.FileName, string(data))
	return dir
}

func mustDataHash(t *testing.T, form DataForm) string {
	t.Helper()
	hash, err := DataHash(form)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func folderHashes(t *testing.T, dir string) (string, string) {
	t.Helper()
	part, err := Read(dir)
	if err != nil {
		t.Fatalf("Read(%s): %v", dir, err)
	}
	return part.Hash.Data, part.Hash.Display
}

func TestValidFolderPasses(t *testing.T) {
	dir := writeFolder(t, testPart(), nil)
	if _, err := Read(dir); err != nil {
		t.Fatal(err)
	}
	form, err := FromPartFolder(dir)
	if err != nil {
		t.Fatal(err)
	}
	if form.Symbol == "" || form.Footprint == "" {
		t.Errorf("symbol %q, footprint %q: want both hashes", form.Symbol, form.Footprint)
	}
}

// A part without a footprint: empty footprint hash, no Footprint field.
func TestEmptyFootprintAllowed(t *testing.T) {
	dir := writeFolder(t, testPart(), nil)
	if err := os.Remove(filepath.Join(dir, partfile.FootprintFileName)); err != nil {
		t.Fatal(err)
	}
	part, err := partfile.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	form, err := FromPart(part, dir)
	if err != nil || form.Footprint != "" {
		t.Fatalf("FromPart = %q, %v; want an empty footprint hash", form.Footprint, err)
	}
	// Without the Footprint field and with the new data hash, the folder is valid.
	var fields []partfile.Field
	for _, field := range part.KiCad.Fields {
		if field.Name != "Footprint" {
			fields = append(fields, field)
		}
	}
	part.KiCad.Fields = fields
	part.Hash.Data = mustDataHash(t, form)
	part.Hash.Display = DisplayHash(part)
	if problems := Validate(part, dir); len(problems) > 0 {
		t.Errorf("problems: %v", problems)
	}
	if err := os.WriteFile(filepath.Join(dir, partfile.FootprintFileName), []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if problems := Validate(part, dir); len(problems) > 0 {
		t.Errorf("blank footprint file: %v", problems)
	}
}

// Validate recomputes the hashes and the fields.
func TestValidateHashesAndFields(t *testing.T) {
	dir := writeFolder(t, testPart(), nil)
	base, err := partfile.Read(dir)
	if err != nil {
		t.Fatal(err)
	}

	edited := base
	edited.Kidra.MPN = "RC0603FR-0710KX" // without updating the hash or the field
	problems := Validate(edited, dir)
	if !partfile.HasCode(problems, partfile.CodeDataHashMismatch) || !partfile.HasCode(problems, partfile.CodeFieldsMismatch) {
		t.Errorf("edited mpn: %v", problems)
	}

	edited = base
	edited.KiCad.Fields = append([]partfile.Field(nil), base.KiCad.Fields...)
	for i := range edited.KiCad.Fields {
		if edited.KiCad.Fields[i].Name == "Manufacturer" {
			edited.KiCad.Fields[i].Value = "Vishay" // a hand edit of a field value (REQ-CON-4)
		}
	}
	problems = Validate(edited, dir)
	if !partfile.HasCode(problems, partfile.CodeFieldsMismatch) || partfile.HasCode(problems, partfile.CodeDataHashMismatch) {
		t.Errorf("edited field: %v", problems)
	}

	edited = base
	edited.Hash.Display = "kp1:" + strings.Repeat("0", 64)
	if problems := Validate(edited, dir); !partfile.HasCode(problems, partfile.CodeDisplayHashMismatch) {
		t.Errorf("wrong display hash: %v", problems)
	}

	if err := os.WriteFile(filepath.Join(dir, partfile.SymbolFileName), []byte("(kicad_symbol_lib (symbol \"other\"))"), 0o644); err != nil {
		t.Fatal(err)
	}
	if problems := Validate(base, dir); !partfile.HasCode(problems, partfile.CodeBadSymbol) {
		t.Errorf("symbol without the part's symbol: %v", problems)
	}
	if _, err := FromPartFolder(dir); !errors.As(err, new(*SymbolError)) {
		t.Errorf("FromPartFolder = %v; want a *SymbolError", err)
	}
}

// The stored Value text is not checked against kidra.value.
func TestValueTextIsFree(t *testing.T) {
	dir := writeFolder(t, testPart(), func(fields []partfile.Field) { fields[0].Value = "10 kΩ" })
	if _, err := Read(dir); err != nil {
		t.Error(err)
	}
}

const kidraKeysInOrder = `{"format":1,"id":"` + testID + `","symbolName":"` + testSymbolName + `","origin":"i-4f9a2c71e0b3","aliases":[],
"kidra":{"category":"Resistors","designator":"R","description":"d","tags":["b","a"],"value":{"si":10000,"unit":"Ohm"},
"manufacturer":"Yageo","mpn":"M","status":"Active","excludeFromBom":false,"excludeFromBoard":true,
"ratings":[{"key":"T","value":"1%"},{"key":"P","value":"0.1W"}],"distributors":[{"name":"Mouser","number":"1"}],"footprintName":"F"},
"files":[{"role":"datasheet","hash":"` + datasheetHash + `","ext":"pdf","visibility":"local","redistributable":false,"sourceUrl":"https://x.test/a.pdf"}],
"kicad":{"fields":[]},"hash":{"data":"","display":""}}`

const kidraKeysShuffled = `{"hash":{"display":"","data":""},"kicad":{"fields":[]},
"files":[{"sourceUrl":"https://x.test/a.pdf","redistributable":false,"visibility":"local","ext":"pdf","hash":"` + datasheetHash + `","role":"datasheet"}],
"kidra":{"footprintName":"F","distributors":[{"number":"1","name":"Mouser"}],"ratings":[{"value":"0.1W","key":"P"},{"value":"1%","key":"T"}],
"excludeFromBoard":true,"excludeFromBom":false,"status":"Active","mpn":"M","manufacturer":"Yageo","value":{"unit":"Ohm","si":1e4},
"tags":["a","b","a"],"description":"d","designator":"R","category":"Resistors"},
"aliases":[],"origin":"i-4f9a2c71e0b3","symbolName":"` + testSymbolName + `","id":"` + testID + `","format":1}`

// goldenCanonical and goldenDataHash pin the canonical JSON encoder and the data form
// (UT-18); the hash was checked with sha256sum. A change here changes every stored
// version: it needs a new form version.
var (
	goldenCanonical = `{"files":[{"ext":"pdf","redistributable":false,"ref":"sha256:` + datasheetHash + `","role":"datasheet","sourceUrl":"https://x.test/a.pdf"}],` +
		`"footprint":"","kidra":{"category":"Resistors","description":"d","designator":"R","distributors":[{"name":"Mouser","number":"1"}],` +
		`"excludeFromBoard":true,"excludeFromBom":false,"manufacturer":"Yageo","mpn":"M","ratings":[{"key":"P","value":"0.1W"},{"key":"T","value":"1%"}],` +
		`"status":"Active","tags":["a","b"],"value":{"si":10000,"unit":"Ohm"}},"symbol":"` + strings.Repeat("ab", 32) + `","v":1}`
	goldenDataHash = "kd1:609f49435b4e8fb10130ad1ff009ce1334c4492adcd3efee8e660cfc3020897a"
)

func formFromJSON(t *testing.T, data string) DataForm {
	t.Helper()
	part, err := partfile.Decode([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	form := DataForm{V: Version, Kidra: part.Kidra, Symbol: strings.Repeat("ab", 32)}
	for _, file := range part.Files {
		form.Files = append(form.Files, FileRefOf(file))
	}
	return form
}

// UT-18: the same data form with keys (and lists) in another order gives the same
// canonical JSON and hash; the golden hash is unchanged.
func TestUT18CanonicalJSONOrderAndGolden(t *testing.T) {
	a, b := formFromJSON(t, kidraKeysInOrder), formFromJSON(t, kidraKeysShuffled)
	canonicalA, err := a.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	canonicalB, _ := b.Canonical()
	if string(canonicalA) != string(canonicalB) {
		t.Errorf("canonical forms differ:\n%s\n%s", canonicalA, canonicalB)
	}
	if string(canonicalA) != goldenCanonical {
		t.Errorf("canonical JSON changed:\n got %s\nwant %s", canonicalA, goldenCanonical)
	}
	if hash := mustDataHash(t, a); hash != goldenDataHash {
		t.Errorf("golden data hash changed: %s", hash)
	}
	if mustDataHash(t, b) != mustDataHash(t, a) {
		t.Error("data hashes differ")
	}
}

// UT-19: an empty and a missing manufacturer hash alike (and so do surrounding spaces).
func TestUT19EmptyAndMissingHashAlike(t *testing.T) {
	empty := formFromJSON(t, strings.Replace(kidraKeysInOrder, `"manufacturer":"Yageo"`, `"manufacturer":""`, 1))
	missing := formFromJSON(t, strings.Replace(kidraKeysInOrder, `"manufacturer":"Yageo",`, ``, 1))
	if mustDataHash(t, empty) != mustDataHash(t, missing) {
		t.Error("empty and missing manufacturer hash differently")
	}
	noLists := formFromJSON(t, strings.Replace(kidraKeysInOrder, `"tags":["b","a"],`, ``, 1))
	emptyLists := formFromJSON(t, strings.Replace(kidraKeysInOrder, `"tags":["b","a"]`, `"tags":[]`, 1))
	if mustDataHash(t, noLists) != mustDataHash(t, emptyLists) {
		t.Error("empty and missing tags hash differently")
	}
	spaced := formFromJSON(t, strings.Replace(kidraKeysInOrder, `"manufacturer":"Yageo"`, `"manufacturer":"  Yageo\t"`, 1))
	if mustDataHash(t, spaced) != mustDataHash(t, formFromJSON(t, kidraKeysInOrder)) {
		t.Error("surrounding whitespace changes the hash")
	}
	decomposed := formFromJSON(t, strings.Replace(kidraKeysInOrder, `"description":"d"`, `"description":"Wu\u0308rth"`, 1))
	composed := formFromJSON(t, strings.Replace(kidraKeysInOrder, `"description":"d"`, `"description":"Würth"`, 1))
	if mustDataHash(t, decomposed) != mustDataHash(t, composed) {
		t.Error("NFC and NFD text hash differently")
	}
	upper := formFromJSON(t, strings.Replace(kidraKeysInOrder, `"manufacturer":"Yageo"`, `"manufacturer":"YAGEO"`, 1))
	if mustDataHash(t, upper) == mustDataHash(t, formFromJSON(t, kidraKeysInOrder)) {
		t.Error("case must count")
	}
}

// UT-23: the description changes the data hash; field and file visibility only the
// display hash.
func TestUT23DataAndDisplayHash(t *testing.T) {
	baseData, baseDisplay := folderHashes(t, writeFolder(t, testPart(), nil))

	description := testPart()
	description.Kidra.Description = "Thick film resistor 10k 1% 0603, AEC-Q200"
	data, display := folderHashes(t, writeFolder(t, description, nil))
	if data == baseData || display != baseDisplay {
		t.Errorf("description: data changed %v, display changed %v; want true, false", data != baseData, display != baseDisplay)
	}

	data, display = folderHashes(t, writeFolder(t, testPart(), func(fields []partfile.Field) {
		for i := range fields {
			if fields[i].Name == "Manufacturer" {
				fields[i].Visible = true
			}
		}
	}))
	if data != baseData || display == baseDisplay {
		t.Errorf("field visibility: data changed %v, display changed %v; want false, true", data != baseData, display != baseDisplay)
	}

	fileVisibility := testPart()
	fileVisibility.Files[0].Visibility = partfile.VisibilityShared
	fileVisibility.Files[0].Redistributable = boolPtr(true)
	redistributableOnly := testPart()
	redistributableOnly.Files[0].Redistributable = boolPtr(true)
	baseRedistributable, baseRedistributableDisplay := folderHashes(t, writeFolder(t, redistributableOnly, nil))
	data, display = folderHashes(t, writeFolder(t, fileVisibility, nil))
	if data != baseRedistributable || display == baseRedistributableDisplay {
		t.Errorf("file visibility: data changed %v, display changed %v; want false, true",
			data != baseRedistributable, display != baseRedistributableDisplay)
	}
}

// Stock models and URL-only attachments have no visibility and stay out of the display form.
func TestDisplayFormLeavesOutStockModels(t *testing.T) {
	part := testPart()
	part.KiCad.Fields = []partfile.Field{{Name: "Value", Value: "10k", Visible: true}, {Name: "Description", Value: "x"}}
	got := string(DisplayCanonical(part))
	want := `{"fields":[{"name":"Description","visible":false},{"name":"Value","visible":true}],` +
		`"files":[{"ref":"sha256:` + datasheetHash + `","visibility":"local"}],"v":1}`
	if got != want {
		t.Errorf("display form\n got %s\nwant %s", got, want)
	}
	withoutStock := part
	withoutStock.Files = part.Files[:1]
	if DisplayHash(withoutStock) != DisplayHash(part) {
		t.Error("a stock model changes the display hash")
	}
}

// Data form file references by kind.
func TestFileRefs(t *testing.T) {
	cases := []struct {
		file partfile.File
		want FileRef
	}{
		{partfile.File{Role: "datasheet", Hash: datasheetHash, Ext: "pdf", Visibility: "local", Redistributable: boolPtr(true), SourceURL: "https://a.test/x.pdf"},
			FileRef{Role: "datasheet", Ref: "sha256:" + datasheetHash, Ext: "pdf", Redistributable: true, SourceURL: "https://a.test/x.pdf"}},
		{partfile.File{Role: "datasheet", SourceURL: "https://a.test/x.pdf"},
			FileRef{Role: "datasheet", Ref: "url:https://a.test/x.pdf", SourceURL: "https://a.test/x.pdf"}},
		{partfile.File{Role: "3d-model", Source: "kicad-stock:A.3dshapes/B.STEP"},
			FileRef{Role: "3d-model", Ref: "path:kicad-stock:A.3dshapes/B.STEP", Ext: "step"}},
		{partfile.File{Role: "3d-model", Source: "library:3dmodels/b.wrl", Hash: datasheetHash, Ext: "step", Visibility: "shared", Redistributable: boolPtr(true)},
			FileRef{Role: "3d-model", Ref: "path:library:3dmodels/b.wrl", Ext: "wrl", Redistributable: true}},
	}
	for _, tc := range cases {
		if got := FileRefOf(tc.file); got != tc.want {
			t.Errorf("FileRefOf(%+v) = %+v; want %+v", tc.file, got, tc.want)
		}
	}
}

// UT-24: model paths normalise as in the source path table; var: and abs: can't be shared.
func TestUT24ModelSources(t *testing.T) {
	repo := t.TempDir()
	inRepo := filepath.Join(repo, "3dmodels", "Package_SO.3dshapes", "SOIC-8.step")
	if err := os.MkdirAll(filepath.Dir(inRepo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inRepo, []byte("version https://git-lfs.github.com/spec/v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolver := modelsource.Resolver{ModelDir: "3dmodels"}
	hash := strings.Repeat("0a", 32)
	cases := []struct {
		path, want string
		shareable  bool
	}{
		{"${KICAD6_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603_1608Metric.wrl", "kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.wrl", true},
		{"${KICAD7_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603_1608Metric.step", "kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.step", true},
		{"${KICAD8_3DMODEL_DIR}/a/./b/../R.step", "kicad-stock:a/R.step", true},
		{"${KICAD9_3DMODEL_DIR}/Package_SO.3dshapes/SOIC-8.step", "library:3dmodels/Package_SO.3dshapes/SOIC-8.step", true},
		{"${KICAD10_3DMODEL_DIR}\\Resistor_SMD.3dshapes\\R_0805.step", "kicad-stock:Resistor_SMD.3dshapes/R_0805.step", true},
		{"${KIDRA_3DMODEL_DIR}/Own/Part.STEP", "library:3dmodels/Own/Part.STEP", true},
		{"${KICAD_USER_3DMODEL_DIR}/x.step", "library:3dmodels/x.step", true},
		{"${KIPRJMOD}/x.step", "library:3dmodels/x.step", true},
		{"${KICAD_USER_BASE_DIR}/models/x.step", "library:models/x.step", true},
		{"Own\\sub\\..\\Part.step", "library:3dmodels/Own/Part.step", true},
		{"../other/x.step", "library:other/x.step", true},
		{"${KIDRA_PRIVATE_3DMODELS}/" + strings.ToUpper(hash) + ".STEP", "private:" + hash + ".step", true},
		{"${MYLIB}/a/../b.step", "var:MYLIB/b.step", false},
		{"/opt/models/x.step", "abs:/opt/models/x.step", false},
		{"C:\\models\\x.step", "abs:C:/models/x.step", false},
	}
	for _, tc := range cases {
		got, err := ModelSource(resolver, tc.path, repo)
		if err != nil || got != tc.want {
			t.Errorf("ModelSource(%q) = %q, %v; want %q", tc.path, got, err, tc.want)
			continue
		}
		if Shareable(got) != tc.shareable {
			t.Errorf("Shareable(%q) = %v; want %v", got, !tc.shareable, tc.shareable)
		}
	}
	// Without a library root the stock-in-repository check is skipped.
	if got, _ := ModelSource(resolver, "${KICAD9_3DMODEL_DIR}/Package_SO.3dshapes/SOIC-8.step", ""); got != "kicad-stock:Package_SO.3dshapes/SOIC-8.step" {
		t.Errorf("without library root: %q", got)
	}
	for _, bad := range []string{"", "../../x.step", "${KIDRA_3DMODEL_DIR}/../../x.step", "a/${X}/b.step"} {
		if got, err := ModelSource(resolver, bad, repo); err == nil {
			t.Errorf("ModelSource(%q) = %q; want an error", bad, got)
		}
	}
}

// UT-99: footprintName is in neither hash, and validate passes for both.
func TestUT99FootprintNameNotHashed(t *testing.T) {
	a, b := testPart(), testPart()
	b.Kidra.FootprintName = "R_0603_Custom"
	dirA, dirB := writeFolder(t, a, nil), writeFolder(t, b, nil)
	dataA, displayA := folderHashes(t, dirA)
	dataB, displayB := folderHashes(t, dirB)
	if dataA != dataB || displayA != displayB {
		t.Errorf("footprintName changes a hash: data %v, display %v", dataA != dataB, displayA != displayB)
	}
	contentA, _ := os.ReadFile(filepath.Join(dirA, partfile.FileName))
	contentB, _ := os.ReadFile(filepath.Join(dirB, partfile.FileName))
	if string(contentA) == string(contentB) {
		t.Error("the two part.json files should differ in footprintName")
	}
}
