package importpart

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/ownform"
	"kidra/internal/collab/partfile"
	"kidra/internal/collab/pullctx"
	"kidra/internal/library/modelsource"
)

func migratedApp(t *testing.T) *core.BaseApp {
	t.Helper()
	core.AppMigrations = core.MigrationsList{}
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	if err := jsvm.Register(app, jsvm.Config{MigrationsDir: filepath.Join("..", "..", "..", "pb_migrations"), HooksFilesPattern: `^$`}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatalf("migrations failed: %v", err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	return app
}

func create(t *testing.T, app core.App, collection string, fields map[string]any) *core.Record {
	t.Helper()
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(c)
	for key, value := range fields {
		record.Set(key, value)
	}
	if err := app.Save(record); err != nil {
		t.Fatalf("create %s: %v", collection, err)
	}
	return record
}

const symbolFile = `(kicad_symbol_lib (version 20251024) (generator "kicad_symbol_editor")
  (symbol "LM317" (in_bom yes) (on_board yes)
    (property "Reference" "U" (at 0 5.08 0) (effects (font (size 1.27 1.27))))
    (property "Value" "LM317" (at 0 -5.08 0) (effects (font (size 1.27 1.27))))
    (symbol "LM317_1_1"
      (pin input line (at -5.08 0 0) (length 2.54) (name "IN" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27)))))
    )
  )
  (symbol "LM317_TI" (in_bom yes) (on_board yes)
    (property "Reference" "U" (at 0 5.08 0) (effects (font (size 1.27 1.27))))
    (property "Value" "LM317_TI" (at 0 -5.08 0) (effects (font (size 1.27 1.27))))
    (symbol "LM317_TI_1_1"
      (pin input line (at -5.08 0 0) (length 2.54) (name "IN" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27)))))
    )
  )
)
`

const footprintFile = `(footprint "TO-220" (version 20260206) (generator "pcbnew") (layer "F.Cu")
  (pad "1" smd rect (at -1 0) (size 1 1) (layers "F.Cu" "F.Paste" "F.Mask"))
)
`

// fixture is an instance with master data and synced library entries.
type fixture struct {
	app        *core.BaseApp
	libraryDir string
	ids        map[string]string
}

func newFixture(t *testing.T) fixture {
	app := migratedApp(t)
	f := fixture{app: app, libraryDir: t.TempDir(), ids: map[string]string{}}
	for p, content := range map[string]string{
		"symbols/Lib.kicad_sym":                 symbolFile,
		"footprints/FP.pretty/TO-220.kicad_mod": footprintFile,
		"footprints/FP.pretty/Kept.kicad_mod":   modelFootprint("Kept", "${KIDRA_3DMODEL_DIR}/Pulled/X.step"),
		"footprints/FP.pretty/Moved.kicad_mod":  modelFootprint("Moved", "${KIDRA_3DMODEL_DIR}/Conn/X.step"),
	} {
		full := filepath.Join(f.libraryDir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	symLib := create(t, app, "symbolLibraries", map[string]any{"name": "Lib", "available": true})
	f.ids["symbol"] = create(t, app, "symbols", map[string]any{"name": "LM317", "library": symLib.Id, "available": true}).Id
	fpLib := create(t, app, "footprintLibraries", map[string]any{"name": "FP", "available": true})
	f.ids["footprint"] = create(t, app, "footprints", map[string]any{"name": "TO-220", "library": fpLib.Id, "available": true}).Id
	for _, name := range []string{"Kept", "Moved"} {
		create(t, app, "footprints", map[string]any{"name": name, "library": fpLib.Id, "available": true})
	}
	f.ids["manufacturer"] = create(t, app, "manufacturers", map[string]any{"name": "Texas Instruments"}).Id
	f.ids["category"] = create(t, app, "categories", map[string]any{"name": "Regulators"}).Id
	f.ids["designator"] = create(t, app, "designators", map[string]any{"name": "IC", "designatorString": "U"}).Id
	set := create(t, app, "unitSets", map[string]any{"name": "Voltage"})
	f.ids["V"] = create(t, app, "units", map[string]any{"name": "V", "symbolFancy": "V", "symbolLetter": "V", "factor": 1, "unitSet": set.Id}).Id
	f.ids["mV"] = create(t, app, "units", map[string]any{"name": "mV", "symbolFancy": "mV", "symbolLetter": "m", "factor": 0.001, "unitSet": set.Id}).Id
	f.ids["Mouser"] = create(t, app, "distributors", map[string]any{"name": "Mouser"}).Id
	f.ids["smd"] = create(t, app, "tags", map[string]any{"name": "smd"}).Id
	return f
}

// dirReader reads the library from a folder (ownform.Options.Library).
type dirReader string

func (d dirReader) Symbol(library, _ string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(d), "symbols", library+".kicad_sym"))
}

func (d dirReader) Footprint(library, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(d), "footprints", library+".pretty", name+".kicad_mod"))
}

