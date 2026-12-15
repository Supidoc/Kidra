package library

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/gitrepo"
	"kidra/internal/kicad/symlib"
)

// parseSymbolLibraries reads symbols/*.kicad_sym from the repository worktree and
// syncs the symbolLibraries/symbols collections. It returns the render jobs for
// symbols whose preview is missing or out of date (only when rendering is available).
func parseSymbolLibraries(manager *gitrepo.Manager, app core.App, renderAvailable bool) ([]renderJob, error) {
	symbolLibraries, err := readSymbolLibraries(manager)
	if err != nil {
		return nil, err
	}
	return updateSymbolLibrariesInDatabase(app, symbolLibraries, renderAvailable)
}

func readSymbolLibraries(manager *gitrepo.Manager) ([]*symlib.Library, error) {
	manager.RLock()
	defer manager.RUnlock()

	repoFS := os.DirFS(manager.RepoPath())
	entries, err := fs.ReadDir(repoFS, "symbols")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read symbols directory: %w", err)
	}

	symbolLibraries := make([]*symlib.Library, 0)
	for _, entry := range entries {
		if entry.IsDir() || path.Ext(entry.Name()) != ".kicad_sym" {
			continue
		}
		content, err := fs.ReadFile(repoFS, path.Join("symbols", entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read symbol library file %q: %w", entry.Name(), err)
		}
		symbolLibrary, err := symlib.Parse(entry.Name(), content)
		if err != nil {
			return nil, fmt.Errorf("parse symbol library: %w", err)
		}
		symbolLibraries = append(symbolLibraries, symbolLibrary)
	}
	return symbolLibraries, nil
}

func updateSymbolLibrariesInDatabase(app core.App, symbolLibraries []*symlib.Library, renderAvailable bool) ([]renderJob, error) {
	libraryCollection, err := app.FindCollectionByNameOrId("symbolLibraries")
	if err != nil {
		return nil, fmt.Errorf("find symbol_libraries collection: %w", err)
	}

	libraryRecords, err := app.FindAllRecords("symbolLibraries")
	if err != nil {
		return nil, fmt.Errorf("find symbol library records: %w", err)
	}

	// Mark all existing symbol libraries as unavailable if they are not in the new list
	for _, record := range libraryRecords {
		if slices.ContainsFunc(symbolLibraries, func(lib *symlib.Library) bool {
			return lib.Name == record.GetString("name")
		}) {
			continue
		}
		if !record.GetBool("available") {
			continue
		}
		record.Set("available", false)
		if err := app.Save(record); err != nil {
			return nil, fmt.Errorf("mark symbol library %q unavailable: %w", record.GetString("name"), err)
		}
	}

	// Add new libraries and set existing ones as available
	for _, library := range symbolLibraries {
		record, err := app.FindFirstRecordByData("symbolLibraries", "name", library.Name)
		if errors.Is(err, sql.ErrNoRows) {
			record = core.NewRecord(libraryCollection)
			record.Set("name", library.Name)
			record.Set("available", true)

			if err := app.Save(record); err != nil {
				return nil, fmt.Errorf("save symbol library %q: %w", library.Name, err)
			}
		} else if err != nil {
			return nil, fmt.Errorf("find symbol library %q: %w", library.Name, err)
		} else if !record.GetBool("available") {
			record.Set("available", true)
			if err := app.Save(record); err != nil {
				return nil, fmt.Errorf("save symbol library %q: %w", library.Name, err)
			}
		}
	}

	libraryRecords, err = app.FindAllRecords("symbolLibraries")
	if err != nil {
		return nil, fmt.Errorf("find symbol library records: %w", err)
	}

	var jobs []renderJob
	for _, record := range libraryRecords {
		if !record.GetBool("available") {
			if err := setSymbolsUnavailableForLibrary(app, record); err != nil {
				return nil, fmt.Errorf("set symbols unavailable for library %q: %w", record.GetString("name"), err)
			}
			continue
		}
		symbolLibraryIndex := slices.IndexFunc(symbolLibraries, func(lib *symlib.Library) bool {
			return lib.Name == record.GetString("name")
		})
		if symbolLibraryIndex >= 0 {
			symbolLibrary := symbolLibraries[symbolLibraryIndex]
			libraryJobs, err := createAndUpdateSymbolsForLibrary(app, symbolLibrary, record, renderAvailable)
			if err != nil {
				return nil, fmt.Errorf("create and update symbols for library %q: %w", record.GetString("name"), err)
			}
			jobs = append(jobs, libraryJobs...)
		}
	}

	return jobs, nil
}

func createAndUpdateSymbolsForLibrary(app core.App, library *symlib.Library, symbolLibrary *core.Record, renderAvailable bool) ([]renderJob, error) {
	records, err := app.FindRecordsByFilter("symbols", "library = {:libraryId}", "", 0, 0, dbx.Params{"libraryId": symbolLibrary.Id})
	if err != nil {
		return nil, fmt.Errorf("find symbol records: %w", err)
	}
	collection, err := app.FindCollectionByNameOrId("symbols")
	if err != nil {
		return nil, fmt.Errorf("find symbols collection: %w", err)
	}

	var jobs []renderJob
	for _, symbol := range library.Symbols {
		index := slices.IndexFunc(records, func(record *core.Record) bool {
			return record.GetString("name") == symbol.Name
		})
		var record *core.Record
		changed := false
		if index >= 0 {
			record = records[index]
		} else {
			record = core.NewRecord(collection)
			record.Set("name", symbol.Name)
			record.Set("library", symbolLibrary.Id)
			changed = true
		}
		if !record.GetBool("available") {
			record.Set("available", true)
			changed = true
		}
		if record.GetInt("pinCount") != symbol.PinCount {
			record.Set("pinCount", symbol.PinCount)
			changed = true
		}
		if record.GetString("canonicalHash") != symbol.CanonicalHash {
			record.Set("canonicalHash", symbol.CanonicalHash)
			changed = true
		}
		if applySourceHash(record, symbol.Hash, renderAvailable) {
			changed = true
		}
		if changed {
			if err := app.Save(record); err != nil {
				return nil, fmt.Errorf("save symbol %q: %w", symbol.Name, err)
			}
		}
		if renderAvailable && needsRender(record, symbol.Hash) {
			jobs = append(jobs, renderJob{
				kind:     renderKindSymbol,
				recordId: record.Id,
				input:    path.Join("symbols", library.FileName),
				name:     symbol.Name,
				hash:     symbol.Hash,
			})
		}
	}

	// Mark symbols that are no longer present in the library as unavailable
	for _, record := range records {
		index := slices.IndexFunc(library.Symbols, func(symbol symlib.Symbol) bool {
			return symbol.Name == record.GetString("name")
		})
		if index < 0 && record.GetBool("available") {
			record.Set("available", false)
			if err := app.Save(record); err != nil {
				return nil, fmt.Errorf("update symbol %q: %w", record.GetString("name"), err)
			}
		}
	}
	return jobs, nil
}

func setSymbolsUnavailableForLibrary(app core.App, symbolLibrary *core.Record) error {
	records, err := app.FindRecordsByFilter("symbols", "library = {:libraryId} && available = true", "", 0, 0, dbx.Params{"libraryId": symbolLibrary.Id})
	if err != nil {
		return fmt.Errorf("find symbol records: %w", err)
	}

	for _, record := range records {
		record.Set("available", false)
		if err := app.Save(record); err != nil {
			return fmt.Errorf("update symbol %q: %w", record.GetString("name"), err)
		}
	}
	return nil
}
