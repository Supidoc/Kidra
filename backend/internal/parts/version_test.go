package parts

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"
	"github.com/pocketbase/pocketbase/tools/filesystem"
)

// migratedApp opens a fresh data dir with the JS migrations applied and the version hooks.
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
	registerVersionHooks(app)
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	return app
}

func create(t *testing.T, app core.App, collection string, data map[string]any) *core.Record {
	t.Helper()
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(c)
	for k, v := range data {
		r.Set(k, v)
	}
	if err := app.SaveNoValidate(r); err != nil {
		t.Fatalf("create %s: %v", collection, err)
	}
	return r
}

func version(t *testing.T, app core.App, id string) int {
	t.Helper()
	r, err := app.FindRecordById("parts", id)
	if err != nil {
		t.Fatal(err)
	}
	return r.GetInt("version")
}

func TestPartVersionIsServerOwned(t *testing.T) {
	app := migratedApp(t)
	part := create(t, app, "parts", map[string]any{"version": 42})
	if v := version(t, app, part.Id); v != 1 {
		t.Fatalf("created version = %d, want 1", v)
	}
	part.Set("version", 99)
	part.Set("description", "x")
	if err := app.SaveNoValidate(part); err != nil {
		t.Fatal(err)
	}
	if v := version(t, app, part.Id); v != 2 {
		t.Fatalf("updated version = %d, want 2", v)
	}
}

func TestRelatedChangesBumpParts(t *testing.T) {
	app := migratedApp(t)
	rating := create(t, app, "ratings", nil)
	rating2 := create(t, app, "ratings", nil) // keeps the part alive when rating is deleted
	tag := create(t, app, "tags", nil)
	man := create(t, app, "manufacturers", nil)
	dist := create(t, app, "distributors", nil)
	dp := create(t, app, "distributorParts", map[string]any{"distributor": dist.Id})
	att := create(t, app, "attachments", map[string]any{
		"file": []*filesystem.File{mustFile(t, "a.txt", "one")},
	})
	part := create(t, app, "parts", map[string]any{
		"ratings": []string{rating.Id, rating2.Id}, "tags": []string{tag.Id}, "manufacturer": man.Id,
		"distributorParts": []string{dp.Id}, "attachments": []string{att.Id},
	})
	other := create(t, app, "parts", nil)

	want := 1
	check := func(what string) {
		t.Helper()
		want++
		if v := version(t, app, part.Id); v != want {
			t.Fatalf("%s: version = %d, want %d", what, v, want)
		}
		if v := version(t, app, other.Id); v != 1 {
			t.Fatalf("%s: unrelated part bumped to %d", what, v)
		}
	}
	for what, r := range map[string]*core.Record{"rating": rating, "tag": tag, "manufacturer": man, "distributor part": dp, "distributor": dist} {
		r.Set("created", r.GetString("created")) // force a save
		if err := app.SaveNoValidate(r); err != nil {
			t.Fatal(what, err)
		}
		check(what)
	}

	// Only a replaced file counts for attachments.
	att = mustFind(t, app, "attachments", att.Id)
	att.Set("description", "meta")
	if err := app.SaveNoValidate(att); err != nil {
		t.Fatal(err)
	}
	if v := version(t, app, part.Id); v != want {
		t.Fatalf("attachment metadata bumped to %d", v)
	}
	att.Set("file", mustFile(t, "b.txt", "two"))
	if err := app.SaveNoValidate(att); err != nil {
		t.Fatal(err)
	}
	check("attachment file")
	// The other fields the exported part data reads count too.
	for field, value := range map[string]any{"kind": "other", "url": "https://example.com/b.txt", "redistributable": true} {
		att = mustFind(t, app, "attachments", att.Id)
		att.Set(field, value)
		if err := app.SaveNoValidate(att); err != nil {
			t.Fatal(field, err)
		}
		check("attachment " + field)
	}

	if err := app.Delete(mustFind(t, app, "ratings", rating.Id)); err != nil {
		t.Fatal(err)
	}
	if v := version(t, app, part.Id); v <= want {
		t.Fatalf("rating delete did not bump (version %d)", v)
	}
}

func TestOneBumpPerTransaction(t *testing.T) {
	app := migratedApp(t)
	rating := create(t, app, "ratings", nil)
	tag := create(t, app, "tags", nil)
	part := create(t, app, "parts", map[string]any{"ratings": []string{rating.Id}, "tags": []string{tag.Id}})
	err := app.RunInTransaction(func(tx core.App) error {
		for _, r := range []*core.Record{rating, tag} {
			if err := tx.SaveNoValidate(r); err != nil {
				return err
			}
		}
		part.Set("description", "y")
		return tx.SaveNoValidate(part)
	})
	if err != nil {
		t.Fatal(err)
	}
	if v := version(t, app, part.Id); v != 2 {
		t.Fatalf("version = %d, want 2", v)
	}
}

func TestBumpSaveIsRecognisable(t *testing.T) {
	app := migratedApp(t)
	rating := create(t, app, "ratings", nil)
	part := create(t, app, "parts", map[string]any{"ratings": []string{rating.Id}})
	var bumps, saves int
	app.OnRecordUpdate("parts").BindFunc(func(e *core.RecordEvent) error {
		if IsVersionBump(e.Context) {
			bumps++
		} else {
			saves++
		}
		return e.Next()
	})
	if err := app.SaveNoValidate(rating); err != nil {
		t.Fatal(err)
	}
	if bumps != 1 || saves != 0 {
		t.Fatalf("bumps %d saves %d, want 1 and 0 (no loop)", bumps, saves)
	}
	if IsVersionBump(context.Background()) {
		t.Fatal("plain context reads as bump")
	}
	if v := version(t, app, part.Id); v != 2 {
		t.Fatalf("version = %d, want 2", v)
	}
}

func mustFile(t *testing.T, name, content string) *filesystem.File {
	t.Helper()
	f, err := filesystem.NewFileFromBytes([]byte(content), name)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func mustFind(t *testing.T, app core.App, collection, id string) *core.Record {
	t.Helper()
	r, err := app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDeletingPartCascadesWithHooks(t *testing.T) {
	app := migratedApp(t)
	rating := create(t, app, "ratings", nil)
	part := create(t, app, "parts", map[string]any{"ratings": []string{rating.Id}})
	if err := app.Delete(part); err != nil {
		t.Fatal(err)
	}
}
