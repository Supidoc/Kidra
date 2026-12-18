package kicadapi

import (
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/plugins/jsvm"
	"github.com/pocketbase/pocketbase/tests"
	"github.com/pocketbase/pocketbase/tools/filesystem"
)

// fileFixture is a migrated data dir with attachments, parts and users, cloned by each
// API scenario (tests.NewTestAppWithConfig copies the data dir).
type fileFixture struct {
	dir string
	// datasheet is the primary datasheet of a part; spare a datasheet no part uses;
	// model a private 3D model linked to a part as an attachment.
	datasheet, spare, model *core.Record
	// adminFileToken / userFileToken are file tokens of an admin and of a plain user;
	// adminAuthToken is the admin's auth token.
	adminFileToken, userFileToken, adminAuthToken string
}

var (
	fixtureOnce sync.Once
	fixture     fileFixture
	fixtureErr  error
)

const datasheetContent = "%PDF-1.4 datasheet"

func loadFixture(t *testing.T) fileFixture {
	t.Helper()
	fixtureOnce.Do(func() { fixture, fixtureErr = buildFixture() })
	if fixtureErr != nil {
		t.Fatal(fixtureErr)
	}
	return fixture
}

func buildFixture() (fileFixture, error) {
	var fx fileFixture
	dir, err := os.MkdirTemp("", "kidra-kicadapi-files")
	if err != nil {
		return fx, err
	}
	fx.dir = dir
	core.AppMigrations = core.MigrationsList{}
	app := core.NewBaseApp(core.BaseAppConfig{DataDir: dir})
	defer app.ResetBootstrapState()
	if err := jsvm.Register(app, jsvm.Config{MigrationsDir: filepath.Join("..", "..", "pb_migrations"), HooksFilesPattern: `^$`}); err != nil {
		return fx, err
	}
	if err := app.Bootstrap(); err != nil {
		return fx, err
	}
	if err := app.RunAllMigrations(); err != nil {
		return fx, err
	}

	attachment := func(name, kind, content string) (*core.Record, error) {
		collection, err := app.FindCollectionByNameOrId("attachments")
		if err != nil {
			return nil, err
		}
		file, err := filesystem.NewFileFromBytes([]byte(content), name)
		if err != nil {
			return nil, err
		}
		record := core.NewRecord(collection)
		record.Set("name", name)
		record.Set("kind", kind)
		record.Set("file", file)
		return record, app.Save(record)
	}
	if fx.datasheet, err = attachment("lm358.pdf", "datasheet", datasheetContent); err != nil {
		return fx, err
	}
	if fx.spare, err = attachment("spare.pdf", "datasheet", "%PDF-1.4 spare"); err != nil {
		return fx, err
	}
	if fx.model, err = attachment("licensed.step", "3d-model", "ISO-10303-21; licensed"); err != nil {
		return fx, err
	}

	parts, err := app.FindCollectionByNameOrId("parts")
	if err != nil {
		return fx, err
	}
	part := core.NewRecord(parts)
	part.Set("status", "Active")
	part.Set("valueRaw", "LM358")
	part.Set("datasheet", fx.datasheet.Id)
	part.Set("attachments", []string{fx.datasheet.Id, fx.model.Id})
	if err := app.SaveNoValidate(part); err != nil {
		return fx, err
	}
	// A 3D model wrongly set as a primary datasheet must still not be served.
	misuse := core.NewRecord(parts)
	misuse.Set("status", "Active")
	misuse.Set("valueRaw", "misuse")
	misuse.Set("datasheet", fx.model.Id)
	if err := app.SaveNoValidate(misuse); err != nil {
		return fx, err
	}

	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		return fx, err
	}
	user := func(email string, roles []string) (*core.Record, error) {
		record := core.NewRecord(users)
		record.SetEmail(email)
		record.SetPassword("test-password-123")
		record.Set("roles", roles)
		return record, app.Save(record)
	}
	admin, err := user("admin@example.com", []string{"admin"})
	if err != nil {
		return fx, err
	}
	if fx.adminFileToken, err = admin.NewFileToken(); err != nil {
		return fx, err
	}
	if fx.adminAuthToken, err = admin.NewAuthToken(); err != nil {
		return fx, err
	}
	plain, err := user("user@example.com", []string{"user"})
	if err != nil {
		return fx, err
	}
	if fx.userFileToken, err = plain.NewFileToken(); err != nil {
		return fx, err
	}
	return fx, nil
}

