package export_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"
	"github.com/pocketbase/pocketbase/tools/filesystem"

	"kidra/internal/collab/export"
	"kidra/internal/collab/ownform"
	"kidra/internal/gitrepo"
	"kidra/internal/kicadapi"
	"kidra/internal/library"
	"kidra/internal/library/modelsource"
	"kidra/internal/parts"
)

// migratedApp opens a fresh data dir with the JS migrations applied.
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

func isolateGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, name string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// libraryRepo is a committed standalone library: the golden KiCad 6 symbols (derived
// LM358 included) and the KiCad 9 R_0603 footprint with a library and a private model.
func libraryRepo(t *testing.T) string {
	t.Helper()
	isolateGit(t)
	repo := t.TempDir()
	runGit(t, repo, "init", "--quiet", "--initial-branch=main")
	runGit(t, repo, "config", "user.name", "test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	writeFile(t, filepath.Join(repo, "symbols", "Device.kicad_sym"), golden(t, "kicad6", "original", "device.kicad_sym"))
	writeFile(t, filepath.Join(repo, "symbols", "Opamp.kicad_sym"), golden(t, "kicad6", "original", "opamp.kicad_sym"))
	footprint := strings.TrimSpace(string(golden(t, "kicad9", "upgraded", "fp.pretty", "R_0603_1608Metric.kicad_mod")))
	footprint = footprint[:len(footprint)-1] + "\t(model \"${KIDRA_3DMODEL_DIR}/R_0603.step\")\n" +
		"\t(model \"${KIDRA_PRIVATE_3DMODELS}/" + sha(privateSTEP) + ".step\")\n)\n"
	writeFile(t, filepath.Join(repo, "footprints", "Resistor_SMD.pretty", "R_0603_1608Metric.kicad_mod"), []byte(footprint))
	writeFile(t, filepath.Join(repo, "footprints", "Old.pretty", "SOT-23-5.kicad_mod"), golden(t, "kicad6", "original", "fp.pretty", "SOT-23-5.kicad_mod"))
	writeFile(t, filepath.Join(repo, "3dmodels", "R_0603.step"), []byte(librarySTEP))
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "--quiet", "-m", "library")
	return repo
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

type ownParts struct {
	resistor, opamp, raw *core.Record
}

// seed creates three own parts: a numeric resistor with every relation and attachments
// (datasheet with URL, an image uploaded before contentHash existed, a URL-only app note,
// a private 3D model), a derived op-amp symbol with a KiCad 6 footprint, and a raw-value
// part without footprint. ratings adds ratings to the resistor.
func seed(t *testing.T, app core.App, ratings ...[2]string) ownParts {
	t.Helper()
	set := newRecord(t, app, "unitSets", map[string]any{"name": "Resistance"})
	newRecord(t, app, "units", map[string]any{"name": "Ohm", "factor": 1, "symbolLetter": "R", "unitSet": set.Id})
	kOhm := newRecord(t, app, "units", map[string]any{"name": "kOhm", "factor": 1000, "symbolLetter": "k", "unitSet": set.Id})
	category := newRecord(t, app, "categories", map[string]any{"name": "Resistors"})
	designator := newRecord(t, app, "designators", map[string]any{"name": "Resistor", "designatorString": "R"})
	manufacturer := newRecord(t, app, "manufacturers", map[string]any{"name": "Yageo"})
	distributor := newRecord(t, app, "distributors", map[string]any{"name": "Mouser"})
	distributorPart := newRecord(t, app, "distributorParts", map[string]any{"distributor": distributor.Id, "distributorNumber": "603-RC0603FR-0710KL"})
	tag := newRecord(t, app, "tags", map[string]any{"name": "smd"})
	ratingIDs := []string{newRecord(t, app, "ratings", map[string]any{"key": "Tolerance", "value": "1%"}).Id}
	for _, rating := range ratings {
		ratingIDs = append(ratingIDs, newRecord(t, app, "ratings", map[string]any{"key": rating[0], "value": rating[1]}).Id)
	}
	device := newRecord(t, app, "symbolLibraries", map[string]any{"name": "Device", "available": true})
	opampLib := newRecord(t, app, "symbolLibraries", map[string]any{"name": "Opamp", "available": true})
	resistorSMD := newRecord(t, app, "footprintLibraries", map[string]any{"name": "Resistor_SMD", "available": true})
	old := newRecord(t, app, "footprintLibraries", map[string]any{"name": "Old", "available": true})
	symR := newRecord(t, app, "symbols", map[string]any{"name": "R", "library": device.Id, "available": true})
	symLM358 := newRecord(t, app, "symbols", map[string]any{"name": "LM358", "library": opampLib.Id, "available": true})
	symC := newRecord(t, app, "symbols", map[string]any{"name": "C_Small", "library": device.Id, "available": true})
	fpR := newRecord(t, app, "footprints", map[string]any{"name": "R_0603_1608Metric", "library": resistorSMD.Id, "available": true})
	fpSOT := newRecord(t, app, "footprints", map[string]any{"name": "SOT-23-5", "library": old.Id, "available": true})
	datasheet := newRecord(t, app, "attachments", map[string]any{"name": "Datasheet", "kind": "datasheet",
		"file": newFile(t, datasheetPDF, "ds.pdf"), "contentHash": sha(datasheetPDF), "url": "https://example.com/r.pdf"})
	photo := newRecord(t, app, "attachments", map[string]any{"name": "Photo", "kind": "image",
		"file": newFile(t, photoPNG, "photo.PNG"), "redistributable": true})
	note := newRecord(t, app, "attachments", map[string]any{"name": "Note", "kind": "app-note", "url": "https://example.com/note.pdf"})
	model := newRecord(t, app, "attachments", map[string]any{"name": "Model", "kind": "3d-model",
		"file": newFile(t, privateSTEP, "model.step"), "contentHash": sha(privateSTEP)})

	return ownParts{
		resistor: newRecord(t, app, "parts", map[string]any{
			"isNumeric": true, "valueSi": 10.0, "unit": kOhm.Id, "description": "Thick film resistor",
			"designator": designator.Id, "category": category.Id, "manufacturer": manufacturer.Id,
			"manufacturerNumber": "RC0603FR-0710KL", "status": "Active", "excludeFromBoard": true,
			"symbol": symR.Id, "footprint": fpR.Id, "datasheet": datasheet.Id,
			"tags": []string{tag.Id}, "ratings": ratingIDs, "distributorParts": []string{distributorPart.Id},
			"attachments": []string{datasheet.Id, photo.Id, note.Id, model.Id},
		}),
		opamp: newRecord(t, app, "parts", map[string]any{
			"isNumeric": false, "valueRaw": "LM358", "description": "Dual op-amp", "category": category.Id,
			"symbol": symLM358.Id, "footprint": fpSOT.Id, "status": "Active",
		}),
		raw: newRecord(t, app, "parts", map[string]any{
			"isNumeric": false, "valueRaw": "100n", "description": "Capacitor", "symbol": symC.Id,
		}),
	}
}

func recordSources(t *testing.T, app core.App, repo string, part *core.Record) (ownform.Options, export.Sources) {
	t.Helper()
	manager, err := gitrepo.NewStandalone(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	reader := library.NewCommittedReader(manager)
	resolver := modelsource.Resolver{ModelDir: "3dmodels"}
	return ownform.Options{Library: reader, Resolver: resolver}, export.Sources{
		Library: reader, Models: export.LibraryModels{Manager: manager, Committed: true},
		Storage: export.RecordStorage{App: app, Part: part}, Resolver: resolver,
	}
}

func exportRecord(t *testing.T, app core.App, repo string, record *core.Record) (export.Export, string) {
	t.Helper()
	part, err := app.FindRecordById("parts", record.Id)
	if err != nil {
		t.Fatal(err)
	}
	options, sources := recordSources(t, app, repo, part)
	own, err := export.FromRecord(app, part, options)
	if err != nil {
		t.Fatalf("FromRecord: %v", err)
	}
	e, err := export.Build(context.Background(), own, sources, export.Options{Origin: testOrigin})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	fresh, _ := app.FindRecordById("parts", record.Id)
	version, err := ownform.Version(app, fresh, options)
	if err != nil {
		t.Fatal(err)
	}
	return e, version
}

// UT-46 and UT-20: for every own-part fixture (records and library), the part folder the
// exporter writes has the own version as its data hash, and passes module 1's validation.
func TestUT20UT46ExportFromRecordsMatchesOwnVersion(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	fixtures := seed(t, app)
	for name, record := range map[string]*core.Record{"resistor": fixtures.resistor, "derived op-amp, KiCad 6 files": fixtures.opamp, "raw, no footprint": fixtures.raw} {
		t.Run(name, func(t *testing.T) {
			e, own := exportRecord(t, app, repo, record)
			folder, _ := writeAndCheck(t, e)
			if folder != own || e.Part.Hash.Data != own {
				t.Errorf("folder %s, part.json %s, own version %s", folder, e.Part.Hash.Data, own)
			}
		})
	}
	e, _ := exportRecord(t, app, repo, fixtures.resistor)
	paths := []string{}
	for _, file := range e.Files {
		paths = append(paths, file.Path())
	}
	for _, want := range []string{".kidra/files/shared/" + sha(photoPNG) + ".png", ".kidra/files/local/" + sha(privateSTEP) + ".step",
		".kidra/files/shared/" + sha(librarySTEP) + ".step", ".kidra/files/local/" + sha(datasheetPDF) + ".pdf"} {
		if !slices.Contains(paths, want) {
			t.Errorf("files %v lack %s", paths, want)
		}
	}
}

// UT-47 and UT-103: the same part through the KiCad HTTP API and the exporter has the same
// field names, order and values, except Footprint and Datasheet (and ki_keywords, which
// the HTTP API leaves to KiCad's top-level keywords); colliding rating names get the
// same suffixes in both.
func TestUT47UT103FieldsLikeHTTPAPI(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	fixtures := seed(t, app, [2]string{"Value", "x"}, [2]string{"footprint", "y"})
	e, _ := exportRecord(t, app, repo, fixtures.resistor)
	part, _ := app.FindRecordById("parts", fixtures.resistor.Id)
	dto, err := kicadapi.PartRecordToDto(part, app, "http://kidra.test")
	if err != nil {
		t.Fatal(err)
	}
	var api, exported []parts.Field
	for _, field := range []parts.Field(dto.Fields) {
		if field.Name != parts.FieldFootprint && field.Name != parts.FieldDatasheet {
			api = append(api, field)
		}
	}
	for _, field := range e.Part.KiCad.Fields {
		if field.Name != parts.FieldFootprint && field.Name != parts.FieldDatasheet && field.Name != parts.FieldKeywords {
			exported = append(exported, parts.Field{Name: field.Name, Value: field.Value, Visible: field.Visible})
		}
	}
	if !slices.Equal(api, exported) {
		t.Errorf("HTTP API fields %v\nexporter fields %v", api, exported)
	}
	names := []string{}
	for _, field := range exported {
		names = append(names, field.Name)
	}
	for _, want := range []string{"Value (rating)", "footprint (rating)"} {
		if !slices.Contains(names, want) {
			t.Errorf("fields %v lack %q", names, want)
		}
	}
}

// The datasheet's content attached a second time as another kind (role other, its own
// redistributable flag): the export's kd1 still equals ownform.Version.
func TestSameContentTwoRolesMatchesOwnVersion(t *testing.T) {
	app := migratedApp(t)
	repo := libraryRepo(t)
	fixtures := seed(t, app)
	copyOf := newRecord(t, app, "attachments", map[string]any{"name": "Manual", "kind": "reference-manual",
		"file": newFile(t, datasheetPDF, "manual.pdf"), "contentHash": sha(datasheetPDF), "redistributable": true})
	fixtures.resistor.Set("attachments", append(fixtures.resistor.GetStringSlice("attachments"), copyOf.Id))
	if err := app.SaveNoValidate(fixtures.resistor); err != nil {
		t.Fatal(err)
	}
	e, own := exportRecord(t, app, repo, fixtures.resistor)
	folder, _ := writeAndCheck(t, e)
	if folder != own || e.Part.Hash.Data != own {
		t.Errorf("folder %s, part.json %s, own version %s", folder, e.Part.Hash.Data, own)
	}
	count := 0
	for _, file := range e.Part.Files {
		if file.Hash == sha(datasheetPDF) {
			count++
		}
	}
	if count != 2 {
		t.Errorf("%d entries for the shared content, want 2", count)
	}
}
