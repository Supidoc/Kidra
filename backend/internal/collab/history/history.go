// Package history reads a checkout's git history for the status of its mappings
// (detailed design, module 2, "Picking the base"): it picks each mapping's base from its
// agreed pairs, anchors adopt pairs and rewritten commits, and tells whether HEAD is
// behind another branch.
//
// HEAD's commit graph is loaded once per HEAD and kept in <git dir>/kidra/cache/graph,
// extended when HEAD moves forward and rebuilt when it doesn't; ancestry is checked in
// memory. A History is not safe for concurrent use.
package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"kidra/internal/collab/status"
)

// History is one checkout's history at one HEAD.
type History struct {
	repo      Repo
	top       string // working tree root
	gitDir    string
	commonDir string
	branch    string // refs/heads/…, empty when detached
	g         *graph // nil when HEAD is unborn

	fingerprints kvCache // "<commit> <folder>" → fingerprint ("" for no change)
	versions     kvCache // "<commit> <folder>" → project version at that commit

	aheadDone bool
	ahead     map[string]bool // commits in branches HEAD is an ancestor of, not in HEAD
}

// Open reads the repository state and loads HEAD's graph.
func Open(ctx context.Context, repo Repo) (*History, error) {
	out, err := repo.Git(ctx, Call{}, "rev-parse", "--path-format=absolute",
		"--show-toplevel", "--absolute-git-dir", "--git-common-dir", "--is-shallow-repository")
	if err != nil {
		return nil, fmt.Errorf("not a git working tree: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 4 || lines[0] == "" {
		return nil, fmt.Errorf("not a git working tree (rev-parse: %q)", out)
	}
	h := &History{repo: repo, top: lines[0], gitDir: lines[1], commonDir: lines[2]}
	shallow := lines[3] == "true"
	cache := filepath.Join(h.gitDir, "kidra", "cache")
	h.fingerprints.file = filepath.Join(cache, "fingerprints")
	h.versions.file = filepath.Join(cache, "projectversions")

	if b, err := repo.Git(ctx, Call{}, "symbolic-ref", "-q", "HEAD"); err == nil {
		h.branch = strings.TrimSpace(string(b))
	}
	head, err := repo.Git(ctx, Call{}, "rev-parse", "-q", "--verify", "HEAD^{commit}")
	if err != nil {
		return h, nil // unborn branch: no history, every pair unreachable
	}
	h.g, err = loadGraph(ctx, repo, filepath.Join(cache, "graph"), strings.TrimSpace(string(head)), shallow)
	if err != nil {
		return nil, err
	}
	return h, nil
}

// Head returns HEAD's commit, empty when the branch is unborn.
func (h *History) Head() string {
	if h.g == nil {
		return ""
	}
	return h.g.head
}

// Branch returns the checked-out branch (refs/heads/…), empty when HEAD is detached.
func (h *History) Branch() string { return h.branch }

// Shallow reports a shallow clone.
func (h *History) Shallow() bool { return h.g != nil && h.g.shallow }

// Top is the working tree root.
func (h *History) Top() string { return h.top }

// GitDir and CommonDir are the per-worktree and the shared git folder.
func (h *History) GitDir() string    { return h.gitDir }
func (h *History) CommonDir() string { return h.commonDir }

// busyMarkers are the files git leaves in the git dir while an operation runs.
var busyMarkers = []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-merge", "rebase-apply"}

// Writable reports whether Kidra may commit here: HEAD on a branch and no merge,
// rebase, cherry-pick, revert or bisect in progress. It reads the git dir now.
func (h *History) Writable() bool {
	if h.branch == "" {
		return false
	}
	for _, m := range busyMarkers {
		if _, err := os.Lstat(filepath.Join(h.gitDir, m)); err == nil {
			return false
		}
	}
	return true
}

// LastChange returns the commit nearest to HEAD on its first-parent chain that changed
// the folder.
func (h *History) LastChange(folder string) (string, bool) {
	if h.g == nil {
		return "", false
	}
	c, ok := h.g.lastChange(folder)
	if !ok {
		return "", false
	}
	return h.g.ids[c], true
}

// Fingerprint returns the change fingerprint of a commit in HEAD's history for the
// folder: git diff-tree -p <first parent> <commit> -- <folder> | git patch-id --stable,
// empty when the commit didn't change the folder.
func (h *History) Fingerprint(ctx context.Context, commit, folder string) (string, error) {
	if h.g == nil {
		return "", errors.New("no history")
	}
	c, ok := h.g.has(commit)
	if !ok {
		return "", fmt.Errorf("commit %s is not in HEAD's history", commit)
	}
	fps, err := h.fingerprintsOf(ctx, folder, []int32{c})
	if err != nil {
		return "", err
	}
	return fps[c], nil
}

// Mapping is what PickBase needs of one mapping.
type Mapping struct {
	// Folder is the part folder, .kidra/parts/<project part id>.
	Folder string
	// Pairs are the mapping's agreed pairs: the instance's and the outbox's.
	Pairs []status.Pair
	// Project is the current project version, nil when the folder isn't in the
	// checkout or is invalid.
	Project *status.Version
}

// Pick is the outcome of PickBase.
type Pick struct {
	Base *status.Base
	// Append holds anchored copies of adopt pairs the agent should record (pairs are
	// never changed). A copy already among the pairs is not repeated.
	Append []status.Pair
}

type candidate struct {
	pair   status.Pair
	commit int32 // in HEAD's history, -1 when not reachable
	exact  status.Exactness
}

// PickBase returns the base of one mapping in this checkout.
func (h *History) PickBase(ctx context.Context, m Mapping) (Pick, error) {
	var pick Pick
	if len(m.Pairs) == 0 {
		return pick, nil
	}
	cands := make([]candidate, 0, len(m.Pairs))
	var adopt []status.Pair
	for _, p := range m.Pairs {
		if p.Commit == "" {
			if p.TreeID != "" {
				adopt = append(adopt, p)
			}
			continue
		}
		cands = append(cands, candidate{pair: p, commit: -1})
	}

	if h.g != nil {
		// 2. Adopt pairs: anchor at the oldest commit of the latest run whose folder has
		// the pair's tree id.
		for _, p := range adopt {
			c, ok, err := h.adoptAnchor(ctx, m.Folder, p.TreeID)
			if err != nil {
				return pick, err
			}
			if !ok {
				continue
			}
			anchored := p
			anchored.ID = ""
			anchored.Commit = h.g.ids[c]
			if anchored.Fingerprint, err = h.Fingerprint(ctx, anchored.Commit, m.Folder); err != nil {
				return pick, err
			}
			if !hasAnchored(cands, anchored) {
				pick.Append = append(pick.Append, anchored)
				cands = append(cands, candidate{pair: anchored, commit: -1})
			}
		}
		// Reachable by commit; else 3. by fingerprint.
		var lost []int
		for i := range cands {
			if c, ok := h.g.has(cands[i].pair.Commit); ok {
				cands[i].commit, cands[i].exact = c, status.ExactCommit
			} else if cands[i].pair.Fingerprint != "" {
				lost = append(lost, i)
			}
		}
		if len(lost) > 0 {
			byFP, err := h.fingerprintIndex(ctx, m.Folder)
			if err != nil {
				return pick, err
			}
			for _, i := range lost {
				if c, ok := byFP[cands[i].pair.Fingerprint]; ok {
					cands[i].commit, cands[i].exact = c, status.ExactFingerprint
				}
			}
		}
	}

	// 4. Exact: the maxima of the reachable candidates.
	if base := h.maxima(cands, m.Project); base != nil {
		pick.Base = base
		return pick, nil
	}

	// 5. Weak: the newest candidate whose project version appears in HEAD's history.
	all := make([]status.Pair, 0, len(m.Pairs)+len(pick.Append))
	all = append(all, m.Pairs...)
	all = append(all, pick.Append...)
	seen, err := h.historyVersions(ctx, m.Folder)
	if err != nil {
		return pick, err
	}
	var best *status.Pair
	for i := range all {
		if seen[all[i].Project] && (best == nil || newer(all[i], *best)) {
			best = &all[i]
		}
	}
	if best != nil {
		pick.Base = &status.Base{Pair: *best, Exactness: status.Weak}
	}
	return pick, nil
}

func hasAnchored(cands []candidate, p status.Pair) bool {
	for _, c := range cands {
		q := c.pair
		if q.Commit == p.Commit && q.TreeID == p.TreeID && q.Project == p.Project && q.Own == p.Own {
			return true
		}
	}
	return false
}

// newer orders pairs by creation time, then id, for a stable "newest".
func newer(a, b status.Pair) bool {
	if !a.Created.Equal(b.Created) {
		return a.Created.After(b.Created)
	}
	return a.ID > b.ID
}

// maxima implements step 4. Several pairs on one commit: the newest. Maxima with the
// same versions count as one. Several distinct ones: the one equal to the current
// project version if exactly one is, else weak (the newest).
func (h *History) maxima(cands []candidate, project *status.Version) *status.Base {
	perCommit := map[int32]candidate{}
	for _, c := range cands {
		if c.commit < 0 {
			continue
		}
		if old, ok := perCommit[c.commit]; !ok || newer(c.pair, old.pair) {
			perCommit[c.commit] = c
		}
	}
	if len(perCommit) == 0 {
		return nil
	}
	var max []candidate
	for c, cand := range perCommit {
		dominated := false
		for d := range perCommit {
			if d != c && h.g.isAncestor(c, d) {
				dominated = true
				break
			}
		}
		if !dominated {
			max = append(max, cand)
		}
	}
	type key struct {
		p   status.Version
		own string
	}
	groups := map[key]candidate{}
	for _, c := range max {
		k := key{c.pair.Project, c.pair.Own}
		if old, ok := groups[k]; !ok || betterOfSame(c, old) {
			groups[k] = c
		}
	}
	if len(groups) == 1 {
		for _, c := range groups {
			return &status.Base{Pair: c.pair, Exactness: c.exact}
		}
	}
	var match []candidate
	var newest candidate
	first := true
	for _, c := range groups {
		if project != nil && c.pair.Project == *project {
			match = append(match, c)
		}
		if first || newer(c.pair, newest.pair) {
			newest, first = c, false
		}
	}
	if len(match) == 1 {
		return &status.Base{Pair: match[0].pair, Exactness: match[0].exact}
	}
	return &status.Base{Pair: newest.pair, Exactness: status.Weak}
}

// betterOfSame picks the representative of equal maxima: an exact commit over a
// fingerprint match, then the newest.
func betterOfSame(a, b candidate) bool {
	if a.exact != b.exact {
		return a.exact < b.exact
	}
	return newer(a.pair, b.pair)
}

// adoptAnchor finds the oldest commit of the latest unbroken run of commits on HEAD's
// first-parent chain whose folder has the tree id. Only the folder's current life
// counts: a run before a commit that removed the folder is not used.
func (h *History) adoptAnchor(ctx context.Context, folder, tree string) (int32, bool, error) {
	changes := h.g.firstParentChanges(folder) // nearest to HEAD first
	if len(changes) == 0 {
		return -1, false, nil
	}
	var in bytes.Buffer
	for _, c := range changes {
		fmt.Fprintf(&in, "%s:%s\n", h.g.ids[c], folder)
	}
	out, err := h.repo.Git(ctx, Call{Stdin: &in}, "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return -1, false, fmt.Errorf("cat-file: %w", err)
	}
	trees := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(trees) != len(changes) {
		return -1, false, fmt.Errorf("cat-file: %d answers for %d commits", len(trees), len(changes))
	}
	found := -1
	for i, line := range trees {
		id, typ, _ := strings.Cut(line, " ")
		match := typ == "tree" && id == tree
		if found < 0 {
			if match {
				found = i
			} else if typ != "tree" {
				// The folder was removed here: an earlier life is never the anchor
				// (the pair was written for the folder as it is now).
				return -1, false, nil
			}
			continue
		}
		if !match {
			break
		}
		found = i
	}
	if found < 0 {
		return -1, false, nil
	}
	return changes[found], true, nil
}

// fingerprintIndex maps the change fingerprints of every commit in HEAD's history that
// changed the folder to the commit; several commits with one fingerprint: the newest.
func (h *History) fingerprintIndex(ctx context.Context, folder string) (map[string]int32, error) {
	cs := append([]int32(nil), h.g.changed[folder]...)
	fps, err := h.fingerprintsOf(ctx, folder, cs)
	if err != nil {
		return nil, err
	}
	h.g.newestFirst(cs)
	idx := map[string]int32{}
	for _, c := range cs {
		if fp := fps[c]; fp != "" {
			if _, ok := idx[fp]; !ok {
				idx[fp] = c
			}
		}
	}
	return idx, nil
}

// fingerprintsOf computes the fingerprints of commits for one folder, from the cache
// or with one diff-tree and one patch-id call for all missing ones.
func (h *History) fingerprintsOf(ctx context.Context, folder string, cs []int32) (map[int32]string, error) {
	res := make(map[int32]string, len(cs))
	var missing []int32
	for _, c := range cs {
		if fp, ok := h.fingerprints.get(h.g.ids[c] + " " + folder); ok {
			res[c] = fp
		} else {
			missing = append(missing, c)
		}
	}
	if len(missing) == 0 {
		return res, nil
	}
	var in bytes.Buffer
	var run []int32
	for _, c := range missing {
		ps := h.g.parents[c]
		if len(ps) == 0 && h.g.shallow {
			// A shallow boundary commit: git doesn't hold its parents, so its change
			// can't be computed (and isn't cached).
			res[c] = ""
			continue
		}
		run = append(run, c)
		in.WriteString(h.g.ids[c])
		if len(ps) > 0 {
			in.WriteByte(' ')
			in.WriteString(h.g.ids[ps[0]])
		}
		in.WriteByte('\n')
	}
	if len(run) == 0 {
		return res, nil
	}
	return h.runFingerprints(ctx, folder, res, run, &in)
}

func (h *History) runFingerprints(ctx context.Context, folder string, res map[int32]string, cs []int32, in *bytes.Buffer) (map[int32]string, error) {
	diff, err := h.repo.Git(ctx, Call{Stdin: in}, "diff-tree", "-p", "--stdin", "--root", "--no-renames", "--", folder)
	if err != nil {
		return nil, fmt.Errorf("diff-tree: %w", err)
	}
	got := map[string]string{}
	if len(diff) > 0 {
		out, err := h.repo.Git(ctx, Call{Stdin: bytes.NewReader(diff)}, "patch-id", "--stable")
		if err != nil {
			return nil, fmt.Errorf("patch-id: %w", err)
		}
		for line := range strings.Lines(string(out)) {
			f := strings.Fields(line)
			if len(f) == 2 {
				got[f[1]] = f[0]
			}
		}
	}
	store := make(map[string]string, len(cs))
	for _, c := range cs {
		fp := got[h.g.ids[c]]
		res[c] = fp
		store[h.g.ids[c]+" "+folder] = fp
	}
	h.fingerprints.put(store)
	return res, nil
}

// historyVersions returns the project versions the folder had at the commits in HEAD's
// history that changed it, read from the committed part.json's hash fields.
func (h *History) historyVersions(ctx context.Context, folder string) (map[status.Version]bool, error) {
	seen := map[status.Version]bool{}
	if h.g == nil {
		return seen, nil
	}
	var missing []int32
	for _, c := range h.g.changed[folder] {
		if v, ok := h.versions.get(h.g.ids[c] + " " + folder); ok {
			if d, p, ok := strings.Cut(v, " "); ok {
				seen[status.Version{Data: d, Display: p}] = true
			}
		} else {
			missing = append(missing, c)
		}
	}
	if len(missing) == 0 {
		return seen, nil
	}
	var in bytes.Buffer
	for _, c := range missing {
		fmt.Fprintf(&in, "%s:%s/part.json\n", h.g.ids[c], folder)
	}
	out, err := h.repo.Git(ctx, Call{Stdin: &in}, "cat-file", "--batch")
	if err != nil {
		return nil, fmt.Errorf("cat-file: %w", err)
	}
	store := map[string]string{}
	for _, c := range missing {
		var content []byte
		content, out, err = nextBatchObject(out)
		if err != nil {
			return nil, err
		}
		v := ""
		if content != nil {
			var pj struct {
				Hash struct {
					Data    string `json:"data"`
					Display string `json:"display"`
				} `json:"hash"`
			}
			if json.Unmarshal(content, &pj) == nil && pj.Hash.Data != "" && pj.Hash.Display != "" &&
				!strings.Contains(pj.Hash.Data, " ") && !strings.Contains(pj.Hash.Display, " ") {
				v = pj.Hash.Data + " " + pj.Hash.Display
				seen[status.Version{Data: pj.Hash.Data, Display: pj.Hash.Display}] = true
			}
		}
		store[h.g.ids[c]+" "+folder] = v
	}
	h.versions.put(store)
	return seen, nil
}

// nextBatchObject splits one answer off cat-file --batch output: the content of a
// blob, or nil for a missing object (a commit that deleted the folder).
func nextBatchObject(out []byte) (content, rest []byte, err error) {
	header, rest, ok := bytes.Cut(out, []byte("\n"))
	if !ok {
		return nil, nil, errors.New("cat-file: truncated output")
	}
	f := strings.Fields(string(header))
	if len(f) == 2 && f[1] == "missing" || len(f) == 2 && f[1] == "ambiguous" {
		return nil, rest, nil
	}
	if len(f) != 3 {
		return nil, nil, fmt.Errorf("cat-file: unexpected header %q", header)
	}
	var size int
	if _, err := fmt.Sscanf(f[2], "%d", &size); err != nil || size < 0 || size+1 > len(rest) {
		return nil, nil, fmt.Errorf("cat-file: bad size in %q", header)
	}
	if f[1] != "blob" {
		return nil, rest[size+1:], nil
	}
	return rest[:size], rest[size+1:], nil
}