func TestMain(m *testing.M) {
	code := m.Run()
	if fixture.dir != "" {
		_ = os.RemoveAll(fixture.dir)
	}
	os.Exit(code)
}

func fixtureApp(fx fileFixture) func(t testing.TB) *tests.TestApp {
	return func(t testing.TB) *tests.TestApp {
		app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: fx.dir})
		if err != nil {
			t.Fatal(err)
		}
		Register(app)
		return app
	}
}

func filePath(record *core.Record) string {
	return "/api/files/attachments/" + record.Id + "/" + record.GetString("file")
}

// Attachment files are protected: without a file token (or with one of a user the viewRule
// refuses) PocketBase answers 404; an admin's file token gets the file.
func TestAttachmentFilesNeedFileToken(t *testing.T) {
	fx := loadFixture(t)
	scenarios := []tests.ApiScenario{
		{
			Name:            "datasheet without token",
			Method:          http.MethodGet,
			URL:             filePath(fx.datasheet),
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "private model without token",
			Method:          http.MethodGet,
			URL:             filePath(fx.model),
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "private model with an auth header but no file token",
			Method:          http.MethodGet,
			URL:             filePath(fx.model),
			Headers:         map[string]string{"Authorization": fx.adminAuthToken},
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "private model with a bogus token",
			Method:          http.MethodGet,
			URL:             filePath(fx.model) + "?token=bogus",
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "private model with a non-admin file token",
			Method:          http.MethodGet,
			URL:             filePath(fx.model) + "?token=" + fx.userFileToken,
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "private model with an admin file token",
			Method:          http.MethodGet,
			URL:             filePath(fx.model) + "?token=" + fx.adminFileToken,
			ExpectedStatus:  http.StatusOK,
			ExpectedContent: []string{"ISO-10303-21; licensed"},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "datasheet with an admin file token",
			Method:          http.MethodGet,
			URL:             filePath(fx.datasheet) + "?token=" + fx.adminFileToken,
			ExpectedStatus:  http.StatusOK,
			ExpectedContent: []string{datasheetContent},
			TestAppFactory:  fixtureApp(fx),
		},
	}
	for _, scenario := range scenarios {
		scenario.Test(t)
	}
}

// KiCad opens the Datasheet field without a login: the part's datasheet link goes through
// the KiCad API's datasheet route, which serves only primary datasheets.
func TestDatasheetLinkResolvesWithoutLogin(t *testing.T) {
	fx := loadFixture(t)
	app, err := tests.NewTestAppWithConfig(core.BaseAppConfig{DataDir: fx.dir})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	handler := serve(t, app)

	part, err := app.FindFirstRecordByData("parts", "datasheet", fx.datasheet.Id)
	if err != nil {
		t.Fatal(err)
	}
	var one decoded
	get(t, handler, "/kicad-api/v1/parts/"+part.Id+".json", &one)
	link := one.Fields["Datasheet"].Value
	want := "http://example.com/kicad-api/v1/datasheets/" + fx.datasheet.Id + "/" + fx.datasheet.GetString("file")
	if link != want {
		t.Fatalf("Datasheet = %q, want %q", link, want)
	}

	scenarios := []tests.ApiScenario{
		{
			Name:            "primary datasheet",
			Method:          http.MethodGet,
			URL:             "/kicad-api/v1/datasheets/" + fx.datasheet.Id + "/" + fx.datasheet.GetString("file"),
			ExpectedStatus:  http.StatusOK,
			ExpectedContent: []string{datasheetContent},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "wrong file name",
			Method:          http.MethodGet,
			URL:             "/kicad-api/v1/datasheets/" + fx.datasheet.Id + "/other.pdf",
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "datasheet no part uses",
			Method:          http.MethodGet,
			URL:             "/kicad-api/v1/datasheets/" + fx.spare.Id + "/" + fx.spare.GetString("file"),
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "private 3D model set as a part's datasheet",
			Method:          http.MethodGet,
			URL:             "/kicad-api/v1/datasheets/" + fx.model.Id + "/" + fx.model.GetString("file"),
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
		{
			Name:            "unknown attachment",
			Method:          http.MethodGet,
			URL:             "/kicad-api/v1/datasheets/missing/x.pdf",
			ExpectedStatus:  http.StatusNotFound,
			ExpectedContent: []string{`"status":404`},
			TestAppFactory:  fixtureApp(fx),
		},
	}
	for _, scenario := range scenarios {
		scenario.Test(t)
	}
}
