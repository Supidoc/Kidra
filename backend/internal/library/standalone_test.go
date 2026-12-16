package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/gitrepo"
	"kidra/internal/library/modelsource"
)

type noRenderer struct{}

func (noRenderer) Available() bool { return false }
func (noRenderer) RenderSymbol(context.Context, string, string) ([]byte, error) {
	return nil, os.ErrInvalid
}
func (noRenderer) RenderFootprint(context.Context, string, string) ([]byte, error) {
	return nil, os.ErrInvalid
}

func availableSymbols(t *testing.T, app core.App) map[string]bool {
	t.Helper()
	records, err := app.FindRecordsByFilter("symbols", "available = true", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, record := range records {
		names[record.GetString("name")] = true
	}
	return names
}

// In standalone mode the sync parses the working tree in place, re-parses after an edit
// and leaves the repository as it found it.
func TestStandaloneSyncWatchesTheWorkingTree(t *testing.T) {
	repo := libraryRepo(t)
	// Uncommitted work of the member that Kidra must leave alone.
	writeRepoFile(t, filepath.Join(repo, "notes.txt"), []byte("untracked"))
	app := migratedApp(t)
	manager, err := gitrepo.NewStandalone(repo, "")
	if err != nil {
		t.Fatal(err)
	}
	librarySync := NewSync(app, manager, noRenderer{}, modelsource.Resolver{ModelDir: "3dmodels"})

	if !librarySync.Run(true) {
		t.Fatal("Run skipped")
	}
	got := availableSymbols(t, app)
	if !got["LM2904"] || !got["LM358"] {
		t.Fatalf("symbols after the first parse: %v", got)
	}

	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		librarySync.Watch(10*time.Millisecond, stop)
		close(done)
	}()
	defer func() { close(stop); <-done }() // before the app is closed

	writeRepoFile(t, filepath.Join(repo, "symbols", "Dir.kicad_symdir", "NEW.kicad_sym"),
		[]byte("(kicad_symbol_lib (version 20251024)\n\t(symbol \"NEW\" (extends \"LM2904\"))\n)\n"))
	statusBefore := runGit(t, repo, "status", "--porcelain", "--ignored")
	headBefore := runGit(t, repo, "rev-parse", "HEAD")

	deadline := time.Now().Add(5 * time.Second)
	for !availableSymbols(t, app)["NEW"] {
		if time.Now().After(deadline) {
			t.Fatal("the watcher did not re-parse the new symbol")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if got := runGit(t, repo, "status", "--porcelain", "--ignored"); got != statusBefore {
		t.Errorf("status changed:\n%s\nwant\n%s", got, statusBefore)
	}
	if got := runGit(t, repo, "rev-parse", "HEAD"); got != headBefore {
		t.Errorf("HEAD moved to %s", got)
	}
}
