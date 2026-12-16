package ownform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"
	"github.com/pocketbase/pocketbase/tools/filesystem"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
	"kidra/internal/gitrepo"
	"kidra/internal/library"
	"kidra/internal/library/modelsource"
)

// migratedApp opens a fresh data dir with the JS migrations applied. jsvm registers JS
// migrations in the global core.AppMigrations, so the list is reset first.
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

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symbolLibrary(pinY string) string {
	return `(kicad_symbol_lib (version 20241209) (generator "kicad_symbol_editor")
  (symbol "R_10k" (in_bom yes) (on_board yes)
    (property "Reference" "R" (at 0 0 0) (effects (font (size 1.27 1.27))))
    (property "Value" "R_10k" (at 0 -2.54 0) (effects (font (size 1.27 1.27))))
    (symbol "R_10k_1_1"
      (rectangle (start -1 2) (end 1 -2) (stroke (width 0.254) (type default)) (fill (type none)))
      (pin passive line (at 0 ` + pinY + ` 270) (length 1.27) (name "~" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27)))))
      (pin passive line (at 0 -3.81 90) (length 1.27) (name "~" (effects (font (size 1.27 1.27)))) (number "2" (effects (font (size 1.27 1.27)))))
    )
  )
)
`
}

const footprint = `(footprint "R_0603" (version 20241229) (generator "pcbnew") (layer "F.Cu")
  (property "Reference" "REF**" (at 0 -1.43 0) (layer "F.SilkS") (effects (font (size 1 1) (thickness 0.15))))
  (property "Value" "R_0603" (at 0 1.43 0) (layer "F.Fab") (effects (font (size 1 1) (thickness 0.15))))
  (attr smd)
  (pad "1" smd roundrect (at -0.825 0) (size 0.8 0.95) (layers "F.Cu" "F.Paste" "F.Mask") (roundrect_rratio 0.25))
  (pad "2" smd roundrect (at 0.825 0) (size 0.8 0.95) (layers "F.Cu" "F.Paste" "F.Mask") (roundrect_rratio 0.25))
  (model "${KIDRA_3DMODEL_DIR}/R_0603.step" (offset (xyz 0 0 0)) (scale (xyz 1 1 1)) (rotate (xyz 0 0 0)))
  (model "${KICAD9_3DMODEL_DIR}\\Resistor_SMD.3dshapes\\R_0603_1608Metric.wrl" (offset (xyz 0 0 0)) (scale (xyz 1 1 1)) (rotate (xyz 0 0 0)))
)
`

// libraryRepo is a committed standalone library repository with symbols/Lib.kicad_sym
// (R_10k), footprints/fp.pretty/R_0603.kicad_mod and its model 3dmodels/R_0603.step.
func libraryRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runGit(t, repo, "init", "--quiet", "--initial-branch=main")
	runGit(t, repo, "config", "user.name", "test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	runGit(t, repo, "config", "commit.gpgsign", "false")
	writeFile(t, filepath.Join(repo, "symbols", "Lib.kicad_sym"), symbolLibrary("3.81"))
	writeFile(t, filepath.Join(repo, "footprints", "fp.pretty", "R_0603.kicad_mod"), footprint)
	writeFile(t, filepath.Join(repo, "3dmodels", "R_0603.step"), "ISO-10303-21;\nHEADER;\n")
	commitAll(t, repo, "library")
	return repo
}

func commitAll(t *testing.T, repo, message string) {
	t.Helper()
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "--quiet", "--allow-empty", "-m", message)
}

