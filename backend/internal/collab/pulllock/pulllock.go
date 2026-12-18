// Package pulllock is the instance's pull-pending lock (detailed design, module 2, "The
// pull-pending lock"): while a mapping has a pending Kidra pull, saves that change the
// own part's exported data are refused.
//
// Two kinds of save pass: a version-only bump (parts.IsVersionBump), so renaming a
// manufacturer or another master-data record never fails because one of its parts is
// locked; and the saves importpart makes after the merge (module 5), which carry the
// pending pull's action id (WithAction). Master data and library files themselves are
// not locked; the library writer's merge-time check catches those.
//
// Module 7 registers the lock once its collections exist; until then nothing calls
// RegisterPullLock.
package pulllock

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"

	"kidra/internal/collab/pullctx"
	"kidra/internal/parts"
)

// Pending is the pending pull that locks an own part.
type Pending struct {
	Action  string // the pull's action id (projectPartMaps.pendingPull.action)
	Project string // project name, for the message
}

// PendingPulls tells whether an own part is locked. It is called inside the save's
// transaction with the event's app.
type PendingPulls interface {
	PendingPull(app core.App, ownPartID string) (Pending, bool, error)
}

// LockedError refuses a save of a locked part.
type LockedError struct {
	Part    string
	Project string
}

func (e *LockedError) Error() string {
	return fmt.Sprintf("part locked: pull pending in %s", e.Project)
}

// WithAction marks ctx as a save made by the action with the given id (importpart
// after the merge of a pull). Pass it to SaveWithContext. It uses package pullctx's key,
// which importpart sets, so both mark the same save.
func WithAction(ctx context.Context, action string) context.Context {
	return pullctx.WithPendingAction(ctx, action)
}

// ActionOf returns the action id WithAction (or pullctx.WithPendingAction) stored in
// ctx, "" when none.
func ActionOf(ctx context.Context) string {
	s, _ := pullctx.PendingAction(ctx)
	return s
}

// ExportedPartFields are the fields of a parts record that its own version (ownform)
// is built from. A save that changes none of them passes.
var ExportedPartFields = []string{
	"valueRaw", "valueSi", "isNumeric", "unit", "description", "designator", "footprint", "symbol",
	"manufacturer", "manufacturerNumber", "category", "excludeFromBoard", "excludeFromBom", "status",
	"ratings", "distributorParts", "datasheet", "tags", "attachments",
}

// owned lists the collections whose records belong to one part, with the part fields
// that reference them. Master data (manufacturers, units, tags, ...) is shared and
// not locked.
var owned = map[string][]string{
	"ratings":          {"ratings"},
	"distributorParts": {"distributorParts"},
	"attachments":      {"attachments", "datasheet"},
}

// lockPriority runs the lock before every other handler, so it sees the client's
// changes only and refuses before anything else runs.
const lockPriority = -100

// RegisterPullLock binds the lock to updates and deletes of parts and of the records
// parts own (ratings, distributor parts, attachments).
func RegisterPullLock(app core.App, pulls PendingPulls) {
	l := &lock{pulls: pulls}
	app.OnRecordUpdate("parts").Bind(&hook.Handler[*core.RecordEvent]{
		Priority: lockPriority,
		Func: func(e *core.RecordEvent) error {
			changed, err := exportedChanged(e.App, e.Record)
			if err != nil {
				return err
			}
			if changed {
				if err := l.check(e, e.Record.Id); err != nil {
					return err
				}
			}
			return e.Next()
		},
	})
	app.OnRecordDelete("parts").Bind(&hook.Handler[*core.RecordEvent]{
		Priority: lockPriority,
		Func: func(e *core.RecordEvent) error {
			if err := l.check(e, e.Record.Id); err != nil {
				return err
			}
			return e.Next()
		},
	})
	for name, fields := range owned {
		handler := func(e *core.RecordEvent) error {
			ids, err := partsReaching(e.App, fields, e.Record.Id)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if err := l.check(e, id); err != nil {
					return err
				}
			}
			return e.Next()
		}
		app.OnRecordUpdate(name).Bind(&hook.Handler[*core.RecordEvent]{Priority: lockPriority, Func: handler})
		app.OnRecordDelete(name).Bind(&hook.Handler[*core.RecordEvent]{Priority: lockPriority, Func: handler})
	}
}

type lock struct {
	pulls PendingPulls
}

// check refuses the save when the part is locked, unless the save is a version-only
// bump or carries the pending pull's action id.
func (l *lock) check(e *core.RecordEvent, partID string) error {
	ctx := e.Context
	if ctx == nil {
		ctx = context.Background()
	}
	if parts.IsVersionBump(ctx) {
		return nil
	}
	p, locked, err := l.pulls.PendingPull(e.App, partID)
	if err != nil {
		return fmt.Errorf("pull lock of part %s: %w", partID, err)
	}
	if !locked {
		return nil
	}
	if a := ActionOf(ctx); a != "" && a == p.Action {
		return nil
	}
	return &LockedError{Part: partID, Project: p.Project}
}

// exportedChanged reports whether the save changes an exported field. A change that
// only drops relation ids whose target record no longer exists doesn't count: that is
// PocketBase clearing the relation after a master-data delete (the cascade save runs
// in the delete's transaction after the target row is gone), and master-data changes
// are never locked. A direct edit that clears a relation to an existing record counts.
func exportedChanged(app core.App, r *core.Record) (bool, error) {
	orig := r.Original()
	for _, name := range ExportedPartFields {
		field := r.Collection().Fields.GetByName(name)
		if field == nil || equalValues(r.Get(name), orig.Get(name)) {
			continue
		}
		rel, ok := field.(*core.RelationField)
		if !ok {
			return true, nil
		}
		dangling, err := onlyDanglingRemoved(app, rel, orig.GetStringSlice(name), r.GetStringSlice(name))
		if err != nil {
			return false, err
		}
		if !dangling {
			return true, nil
		}
	}
	return false, nil
}

// onlyDanglingRemoved reports whether after is before minus ids whose records don't
// exist (in app's transaction).
func onlyDanglingRemoved(app core.App, rel *core.RelationField, before, after []string) (bool, error) {
	for _, id := range after {
		if !slices.Contains(before, id) {
			return false, nil // something added
		}
	}
	for _, id := range before {
		if slices.Contains(after, id) {
			continue
		}
		_, err := app.FindRecordById(rel.CollectionId, id)
		if err == nil {
			return false, nil // removed a record that still exists
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	return true, nil
}

func equalValues(a, b any) bool {
	as, aok := a.([]string)
	bs, bok := b.([]string)
	if aok || bok {
		return slices.Equal(as, bs)
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

// partsReaching finds the parts that reference the record through the given fields.
func partsReaching(app core.App, fields []string, id string) ([]string, error) {
	var ids []string
	for _, field := range fields {
		records, err := app.FindRecordsByFilter("parts", field+".id ?= {:id}", "", 0, 0, dbx.Params{"id": id})
		if err != nil {
			return nil, err
		}
		for _, r := range records {
			if !slices.Contains(ids, r.Id) {
				ids = append(ids, r.Id)
			}
		}
	}
	return ids, nil
}
