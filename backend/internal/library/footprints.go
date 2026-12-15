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
	"kidra/internal/kicad/fplib"
)

// parseFootprintLibraries reads footprints/*.pretty from the repository worktree and
// syncs the footprintLibraries/footprints collections. It returns the render jobs for
// footprints whose preview is missing or out of date (only when rendering is available).
func parseFootprintLibraries(manager *gitrepo.Manager, app core.App, renderAvailable bool) ([]renderJob, error) {
	libraries, err := readFootprintLibraries(manager)
	if err != nil {
		return nil, err
	}
	return updateFootprintLibrariesInDatabase(app, libraries, renderAvailable)
}

func readFootprintLibraries(manager *gitrepo.Manager) ([]*fplib.Library, error) {
	manager.RLock()
	defer manager.RUnlock()

	repoFS := os.DirFS(manager.RepoPath())
	entries, err := fs.ReadDir(repoFS, "footprints")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read footprints directory: %w", err)
	}

	libraries := make([]*fplib.Library, 0)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		library, err := fplib.ParseLibrary(repoFS, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("parse footprint library: %w", err)
		}
		libraries = append(libraries, library)
	}
	return libraries, nil
}

func updateFootprintLibrariesInDatabase(app core.App, footprintLibraries []*fplib.Library, renderAvailable bool) ([]renderJob, error) {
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
		}) {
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
		if !record.GetBool("available") {
			if err := setFootprintsUnavailableForLibrary(app, record); err != nil {
				return nil, fmt.Errorf("set footprints unavailable for library %q: %w", record.GetString("name"), err)
			}
			continue
		}
		footprintLibraryIndex := slices.IndexFunc(footprintLibraries, func(lib *fplib.Library) bool {
			return lib.Name == record.GetString("name")
		})
		if footprintLibraryIndex >= 0 {
			footprintLibrary := footprintLibraries[footprintLibraryIndex]
			libraryJobs, err := createAndUpdateFootprintsForLibrary(app, footprintLibrary, record, renderAvailable)
			if err != nil {
				return nil, fmt.Errorf("create and update footprints for library %q: %w", record.GetString("name"), err)
			}
			jobs = append(jobs, libraryJobs...)
		}
	}

	return jobs, nil
}

func createAndUpdateFootprintsForLibrary(app core.App, library *fplib.Library, footprintLibrary *core.Record, renderAvailable bool) ([]renderJob, error) {
	records, err := app.FindRecordsByFilter("footprints", "library = {:libraryId}", "", 0, 0, dbx.Params{"libraryId": footprintLibrary.Id})
	if err != nil {
		return nil, fmt.Errorf("find footprint records: %w", err)
	}
	collection, err := app.FindCollectionByNameOrId("footprints")
	if err != nil {
		return nil, fmt.Errorf("find footprint collection: %w", err)
	}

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
				return nil, fmt.Errorf("save footprint %q: %w", footprint.Name, err)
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
				return nil, fmt.Errorf("update footprint %q: %w", record.GetString("name"), err)
			}
		}
	}
	return jobs, nil
}

func setFootprintsUnavailableForLibrary(app core.App, footprintLibrary *core.Record) error {
	records, err := app.FindRecordsByFilter("footprints", "library = {:libraryId} && available = true", "", 0, 0, dbx.Params{"libraryId": footprintLibrary.Id})
	if err != nil {
		return fmt.Errorf("find footprint records: %w", err)
	}

	for _, record := range records {
		record.Set("available", false)
		if err := app.Save(record); err != nil {
			return fmt.Errorf("update footprint %q: %w", record.GetString("name"), err)
		}
	}
	return nil
}
