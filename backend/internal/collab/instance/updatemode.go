package instance

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/collab/snapshot"
	"kidra/internal/collab/status"
)

// Candidate is one mapping whose auto-follow gate (module 2, rule 12) would open in a
// session once the project is switched back to autoFollow: auto-follow would push it.
type Candidate struct {
	Session       string `json:"session"`
	User          string `json:"user"`
	Machine       string `json:"machine"`
	Checkout      string `json:"checkout"`
	Branch        string `json:"branch"`
	Head          string `json:"head"`
	Mapping       string `json:"mapping"`
	ProjectPartID string `json:"projectPartId"`
}

// ErrCandidatesChanged: the list the member confirmed is no longer the current one.
var ErrCandidatesChanged = errors.New("the parts auto-follow would push have changed")

// AutoFollowCandidates lists, from the latest snapshot of every session of the project,
// the mappings auto-follow would push (module 7, "Update mode and excluded branches"):
// each entry is evaluated again with AutoFollow on, unless the session's branch is
// excluded; mappings unmapped since the snapshot are left out. Sorted by session, then
// project part.
func AutoFollowCandidates(app core.App, projectID string) ([]Candidate, error) {
	project, err := app.FindRecordById(Projects, projectID)
	if err != nil {
		return nil, err
	}
	var excluded []string
	if err := project.UnmarshalJSONField("autoFollowExcludedBranches", &excluded); err != nil {
		return nil, fmt.Errorf("autoFollowExcludedBranches: %w", err)
	}
	mappings, err := Mappings(app, projectID)
	if err != nil {
		return nil, err
	}
	mapped := map[string]bool{}
	for _, m := range mappings {
		mapped[m.ID] = true
	}
	sessions, err := app.FindRecordsByFilter(Sessions, "project = {:project}", "id", 0, 0, dbx.Params{"project": projectID})
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, s := range sessions {
		raw := s.GetString("snapshot")
		if raw == "" || raw == "null" {
			continue
		}
		var snap snapshot.Snapshot
		if err := s.UnmarshalJSONField("snapshot", &snap); err != nil {
			return nil, fmt.Errorf("snapshot of session %s: %w", s.Id, err)
		}
		if snapshot.Excluded(snap.Branch, excluded) {
			continue
		}
		for _, e := range snap.Entries {
			if !mapped[e.MappingID] { // unmapped, or unmapped since the snapshot
				continue
			}
			in := e.Input
			in.AutoFollow = true
			if !status.Evaluate(in).AutoPush {
				continue
			}
			out = append(out, Candidate{
				Session:       s.Id,
				User:          s.GetString("user"),
				Machine:       s.GetString("machine"),
				Checkout:      s.GetString("checkout"),
				Branch:        snap.Branch,
				Head:          snap.Head,
				Mapping:       e.MappingID,
				ProjectPartID: e.ProjectPartID,
			})
		}
	}
	slices.SortFunc(out, func(a, b Candidate) int {
		if c := strings.Compare(a.Session, b.Session); c != 0 {
			return c
		}
		return strings.Compare(a.ProjectPartID, b.ProjectPartID)
	})
	return out, nil
}

// ConfirmAutoFollow switches the project to autoFollow after the member confirmed the
// list AutoFollowCandidates gave. When the list changed meanwhile (a new snapshot) it
// returns ErrCandidatesChanged with the current list, and the mode stays.
func ConfirmAutoFollow(app core.App, projectID string, confirmed []Candidate) ([]Candidate, error) {
	var current []Candidate
	err := app.RunInTransaction(func(tx core.App) error {
		var err error
		if current, err = AutoFollowCandidates(tx, projectID); err != nil {
			return err
		}
		if !slices.Equal(current, confirmed) {
			return ErrCandidatesChanged
		}
		project, err := tx.FindRecordById(Projects, projectID)
		if err != nil {
			return err
		}
		project.Set("updateMode", ModeAutoFollow)
		return tx.Save(project)
	})
	return current, err
}
