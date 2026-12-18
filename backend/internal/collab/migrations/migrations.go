// Package migrations holds the Go migrations of project sharing (detailed design, module
// 7, "Collections"): the collections projects, projectPartMaps, projectAgreedPairs,
// projectSessions and projectActions with their indexes and API rules.
//
// Nothing registers them at import time: Phase B stays inert until the wiring step, where
// internal/app calls Register(&core.AppMigrations); Phase B's tests call Register on a
// freshly reset list. They sort after the JS migrations by file name.
package migrations

import (
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

// File is the migration's file name; PocketBase sorts and records migrations by it.
const File = "1797100000_collab_collections.go"

// Collection ids, fixed so later migrations and tests can name them.
const (
	ProjectsID      = "pbc_1797100001"
	PartMapsID      = "pbc_1797100002"
	AgreedPairsID   = "pbc_1797100003"
	SessionsID      = "pbc_1797100004"
	ActionsID       = "pbc_1797100005"
	uuidV4          = "[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}"
	member          = `@request.auth.id != ""`
	ownSession      = `@request.auth.id != "" && session.user = @request.auth.id`
	hashMax         = 200
	defaultTextMax  = 2000
	maxJSONSize     = 2 << 20 // 2 MB: a session snapshot of a large project
	ownFormMaxBytes = 1 << 20
)

// Action kinds (module 7, "Action kinds").
var ActionKinds = []string{
	"push", "edit", "remove", "adopt", "relink", "mergeDuplicates", "pull", "retry", "accept", "fetchFiles",
}

// Action states.
var ActionStates = []string{"queued", "running", "done", "failed", "stale", "expired"}

// PairSources are status.Source values.
var PairSources = []string{"push", "pull", "adopt", "import", "hand", "accept", "equal"}

// Register adds the collaboration migrations to list.
func Register(list *core.MigrationsList) {
	list.Register(up, down, File)
}

func up(app core.App) error {
	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		return err
	}
	parts, err := app.FindCollectionByNameOrId("parts")
	if err != nil {
		return err
	}

	projects := newCollection("projects", ProjectsID)
	projects.ListRule = types.Pointer(member)
	projects.ViewRule = types.Pointer(member)
	// A new project starts manual; autoFollow only through the confirm path.
	projects.CreateRule = types.Pointer(member +
		` && (@request.body.updateMode:isset = false || @request.body.updateMode = "" || @request.body.updateMode = "manual")`)
	// autoFollow only through the confirm path (instance.ConfirmAutoFollow), which writes
	// with the app; switching to manual is a plain update.
	projects.UpdateRule = types.Pointer(member +
		` && (@request.body.updateMode:changed = false || @request.body.updateMode = "manual")`)
	projects.Fields.Add(
		&core.TextField{Name: "name", Required: true, Max: 200, Presentable: true},
		&core.TextField{Name: "repository", Max: defaultTextMax},
		&core.SelectField{Name: "updateMode", MaxSelect: 1, Values: []string{"manual", "autoFollow"}},
		&core.JSONField{Name: "autoFollowExcludedBranches", MaxSize: 64 << 10},
		&core.BoolField{Name: "removeUnused"},
	)
	addAutodates(projects)
	if err := app.Save(projects); err != nil {
		return err
	}

	maps := newCollection("projectPartMaps", PartMapsID)
	maps.ListRule = types.Pointer(member)
	maps.ViewRule = types.Pointer(member)
	// Only the instance (the app) writes pendingPull, rejectedAt and the imported
	// hashes; a mapping's project and project part never change, its own part only
	// while it has none and no pull is pending (instance hook). Unmap is a soft delete:
	// setting unmappedAt (the hook stamps the time and refuses it during a pending
	// pull); an unmapped mapping is read-only, and nobody but superusers deletes one, so
	// its agreed pairs survive.
	maps.CreateRule = types.Pointer(member + notSet("pendingPull", "rejectedAt", "importedSymbolHash", "importedFootprintHash", "unmappedAt"))
	maps.UpdateRule = types.Pointer(member + ` && unmappedAt = ""` + unchanged("project", "projectPartId",
		"pendingPull", "rejectedAt", "importedSymbolHash", "importedFootprintHash"))
	maps.Fields.Add(
		&core.RelationField{Name: "project", CollectionId: ProjectsID, MaxSelect: 1, Required: true, CascadeDelete: true},
		&core.TextField{Name: "projectPartId", Required: true, Min: 36, Max: 36, Pattern: "^" + uuidV4 + "$"},
		&core.RelationField{Name: "ownPart", CollectionId: parts.Id, MaxSelect: 1},
		&core.JSONField{Name: "pendingPull", MaxSize: 64 << 10},
		&core.DateField{Name: "rejectedAt"},
		&core.TextField{Name: "importedSymbolHash", Max: hashMax},
		&core.TextField{Name: "importedFootprintHash", Max: hashMax},
		&core.DateField{Name: "unmappedAt"},
	)
	addAutodates(maps)
	// Unmapped mappings don't count, so a part can be mapped again. PocketBase stores
	// an empty date as ''.
	maps.AddIndex("idx_projectPartMaps_project_part", true, "`project`, `projectPartId`", "`unmappedAt` = ''")
	maps.AddIndex("idx_projectPartMaps_project_own", true, "`project`, `ownPart`", "`ownPart` != '' AND `unmappedAt` = ''")
	maps.AddIndex("idx_projectPartMaps_ownPart", false, "`ownPart`", "")
	if err := app.Save(maps); err != nil {
		return err
	}

	pairs := newCollection("projectAgreedPairs", AgreedPairsID)
	pairs.ListRule = types.Pointer(member)
	pairs.ViewRule = types.Pointer(member)
	pairs.CreateRule = types.Pointer(member)
	// UpdateRule and DeleteRule stay nil: superusers only, so pairs are append-only.
	// Unmap doesn't delete the mapping, so its pairs stay; only deleting the mapping
	// itself (a superuser, or the delete of its project) deletes them with it.
	pairs.Fields.Add(
		&core.RelationField{Name: "mapping", CollectionId: PartMapsID, MaxSelect: 1, Required: true, CascadeDelete: true},
		&core.TextField{Name: "projectData", Required: true, Max: hashMax},
		&core.TextField{Name: "projectDisplay", Max: hashMax},
		&core.TextField{Name: "ownData", Required: true, Max: hashMax},
		&core.TextField{Name: "commit", Max: 64, Pattern: "^[0-9a-f]*$"},
		&core.TextField{Name: "treeId", Max: 64, Pattern: "^[0-9a-f]*$"},
		&core.TextField{Name: "fingerprint", Max: 64, Pattern: "^[0-9a-f]*$"},
		&core.JSONField{Name: "heldBack", MaxSize: 16 << 10},
		&core.SelectField{Name: "source", MaxSelect: 1, Required: true, Values: PairSources},
		&core.DateField{Name: "agreedAt"},
		&core.TextField{Name: "ownForm", Max: ownFormMaxBytes},
	)
	addAutodates(pairs)
	pairs.AddIndex("idx_projectAgreedPairs_unique", true,
		"`mapping`, `projectData`, `projectDisplay`, `ownData`, `commit`, `treeId`", "")
	if err := app.Save(pairs); err != nil {
		return err
	}

	sessions := newCollection("projectSessions", SessionsID)
	sessions.ListRule = types.Pointer(member)
	sessions.ViewRule = types.Pointer(member)
	sessions.CreateRule = types.Pointer(member + ` && user = @request.auth.id`)
	sessions.UpdateRule = types.Pointer(member + ` && user = @request.auth.id && @request.body.user:changed = false`)
	sessions.Fields.Add(
		&core.RelationField{Name: "project", CollectionId: ProjectsID, MaxSelect: 1, Required: true, CascadeDelete: true},
		&core.RelationField{Name: "user", CollectionId: users.Id, MaxSelect: 1, Required: true, CascadeDelete: true},
		&core.TextField{Name: "machine", Required: true, Max: 200},
		&core.TextField{Name: "checkout", Max: defaultTextMax},
		&core.TextField{Name: "branch", Max: 1000},
		&core.TextField{Name: "head", Max: 64, Pattern: "^[0-9a-f]*$"},
		&core.SelectField{Name: "state", MaxSelect: 1, Values: []string{"idle", "busy"}},
		&core.JSONField{Name: "snapshot", MaxSize: maxJSONSize},
		&core.DateField{Name: "snapshotAt"},
	)
	addAutodates(sessions)
	sessions.AddIndex("idx_projectSessions_project", false, "`project`", "")
	if err := app.Save(sessions); err != nil {
		return err
	}

	actions := newCollection("projectActions", ActionsID)
	actions.ListRule = types.Pointer(ownSession)
	actions.ViewRule = types.Pointer(ownSession)
	actions.CreateRule = types.Pointer(ownSession + ` && createdBy = @request.auth.id`)
	actions.UpdateRule = types.Pointer(ownSession + unchanged("session", "createdBy", "kind", "auto", "params",
		"expectedBranch", "expectedHead", "expectedParts", "expectedSchematics", "expires"))
	actions.Fields.Add(
		&core.RelationField{Name: "session", CollectionId: SessionsID, MaxSelect: 1, Required: true, CascadeDelete: true},
		&core.RelationField{Name: "createdBy", CollectionId: users.Id, MaxSelect: 1, Required: true, CascadeDelete: true},
		&core.SelectField{Name: "kind", MaxSelect: 1, Required: true, Values: ActionKinds},
		&core.BoolField{Name: "auto"},
		&core.JSONField{Name: "params", MaxSize: maxJSONSize},
		&core.TextField{Name: "expectedBranch", Max: 1000},
		&core.TextField{Name: "expectedHead", Max: 64, Pattern: "^[0-9a-f]*$"},
		&core.JSONField{Name: "expectedParts", MaxSize: maxJSONSize},
		&core.JSONField{Name: "expectedSchematics", MaxSize: maxJSONSize},
		&core.SelectField{Name: "state", MaxSelect: 1, Values: ActionStates},
		&core.DateField{Name: "expires"},
		&core.JSONField{Name: "result", MaxSize: maxJSONSize},
	)
	addAutodates(actions)
	actions.AddIndex("idx_projectActions_session_state", false, "`session`, `state`", "")
	return app.Save(actions)
}

