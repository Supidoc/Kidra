package notify

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"
	"github.com/pocketbase/pocketbase/tools/types"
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

func newUser(t *testing.T, app core.App, email string) *core.Record {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	user := core.NewRecord(collection)
	user.SetEmail(email)
	user.SetPassword("password123")
	if err := app.SaveNoValidate(user); err != nil {
		t.Fatal(err)
	}
	return user
}

func find(t *testing.T, app core.App, key string) *core.Record {
	t.Helper()
	records, err := app.FindRecordsByFilter(CollectionName, "key = {:key}", "", 0, 0, map[string]any{"key": key})
	if err != nil || len(records) != 1 {
		t.Fatalf("notices with key %q: %d, err %v", key, len(records), err)
	}
	return records[0]
}

func notice(key string) Notice {
	return Notice{Key: key, Severity: SeverityWarning, Source: SourceLibrary, Title: "t", Body: "b"}
}

// UT-126
func TestRaiseTwiceKeepsOneNotice(t *testing.T) {
	app := migratedApp(t)
	for range 2 {
		if err := Raise(app, notice("a")); err != nil {
			t.Fatal(err)
		}
	}
	record := find(t, app, "a")
	if record.GetInt("count") != 2 {
		t.Errorf("count = %d, want 2", record.GetInt("count"))
	}
	if !record.GetDateTime("resolved").IsZero() {
		t.Error("notice is resolved")
	}
}

// UT-127
func TestRaiseReopensResolvedNotice(t *testing.T) {
	app := migratedApp(t)
	user := newUser(t, app, "a@example.com")
	if err := Raise(app, notice("a")); err != nil {
		t.Fatal(err)
	}
	record := find(t, app, "a")
	record.Set("readBy", []string{user.Id})
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(app, "a"); err != nil {
		t.Fatal(err)
	}
	if find(t, app, "a").GetDateTime("resolved").IsZero() {
		t.Fatal("notice not resolved")
	}

	if err := Raise(app, notice("a")); err != nil {
		t.Fatal(err)
	}
	record = find(t, app, "a")
	if !record.GetDateTime("resolved").IsZero() || len(record.GetStringSlice("readBy")) != 0 {
		t.Errorf("not reopened: resolved %v, readBy %v", record.GetDateTime("resolved"), record.GetStringSlice("readBy"))
	}
}

func TestSeverityRiseClearsReadBy(t *testing.T) {
	app := migratedApp(t)
	user := newUser(t, app, "a@example.com")
	if err := Raise(app, notice("a")); err != nil {
		t.Fatal(err)
	}
	record := find(t, app, "a")
	record.Set("readBy", []string{user.Id})
	if err := app.Save(record); err != nil {
		t.Fatal(err)
	}

	if err := Raise(app, notice("a")); err != nil { // same severity: stays read
		t.Fatal(err)
	}
	if len(find(t, app, "a").GetStringSlice("readBy")) != 1 {
		t.Error("readBy cleared without a severity rise")
	}
	worse := notice("a")
	worse.Severity = SeverityError
	if err := Raise(app, worse); err != nil {
		t.Fatal(err)
	}
	if len(find(t, app, "a").GetStringSlice("readBy")) != 0 {
		t.Error("readBy kept after a severity rise")
	}
}

// UT-128
func TestResolveMissing(t *testing.T) {
	app := migratedApp(t)
	for _, key := range []string{"p:a", "p:b", "p:c", "q:a"} {
		if err := Raise(app, notice(key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := ResolveMissing(app, "p:", []string{"p:a"}); err != nil {
		t.Fatal(err)
	}
	for key, wantResolved := range map[string]bool{"p:a": false, "p:b": true, "p:c": true, "q:a": false} {
		if got := !find(t, app, key).GetDateTime("resolved").IsZero(); got != wantResolved {
			t.Errorf("%s resolved = %v, want %v", key, got, wantResolved)
		}
	}
}

// UT-129
func TestListRuleScopesNoticesToUser(t *testing.T) {
	app := migratedApp(t)
	alice := newUser(t, app, "alice@example.com")
	bob := newUser(t, app, "bob@example.com")
	global := notice("global")
	forAlice := notice("alice")
	forAlice.User = alice.Id
	for _, n := range []Notice{global, forAlice} {
		if err := Raise(app, n); err != nil {
			t.Fatal(err)
		}
	}

	collection, err := app.FindCollectionByNameOrId(CollectionName)
	if err != nil {
		t.Fatal(err)
	}
	records, err := app.FindAllRecords(CollectionName)
	if err != nil {
		t.Fatal(err)
	}
	visibleKeys := func(user *core.Record) []string {
		var keys []string
		for _, record := range records {
			info := &core.RequestInfo{Context: core.RequestInfoContextDefault, Auth: user}
			ok, err := app.CanAccessRecord(record, info, collection.ListRule)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				keys = append(keys, record.GetString("key"))
			}
		}
		slices.Sort(keys)
		return keys
	}
	if got := visibleKeys(alice); !slices.Equal(got, []string{"alice", "global"}) {
		t.Errorf("alice sees %v", got)
	}
	if got := visibleKeys(bob); !slices.Equal(got, []string{"global"}) {
		t.Errorf("bob sees %v", got)
	}
	if got := visibleKeys(nil); len(got) != 0 {
		t.Errorf("guest sees %v", got)
	}
}

func TestCleanupDeletesOldResolvedAndInfoNotices(t *testing.T) {
	app := migratedApp(t)
	old := types.NowDateTime().Add(-31 * 24 * time.Hour)
	for _, n := range []Notice{notice("resolved-old"), notice("info-old"), notice("resolved-new"), notice("keep")} {
		if n.Key == "info-old" {
			n.Severity = SeverityInfo
		}
		if err := Raise(app, n); err != nil {
			t.Fatal(err)
		}
	}
	for key, field := range map[string]string{"resolved-old": "resolved", "info-old": "lastSeen"} {
		record := find(t, app, key)
		record.Set(field, old)
		if err := app.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := Resolve(app, "resolved-new"); err != nil {
		t.Fatal(err)
	}
	if err := Cleanup(app, time.Now()); err != nil {
		t.Fatal(err)
	}
	records, _ := app.FindAllRecords(CollectionName)
	var keys []string
	for _, record := range records {
		keys = append(keys, record.GetString("key"))
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"keep", "resolved-new"}) {
		t.Errorf("remaining = %v", keys)
	}
}
