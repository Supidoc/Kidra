// Package instance holds what the instance enforces for project sharing (detailed
// design, module 7): action expiry and state changes, defaults of new projects, the
// update-mode switch and the pull-pending lock (module 2) backed by projectPartMaps. It
// also reads pairs and pull states from the collections for the status logic.
//
// The collections come from internal/collab/migrations. Nothing calls Register until the
// wiring step (internal/app).
//
// Clients send only the fields they change in an update: the rules that protect fields
// use PocketBase's :changed modifier, which counts a JSON field sent back as null as a
// change from its stored value.
package instance

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"kidra/internal/collab/pulllock"
)

// Collection names.
const (
	Projects    = "projects"
	PartMaps    = "projectPartMaps"
	AgreedPairs = "projectAgreedPairs"
	Sessions    = "projectSessions"
	Actions     = "projectActions"
)

// Update modes of a project.
const (
	ModeManual     = "manual"
	ModeAutoFollow = "autoFollow"
)

// Action states.
const (
	StateQueued  = "queued"
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
	StateStale   = "stale"
	StateExpired = "expired"
)

// ActionLifetime is how long a queued action may wait for its agent.
const ActionLifetime = 24 * time.Hour

// DefaultExcludedBranches is autoFollowExcludedBranches of a new project.
var DefaultExcludedBranches = []string{"release/*"}

// transitions are the allowed action state changes (module 7, Action lifecycle step 3).
var transitions = map[string][]string{
	StateQueued:  {StateRunning, StateExpired, StateStale},
	StateRunning: {StateDone, StateFailed, StateStale},
}