func (f fixture) ownVersion(app core.App, part *core.Record) (string, error) {
	return ownform.Version(app, part, ownform.Options{Library: dirReader(f.libraryDir), Resolver: modelsource.Resolver{ModelDir: "3dmodels"}})
}

func projectPart(t *testing.T) (partfile.Part, []File) {
	t.Helper()
	datasheet := []byte("%PDF-1.4 datasheet")
	sum := sha256.Sum256(datasheet)
	hash := hex.EncodeToString(sum[:])
	path := filepath.Join(t.TempDir(), hash+".pdf")
	if err := os.WriteFile(path, datasheet, 0o644); err != nil {
		t.Fatal(err)
	}
	part := partfile.Part{
		Format:     1,
		ID:         "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90",
		SymbolName: "8f3c1e2a5b7d",
		Kidra: partfile.Kidra{
			Category: "Regulators", Designator: "U", Description: "Adjustable regulator",
			Tags: []string{"smd"}, Value: partfile.NumericValue(1.25, "V"),
			Manufacturer: "Texas Instruments", MPN: "LM317", Status: "Active",
			Ratings:      []partfile.Rating{{Key: "Vin max", Value: "40 V"}},
			Distributors: []partfile.Distributor{{Name: "Mouser", Number: "595-LM317"}},
		},
		Files: []partfile.File{{Role: partfile.RoleDatasheet, Hash: hash, Ext: "pdf", Visibility: partfile.VisibilityLocal,
			Redistributable: new(bool), SourceURL: "https://example.com/lm317.pdf"}},
	}
	return part, []File{{File: part.Files[0], Path: path}}
}

// projectVersion is the data hash of the project part with the fixture's symbol and
// footprint in its folder.
func projectVersion(t *testing.T, part partfile.Part) string {
	return projectVersionWith(t, part, footprintFile)
}

func projectVersionWith(t *testing.T, part partfile.Part, footprint string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, partfile.SymbolFileName), []byte(symbolFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, partfile.FootprintFileName), []byte(footprint), 0o644); err != nil {
		t.Fatal(err)
	}
	part.SymbolName = "LM317"
	form, err := dataform.FromPart(part, dir)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := dataform.DataHash(form)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