func down(app core.App) error {
	for _, name := range []string{"projectActions", "projectSessions", "projectAgreedPairs", "projectPartMaps", "projects"} {
		c, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			return err
		}
		if err := app.Delete(c); err != nil {
			return err
		}
	}
	return nil
}

// newCollection is a base collection with the project's UUID v4 id field (A1): the
// pattern anchored, the autogenerate pattern without anchors (PocketBase's generator
// rejects them).
func newCollection(name, id string) *core.Collection {
	c := core.NewBaseCollection(name, id)
	c.Fields.Add(&core.TextField{
		Name:                "id",
		System:              true,
		PrimaryKey:          true,
		Required:            true,
		Min:                 36,
		Max:                 36,
		Pattern:             "^" + uuidV4 + "$",
		AutogeneratePattern: uuidV4,
	})
	return c
}

func addAutodates(c *core.Collection) {
	c.Fields.Add(
		&core.AutodateField{Name: "created", OnCreate: true},
		&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
	)
}

// notSet refuses the fields in a create's body.
func notSet(fields ...string) string {
	s := ""
	for _, f := range fields {
		s += " && @request.body." + f + ":isset = false"
	}
	return s
}

// unchanged writes "only hooks may change a field" as one condition per field.
func unchanged(fields ...string) string {
	s := ""
	for _, f := range fields {
		s += " && @request.body." + f + ":changed = false"
	}
	return s
}
