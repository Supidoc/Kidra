// Package snapshot collects the status inputs of every mapping in one checkout and
// evaluates them (detailed design, module 2, "Collecting the versions" and "Evaluation
// per session"). The instance side (pairs, pending pulls, own versions) comes in through
// small interfaces, so the package runs in the agent and in tests alike.
package snapshot

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"kidra/internal/collab/history"
	"kidra/internal/collab/partfile"
	"kidra/internal/collab/status"
	"kidra/internal/collab/writepath"
)

// Mapping is one record of projectPartMaps (module 7).
type Mapping struct {
	ID            string
	ProjectPartID string
	OwnPartID     string
}

// Pull is the state of a mapping's Kidra pull as the instance knows it.
type Pull struct {
	State status.PullState
	// RejectedAt is when the pull request was closed unmerged (State PullRejected).
	RejectedAt time.Time
}

// Own is an own part as the status needs it.
type Own struct {
	Exists  bool
	Active  bool
	Version string // own data hash, kd1:…
}

// Pairs lists the agreed pairs of the project on the instance, per mapping id.
type Pairs interface {
	Pairs(ctx context.Context) (map[string][]status.Pair, error)
}

// Pulls lists the pull state of the project's mappings, per mapping id; a mapping
// without an entry has no pull.
type Pulls interface {
	Pulls(ctx context.Context) (map[string]Pull, error)
}

// OwnVersions returns own parts by id; a missing id is a missing own part.
type OwnVersions interface {
	Own(ctx context.Context, ids []string) (map[string]Own, error)
}

// Options are the inputs of Collect.
type Options struct {
	Repo     history.Repo
	Mappings []Mapping
	Pairs    Pairs
	Pulls    Pulls
	Own      OwnVersions
	// AutoFollow is the project's update mode; ExcludedBranches its
	// autoFollowExcludedBranches globs (path.Match on the short branch name).
	AutoFollow       bool
	ExcludedBranches []string
	// PartialOffline: a partial clone whose batch fetch of missing part files failed;
	// counts as shallow.
	PartialOffline bool
	// Now stamps the pairs the agent appends; time.Now when nil.
	Now func() time.Time
}

// Entry is one project part folder or mapping of the checkout.
type Entry struct {
	ProjectPartID string
	MappingID     string // empty: unmapped
	Folder        string
	Input         status.Input
	Result        status.Result
	// Problems are the validation findings of an Invalid folder.
	Problems []partfile.Problem
	// Append are pairs the agent should record on the instance: anchored copies of
	// adopt pairs and a found-equal pair.
	Append []status.Pair
}

// Snapshot is the evaluated state of one checkout.
type Snapshot struct {
	Head    string
	Branch  string
	Entries []Entry
}

// OutboxData is what the agent puts in writepath.PairRecord.Data for a pair, so a pair
// waiting in the outbox counts as a candidate before the instance has it.
type OutboxData struct {
	Mapping  string         `json:"mapping"`
	Project  status.Version `json:"project"`
	Own      string         `json:"own"`
	Source   status.Source  `json:"source"`
	HeldBack []string       `json:"heldBack,omitempty"`
	Created  time.Time      `json:"created"`
}

