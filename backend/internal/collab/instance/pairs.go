package instance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/collab/pulllock"
	"kidra/internal/collab/snapshot"
	"kidra/internal/collab/status"
)

// PendingPull is projectPartMaps.pendingPull: the Kidra pull a mapping waits for
// (module 5, server mode). The mapping's own part is locked while it is set.
type PendingPull struct {
	Action      string `json:"action"`      // the pull's action id
	PullRequest string `json:"pullRequest"` // pull request URL ("" for a direct push)
	OwnVersion  string `json:"ownVersion"`  // own version at the start of the pull
}

// PendingPullOf reads the mapping's pending pull; ok is false when it has none.
func PendingPullOf(mapping *core.Record) (PendingPull, bool) {
	var p PendingPull
	if err := mapping.UnmarshalJSONField("pendingPull", &p); err != nil || p.Action == "" {
		return PendingPull{}, false
	}
	return p, true
}

// active selects mappings that aren't unmapped (unmap is a soft delete).
const active = "unmappedAt = ''"

// MapPulls implements pulllock.PendingPulls over projectPartMaps.pendingPull of the
// mappings that aren't unmapped.
type MapPulls struct{}

// PendingPull implements pulllock.PendingPulls.
func (MapPulls) PendingPull(app core.App, ownPartID string) (pulllock.Pending, bool, error) {
	if ownPartID == "" {
		return pulllock.Pending{}, false, nil
	}
	maps, err := app.FindRecordsByFilter(PartMaps, "ownPart = {:id} && "+active, "", 0, 0, dbx.Params{"id": ownPartID})
	if err != nil {
		return pulllock.Pending{}, false, err
	}
	for _, m := range maps {
		p, ok := PendingPullOf(m)
		if !ok {
			continue
		}
		name := m.GetString("project")
		if project, err := app.FindRecordById(Projects, name); err == nil {
			name = project.GetString("name")
		} else if !errors.Is(err, sql.ErrNoRows) {
			return pulllock.Pending{}, false, err
		}
		return pulllock.Pending{Action: p.Action, Project: name}, true, nil
	}
	return pulllock.Pending{}, false, nil
}

// Mappings lists the project's mappings (not unmapped) for snapshot.Options.
func Mappings(app core.App, projectID string) ([]snapshot.Mapping, error) {
	records, err := app.FindRecordsByFilter(PartMaps, "project = {:project} && "+active, "projectPartId", 0, 0,
		dbx.Params{"project": projectID})
	if err != nil {
		return nil, err
	}
	out := make([]snapshot.Mapping, 0, len(records))
	for _, r := range records {
		out = append(out, snapshot.Mapping{ID: r.Id, ProjectPartID: r.GetString("projectPartId"), OwnPartID: r.GetString("ownPart")})
	}
	return out, nil
}

// Pairs implements snapshot.Pairs for one project from projectAgreedPairs, per mapping
// that isn't unmapped. The history survives a re-map: a mapping also gets the pairs of
// the project's unmapped mappings with the same project part and own part, with
// Pair.Mapping set to it (Pair.ID stays the stored pair's).
type Pairs struct {
	App     core.App
	Project string
}

// Pairs implements snapshot.Pairs.
func (p Pairs) Pairs(context.Context) (map[string][]status.Pair, error) {
	maps, err := p.App.FindRecordsByFilter(PartMaps, "project = {:project}", "", 0, 0, dbx.Params{"project": p.Project})
	if err != nil {
		return nil, err
	}
	type key struct{ part, own string }
	current := map[key]string{} // mapping not unmapped, by key
	for _, m := range maps {
		if m.GetDateTime("unmappedAt").IsZero() {
			current[key{m.GetString("projectPartId"), m.GetString("ownPart")}] = m.Id
		}
	}
	target := map[string]string{} // any mapping id -> mapping the pairs count for
	for _, m := range maps {
		if id, ok := current[key{m.GetString("projectPartId"), m.GetString("ownPart")}]; ok {
			target[m.Id] = id
		}
	}
	records, err := p.App.FindRecordsByFilter(AgreedPairs, "mapping.project = {:project}", "created", 0, 0,
		dbx.Params{"project": p.Project})
	if err != nil {
		return nil, err
	}
	out := map[string][]status.Pair{}
	for _, r := range records {
		to, ok := target[r.GetString("mapping")]
		if !ok {
			continue
		}
		pair, err := PairFromRecord(r)
		if err != nil {
			return nil, err
		}
		pair.Mapping = to
		out[to] = append(out[to], pair)
	}
	return out, nil
}

