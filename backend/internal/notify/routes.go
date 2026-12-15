package notify

import (
	"net/http"
	"slices"
	"time"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
)

// Register adds the read routes and the daily cleanup job.
//
//	POST /api/kidra/notifications/{id}/read   mark one notice read for the requester
//	POST /api/kidra/notifications/read-all    mark every notice visible to the requester read
func Register(app core.App) {
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		se.Router.POST("/api/kidra/notifications/{id}/read", func(e *core.RequestEvent) error {
			record, err := e.App.FindRecordById(CollectionName, e.Request.PathValue("id"))
			if err != nil || !visibleTo(record, e.Auth.Id) {
				return e.NotFoundError("Notification not found.", nil)
			}
			if err := markRead(e.App, record, e.Auth.Id); err != nil {
				return e.InternalServerError("Could not mark the notification read.", err)
			}
			return e.NoContent(http.StatusNoContent)
		}).Bind(apis.RequireAuth())

		se.Router.POST("/api/kidra/notifications/read-all", func(e *core.RequestEvent) error {
			records, err := e.App.FindAllRecords(CollectionName)
			if err != nil {
				return e.InternalServerError("Could not load the notifications.", err)
			}
			for _, record := range records {
				if !visibleTo(record, e.Auth.Id) {
					continue
				}
				if err := markRead(e.App, record, e.Auth.Id); err != nil {
					return e.InternalServerError("Could not mark the notifications read.", err)
				}
			}
			return e.NoContent(http.StatusNoContent)
		}).Bind(apis.RequireAuth())
		return se.Next()
	})

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		err := app.Cron().Add("notifications-cleanup", "17 3 * * *", func() {
			if err := Cleanup(app, time.Now()); err != nil {
				app.Logger().Warn("notification cleanup failed", "error", err)
			}
		})
		if err != nil {
			app.Logger().Error("registering the notification cleanup failed", "error", err)
		}
		return se.Next()
	})
}

// visibleTo mirrors the collection's list/view rule.
func visibleTo(record *core.Record, userId string) bool {
	owner := record.GetString("user")
	return owner == "" || owner == userId
}

func markRead(app core.App, record *core.Record, userId string) error {
	mu.Lock()
	defer mu.Unlock()
	// Reload under the lock, so concurrent readers don't overwrite each other's readBy.
	record, err := app.FindRecordById(CollectionName, record.Id)
	if err != nil {
		return err
	}
	if slices.Contains(record.GetStringSlice("readBy"), userId) {
		return nil
	}
	record.Set("readBy+", userId)
	return app.Save(record)
}
