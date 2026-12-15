package app

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/plugins/jsvm"
	"github.com/pocketbase/pocketbase/tools/filesystem"
)

const uuidMigration = "1797000000_uuid_ids.js"

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// migratedApp opens dataDir with the JS migrations in migrationsDir applied. jsvm registers
// JS migrations in the global core.AppMigrations, so the list is reset first; otherwise
// migrations registered by an earlier test would run too.
func migratedApp(t *testing.T, dataDir string, migrationsDir string) *core.BaseApp {
	t.Helper()
	core.AppMigrations = core.MigrationsList{}
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: dataDir})
	if err := jsvm.Register(app, jsvm.Config{MigrationsDir: migrationsDir, HooksFilesPattern: noHooksPattern}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatalf("migrations failed: %v", err)
	}
	return app
}

// migrationsWithout copies backend/pb_migrations without the named migration.
func migrationsWithout(t *testing.T, skip string) string {
	t.Helper()
	source := filepath.Join("..", "..", "pb_migrations")
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, entry := range entries {
		if entry.Name() == skip {
			continue
		}
		content, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func saveRecord(t *testing.T, app core.App, collection string, values map[string]any) *core.Record {
	t.Helper()
	coll, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(coll)
	for key, value := range values {
		record.Set(key, value)
	}
	if err := app.SaveNoValidate(record); err != nil {
		t.Fatalf("save %s: %v", collection, err)
	}
	return record
}

func fileExists(t *testing.T, app core.App, key string) bool {
	t.Helper()
	fsys, err := app.NewFilesystem()
	if err != nil {
		t.Fatal(err)
	}
	defer fsys.Close()
	exists, err := fsys.Exists(key)
	if err != nil {
		t.Fatal(err)
	}
	return exists
}

// TestUUIDMigrationConvertsData seeds a database with the migrations before the UUID
// migration, applies it on the same data dir and checks ids, relations, auth references,
// files, the tags view and the new fields.
func TestUUIDMigrationConvertsData(t *testing.T) {
	dataDir := t.TempDir()

	// Before: 15-character ids.
	old := migratedApp(t, dataDir, migrationsWithout(t, uuidMigration))
	unitSet := saveRecord(t, old, "unitSets", map[string]any{"name": "Resistance"})
	unit := saveRecord(t, old, "units", map[string]any{"name": "Ohm", "unitSet": unitSet.Id, "factor": 1})
	category := saveRecord(t, old, "categories", map[string]any{"name": "Resistors"})
	tagA := saveRecord(t, old, "tags", map[string]any{"name": "smd"})
	tagB := saveRecord(t, old, "tags", map[string]any{"name": "0603"})
	library := saveRecord(t, old, "footprintLibraries", map[string]any{"name": "Resistor_SMD", "available": true})
	preview, err := filesystem.NewFileFromBytes([]byte("<svg/>"), "R_0603.svg")
	if err != nil {
		t.Fatal(err)
	}
	footprint := saveRecord(t, old, "footprints", map[string]any{"name": "R_0603", "library": library.Id, "preview": preview})
	datasheet, err := filesystem.NewFileFromBytes([]byte("%PDF-1.4"), "ds.pdf")
	if err != nil {
		t.Fatal(err)
	}
	attachment := saveRecord(t, old, "attachments", map[string]any{"name": "Datasheet", "file": []*filesystem.File{datasheet}})
	part := saveRecord(t, old, "parts", map[string]any{
		"unit": unit.Id, "category": category.Id, "footprint": footprint.Id,
		"tags": []string{tagA.Id, tagB.Id}, "attachments": []string{attachment.Id},
	})
	user := saveRecord(t, old, "users", map[string]any{"email": "member@example.com", "password": "password-123", "emailVisibility": false})
	origin := saveRecord(t, old, "_authOrigins", map[string]any{
		"collectionRef": user.Collection().Id, "recordRef": user.Id, "fingerprint": "fp",
	})

	oldFootprintFile := footprint.BaseFilesPath() + "/" + footprint.GetString("preview")
	oldAttachmentFile := attachment.BaseFilesPath() + "/" + attachment.GetStringSlice("file")[0]
	if !fileExists(t, old, oldFootprintFile) || !fileExists(t, old, oldAttachmentFile) {
		t.Fatal("seed files missing")
	}
	old.ResetBootstrapState()

	// After: the UUID migration on the same data.
	app := migratedApp(t, dataDir, filepath.Join("..", "..", "pb_migrations"))
	defer app.ResetBootstrapState()

	newID := func(collection string, name string) *core.Record {
		t.Helper()
		record, err := app.FindFirstRecordByData(collection, "name", name)
		if err != nil {
			t.Fatalf("%s %q: %v", collection, name, err)
		}
		if !uuidV4.MatchString(record.Id) {
			t.Errorf("%s %q id %q is not a UUID v4", collection, name, record.Id)
		}
		return record
	}
	newUnit := newID("units", "Ohm")
	newUnitSet := newID("unitSets", "Resistance")
	newCategory := newID("categories", "Resistors")
	newTagA, newTagB := newID("tags", "smd"), newID("tags", "0603")
	newLibrary := newID("footprintLibraries", "Resistor_SMD")
	newFootprint := newID("footprints", "R_0603")
	newAttachment := newID("attachments", "Datasheet")

	parts, err := app.FindAllRecords("parts")
	if err != nil || len(parts) != 1 {
		t.Fatalf("parts: %v %v", parts, err)
	}
	newPart := parts[0]
	if !uuidV4.MatchString(newPart.Id) || newPart.Id == part.Id {
		t.Errorf("part id %q", newPart.Id)
	}
	if newPart.GetString("unit") != newUnit.Id || newPart.GetString("category") != newCategory.Id || newPart.GetString("footprint") != newFootprint.Id {
		t.Errorf("single relations not rewritten: %v", newPart.FieldsData())
	}
	if got := newPart.GetStringSlice("tags"); !slices.Equal(got, []string{newTagA.Id, newTagB.Id}) {
		t.Errorf("tags = %v, want order kept", got)
	}
	if got := newPart.GetStringSlice("attachments"); !slices.Equal(got, []string{newAttachment.Id}) {
		t.Errorf("attachments = %v", got)
	}
	if newUnit.GetString("unitSet") != newUnitSet.Id || newFootprint.GetString("library") != newLibrary.Id {
		t.Error("relations of master data not rewritten")
	}

	newUser, err := app.FindAuthRecordByEmail("users", "member@example.com")
	if err != nil || !uuidV4.MatchString(newUser.Id) {
		t.Fatalf("user: %v %v", newUser, err)
	}
	newOrigin, err := app.FindRecordById("_authOrigins", origin.Id)
	if err != nil || newOrigin.GetString("recordRef") != newUser.Id {
		t.Errorf("auth origin recordRef not rewritten: %v %v", newOrigin, err)
	}

	newFootprintFile := newFootprint.BaseFilesPath() + "/" + newFootprint.GetString("preview")
	newAttachmentFile := newAttachment.BaseFilesPath() + "/" + newAttachment.GetStringSlice("file")[0]
	if !fileExists(t, app, newFootprintFile) || !fileExists(t, app, newAttachmentFile) {
		t.Error("files not copied to the new record folders")
	}

	var counts []struct {
		Name      string `db:"name"`
		PartCount int    `db:"partCount"`
	}
	if err := app.DB().NewQuery("SELECT name, partCount FROM tagsPartsCountView").All(&counts); err != nil {
		t.Fatal(err)
	}
	for _, count := range counts {
		if count.PartCount != 1 {
			t.Errorf("tagsPartsCountView %s = %d, want 1", count.Name, count.PartCount)
		}
	}

	// New records get UUIDs; the new fields exist.
	created := saveRecord(t, app, "manufacturers", map[string]any{"name": "Yageo"})
	if !uuidV4.MatchString(created.Id) {
		t.Errorf("new record id %q", created.Id)
	}
	attachments, _ := app.FindCollectionByNameOrId("attachments")
	categories, _ := app.FindCollectionByNameOrId("categories")
	for _, field := range []struct {
		collection *core.Collection
		name       string
	}{{attachments, "contentHash"}, {attachments, "redistributable"}, {categories, "defaultSymbolLibrary"}, {categories, "defaultFootprintLibrary"}} {
		if field.collection.Fields.GetByName(field.name) == nil {
			t.Errorf("field %s.%s missing", field.collection.Name, field.name)
		}
	}

	// The cleanup removes the old folders and the id map.
	if !fileExists(t, app, oldFootprintFile) {
		t.Fatal("old files must stay until the cleanup")
	}
	if err := cleanupOldIdFiles(app); err != nil {
		t.Fatal(err)
	}
	if fileExists(t, app, oldFootprintFile) || fileExists(t, app, oldAttachmentFile) {
		t.Error("old files not deleted")
	}
	if !fileExists(t, app, newFootprintFile) {
		t.Error("cleanup deleted new files")
	}
	if app.HasTable(idMapTable) {
		t.Error("id map not dropped")
	}
	if err := cleanupOldIdFiles(app); err != nil {
		t.Errorf("second cleanup: %v", err)
	}
}

// TestUUIDMigrationOnEmptyDatabase checks the id fields of every collection.
func TestUUIDMigrationOnEmptyDatabase(t *testing.T) {
	app := migratedApp(t, t.TempDir(), filepath.Join("..", "..", "pb_migrations"))
	defer app.ResetBootstrapState()

	collections, err := app.FindAllCollections(core.CollectionTypeBase, core.CollectionTypeAuth)
	if err != nil {
		t.Fatal(err)
	}
	for _, collection := range collections {
		if collection.System {
			continue
		}
		id, ok := collection.Fields.GetByName("id").(*core.TextField)
		if !ok {
			t.Fatalf("%s: id field type", collection.Name)
		}
		if id.Min != 36 || id.Max != 36 || id.AutogeneratePattern == "" || id.Pattern == "" {
			t.Errorf("%s id field = %+v", collection.Name, id)
		}
		generated := core.NewRecord(collection)
		if err := app.SaveNoValidate(generated); err == nil && !uuidV4.MatchString(generated.Id) {
			t.Errorf("%s generated id %q", collection.Name, generated.Id)
		}
	}
}