// PairFromRecord converts a projectAgreedPairs record. Created is agreedAt (an
// anchored copy keeps the adopt pair's time), else the record's creation time.
func PairFromRecord(r *core.Record) (status.Pair, error) {
	p := status.Pair{
		ID:          r.Id,
		Mapping:     r.GetString("mapping"),
		Project:     status.Version{Data: r.GetString("projectData"), Display: r.GetString("projectDisplay")},
		Own:         r.GetString("ownData"),
		Commit:      r.GetString("commit"),
		TreeID:      r.GetString("treeId"),
		Fingerprint: r.GetString("fingerprint"),
		Source:      status.Source(r.GetString("source")),
		Created:     r.GetDateTime("agreedAt").Time(),
	}
	if p.Created.IsZero() {
		p.Created = r.GetDateTime("created").Time()
	}
	if err := r.UnmarshalJSONField("heldBack", &p.HeldBack); err != nil {
		return p, fmt.Errorf("pair %s: heldBack: %w", r.Id, err)
	}
	return p, nil
}

// AddPair stores a pair; a pair already stored (same mapping, versions, commit and tree
// id) counts as stored, as the outbox treats the unique-constraint error. ownForm is
// the compressed own form (module 1, Kidra upgrades), may be empty.
func AddPair(app core.App, p status.Pair, ownForm string) (created bool, err error) {
	collection, err := app.FindCollectionByNameOrId(AgreedPairs)
	if err != nil {
		return false, err
	}
	r := core.NewRecord(collection)
	r.Set("mapping", p.Mapping)
	r.Set("projectData", p.Project.Data)
	r.Set("projectDisplay", p.Project.Display)
	r.Set("ownData", p.Own)
	r.Set("commit", p.Commit)
	r.Set("treeId", p.TreeID)
	r.Set("fingerprint", p.Fingerprint)
	r.Set("heldBack", p.HeldBack)
	r.Set("source", string(p.Source))
	if p.Created.IsZero() {
		p.Created = time.Now()
	}
	r.Set("agreedAt", p.Created.UTC())
	r.Set("ownForm", ownForm)
	saveErr := app.Save(r)
	if saveErr == nil {
		return true, nil
	}
	existing, err := app.FindFirstRecordByFilter(AgreedPairs,
		"mapping = {:m} && projectData = {:pd} && projectDisplay = {:pp} && ownData = {:o} && commit = {:c} && treeId = {:t}",
		dbx.Params{"m": p.Mapping, "pd": p.Project.Data, "pp": p.Project.Display, "o": p.Own, "c": p.Commit, "t": p.TreeID})
	if err == nil && existing != nil {
		return false, nil
	}
	return false, saveErr
}

// Pulls implements snapshot.Pulls for one project from projectPartMaps: a pending pull
// is PullPending, a rejectedAt without one PullRejected (snapshot applies the exit of
// rule 3). A merged pull clears pendingPull once its pair is stored, so it isn't kept.
type Pulls struct {
	App     core.App
	Project string
}

// Pulls implements snapshot.Pulls.
func (p Pulls) Pulls(context.Context) (map[string]snapshot.Pull, error) {
	records, err := p.App.FindRecordsByFilter(PartMaps, "project = {:project} && "+active, "", 0, 0, dbx.Params{"project": p.Project})
	if err != nil {
		return nil, err
	}
	out := map[string]snapshot.Pull{}
	for _, r := range records {
		if _, ok := PendingPullOf(r); ok {
			out[r.Id] = snapshot.Pull{State: status.PullPending}
			continue
		}
		if at := r.GetDateTime("rejectedAt"); !at.IsZero() {
			out[r.Id] = snapshot.Pull{State: status.PullRejected, RejectedAt: at.Time()}
		}
	}
	return out, nil
}
