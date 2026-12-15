package library

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/gitrepo"
	"kidra/internal/kicad/symlib"
)

// parseSymbolLibraries reads the symbol libraries in symbols/ (*.kicad_sym files and
// *.kicad_symdir directories) from the repository worktree and syncs the
// symbolLibraries/symbols collections. It returns the render jobs for symbols whose
// preview is missing or out of date (only when rendering is available).
//
// Libraries that fail to parse or duplicate another one are skipped and reported in report;
// the database keeps what it knows about a library that failed to parse.
func parseSymbolLibraries(manager *gitrepo.Manager, app core.App, renderAvailable bool, report *parseReport) ([]renderJob, error) {
	manager.RLock()
	symbolLibraries, issues, err := readSymbolLibraries(os.DirFS(manager.RepoPath()))
	manager.RUnlock()
	if err != nil {
		return nil, err
	}
	for _, duplicate := range issues.duplicates {
		app.Logger().Warn("symbol library skipped: another library has the same name", "path", path.Join("symbols", duplicate))
	}
	report.addIssues(issues)
	return updateSymbolLibrariesInDatabase(app, symbolLibraries, issues.failedNames(), renderAvailable, &report.symbols)
}

// readSymbolLibraries parses symbols/ of a repository. KiCad names a library after its
// file or directory without the extension; when a .kicad_sym and a .kicad_symdir share a
// name, the first in name order (the .kicad_sym) is used and the other is returned in
// issues.duplicates. A library that can't be read or parsed is skipped and recorded in
// issues.failures; only an unreadable symbols/ directory is an error.
func readSymbolLibraries(repoFS fs.FS) (libraries []*symlib.Library, issues readIssues, err error) {
	entries, err := fs.ReadDir(repoFS, "symbols")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, issues, nil
		}
		return nil, issues, fmt.Errorf("read symbols directory: %w", err)
	}

	names := map[string]bool{}
	for _, entry := range entries {
		var library *symlib.Library
		var libraryErr error
		switch {
		case !entry.IsDir() && path.Ext(entry.Name()) == ".kicad_sym":
			var content []byte
			content, libraryErr = fs.ReadFile(repoFS, path.Join("symbols", entry.Name()))
			if libraryErr != nil {
				libraryErr = fmt.Errorf("read symbol library file %q: %w", entry.Name(), libraryErr)
				break
			}
			library, libraryErr = symlib.Parse(entry.Name(), content)
			if libraryErr != nil {
				libraryErr = fmt.Errorf("parse symbol library: %w", libraryErr)
			}
		case entry.IsDir() && path.Ext(entry.Name()) == ".kicad_symdir":
			library, libraryErr = readSymbolDir(repoFS, entry.Name())
		default:
			continue
		}
		if libraryErr != nil {
			issues.failures = append(issues.failures, parseFailure{
				path: path.Join("symbols", entry.Name()),
				name: strings.TrimSuffix(entry.Name(), path.Ext(entry.Name())),
				err:  libraryErr,
			})
			continue
		}
		if names[library.Name] {
			issues.duplicates = append(issues.duplicates, entry.Name())
			continue
		}
		names[library.Name] = true
		libraries = append(libraries, library)
	}
	return libraries, issues, nil
}

// readSymbolDir parses symbols/<dirName>, a .kicad_symdir with one .kicad_sym per symbol.
func readSymbolDir(repoFS fs.FS, dirName string) (*symlib.Library, error) {
	dir := path.Join("symbols", dirName)
	entries, err := fs.ReadDir(repoFS, dir)
	if err != nil {
		return nil, fmt.Errorf("read symbol library directory %q: %w", dirName, err)
	}
	var files []symlib.File
	for _, entry := range entries {
		if entry.IsDir() || path.Ext(entry.Name()) != ".kicad_sym" {
			continue
		}
		content, err := fs.ReadFile(repoFS, path.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read symbol file %q: %w", path.Join(dirName, entry.Name()), err)
		}
		files = append(files, symlib.File{Name: entry.Name(), Content: content})
	}
	library, err := symlib.ParseDir(dirName, files)
	if err != nil {
		return nil, fmt.Errorf("parse symbol library: %w", err)
	}
	return library, nil
}

// updateSymbolLibrariesInDatabase syncs the parsed libraries into the database. Libraries
// named in keep failed to parse; they are left as they are. Changes are added to changes.
func updateSymbolLibrariesInDatabase(app core.App, symbolLibraries []*symlib.Library, keep []string, renderAvailable bool, changes *changeList) ([]renderJob, error) {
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
		}) || slices.Contains(keep, record.GetString("name")) {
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
		if slices.Contains(keep, record.GetString("name")) {
			continue
		}
		if !record.GetBool("available") {
			removed, err := setSymbolsUnavailableForLibrary(app, record)
			if err != nil {
				return nil, fmt.Errorf("set symbols unavailable for library %q: %w", record.GetString("name"), err)
			}
			changes.merge(removed)
			continue
		}
		symbolLibraryIndex := slices.IndexFunc(symbolLibraries, func(lib *symlib.Library) bool {
			return lib.Name == record.GetString("name")
		})
		if symbolLibraryIndex >= 0 {
			symbolLibrary := symbolLibraries[symbolLibraryIndex]
			libraryJobs, libraryChanges, err := createAndUpdateSymbolsForLibrary(app, symbolLibrary, record, renderAvailable)
			if err != nil {
				return nil, fmt.Errorf("create and update symbols for library %q: %w", record.GetString("name"), err)
			}
			changes.merge(libraryChanges)
			jobs = append(jobs, libraryJobs...)
		}
	}

	return jobs, nil
}

func createAndUpdateSymbolsForLibrary(app core.App, library *symlib.Library, symbolLibrary *core.Record, renderAvailable bool) ([]renderJob, changeList, error) {
	records, err := app.FindRecordsByFilter("symbols", "library = {:libraryId}", "", 0, 0, dbx.Params{"libraryId": symbolLibrary.Id})
	if err != nil {
		return nil, changeList{}, fmt.Errorf("find symbol records: %w", err)
	}
	collection, err := app.FindCollectionByNameOrId("symbols")
	if err != nil {
		return nil, changeList{}, fmt.Errorf("find symbols collection: %w", err)
	}

	// Compare with the stored state before the loop below overwrites it.
	parsed := make([]element, len(library.Symbols))
	for i, symbol := range library.Symbols {
		parsed[i] = element{Name: symbol.Name, CanonicalHash: symbol.CanonicalHash}
	}
	changes := diffElements(symbolLibrary.GetString("name"), records, parsed)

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
				return nil, changeList{}, fmt.Errorf("save symbol %q: %w", symbol.Name, err)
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
				return nil, changeList{}, fmt.Errorf("update symbol %q: %w", record.GetString("name"), err)
			}
		}
	}
	return jobs, changes, nil
}

// setSymbolsUnavailableForLibrary marks the library's symbols unavailable and returns the
// ones that were available as removed.
func setSymbolsUnavailableForLibrary(app core.App, symbolLibrary *core.Record) (changeList, error) {
	records, err := app.FindRecordsByFilter("symbols", "library = {:libraryId} && available = true", "", 0, 0, dbx.Params{"libraryId": symbolLibrary.Id})
	if err != nil {
		return changeList{}, fmt.Errorf("find symbol records: %w", err)
	}

	for _, record := range records {
		record.Set("available", false)
		if err := app.Save(record); err != nil {
			return changeList{}, fmt.Errorf("update symbol %q: %w", record.GetString("name"), err)
		}
	}
	return diffElements(symbolLibrary.GetString("name"), records, nil), nil
}