// An import with nothing respelled or relocated gives an own part whose own version
// equals the project version.
func TestCreateReproducesDataForm(t *testing.T) {
	f := newFixture(t)
	part, files := projectPart(t)
	result, err := Create(context.Background(), f.app, Input{Part: part, Symbol: "Lib:LM317", Footprint: "FP:TO-220", Files: files}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	record := result.Part
	if record.GetString("symbol") != f.ids["symbol"] || record.GetString("footprint") != f.ids["footprint"] ||
		record.GetString("manufacturer") != f.ids["manufacturer"] || record.GetString("unit") != f.ids["V"] {
		t.Fatalf("links wrong: %v", record.FieldsData())
	}
	own, err := f.ownVersion(f.app, record)
	if err != nil {
		t.Fatal(err)
	}
	if want := projectVersion(t, part); own != want {
		t.Fatalf("own version %s, project version %s", own, want)
	}
	// The datasheet is reused by hash on a second import.
	again, err := Create(context.Background(), f.app, Input{Part: part, Symbol: "Lib:LM317", Footprint: "FP:TO-220", Files: files}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Part.GetString("datasheet") != record.GetString("datasheet") {
		t.Fatal("datasheet attachment not reused")
	}
}

// UT-77: master data existing in another case is matched; missing master data is
// listed for confirmation and created once confirmed.
func TestUT77MasterData(t *testing.T) {
	f := newFixture(t)
	part, files := projectPart(t)
	part.Kidra.Manufacturer = "TEXAS INSTRUMENTS"
	part.Kidra.Category = "regulators"
	part.Kidra.Tags = []string{"SMD", "automotive"}
	part.Kidra.Distributors = append(part.Kidra.Distributors, partfile.Distributor{Name: "DigiKey", Number: "296-LM317"})
	part.Kidra.Value = partfile.NumericValue(1.25, "volt")

	missing, err := Check(f.app, part)
	if err != nil {
		t.Fatal(err)
	}
	want := []Missing{{KindTag, "automotive"}, {KindDistributor, "DigiKey"}, {KindUnit, "volt"}}
	if !slices.Equal(missing, want) {
		t.Fatalf("missing = %v, want %v", missing, want)
	}
	in := Input{Part: part, Symbol: "Lib:LM317", Footprint: "FP:TO-220", Files: files}
	var missingErr *MissingError
	if _, err := Create(context.Background(), f.app, in, Options{}); !errors.As(err, &missingErr) {
		t.Fatalf("err = %v", err)
	}
	if n, _ := f.app.CountRecords("parts"); n != 0 {
		t.Fatal("part created without confirmation")
	}
	result, err := Create(context.Background(), f.app, in, Options{CreateMissing: true})
	if err != nil {
		t.Fatal(err)
	}
	record := result.Part
	if record.GetString("manufacturer") != f.ids["manufacturer"] || record.GetString("category") != f.ids["category"] {
		t.Fatal("existing master data not matched ignoring case")
	}
	tags := record.GetStringSlice("tags")
	if len(tags) != 2 || tags[0] != f.ids["smd"] {
		t.Fatalf("tags = %v", tags)
	}
	if _, err := f.app.FindFirstRecordByData("distributors", "name", "DigiKey"); err != nil {
		t.Fatal("distributor not created")
	}
	unit, err := f.app.FindRecordById("units", record.GetString("unit"))
	if err != nil || unit.GetString("name") != "volt" || unit.GetFloat("factor") != 1 {
		t.Fatalf("unit = %v, %v", unit, err)
	}
	if len(record.GetStringSlice("distributorParts")) != 2 || len(record.GetStringSlice("ratings")) != 1 {
		t.Fatalf("relations: %v", record.FieldsData())
	}
}

func TestNotSynced(t *testing.T) {
	f := newFixture(t)
	part, files := projectPart(t)
	_, err := Create(context.Background(), f.app, Input{Part: part, Symbol: "kidra-imports:LM317", Footprint: "FP:TO-220", Files: files}, Options{})
	if !errors.Is(err, ErrNotSynced) {
		t.Fatalf("err = %v", err)
	}
}

// UT-79 (records side): after the merge the own part is updated when its version is
// still the recorded one; when it changed meanwhile only its library links change and
// it shows diverged.
func TestUT79UpdateOrDiverge(t *testing.T) {
	f := newFixture(t)
	part, files := projectPart(t)
	in := Input{Part: part, Symbol: "Lib:LM317", Footprint: "FP:TO-220", Files: files}
	created, err := Create(context.Background(), f.app, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := f.ownVersion(f.app, created.Part)
	if err != nil {
		t.Fatal(err)
	}
	// The merged library holds the renamed entries.
	symLib, _ := f.app.FindFirstRecordByData("symbolLibraries", "name", "Lib")
	renamed := create(t, f.app, "symbols", map[string]any{"name": "LM317_TI", "library": symLib.Id, "available": true})
	pulled := in
	pulled.Symbol = "Lib:LM317_TI"
	pulled.Part.Kidra.Description = "Pulled description"

	options := Options{ExpectedVersion: recorded, CurrentVersion: f.ownVersion}
	result, err := Update(context.Background(), f.app, created.Part, pulled, options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Diverged || result.Part.GetString("description") != "Pulled description" || result.Part.GetString("symbol") != renamed.Id {
		t.Fatalf("result = %+v %v", result, result.Part.FieldsData())
	}

	// The member edits the part before the next merge: only the link changes.
	record, err := f.app.FindRecordById("parts", created.Part.Id)
	if err != nil {
		t.Fatal(err)
	}
	if recorded, err = f.ownVersion(f.app, record); err != nil {
		t.Fatal(err)
	}
	record.Set("description", "Member edit")
	if err := f.app.Save(record); err != nil {
		t.Fatal(err)
	}
	pulled.Symbol = "Lib:LM317"
	pulled.Part.Kidra.Description = "Second pull"
	result, err = Update(context.Background(), f.app, record, pulled, Options{ExpectedVersion: recorded, CurrentVersion: f.ownVersion})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Diverged || result.Part.GetString("description") != "Member edit" || result.Part.GetString("symbol") != f.ids["symbol"] {
		t.Fatalf("result = %+v %v", result, result.Part.FieldsData())
	}
}

// UT-111: server pull merged: importpart saves the locked own part; a member edit of
// the same part during the pending pull is refused. The lock hook stands in for module
// 7's: it lets a save through only with the pending action id in its context.
func TestUT111PendingLock(t *testing.T) {
	f := newFixture(t)
	part, files := projectPart(t)
	in := Input{Part: part, Symbol: "Lib:LM317", Footprint: "FP:TO-220", Files: files}
	created, err := Create(context.Background(), f.app, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	pending := "act-111"
	locked := map[string]bool{created.Part.Id: true}
	errLocked := errors.New("part locked: pull pending in Board")
	f.app.OnRecordUpdate("parts").BindFunc(func(e *core.RecordEvent) error {
		if locked[e.Record.Id] && !pullctx.Allows(e.Context, pending) {
			return errLocked
		}
		return e.Next()
	})

	member, _ := f.app.FindRecordById("parts", created.Part.Id)
	member.Set("description", "Member edit")
	if err := f.app.Save(member); !errors.Is(err, errLocked) {
		t.Fatalf("member edit: %v, want refused", err)
	}

	pulled := in
	pulled.Part.Kidra.Description = "Merged pull"
	pulled.PendingAction = pending
	result, err := Update(context.Background(), f.app, created.Part, pulled, Options{})
	if err != nil {
		t.Fatalf("importpart save refused: %v", err)
	}
	delete(locked, created.Part.Id) // the pull pair is added, the lock lifted
	if result.Part.GetString("description") != "Merged pull" {
		t.Fatal("not updated")
	}
	member, _ = f.app.FindRecordById("parts", created.Part.Id)
	member.Set("description", "Member edit")
	if err := f.app.Save(member); err != nil {
		t.Fatalf("member edit after the lock: %v", err)
	}
}

func TestStorePrivateModels(t *testing.T) {
	f := newFixture(t)
	content := []byte("solid model")
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	path := filepath.Join(t.TempDir(), "m.step")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	models := []PrivateModel{{Hash: hash, Ext: "step", Path: path}, {Hash: hex.EncodeToString(make([]byte, 32)), Ext: "step"}}
	for range 2 {
		if err := StorePrivateModels(context.Background(), f.app, models, "a1"); err != nil {
			t.Fatal(err)
		}
	}
	records, err := f.app.FindAllRecords("attachments")
	if err != nil || len(records) != 1 || records[0].GetString("contentHash") != hash || records[0].GetBool("redistributable") {
		t.Fatalf("attachments = %v, %v", records, err)
	}
}

func modelFootprint(name, model string) string {
	return `(footprint "` + name + `" (version 20260206) (generator "pcbnew") (layer "F.Cu")
  (pad "1" smd rect (at -1 0) (size 1 1) (layers "F.Cu" "F.Paste" "F.Mask"))
  (model "` + model + `" (offset (xyz 0 0 0)) (scale (xyz 1 1 1)) (rotate (xyz 0 0 0)))
)
`
}

// The own version equals the project version only when nothing was relocated: a model
// the library writer put into another folder gives a different version, and the same
// one every time (the pull pair records both versions).
func TestRelocatedModelVersion(t *testing.T) {
	f := newFixture(t)
	part, files := projectPart(t)
	part.Files = append(part.Files, partfile.File{Role: partfile.Role3DModel, Source: "library:3dmodels/Pulled/X.step",
		Hash: strings.Repeat("ab", 32), Ext: "step", Visibility: partfile.VisibilityShared, Redistributable: boolPtr(true)})
	want := projectVersionWith(t, part, modelFootprint("P", "${KIDRA_3DMODEL_DIR}/Pulled/X.step"))

	kept, err := Create(context.Background(), f.app, Input{Part: part, Symbol: "Lib:LM317", Footprint: "FP:Kept", Files: files}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if own, err := f.ownVersion(f.app, kept.Part); err != nil || own != want {
		t.Fatalf("model kept in place: own %s (%v), project %s", own, err, want)
	}

	moved, err := Create(context.Background(), f.app, Input{Part: part, Symbol: "Lib:LM317", Footprint: "FP:Moved", Files: files}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.ownVersion(f.app, moved.Part)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.ownVersion(f.app, moved.Part)
	if err != nil {
		t.Fatal(err)
	}
	if first == want || first != second {
		t.Fatalf("relocated model: own %s then %s, project %s; want different from the project and stable", first, second, want)
	}
}

// An attachment is reused only with the same kind, URL and redistributable flag.
func TestAttachmentReuse(t *testing.T) {
	f := newFixture(t)
	part, files := projectPart(t)
	in := Input{Part: part, Symbol: "Lib:LM317", Footprint: "FP:TO-220", Files: files}
	first, err := Create(context.Background(), f.app, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	same, err := Create(context.Background(), f.app, in, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if same.Part.GetString("datasheet") != first.Part.GetString("datasheet") {
		t.Fatal("identical attachment not reused")
	}
	for name, mutate := range map[string]func(*Input){
		"other url":             func(in *Input) { in.Files[0].SourceURL = "https://example.com/other.pdf" },
		"no url":                func(in *Input) { in.Files[0].SourceURL = "" },
		"redistributable":       func(in *Input) { in.Files[0].Redistributable = boolPtr(true) },
		"other kind (as other)": func(in *Input) { in.Files[0].Role = partfile.RoleOther },
	} {
		changed := in
		changed.Files = append([]File(nil), in.Files...)
		mutate(&changed)
		changed.Part.Files = []partfile.File{changed.Files[0].File}
		result, err := Create(context.Background(), f.app, changed, Options{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ids := append([]string{result.Part.GetString("datasheet")}, result.Part.GetStringSlice("attachments")...)
		if slices.Contains(ids, first.Part.GetString("datasheet")) {
			t.Errorf("%s: reused an attachment that differs", name)
		}
	}
}

func boolPtr(b bool) *bool { return &b }
