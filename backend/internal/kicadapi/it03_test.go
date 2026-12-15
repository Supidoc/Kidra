package kicadapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"
)

// migratedApp opens a fresh data dir with the JS migrations applied. jsvm registers JS
// migrations in the global core.AppMigrations, so the list is reset first.
func migratedApp(t *testing.T) *core.BaseApp {
	t.Helper()
	core.AppMigrations = core.MigrationsList{}
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
	err := jsvm.Register(app, jsvm.Config{
		MigrationsDir:     filepath.Join("..", "..", "pb_migrations"),
		HooksFilesPattern: `^$`,
	})
	if err != nil {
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

// serve registers the KiCad API on app and returns the router as an http.Handler.
func serve(t *testing.T, app core.App) http.Handler {
	t.Helper()
	Register(app)
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	event := &core.ServeEvent{App: app, Router: router}
	if err := app.OnServe().Trigger(event, func(*core.ServeEvent) error { return nil }); err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return mux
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

func get(t *testing.T, handler http.Handler, path string, into any) {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest("GET", path, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, recorder.Code, recorder.Body)
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), into); err != nil {
		t.Fatalf("GET %s: %v: %s", path, err, recorder.Body)
	}
}

// decoded is a part response as KiCad reads it.
type decoded struct {
	Id       string
	Name     string
	Keywords string
	Fields   map[string]Field
}

// IT-03: the list and the single part send name = part id, and Value holds the part's value.
func TestPartsListAndSingleSendIdAsName(t *testing.T) {
	app := migratedApp(t)
	handler := serve(t, app)

	category := newRecord(t, app, "categories", map[string]any{"name": "Resistors"})
	unitSet := "set1"
	newRecord(t, app, "units", map[string]any{"name": "Ohm", "factor": 1, "symbolLetter": "R", "unitSet": unitSet})
	kiloOhm := newRecord(t, app, "units", map[string]any{"name": "kOhm", "factor": 1000, "symbolLetter": "k", "unitSet": unitSet})
	numeric := newRecord(t, app, "parts", map[string]any{
		"category": category.Id, "status": "Active", "isNumeric": true, "valueSi": 4.7, "unit": kiloOhm.Id,
	})
	// A second part with the same value must get its own name.
	twin := newRecord(t, app, "parts", map[string]any{
		"category": category.Id, "status": "Active", "isNumeric": false, "valueRaw": "4k7",
	})
	tag := newRecord(t, app, "tags", map[string]any{"name": "opamp"})
	raw := newRecord(t, app, "parts", map[string]any{
		"tags": []string{tag.Id}, "category": category.Id, "status": "Active", "isNumeric": false, "valueRaw": "LM358",
	})
	newRecord(t, app, "parts", map[string]any{
		"category": category.Id, "status": "Obsolete", "isNumeric": false, "valueRaw": "old",
	})

	var list []decoded
	get(t, handler, "/kicad-api/v1/parts/category/"+category.Id+".json", &list)
	if len(list) != 3 {
		t.Fatalf("list has %d parts, want 3 (Active only)", len(list))
	}
	wantValue := map[string]string{numeric.Id: "4k7", twin.Id: "4k7", raw.Id: "LM358"}
	for _, part := range list {
		value, ok := wantValue[part.Id]
		if !ok {
			t.Errorf("unexpected part %s", part.Id)
			continue
		}
		if part.Name != part.Id {
			t.Errorf("list: name = %q, want id %q", part.Name, part.Id)
		}
		if got := part.Fields["Value"].Value; got != value {
			t.Errorf("list: Value of %s = %q, want %q", part.Id, got, value)
		}
	}

	var single decoded
	get(t, handler, "/kicad-api/v1/parts/"+raw.Id+".json", &single)
	if single.Name != raw.Id || single.Id != raw.Id {
		t.Errorf("single: id %q name %q, want both %q", single.Id, single.Name, raw.Id)
	}
	if got := single.Fields["Value"]; got.Value != "LM358" || got.Visible != "true" {
		t.Errorf("single: Value = %+v", got)
	}
	// Keywords go top-level only; a ki_keywords field would land on placed symbols.
	if single.Keywords != "opamp" {
		t.Errorf("single: keywords = %q, want opamp", single.Keywords)
	}
	if _, ok := single.Fields["ki_keywords"]; ok {
		t.Error("single: ki_keywords sent as a field")
	}
}
