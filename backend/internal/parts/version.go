package parts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

type bumpKey struct{}

// WithVersionBump marks ctx as belonging to a version bump: a save of a part that changes
// only its version. Pass it to SaveWithContext.
func WithVersionBump(ctx context.Context) context.Context {
	return context.WithValue(ctx, bumpKey{}, true)
}

// IsVersionBump reports whether ctx, the context of a save (RecordEvent.Context), marks a
// version bump. Other hooks (e.g. the pull-pending lock) let such a save through.
func IsVersionBump(ctx context.Context) bool {
	v, _ := ctx.Value(bumpKey{}).(bool)
	return v
}

// reach lists, per collection, the part fields that reference its records.
var reach = map[string][]string{
	"ratings":          {"ratings"},
	"distributorParts": {"distributorParts"},
	"tags":             {"tags"},
	"manufacturers":    {"manufacturer"},
	"units":            {"unit"},
	"categories":       {"category"},
	"designators":      {"designator"},
	"attachments":      {"attachments", "datasheet"},
}

// bumped tracks the parts whose version already moved in a transaction, so a request
// moves each part once. It is keyed by the transaction and dropped when it ends.
var bumped sync.Map // *core.TxAppInfo -> *tracker

type tracker struct {
	mu   sync.Mutex
	done map[string]bool
}

// markBumped records id as bumped in app's transaction and reports whether it already was.
// Outside a transaction nothing is tracked.
func markBumped(app core.App, id string) bool {
	info := app.TxInfo()
	if info == nil {
		return false
	}
	v, loaded := bumped.LoadOrStore(info, &tracker{done: map[string]bool{}})
	if !loaded {
		info.OnComplete(func(error) error { bumped.Delete(info); return nil })
	}
	t := v.(*tracker)
	t.mu.Lock()
	defer t.mu.Unlock()
	was := t.done[id]
	t.done[id] = true
	return was
}

// storedVersion reads the version a part has in the database (inside app's transaction).
func storedVersion(app core.App, id string) (int, error) {
	var v int
	err := app.DB().Select("version").From("parts").Where(dbx.HashExp{"id": id}).Row(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("read version of part %s: %w", id, err)
	}
	return v, nil
}

// setVersion sets the version of a part being saved: 1 on create, else the stored version
// plus one (unchanged if the part was already bumped in this transaction). The client's
// value is ignored.
func setVersion(app core.App, record *core.Record) error {
	if record.IsNew() {
		markBumped(app, record.Id)
		record.Set("version", 1)
		return nil
	}
	v, err := storedVersion(app, record.Id)
	if err != nil {
		return err
	}
	if !markBumped(app, record.Id) {
		v++
	}
	record.Set("version", v)
	return nil
}

// bump increments the version of the part with the given id in a bump save, once per
// transaction. A part that no longer exists is skipped.
func bump(app core.App, id string) error {
	if markBumped(app, id) {
		return nil
	}
	part, err := app.FindRecordById("parts", id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	part.Set("version", part.GetInt("version")+1)
	return app.SaveNoValidateWithContext(WithVersionBump(context.Background()), part)
}

// partIDs finds the parts that reference the record through the given part fields.
func partIDs(app core.App, fields []string, id string) ([]string, error) {
	var ids []string
	seen := map[string]bool{}
	for _, field := range fields {
		records, err := app.FindRecordsByFilter("parts", field+".id ?= {:id}", "", 0, 0, dbx.Params{"id": id})
		if err != nil {
			return nil, err
		}
		for _, r := range records {
			if !seen[r.Id] {
				seen[r.Id] = true
				ids = append(ids, r.Id)
			}
		}
	}
	return ids, nil
}

// reachedParts returns the parts a changed record reaches. Distributors are held by
// distributor parts, which the parts reference.
func reachedParts(app core.App, record *core.Record) ([]string, error) {
	name := record.Collection().Name
	if name == "distributors" {
		dps, err := app.FindRecordsByFilter("distributorParts", "distributor = {:id}", "", 0, 0, dbx.Params{"id": record.Id})
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, dp := range dps {
			more, err := partIDs(app, reach["distributorParts"], dp.Id)
			if err != nil {
				return nil, err
			}
			ids = append(ids, more...)
		}
		return ids, nil
	}
	return partIDs(app, reach[name], record.Id)
}

func bumpAll(app core.App, ids []string) error {
	for _, id := range ids {
		if err := bump(app, id); err != nil {
			return err
		}
	}
	return nil
}

// attachmentFields are the attachment fields a part's exported data depends on (see
// collab/ownform): a change to any of them changes the part. Name and description don't.
var attachmentFields = []string{"file", "kind", "url", "redistributable", "contentHash"}

// attachmentChanged reports whether the save changes the attachment's file or another
// field the part's exported data reads.
func attachmentChanged(record *core.Record) bool {
	if len(record.GetUnsavedFiles("file")) > 0 {
		return true
	}
	original := record.Original()
	for _, field := range attachmentFields {
		if record.GetString(field) != original.GetString(field) {
			return true
		}
	}
	return false
}

// registerVersionHooks makes the part version server-owned. Bumps run through the hook
// event's app, so they share the transaction of the change that triggers them (the API
// wraps every request in one) and a failed bump fails that change.
func registerVersionHooks(app core.App) {
	app.OnRecordCreate("parts").BindFunc(func(e *core.RecordEvent) error {
		if err := setVersion(e.App, e.Record); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnRecordUpdate("parts").BindFunc(func(e *core.RecordEvent) error {
		if !IsVersionBump(e.Context) {
			if err := setVersion(e.App, e.Record); err != nil {
				return err
			}
		}
		return e.Next()
	})

	for name := range reach {
		app.OnRecordUpdate(name).BindFunc(func(e *core.RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			if name == "attachments" && !attachmentChanged(e.Record) {
				return nil
			}
			ids, err := reachedParts(e.App, e.Record)
			if err != nil {
				return err
			}
			return bumpAll(e.App, ids)
		})
	}
	// Parts are looked up before a delete, since it removes the references.
	for _, name := range append([]string{"distributors"}, keys(reach)...) {
		app.OnRecordDelete(name).BindFunc(func(e *core.RecordEvent) error {
			ids, err := reachedParts(e.App, e.Record)
			if err != nil {
				return err
			}
			if err := e.Next(); err != nil {
				return err
			}
			return bumpAll(e.App, ids)
		})
	}
	app.OnRecordUpdate("distributors").BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		ids, err := reachedParts(e.App, e.Record)
		if err != nil {
			return err
		}
		return bumpAll(e.App, ids)
	})
}

func keys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
