package instance

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
	_ "github.com/pocketbase/pocketbase/migrations" // PocketBase's own system migrations
	"github.com/pocketbase/pocketbase/plugins/jsvm"
	"github.com/pocketbase/pocketbase/tests"

	"kidra/internal/collab/migrations"
	"kidra/internal/parts"
)

const jsMigrations = "../../../pb_migrations"

// clock is a settable test clock for Options.Now.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *clock { return &clock{t: time.Now()} }

// resetMigrations registers the JS migrations of app and the collaboration migrations in
// a fresh global list (jsvm registers in core.AppMigrations).
func resetMigrations(t *testing.T, app core.App) {
	t.Helper()
	core.AppMigrations = core.MigrationsList{}
	if err := jsvm.Register(app, jsvm.Config{MigrationsDir: filepath.Join(jsMigrations), HooksFilesPattern: `^$`}); err != nil {
		t.Fatal(err)
	}
	migrations.Register(&core.AppMigrations)
}

// newApp opens a fresh data dir with every migration, the part hooks (A5) and the
// instance hooks.
func newApp(t *testing.T, c *clock) *pocketbase.PocketBase {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	resetMigrations(t, app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatalf("migrations: %v", err)
	}
	parts.RegisterHooks(app)
	Register(app, Options{Now: c.Now})
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	return app
}

var (
	templateOnce sync.Once
	templateDir  string
	templateErr  error
)

// apiApp is a PocketBase test app (HTTP through tests.ApiScenario) on a copy of a
// migrated data dir, with the instance hooks.
func apiApp(t *testing.T, c *clock) *tests.TestApp {
	t.Helper()
	templateOnce.Do(func() {
		templateDir, templateErr = os.MkdirTemp("", "kidra-instance-test")
		if templateErr != nil {
			return
		}
		base := core.NewBaseApp(core.BaseAppConfig{DataDir: templateDir})
		resetMigrations(t, base)
		if templateErr = base.Bootstrap(); templateErr != nil {
			return
		}
		templateErr = base.RunAllMigrations()
		_ = base.ResetBootstrapState()
	})
	if templateErr != nil {
		t.Fatal(templateErr)
	}
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: templateDir})
	if err != nil {
		t.Fatal(err)
	}
	Register(app, Options{Now: c.Now})
	t.Cleanup(app.Cleanup)
	return app
}

func TestMain(m *testing.M) {
	code := m.Run()
	if templateDir != "" {
		_ = os.RemoveAll(templateDir)
	}
	os.Exit(code)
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

// user creates a member and returns it with an auth token.
func user(t *testing.T, app core.App, email string) (*core.Record, string) {
	t.Helper()
	c, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(c)
	r.SetEmail(email)
	r.SetPassword("password123456")
	if err := app.Save(r); err != nil {
		t.Fatalf("user: %v", err)
	}
	token, err := r.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	return r, token
}

// request runs one HTTP request against app and checks the status.
type request struct {
	name, method, url, body, token string
	status                         int
	contains                       []string
}

func (r request) run(t *testing.T, app *tests.TestApp) {
	t.Helper()
	s := tests.ApiScenario{
		Name:                  r.name,
		Method:                r.method,
		URL:                   r.url,
		Headers:               map[string]string{"Authorization": r.token},
		ExpectedStatus:        r.status,
		ExpectedContent:       r.contains,
		TestAppFactory:        func(testing.TB) *tests.TestApp { return app },
		DisableTestAppCleanup: true,
	}
	if r.body != "" {
		s.Body = strings.NewReader(r.body)
	}
	if len(s.ExpectedContent) == 0 {
		s.NotExpectedContent = []string{"\x00never"}
	}
	s.Test(t)
}
