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
	"kidra/internal/kicad/fplib"
)

// parseFootprintLibraries reads footprints/*.pretty from the repository worktree and
// syncs the footprintLibraries/footprints collections. It returns the render jobs for
// footprints whose preview is missing or out of date (only when rendering is available).
//
// A library that fails to parse is skipped and reported in report; the database keeps what
// it knows about it.
func parseFootprintLibraries(manager *gitrepo.Manager, app core.App, renderAvailable bool, report *parseReport) ([]renderJob, error) {
	libraries, failures, err := readFootprintLibraries(manager)
	if err != nil {
		return nil, err
	}
	issues := readIssues{failures: failures}
	report.addIssues(issues)
	for _, library := range libraries {
		for _, footprint := range library.Footprints {
			if footprint.Legacy {
				if report.legacy == nil {
					report.legacy = map[string][]string{}
				}
				dir := path.Join("footprints", library.DirName)
				report.legacy[dir] = append(report.legacy[dir], footprint.Name)
			}
		}
	}
	return updateFootprintLibrariesInDatabase(app, libraries, issues.failedNames(), renderAvailable, &report.footprints)
}

func readFootprintLibraries(manager *gitrepo.Manager) ([]*fplib.Library, []parseFailure, error) {
	manager.RLock()
	defer manager.RUnlock()

	repoFS := os.DirFS(manager.RepoPath())
	entries, err := fs.ReadDir(repoFS, "footprints")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("read footprints directory: %w", err)
	}

	libraries := make([]*fplib.Library, 0)
	var failures []parseFailure
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		library, err := fplib.ParseLibrary(repoFS, entry.Name())
		if err != nil {
			failures = append(failures, parseFailure{
				path: path.Join("footprints", entry.Name()),
				name: strings.TrimSuffix(entry.Name(), ".pretty"),
				err:  fmt.Errorf("parse footprint library: %w", err),
			})
			continue
		}
		libraries = append(libraries, library)
	}
	return libraries, failures, nil
}

// updateFootprintLibrariesInDatabase syncs the parsed libraries into the database. Libraries
// named in keep failed to parse; they are left as they are. Changes are added to changes.
func updateFootprintLibrariesInDatabase(app core.App, footprintLibraries []*fplib.Library, keep []string, renderAvailable bool, changes *changeList) ([]renderJob, error) {
	libraryCollection, err := app.FindCollectionByNameOrId("footprintLibraries")
	if err != nil {
		return nil, fmt.Errorf("find footprint_libraries collection: %w", err)
	}

	libraryRecords, err := app.FindAllRecords("footprintLibraries")
	if err != nil {
		return nil, fmt.Errorf("find footprint library records: %w", err)
	}

	// Mark all existing footprint libraries as unavailable if they are not in the new list
	for _, record := range libraryRecords {
		if slices.ContainsFunc(footprintLibraries, func(lib *fplib.Library) bool {
			return lib.Name == record.GetString("name")
		}) || slices.Contains(keep, record.GetString("name")) {
			continue
		}
		if !record.GetBool("available") {
			continue
		}
		record.Set("available", false)
		if err := app.Save(record); err != nil {
			return nil, fmt.Errorf("mark footprint library %q unavailable: %w", record.GetString("name"), err)
		}
	}

	// Add new libraries and set existing ones as available
	for _, library := range footprintLibraries {
		record, err := app.FindFirstRecordByData("footprintLibraries", "name", library.Name)
		if errors.Is(err, sql.ErrNoRows) {
			record = core.NewRecord(libraryCollection)
			record.Set("name", library.Name)
			record.Set("available", true)

			if err := app.Save(record); err != nil {
				return nil, fmt.Errorf("save footprint library %q: %w", library.Name, err)
			}
		} else if err != nil {
			return nil, fmt.Errorf("find footprint library %q: %w", library.Name, err)
		} else if !record.GetBool("available") {
			record.Set("available", true)
			if err := app.Save(record); err != nil {
				return nil, fmt.Errorf("save footprint library %q: %w", library.Name, err)
			}
		}
	}

	libraryRecords, err = app.FindAllRecords("footprintLibraries")
	if err != nil {
		return nil, fmt.Errorf("find footprint library records: %w", err)
	}

	var jobs []renderJob
	for _, record := range libraryRecords {
		if slices.Contains(keep, record.GetString("name")) {
			continue
		}
		if !record.GetBool("available") {
			removed, err := setFootprintsUnavailableForLibrary(app, record)
			if err != nil {
				return nil, fmt.Errorf("set footprints unavailable for library %q: %w", record.GetString("name"), err)
			}
			changes.merge(removed)
			continue
		}
		footprintLibraryIndex := slices.IndexFunc(footprintLibraries, func(lib *fplib.Library) bool {
			return lib.Name == record.GetString("name")
		})
		if footprintLibraryIndex >= 0 {
			footprintLibrary := footprintLibraries[footprintLibraryIndex]
			libraryJobs, libraryChanges, err := createAndUpdateFootprintsForLibrary(app, footprintLibrary, record, renderAvailable)
			if err != nil {
				return nil, fmt.Errorf("create and update footprints for library %q: %w", record.GetString("name"), err)
			}
			changes.merge(libraryChanges)
			jobs = append(jobs, libraryJobs...)
		}
	}

	return jobs, nil
}

