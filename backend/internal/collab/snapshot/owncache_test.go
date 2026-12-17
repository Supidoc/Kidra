package snapshot

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"

	"kidra/internal/parts"
)

// pbOwn is an OwnSource over a PocketBase app; its "own version" is the part's
// distributor numbers, so a distributor edit changes it.
type pbOwn struct {
	app     core.App
	library string
	calls   int
}

func (s *pbOwn) Records(_ context.Context, ids []string) (map[string]OwnRecord, error) {
	out := map[string]OwnRecord{}
	for _, id := range ids {
		r, err := s.app.FindRecordById("parts", id)
		if err != nil {
			continue
		}
		out[id] = OwnRecord{Exists: true, Active: r.GetString("status") != "Inactive", RecordVersion: r.GetInt("version")}
	}
	return out, nil
}

func (s *pbOwn) LibraryCommit(context.Context) (string, error) { return s.library, nil }

func (s *pbOwn) Version(_ context.Context, id string) (string, error) {
	s.calls++
	r, err := s.app.FindRecordById("parts", id)
	if err != nil {
		return "", err
	}
	var nums []string
	for _, dp := range r.GetStringSlice("distributorParts") {
		d, err := s.app.FindRecordById("distributorParts", dp)
		if err != nil {
			return "", err
		}
		nums = append(nums, d.GetString("distributorNumber"))
	}
	return "kd1:" + strings.Join(nums, ","), nil
}

func pbApp(t *testing.T) *pocketbase.PocketBase {
	t.Helper()
	core.AppMigrations = core.MigrationsList{}
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := jsvm.Register(app, jsvm.Config{
		MigrationsDir:     filepath.Join("..", "..", "..", "pb_migrations"),
		HooksFilesPattern: `^$`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	parts.RegisterHooks(app)
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	return app
}

func newRecord(t *testing.T, app core.App, collection string, data map[string]any) *core.Record {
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
		t.Fatal(err)
	}
	return r
}

// UT-45: after a distributor edit A5 bumps the part's version, so the own version cache
// misses and the new version is computed.
func TestUT45OwnCache(t *testing.T) {
	app := pbApp(t)
	dist := newRecord(t, app, "distributors", map[string]any{"name": "Mouser"})
	dp := newRecord(t, app, "distributorParts", map[string]any{"distributor": dist.Id, "distributorNumber": "603-A"})
	part := newRecord(t, app, "parts", map[string]any{"distributorParts": []string{dp.Id}})

	src := &pbOwn{app: app, library: "c1"}
	cache := &OwnCache{Source: src}
	get := func() string {
		t.Helper()
		m, err := cache.Own(ctx, []string{part.Id, "missing"})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := m["missing"]; ok {
			t.Fatal("missing part reported")
		}
		return m[part.Id].Version
	}
	if v := get(); v != "kd1:603-A" || src.calls != 1 {
		t.Fatalf("first: %s, %d calls", v, src.calls)
	}
	if v := get(); v != "kd1:603-A" || src.calls != 1 {
		t.Fatalf("cached: %s, %d calls", v, src.calls)
	}

	// The distributor part's number changes: A5 bumps the part.
	d, _ := app.FindRecordById("distributorParts", dp.Id)
	d.Set("distributorNumber", "603-B")
	if err := app.SaveNoValidate(d); err != nil {
		t.Fatal(err)
	}
	if v := get(); v != "kd1:603-B" || src.calls != 2 {
		t.Fatalf("after the edit: %s, %d calls", v, src.calls)
	}

	// A new library commit misses too.
	src.library = "c2"
	get()
	if src.calls != 3 {
		t.Fatalf("library change: %d calls", src.calls)
	}
}