// Options configure Register.
type Options struct {
	// Now is the clock; time.Now when nil.
	Now func() time.Time
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// TransitionError refuses an action state change.
type TransitionError struct {
	From, To string
	Expired  bool // a claim of an action whose expires lies in the past
}

func (e *TransitionError) Error() string {
	if e.Expired {
		return "action expired"
	}
	return fmt.Sprintf("action state %s → %s not allowed", e.From, e.To)
}

// Register binds the instance's hooks: action create and state machine, project
// defaults, the freeze when a project switches to manual, and the pull-pending lock.
func Register(app core.App, opt Options) {
	app.OnRecordCreate(Actions).BindFunc(func(e *core.RecordEvent) error {
		if e.Record.GetBool("auto") {
			if err := requireAutoFollow(e.App, e.Record.GetString("session")); err != nil {
				return err
			}
		}
		// Clients can't choose state, expiry or result.
		e.Record.Set("state", StateQueued)
		e.Record.Set("expires", opt.now().UTC().Add(ActionLifetime))
		e.Record.Set("result", nil)
		return e.Next()
	})
	app.OnRecordUpdate(Actions).BindFunc(func(e *core.RecordEvent) error {
		return guardTransition(e, opt)
	})

	app.OnRecordCreate(Projects).BindFunc(func(e *core.RecordEvent) error {
		if e.Record.GetString("updateMode") == "" {
			e.Record.Set("updateMode", ModeManual)
		}
		if raw, ok := e.Record.Get("autoFollowExcludedBranches").(types.JSONRaw); !ok || len(raw) == 0 || string(raw) == "null" {
			e.Record.Set("autoFollowExcludedBranches", DefaultExcludedBranches)
		}
		return e.Next()
	})
	// removeUnused defaults to true; a bool field can't tell "not sent" from false, so
	// the request hook looks at the body.
	app.OnRecordCreateRequest(Projects).BindFunc(func(e *core.RecordRequestEvent) error {
		info, err := e.RequestInfo()
		if err != nil {
			return err
		}
		if _, sent := info.Body["removeUnused"]; !sent {
			e.Record.Set("removeUnused", true)
		}
		return e.Next()
	})
	app.OnRecordUpdateRequest(PartMaps).BindFunc(func(e *core.RecordRequestEvent) error {
		if !e.HasSuperuserAuth() {
			orig := e.Record.Original()
			if !orig.GetDateTime("unmappedAt").IsZero() {
				return e.BadRequestError("An unmapped mapping can't change.", nil)
			}
			if !e.Record.GetDateTime("unmappedAt").IsZero() {
				if _, pending := PendingPullOf(orig); pending {
					return e.BadRequestError("A mapping can't be unmapped while a pull is pending.", nil)
				}
				e.Record.Set("unmappedAt", opt.now().UTC()) // the server's time
			}
			if e.Record.GetString("ownPart") != orig.GetString("ownPart") {
				if _, pending := PendingPullOf(orig); pending || orig.GetString("ownPart") != "" {
					return e.BadRequestError("The own part of a mapping can only be set while it has none and no pull is pending.", nil)
				}
			}
		}
		return e.Next()
	})
	app.OnRecordUpdate(Projects).BindFunc(func(e *core.RecordEvent) error {
		toManual := e.Record.GetString("updateMode") == ModeManual &&
			e.Record.Original().GetString("updateMode") != ModeManual
		if !toManual {
			return e.Next()
		}
		return inTransaction(e, func(tx core.App) error {
			if err := e.Next(); err != nil {
				return err
			}
			return dropQueuedAutoPushes(tx, e.Record.Id)
		})
	})

	pulllock.RegisterPullLock(app, MapPulls{})
}

// guardTransition allows only the transitions of the state machine. The stored state is
// read again with the event's app inside a transaction around the save: PocketBase
// reads Original() outside of it, so two claims sent at once would both see queued.
// Writes go through one connection, so the second claim's transaction starts after the
// first one committed and sees running.
func guardTransition(e *core.RecordEvent, opt Options) error {
	return inTransaction(e, func(tx core.App) error {
		var stored struct {
			State   string         `db:"state"`
			Expires types.DateTime `db:"expires"`
		}
		err := tx.DB().Select("state", "expires").From(Actions).
			Where(dbx.HashExp{"id": e.Record.Id}).Limit(1).One(&stored)
		if err != nil {
			return fmt.Errorf("action %s: %w", e.Record.Id, err)
		}
		to := e.Record.GetString("state")
		if !slices.Contains(transitions[stored.State], to) {
			return &TransitionError{From: stored.State, To: to}
		}
		if stored.State == StateQueued && to == StateRunning && !stored.Expires.IsZero() &&
			!opt.now().Before(stored.Expires.Time()) {
			return &TransitionError{From: stored.State, To: to, Expired: true}
		}
		if stored.State == StateQueued && to == StateRunning && e.Record.GetBool("auto") {
			if err := requireAutoFollow(tx, e.Record.GetString("session")); err != nil {
				return err
			}
		}
		return e.Next()
	})
}

// inTransaction runs fn, which must call e.Next, with e.App set to a transaction (or the
// one the save already runs in). The after-success hooks run with the event's app once
// this returns, when the transaction is over, so the outer app is put back.
func inTransaction(e *core.RecordEvent, fn func(tx core.App) error) error {
	outer := e.App
	err := outer.RunInTransaction(func(tx core.App) error {
		e.App = tx
		return fn(tx)
	})
	e.App = outer
	return err
}

// ErrNotAutoFollow refuses an auto-push action of a project that isn't in autoFollow
// (an agent that read the mode before the switch to manual).
var ErrNotAutoFollow = errors.New("project is not in autoFollow mode")

// requireAutoFollow checks the update mode of the session's project with app (the
// save's transaction for a claim).
func requireAutoFollow(app core.App, sessionID string) error {
	session, err := app.FindRecordById(Sessions, sessionID)
	if err != nil {
		return err
	}
	project, err := app.FindRecordById(Projects, session.GetString("project"))
	if err != nil {
		return err
	}
	if project.GetString("updateMode") != ModeAutoFollow {
		return ErrNotAutoFollow
	}
	return nil
}

// ExpireDue sets every queued action whose expires has passed to expired; a cron calls
// it (wiring step), and the agent's own check (step 4) covers the time in between.
func ExpireDue(app core.App, now time.Time) (int, error) {
	records, err := app.FindRecordsByFilter(Actions, "state = {:queued} && expires != '' && expires <= {:now}", "", 0, 0,
		dbx.Params{"queued": StateQueued, "now": now.UTC().Format(types.DefaultDateLayout)})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range records {
		r.Set("state", StateExpired)
		r.Set("result", map[string]any{"reason": "expired"})
		if err := app.Save(r); err != nil {
			var te *TransitionError
			if errors.As(err, &te) {
				continue // claimed meanwhile
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// dropQueuedAutoPushes expires the queued auto-push actions of the project's sessions
// (switching to manual freezes the project; a running one finishes).
func dropQueuedAutoPushes(app core.App, projectID string) error {
	records, err := app.FindRecordsByFilter(Actions,
		"session.project = {:project} && auto = true && state = {:queued}", "", 0, 0,
		dbx.Params{"project": projectID, "queued": StateQueued})
	if err != nil {
		return err
	}
	for _, r := range records {
		r.Set("state", StateExpired)
		r.Set("result", map[string]any{"reason": "updateModeManual"})
		if err := app.Save(r); err != nil {
			var te *TransitionError
			if errors.As(err, &te) {
				continue // claimed meanwhile: it runs to the end
			}
			return err
		}
	}
	return nil
}