func createAndUpdateFootprintsForLibrary(app core.App, library *fplib.Library, footprintLibrary *core.Record, renderAvailable bool) ([]renderJob, changeList, error) {
	records, err := app.FindRecordsByFilter("footprints", "library = {:libraryId}", "", 0, 0, dbx.Params{"libraryId": footprintLibrary.Id})
	if err != nil {
		return nil, changeList{}, fmt.Errorf("find footprint records: %w", err)
	}
	collection, err := app.FindCollectionByNameOrId("footprints")
	if err != nil {
		return nil, changeList{}, fmt.Errorf("find footprint collection: %w", err)
	}

	// Compare with the stored state before the loop below overwrites it.
	parsed := make([]element, len(library.Footprints))
	for i, footprint := range library.Footprints {
		parsed[i] = element{Name: footprint.Name, CanonicalHash: footprint.CanonicalHash}
	}
	changes := diffElements(footprintLibrary.GetString("name"), records, parsed)

	var jobs []renderJob
	for _, footprint := range library.Footprints {
		index := slices.IndexFunc(records, func(record *core.Record) bool {
			return record.GetString("name") == footprint.Name
		})
		var record *core.Record
		changed := false
		if index >= 0 {
			record = records[index]
		} else {
			record = core.NewRecord(collection)
			record.Set("name", footprint.Name)
			record.Set("library", footprintLibrary.Id)
			changed = true
		}
		if !record.GetBool("available") {
			record.Set("available", true)
			changed = true
		}
		if record.GetInt("padCount") != footprint.PadCount {
			record.Set("padCount", footprint.PadCount)
			changed = true
		}
		if record.GetString("model3d") != footprint.Model3D {
			record.Set("model3d", footprint.Model3D)
			changed = true
		}
		if record.GetString("canonicalHash") != footprint.CanonicalHash {
			record.Set("canonicalHash", footprint.CanonicalHash)
			changed = true
		}
		if applySourceHash(record, footprint.Hash, renderAvailable) {
			changed = true
		}
		if changed {
			if err := app.Save(record); err != nil {
				return nil, changeList{}, fmt.Errorf("save footprint %q: %w", footprint.Name, err)
			}
		}
		if renderAvailable && needsRender(record, footprint.Hash) {
			jobs = append(jobs, renderJob{
				kind:     renderKindFootprint,
				recordId: record.Id,
				input:    path.Join("footprints", library.DirName),
				name:     footprint.FileStem,
				hash:     footprint.Hash,
			})
		}
	}

	// Mark footprints that are no longer present in the library as unavailable
	for _, record := range records {
		index := slices.IndexFunc(library.Footprints, func(footprint fplib.Footprint) bool {
			return footprint.Name == record.GetString("name")
		})
		if index < 0 && record.GetBool("available") {
			record.Set("available", false)
			if err := app.Save(record); err != nil {
				return nil, changeList{}, fmt.Errorf("update footprint %q: %w", record.GetString("name"), err)
			}
		}
	}
	return jobs, changes, nil
}

// setFootprintsUnavailableForLibrary marks the library's footprints unavailable and returns
// the ones that were available as removed.
func setFootprintsUnavailableForLibrary(app core.App, footprintLibrary *core.Record) (changeList, error) {
	records, err := app.FindRecordsByFilter("footprints", "library = {:libraryId} && available = true", "", 0, 0, dbx.Params{"libraryId": footprintLibrary.Id})
	if err != nil {
		return changeList{}, fmt.Errorf("find footprint records: %w", err)
	}

	for _, record := range records {
		record.Set("available", false)
		if err := app.Save(record); err != nil {
			return changeList{}, fmt.Errorf("update footprint %q: %w", record.GetString("name"), err)
		}
	}
	return diffElements(footprintLibrary.GetString("name"), records, nil), nil
}
