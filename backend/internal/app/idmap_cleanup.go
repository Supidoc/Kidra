package app

import (
	"github.com/pocketbase/pocketbase/core"
)

// idMapTable is written by the migration 1797000000_uuid_ids.js: one row per record whose
// id was converted to a UUID.
const idMapTable = "_kidraIdMap"

type idMapRow struct {
	CollectionID string `db:"collectionId"`
	OldID        string `db:"oldId"`
}

// cleanupOldIdFiles deletes the upload folders of the converted records' old ids and then
// drops the id map. The migration only copies the folders, because a rolled-back migration
// can't restore deleted files. It runs after the migrations committed; when a deletion
// fails, the table stays and the next start tries again.
func cleanupOldIdFiles(app core.App) error {
	if !app.HasTable(idMapTable) {
		return nil
	}

	var rows []idMapRow
	if err := app.DB().Select("collectionId", "oldId").From(idMapTable).All(&rows); err != nil {
		return err
	}

	fsys, err := app.NewFilesystem()
	if err != nil {
		return err
	}
	defer fsys.Close()

	failed := 0
	for _, row := range rows {
		if errs := fsys.DeletePrefix(row.CollectionID + "/" + row.OldID + "/"); len(errs) > 0 {
			failed++
			app.Logger().Warn("deleting files of an old record id failed", "collection", row.CollectionID, "id", row.OldID, "error", errs[0])
		}
	}
	if failed > 0 {
		return nil // keep the map; retried on the next start
	}

	if _, err := app.DB().DropTable(idMapTable).Execute(); err != nil {
		return err
	}
	if len(rows) > 0 {
		app.Logger().Info("removed the upload folders of the old record ids", "records", len(rows))
	}
	return nil
}

// registerIdMapCleanup runs cleanupOldIdFiles once the server starts (after migrations).
func registerIdMapCleanup(app core.App) {
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if err := cleanupOldIdFiles(se.App); err != nil {
			se.App.Logger().Error("cleaning up old record ids failed", "error", err)
		}
		return se.Next()
	})
}
