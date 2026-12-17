package library

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"

	"kidra/internal/notify"
)

// migratedApp opens a fresh data dir with the JS migrations applied. jsvm registers JS
// migrations in the global core.AppMigrations, so the list is reset first.
func migratedApp(t *testing.T) *core.BaseApp {
	t.Helper()
	core.AppMigrations = core.MigrationsList{}
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	if err := jsvm.Register(app, jsvm.Config{MigrationsDir: filepath.Join("..", "..", "pb_migrations"), HooksFilesPattern: `^$`}); err != nil {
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

// A failed-preview notice resolves when its element is gone or unavailable, and stays
// while the element is still in the library.
func TestResolveStaleRenderNotices(t *testing.T) {
	app := migratedApp(t)
	collection, err := app.FindCollectionByNameOrId("symbols")
	if err != nil {
		t.Fatal(err)
	}
	newSymbol := func(available bool) string {
		record := core.NewRecord(collection)
		record.Set("name", "S")
		record.Set("available", available)
		if err := app.SaveNoValidate(record); err != nil {
			t.Fatal(err)
		}
		return record.Id
	}
	available, unavailable := newSymbol(true), newSymbol(false)
	keys := map[string]bool{ // key → still active afterwards
		keyRender + "symbol:" + available:                            true,
		keyRender + "symbol:" + unavailable:                          false,
		keyRender + "footprint:00000000-0000-4000-8000-000000000000": false, // deleted
	}
	for key := range keys {
		if err := notify.Raise(app, notify.Notice{Key: key, Severity: notify.SeverityWarning, Source: notify.SourceLibrary, Title: "x"}); err != nil {
			t.Fatal(err)
		}
	}

	resolveStaleRenderNotices(app)

	for key, wantActive := range keys {
		record, err := app.FindFirstRecordByData(notify.CollectionName, "key", key)
		if err != nil {
			t.Fatal(err)
		}
		if active := record.GetDateTime("resolved").IsZero(); active != wantActive {
			t.Errorf("%s: active = %v, want %v", key, active, wantActive)
		}
	}
}

// One notice per footprint library with KiCad 5 footprints; it resolves once they are re-saved.
func TestReportLegacy(t *testing.T) {
	app := migratedApp(t)
	reportLegacy(app, map[string][]string{"footprints/Old.pretty": {"B", "A"}})
	notice, err := app.FindFirstRecordByData(notify.CollectionName, "key", keyLegacy+"footprints/Old.pretty")
	if err != nil {
		t.Fatal(err)
	}
	if body := notice.GetString("body"); !strings.HasPrefix(body, "In the old KiCad 5 file format: A, B.") {
		t.Errorf("body = %q", body)
	}
	reportLegacy(app, nil)
	notice, err = app.FindRecordById(notify.CollectionName, notice.Id)
	if err != nil {
		t.Fatal(err)
	}
	if notice.GetDateTime("resolved").IsZero() {
		t.Error("notice not resolved after the footprints were re-saved")
	}
}