// Collect evaluates every mapping and every project part folder of the checkout.
func Collect(ctx context.Context, opt Options) (Snapshot, error) {
	now := time.Now
	if opt.Now != nil {
		now = opt.Now
	}
	h, err := history.Open(ctx, opt.Repo)
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Head: h.Head(), Branch: h.Branch()}

	folders, err := readFolders(ctx, opt.Repo, h)
	if err != nil {
		return snap, err
	}
	pairs, err := opt.Pairs.Pairs(ctx)
	if err != nil {
		return snap, fmt.Errorf("pairs: %w", err)
	}
	pairs = mergePairs(pairs, readOutbox(h.CommonDir()))
	pulls, err := opt.Pulls.Pulls(ctx)
	if err != nil {
		return snap, fmt.Errorf("pulls: %w", err)
	}
	ownIDs := make([]string, 0, len(opt.Mappings))
	for _, m := range opt.Mappings {
		if m.OwnPartID != "" {
			ownIDs = append(ownIDs, m.OwnPartID)
		}
	}
	owns, err := opt.Own.Own(ctx, ownIDs)
	if err != nil {
		return snap, fmt.Errorf("own versions: %w", err)
	}

	autoFollow := opt.AutoFollow && !Excluded(h.Branch(), opt.ExcludedBranches)
	writable := h.Writable()
	shallow := h.Shallow() || opt.PartialOffline

	mapped := map[string]bool{}
	for _, m := range opt.Mappings {
		mapped[m.ProjectPartID] = true
		f := folders[m.ProjectPartID]
		e := Entry{ProjectPartID: m.ProjectPartID, MappingID: m.ID, Folder: history.PartsDir + "/" + m.ProjectPartID}
		in := status.Input{Mapped: true, AutoFollow: autoFollow, GitWritable: writable, Shallow: shallow}
		own := owns[m.OwnPartID]
		in.OwnActive = own.Exists && own.Active
		in.Own = own.Version
		mp := pairs[m.ID]
		in.Pull = pullState(pulls[m.ID], mp)

		if f != nil {
			in.FolderState = f.state
			e.Problems = f.problems
			if f.state != status.Invalid {
				v := f.version
				in.Project = &v
			}
			if f.state == status.Uncommitted && !f.inHead && hasAdoptTree(mp, f.tree) {
				in.FolderState = status.AdoptedUncommitted
			}
			if in.FolderState == status.Committed {
				in.LastCommit, _ = h.LastChange(e.Folder)
			}
		}
		if len(mp) > 0 {
			pick, err := h.PickBase(ctx, history.Mapping{Folder: e.Folder, Pairs: mp, Project: in.Project})
			if err != nil {
				return snap, fmt.Errorf("base of %s: %w", m.ProjectPartID, err)
			}
			in.Base = pick.Base
			for _, p := range pick.Append {
				p.Mapping = m.ID // a copy keeps the adopt pair's creation time
				e.Append = append(e.Append, p)
			}
			if in.Project != nil {
				if in.Behind, err = h.Behind(ctx, mp, *in.Project); err != nil {
					return snap, err
				}
			}
		}
		e.Input = in
		e.Result = status.Evaluate(in)
		if add := e.Result.AddPair; add != nil {
			add.Mapping = m.ID
			add.Created = now()
			if add.Fingerprint, err = h.Fingerprint(ctx, add.Commit, e.Folder); err != nil {
				return snap, err
			}
			e.Append = append(e.Append, *add)
		}
		snap.Entries = append(snap.Entries, e)
	}
	ids := make([]string, 0, len(folders))
	for id := range folders {
		if !mapped[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		f := folders[id]
		in := status.Input{FolderState: f.state}
		if f.state != status.Invalid {
			v := f.version
			in.Project = &v
		}
		snap.Entries = append(snap.Entries, Entry{ProjectPartID: id, Folder: history.PartsDir + "/" + id,
			Input: in, Result: status.Evaluate(in), Problems: f.problems})
	}
	return snap, nil
}

// pullState applies the exit of rule 3: a rejected pull stays rejected only while the
// newest pair of the mapping is older than the rejection.
func pullState(p Pull, pairs []status.Pair) status.PullState {
	if p.State != status.PullRejected {
		return p.State
	}
	for _, q := range pairs {
		if q.Created.After(p.RejectedAt) {
			return status.PullNone
		}
	}
	return status.PullRejected
}

func hasAdoptTree(pairs []status.Pair, tree string) bool {
	for _, p := range pairs {
		if p.Commit == "" && p.TreeID != "" && p.TreeID == tree {
			return true
		}
	}
	return false
}

// Excluded reports whether auto-follow is off for the branch (refs/heads/… or a short
// name): its short name matches one of the globs with path.Match, where * doesn't
// cross /. A detached HEAD (empty branch) matches nothing.
func Excluded(branch string, patterns []string) bool {
	short := strings.TrimPrefix(branch, "refs/heads/")
	if short == "" {
		return false
	}
	for _, p := range patterns {
		if ok, err := path.Match(p, short); err == nil && ok {
			return true
		}
	}
	return false
}

// mergePairs adds outbox pairs the instance doesn't hold yet (same mapping, versions,
// commit and tree id).
func mergePairs(instance map[string][]status.Pair, outbox []status.Pair) map[string][]status.Pair {
	type key struct {
		mapping, commit, tree, own string
		project                    status.Version
	}
	out := make(map[string][]status.Pair, len(instance))
	seen := map[key]bool{}
	for m, ps := range instance {
		for _, p := range ps {
			p.Mapping = m
			seen[key{m, p.Commit, p.TreeID, p.Own, p.Project}] = true
			out[m] = append(out[m], p)
		}
	}
	for _, p := range outbox {
		k := key{p.Mapping, p.Commit, p.TreeID, p.Own, p.Project}
		if p.Mapping == "" || seen[k] {
			continue
		}
		seen[k] = true
		out[p.Mapping] = append(out[p.Mapping], p)
	}
	return out
}

// readOutbox reads the pairs waiting in <common dir>/kidra/outbox (module 6). Files that
// don't parse are skipped; the write path keeps retrying them.
func readOutbox(commonDir string) []status.Pair {
	dir := filepath.Join(commonDir, "kidra", "outbox")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []status.Pair
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var rec writepath.PairRecord
		var d OutboxData
		if json.Unmarshal(data, &rec) != nil || len(rec.Data) == 0 || json.Unmarshal(rec.Data, &d) != nil {
			continue
		}
		out = append(out, status.Pair{
			ID:          "outbox:" + strings.TrimSuffix(name, ".json"),
			Mapping:     d.Mapping,
			Project:     d.Project,
			Own:         d.Own,
			Commit:      rec.Commit,
			TreeID:      rec.Tree,
			Fingerprint: rec.Fingerprint,
			HeldBack:    d.HeldBack,
			Source:      d.Source,
			Created:     d.Created,
		})
	}
	return out
}
