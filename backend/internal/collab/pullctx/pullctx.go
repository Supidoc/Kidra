// Package pullctx marks a save as one the pull-pending lock lets through (detailed design,
// module 2, "The pull-pending lock"; module 5, "After the merge"): importpart saves the
// own part of a mapping with a pending pull with the pull's action id in the save
// context, and the lock hook (module 7, internal/collab/instance) accepts a save whose
// context carries the id of the mapping's pending action.
//
// It is a package of its own, without dependencies, so importpart and the hook share
// the key without importing each other.
package pullctx

import "context"

type actionKey struct{}

// WithPendingAction returns ctx marked with the pending pull's action id. An empty id
// leaves ctx unchanged.
func WithPendingAction(ctx context.Context, actionID string) context.Context {
	if actionID == "" {
		return ctx
	}
	return context.WithValue(ctx, actionKey{}, actionID)
}

// PendingAction returns the action id a save's context (RecordEvent.Context) carries.
func PendingAction(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	id, ok := ctx.Value(actionKey{}).(string)
	return id, ok && id != ""
}

// Allows reports whether ctx carries exactly the given pending action id; the lock hook
// calls it with the mapping's pendingPull.action.
func Allows(ctx context.Context, pendingAction string) bool {
	id, ok := PendingAction(ctx)
	return ok && pendingAction != "" && id == pendingAction
}
