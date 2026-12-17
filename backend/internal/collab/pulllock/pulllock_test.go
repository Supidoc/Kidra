package pulllock

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"

	"kidra/internal/parts"
)

// fakePulls locks the parts in its map.
type fakePulls map[string]Pending

func (f fakePulls) PendingPull(_ core.App, id string) (Pending, bool, error) {
	p, ok := f[id]
	return p, ok, nil
}

// newApp opens a fresh data dir with the JS migrations, the part hooks (A5 version
// bumps) and the lock.
func newApp(t *testing.T, pulls PendingPulls) *pocketbase.PocketBase {
	t.Helper()
	core.AppMigrations = core.MigrationsList{}
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	err := jsvm.Register(app, jsvm.Config{
		MigrationsDir:     filepath.Join("..", "..", "..", "pb_migrations"),
		HooksFilesPattern: `^$`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	parts.RegisterHooks(app)
	RegisterPullLock(app, pulls)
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

func reload(t *testing.T, app core.App, collection, id string) *core.Record {
	t.Helper()
	r, err := app.FindRecordById(collection, id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func wantLocked(t *testing.T, err error, what string) {
	t.Helper()
	var le *LockedError
	if !errors.As(err, &le) {
		t.Fatalf("%s: got %v, want part locked", what, err)
	}
	if le.Error() != "part locked: pull pending in Board A" {
		t.Fatalf("%s: message %q", what, le.Error())
	}
}

// UT-44 and UT-123: exported field and rating saves are refused while a pull is
// pending; a non-exported field, a master-data rename (version-only bump of the part)
// and importpart's save with the pull's action id pass.
func TestUT44PullLock(t *testing.T) {
	pulls := fakePulls{}
	app := newApp(t, pulls)

	// A stand-in for a field the own version doesn't read.
	coll, err := app.FindCollectionByNameOrId("parts")
	if err != nil {
		t.Fatal(err)
	}
	coll.Fields.Add(&core.TextField{Name: "notes"})
	if err := app.Save(coll); err != nil {
		t.Fatal(err)
	}

	man := create(t, app, "manufacturers", map[string]any{"name": "Yageo"})
	rating := create(t, app, "ratings", map[string]any{"key": "Tolerance", "value": "1%"})
	x := create(t, app, "parts", map[string]any{"description": "10k", "manufacturer": man.Id, "ratings": []string{rating.Id}})
	y := create(t, app, "parts", map[string]any{"description": "other"})
	pulls[x.Id] = Pending{Action: "act1", Project: "Board A"}

	// Exported field.
	r := reload(t, app, "parts", x.Id)
	r.Set("description", "changed")
	wantLocked(t, app.SaveNoValidate(r), "exported field")

	// Rating of the part (update and delete).
	rt := reload(t, app, "ratings", rating.Id)
	rt.Set("value", "5%")
	wantLocked(t, app.SaveNoValidate(rt), "rating")
	wantLocked(t, app.Delete(reload(t, app, "ratings", rating.Id)), "rating delete")

	// Deleting the part.
	wantLocked(t, app.Delete(reload(t, app, "parts", x.Id)), "part delete")

	// Non-exported field.
	r = reload(t, app, "parts", x.Id)
	r.Set("notes", "on the shelf")
	if err := app.SaveNoValidate(r); err != nil {
		t.Fatalf("non-exported field: %v", err)
	}

	// Master-data rename: passes and bumps the locked part's version.
	before := reload(t, app, "parts", x.Id).GetInt("version")
	m := reload(t, app, "manufacturers", man.Id)
	m.Set("name", "Yageo Corp")
	if err := app.SaveNoValidate(m); err != nil {
		t.Fatalf("manufacturer rename: %v", err)
	}
	if after := reload(t, app, "parts", x.Id).GetInt("version"); after != before+1 {
		t.Fatalf("version %d → %d, want bumped", before, after)
	}

	// importpart's save with the pending action id passes; another action's doesn't.
	r = reload(t, app, "parts", x.Id)
	r.Set("description", "pulled")
	wantLocked(t, app.SaveNoValidateWithContext(WithAction(context.Background(), "other"), r), "other action")
	if err := app.SaveNoValidateWithContext(WithAction(context.Background(), "act1"), r); err != nil {
		t.Fatalf("importpart save: %v", err)
	}
	if got := reload(t, app, "parts", x.Id).GetString("description"); got != "pulled" {
		t.Fatalf("description %q", got)
	}

	// An unlocked part is unaffected.
	ry := reload(t, app, "parts", y.Id)
	ry.Set("description", "fine")
	if err := app.SaveNoValidate(ry); err != nil {
		t.Fatalf("unlocked part: %v", err)
	}

	// After the pull ends, the part can change again.
	delete(pulls, x.Id)
	rt = reload(t, app, "ratings", rating.Id)
	rt.Set("value", "5%")
	if err := app.SaveNoValidate(rt); err != nil {
		t.Fatalf("after the pull: %v", err)
	}
}

// Master-data deletes are never locked: deleting a manufacturer clears the relation on
// a locked part through PocketBase's cascade save, which passes. Clearing the relation
// by hand is still refused.
func TestMasterDataDeleteNotLocked(t *testing.T) {
	pulls := fakePulls{}
	app := newApp(t, pulls)
	man := create(t, app, "manufacturers", map[string]any{"name": "Yageo"})
	man2 := create(t, app, "manufacturers", map[string]any{"name": "Vishay"})
	tag := create(t, app, "tags", map[string]any{"name": "smd"})
	x := create(t, app, "parts", map[string]any{"description": "10k", "manufacturer": man.Id, "tags": []string{tag.Id}})
	y := create(t, app, "parts", map[string]any{"description": "22k", "manufacturer": man2.Id})
	pulls[x.Id] = Pending{Action: "act1", Project: "Board A"}
	pulls[y.Id] = Pending{Action: "act2", Project: "Board A"}

	if err := app.Delete(reload(t, app, "manufacturers", man.Id)); err != nil {
		t.Fatalf("manufacturer delete: %v", err)
	}
	if got := reload(t, app, "parts", x.Id).GetString("manufacturer"); got != "" {
		t.Fatalf("manufacturer still %q", got)
	}
	if err := app.Delete(reload(t, app, "tags", tag.Id)); err != nil {
		t.Fatalf("tag delete: %v", err)
	}

	r := reload(t, app, "parts", y.Id)
	r.Set("manufacturer", "")
	wantLocked(t, app.SaveNoValidate(r), "clearing an existing manufacturer")
}