func options(t *testing.T, repo string, committed bool) Options {
	t.Helper()
	manager, err := gitrepo.NewStandalone(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	reader := library.NewWorkingTreeReader(manager)
	if committed {
		reader = library.NewCommittedReader(manager)
	}
	return Options{Library: reader, Resolver: modelsource.Resolver{ModelDir: "3dmodels"}, LibraryRoot: repo}
}

func newRecord(t *testing.T, app core.App, collection string, values map[string]any) *core.Record {
	t.Helper()
	col, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(col)
	for key, value := range values {
		record.Set(key, value)
	}
	if err := app.SaveNoValidate(record); err != nil {
		t.Fatalf("save %s: %v", collection, err)
	}
	return record
}

func newFile(t *testing.T, content, name string) *filesystem.File {
	t.Helper()
	file, err := filesystem.NewFileFromBytes([]byte(content), name)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

const (
	datasheetContent = "%PDF-1.4 yageo"
	photoContent     = "\x89PNG photo"
	modelContent     = "ISO-10303-21; private"
)

// seeded is a part with every relation; records holds them by a short name.
type seeded struct {
	part    *core.Record
	records map[string]*core.Record
}

// seed creates the fixture part. otherUnits selects a second instance's unit set: base
// unit Ohm with MOhm instead of kOhm, and the value stored as 10000 Ohm instead of 10 kOhm.
func seed(t *testing.T, app core.App, otherUnits bool) seeded {
	t.Helper()
	r := map[string]*core.Record{}
	if otherUnits {
		set := newRecord(t, app, "unitSets", map[string]any{"name": "Widerstand"})
		r["unit"] = newRecord(t, app, "units", map[string]any{"name": "Ohm", "factor": 1, "symbolLetter": "R", "unitSet": set.Id})
		newRecord(t, app, "units", map[string]any{"name": "MOhm", "factor": 1e6, "symbolLetter": "M", "unitSet": set.Id})
		r["partUnit"] = r["unit"]
	} else {
		set := newRecord(t, app, "unitSets", map[string]any{"name": "Resistance"})
		r["unit"] = newRecord(t, app, "units", map[string]any{"name": "Ohm", "factor": 1, "symbolLetter": "R", "unitSet": set.Id})
		r["partUnit"] = newRecord(t, app, "units", map[string]any{"name": "kOhm", "factor": 1000, "symbolLetter": "k", "unitSet": set.Id})
	}
	r["category"] = newRecord(t, app, "categories", map[string]any{"name": "Resistors"})
	r["designator"] = newRecord(t, app, "designators", map[string]any{"name": "Resistor", "designatorString": "R"})
	r["manufacturer"] = newRecord(t, app, "manufacturers", map[string]any{"name": "Yageo"})
	r["distributor"] = newRecord(t, app, "distributors", map[string]any{"name": "Mouser"})
	r["distributorPart"] = newRecord(t, app, "distributorParts", map[string]any{"distributor": r["distributor"].Id, "distributorNumber": "603-RC0603FR-0710KL"})
	r["tag"] = newRecord(t, app, "tags", map[string]any{"name": "smd"})
	r["rating"] = newRecord(t, app, "ratings", map[string]any{"key": "Tolerance", "value": "1%"})
	symbolLibrary := newRecord(t, app, "symbolLibraries", map[string]any{"name": "Lib", "available": true})
	r["symbol"] = newRecord(t, app, "symbols", map[string]any{"name": "R_10k", "library": symbolLibrary.Id, "available": true})
	footprintLibrary := newRecord(t, app, "footprintLibraries", map[string]any{"name": "fp", "available": true})
	r["footprint"] = newRecord(t, app, "footprints", map[string]any{"name": "R_0603", "library": footprintLibrary.Id, "available": true})
	r["datasheet"] = newRecord(t, app, "attachments", map[string]any{"name": "Datasheet", "kind": "datasheet",
		"file": newFile(t, datasheetContent, "ds.pdf"), "contentHash": sha(datasheetContent), "url": "https://www.yageo.com/r.pdf"})
	// Uploaded before the server set contentHash: hashed from storage.
	r["photo"] = newRecord(t, app, "attachments", map[string]any{"name": "Photo", "kind": "image",
		"file": newFile(t, photoContent, "photo.PNG"), "redistributable": true})
	r["appNote"] = newRecord(t, app, "attachments", map[string]any{"name": "App note", "kind": "app-note",
		"url": "https://www.yageo.com/note.pdf"})
	r["model"] = newRecord(t, app, "attachments", map[string]any{"name": "Model", "kind": "3d-model",
		"file": newFile(t, modelContent, "model.step"), "contentHash": sha(modelContent)})

	value := 10.0
	if otherUnits {
		value = 10000
	}
	r["part"] = newRecord(t, app, "parts", map[string]any{
		"isNumeric": true, "valueSi": value, "unit": r["partUnit"].Id, "description": "Thick film resistor",
		"designator": r["designator"].Id, "category": r["category"].Id, "manufacturer": r["manufacturer"].Id,
		"manufacturerNumber": "RC0603FR-0710KL", "status": "Active", "excludeFromBom": false, "excludeFromBoard": true,
		"symbol": r["symbol"].Id, "footprint": r["footprint"].Id, "datasheet": r["datasheet"].Id,
		"tags": []string{r["tag"].Id}, "ratings": []string{r["rating"].Id}, "distributorParts": []string{r["distributorPart"].Id},
		"attachments": []string{r["datasheet"].Id, r["photo"].Id, r["appNote"].Id, r["model"].Id},
	})
	return seeded{part: r["part"], records: r}
}

func version(t *testing.T, app core.App, s seeded, opts Options) string {
	t.Helper()
	part, err := app.FindRecordById("parts", s.part.Id) // fresh, without old expands
	if err != nil {
		t.Fatal(err)
	}
	v, err := Version(app, part, opts)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if !strings.HasPrefix(v, dataform.DataPrefix) || len(v) != len(dataform.DataPrefix)+64 {
		t.Fatalf("version %q", v)
	}
	return v
}

func TestDataFormFromRecord(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	s := seed(t, app, false)
	form, err := DataForm(app, s.part, options(t, repo, true))
	if err != nil {
		t.Fatal(err)
	}
	k := form.Kidra
	if k.Category != "Resistors" || k.Designator != "R" || k.Manufacturer != "Yageo" || k.MPN != "RC0603FR-0710KL" ||
		k.Status != "Active" || k.ExcludeFromBom || !k.ExcludeFromBoard || k.FootprintName != "R_0603" {
		t.Errorf("kidra = %+v", k)
	}
	if k.Value != partfile.NumericValue(10000, "Ohm") {
		t.Errorf("value = %+v; want 10000 Ohm", k.Value)
	}
	if len(k.Tags) != 1 || len(k.Ratings) != 1 || len(k.Distributors) != 1 || k.Distributors[0].Name != "Mouser" {
		t.Errorf("lists = %v %v %v", k.Tags, k.Ratings, k.Distributors)
	}
	if form.Symbol == "" || form.Footprint == "" {
		t.Errorf("symbol %q footprint %q", form.Symbol, form.Footprint)
	}
	want := map[string]dataform.FileRef{
		"path:library:3dmodels/R_0603.step":                            {Role: "3d-model", Ext: "step", Redistributable: true},
		"path:kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.wrl": {Role: "3d-model", Ext: "wrl"},
		"sha256:" + sha(datasheetContent):                              {Role: "datasheet", Ext: "pdf", SourceURL: "https://www.yageo.com/r.pdf"},
		"sha256:" + sha(photoContent):                                  {Role: "image", Ext: "png", Redistributable: true},
		"url:https://www.yageo.com/note.pdf":                           {Role: "other", SourceURL: "https://www.yageo.com/note.pdf"},
		"path:private:" + sha(modelContent) + ".step":                  {Role: "3d-model", Ext: "step"},
	}
	if len(form.Files) != len(want) {
		t.Errorf("files = %+v; want %d entries", form.Files, len(want))
	}
	for _, file := range form.Files {
		expected, ok := want[file.Ref]
		expected.Ref = file.Ref
		if !ok || file != expected {
			t.Errorf("file %+v; want %+v", file, expected)
		}
	}
}

// The own form of a part and the data form of a project folder built from the same data
// give the same hash (a hand-made folder; UT-20 runs the exporter of module 3).
func TestOwnFormMatchesEquivalentPartJSON(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	s := seed(t, app, false)
	opts := options(t, repo, true)
	own := version(t, app, s, opts)

	no, yes := false, true
	part := partfile.Part{
		Kidra: partfile.Kidra{Category: "Resistors", Designator: "R", Description: "Thick film resistor", Tags: []string{"smd"},
			Value: partfile.NumericValue(10000, "Ohm"), Manufacturer: "Yageo", MPN: "RC0603FR-0710KL", Status: "Active",
			ExcludeFromBoard: true, Ratings: []partfile.Rating{{Key: "Tolerance", Value: "1%"}},
			Distributors: []partfile.Distributor{{Name: "Mouser", Number: "603-RC0603FR-0710KL"}}},
		Files: []partfile.File{
			{Role: "3d-model", Source: "library:3dmodels/R_0603.step", Hash: sha("x"), Ext: "step", Visibility: "shared", Redistributable: &yes},
			{Role: "3d-model", Source: "kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.wrl"},
			{Role: "datasheet", Hash: sha(datasheetContent), Ext: "pdf", Visibility: "local", Redistributable: &no, SourceURL: "https://www.yageo.com/r.pdf"},
			{Role: "image", Hash: sha(photoContent), Ext: "png", Visibility: "shared", Redistributable: &yes},
			{Role: "other", SourceURL: "https://www.yageo.com/note.pdf"},
			{Role: "3d-model", Source: "private:" + sha(modelContent) + ".step", Hash: sha(modelContent), Ext: "step", Visibility: "local", Redistributable: &no},
		},
	}
	form := dataform.DataForm{V: dataform.Version, Kidra: part.Kidra}
	for _, file := range part.Files {
		form.Files = append(form.Files, dataform.FileRefOf(file))
	}
	ownForm, err := DataForm(app, s.part, opts)
	if err != nil {
		t.Fatal(err)
	}
	form.Symbol, form.Footprint = ownForm.Symbol, ownForm.Footprint
	project, err := dataform.DataHash(form)
	if err != nil {
		t.Fatal(err)
	}
	if project != own {
		a, _ := ownForm.Canonical()
		b, _ := form.Canonical()
		t.Errorf("own %s != project %s\n own %s\nproj %s", own, project, a, b)
	}
}

// UT-21: renaming the manufacturer, a distributor or a unit, or changing a distributor
// number, changes the own version.
func TestUT21MasterDataRenamesChangeTheVersion(t *testing.T) {
	app := migratedApp(t)
	opts := options(t, libraryRepo(t), true)
	s := seed(t, app, false)
	seen := map[string]string{version(t, app, s, opts): "initial"}
	steps := []struct {
		name, record, field, value string
	}{
		{"rename manufacturer", "manufacturer", "name", "YAGEO Corp."},
		{"rename distributor", "distributor", "name", "Mouser Electronics"},
		{"rename unit", "unit", "name", "Ω"},
		{"change distributor number", "distributorPart", "distributorNumber", "603-RC0603FR-0710KLX"},
		{"rename category", "category", "name", "Resistors SMD"},
		{"rename tag", "tag", "name", "surface-mount"},
	}
	for _, step := range steps {
		record := s.records[step.record]
		record.Set(step.field, step.value)
		if err := app.SaveNoValidate(record); err != nil {
			t.Fatal(err)
		}
		v := version(t, app, s, opts)
		if previous, ok := seen[v]; ok {
			t.Errorf("%s: version unchanged (same as after %s)", step.name, previous)
		}
		seen[v] = step.name
	}
}

// UT-22: the same SI value and unit name on an instance with a different unit set gives
// the same own version.
func TestUT22OtherUnitSetSameVersion(t *testing.T) {
	repo := libraryRepo(t)
	appA := migratedApp(t)
	a := version(t, appA, seed(t, appA, false), options(t, repo, true))
	appB := migratedApp(t)
	b := version(t, appB, seed(t, appB, true), options(t, repo, true))
	if a != b {
		t.Errorf("versions differ: %s (10 kOhm, set Ohm/kOhm) vs %s (10000 Ohm, set Ohm/MOhm)", a, b)
	}
}

// UT-25: a library model replaced by a Git LFS pointer, then deleted, leaves the own
// version unchanged: the model file is never read.
func TestUT25ModelFileNeverRead(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	s := seed(t, app, false)
	model := filepath.Join(repo, "3dmodels", "R_0603.step")
	for _, committed := range []bool{true, false} {
		opts := options(t, repo, committed)
		before := version(t, app, s, opts)

		writeFile(t, model, "version https://git-lfs.github.com/spec/v1\noid sha256:"+sha("x")+"\nsize 42\n")
		commitAll(t, repo, "lfs pointer")
		if v := version(t, app, s, opts); v != before {
			t.Errorf("committed=%v: LFS pointer changed the version", committed)
		}
		if err := os.Remove(model); err != nil {
			t.Fatal(err)
		}
		commitAll(t, repo, "model deleted")
		if v := version(t, app, s, opts); v != before {
			t.Errorf("committed=%v: deleted model changed the version", committed)
		}
		writeFile(t, model, "ISO-10303-21;\nHEADER;\n")
		commitAll(t, repo, "model restored")
	}
}

// UT-27: in a standalone library, a symbol changed in the working tree doesn't change the
// own version until it is committed.
func TestUT27StandaloneVersionFollowsCommits(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	s := seed(t, app, false)
	committed, working := options(t, repo, true), options(t, repo, false)
	before := version(t, app, s, committed)

	writeFile(t, filepath.Join(repo, "symbols", "Lib.kicad_sym"), symbolLibrary("5.08")) // pin moved
	if v := version(t, app, s, committed); v != before {
		t.Error("an uncommitted symbol edit changed the own version")
	}
	if v := version(t, app, s, working); v == before {
		t.Error("the working tree reader doesn't see the edit (test setup)")
	}

	commitAll(t, repo, "move pin")
	if v := version(t, app, s, committed); v == before {
		t.Error("the committed symbol edit didn't change the own version")
	}
}

// A re-save that only changes property text (Value, Manufacturer in the symbol) or adds
// KiCad defaults doesn't change the version; the canonical form drops them.
func TestSymbolPropertyTextNotInVersion(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	s := seed(t, app, false)
	opts := options(t, repo, true)
	before := version(t, app, s, opts)
	edited := strings.Replace(symbolLibrary("3.81"), `(property "Value" "R_10k"`, `(property "Value" "anything"`, 1)
	writeFile(t, filepath.Join(repo, "symbols", "Lib.kicad_sym"), edited)
	commitAll(t, repo, "value text")
	if v := version(t, app, s, opts); v != before {
		t.Error("symbol property text changed the version")
	}
}

func TestRawValueAndMissingParts(t *testing.T) {
	app := migratedApp(t)
	opts := options(t, libraryRepo(t), true)
	s := seed(t, app, false)
	part := s.part
	part.Set("isNumeric", false)
	part.Set("valueRaw", "LM358")
	part.Set("footprint", "")
	if err := app.SaveNoValidate(part); err != nil {
		t.Fatal(err)
	}
	form, err := DataForm(app, part, opts)
	if err != nil {
		t.Fatal(err)
	}
	if form.Kidra.Value != partfile.RawValue("LM358") || form.Footprint != "" {
		t.Errorf("value %+v footprint %q", form.Kidra.Value, form.Footprint)
	}
	for _, file := range form.Files {
		if strings.HasPrefix(file.Ref, "path:library:") || strings.HasPrefix(file.Ref, "path:kicad-stock:") {
			t.Errorf("footprint model without footprint: %+v", file)
		}
	}

	part.Set("symbol", "")
	if err := app.SaveNoValidate(part); err != nil {
		t.Fatal(err)
	}
	fresh, _ := app.FindRecordById("parts", part.Id)
	if _, err := DataForm(app, fresh, opts); !errors.Is(err, ErrNoSymbol) {
		t.Errorf("no symbol: %v; want ErrNoSymbol", err)
	}
}
