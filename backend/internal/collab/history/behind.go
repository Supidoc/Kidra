package history

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"kidra/internal/collab/status"
)

// Behind reports whether HEAD is behind another branch for a mapping: some local or
// remote-tracking branch B other than the current one has HEAD as an ancestor, and one
// of the pairs has its commit in B but not in HEAD with a project version other than
// the current one. Stash, tags and notes are never read.
func (h *History) Behind(ctx context.Context, pairs []status.Pair, current status.Version) (bool, error) {
	if h.g == nil || len(pairs) == 0 {
		return false, nil
	}
	if err := h.loadAhead(ctx); err != nil {
		return false, err
	}
	for _, p := range pairs {
		if p.Commit != "" && h.ahead[p.Commit] && p.Project != current {
			return true, nil
		}
	}
	return false, nil
}

// loadAhead collects, once per History, the commits of every branch HEAD is an
// ancestor of that are not in HEAD, with one for-each-ref and one rev-list call.
func (h *History) loadAhead(ctx context.Context) error {
	if h.aheadDone {
		return nil
	}
	h.aheadDone = true
	h.ahead = map[string]bool{}
	out, err := h.repo.Git(ctx, Call{}, "for-each-ref", "--format=%(objectname) %(objecttype) %(refname) %(symref)",
		"refs/heads/", "refs/remotes/")
	if err != nil {
		return fmt.Errorf("for-each-ref: %w", err)
	}
	var tips []string
	seen := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != "commit" || len(f) > 3 || f[2] == h.branch {
			continue // not a commit, a symbolic ref (origin/HEAD), or the current branch
		}
		tip := f[0]
		if _, inHead := h.g.has(tip); inHead || seen[tip] {
			continue // HEAD itself or one of its ancestors, or already listed
		}
		seen[tip] = true
		tips = append(tips, tip)
	}
	if len(tips) == 0 {
		return nil
	}
	in := strings.Join(append(tips, "^"+h.g.head), "\n") + "\n"
	out, err = h.repo.Git(ctx, Call{Stdin: strings.NewReader(in)}, "rev-list", "--parents", "--stdin")
	if err != nil {
		return fmt.Errorf("rev-list: %w", err)
	}
	parents := map[string][]string{}
	for line := range bytes.Lines(out) {
		f := strings.Fields(string(line))
		if len(f) > 0 {
			parents[f[0]] = f[1:]
		}
	}
	// Per tip, walk its commits outside HEAD; HEAD is an ancestor when one of them has
	// HEAD as a parent.
	for _, tip := range tips {
		visited := map[string]bool{tip: true}
		stack := []string{tip}
		reaches := false
		for len(stack) > 0 {
			c := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			for _, p := range parents[c] {
				if p == h.g.head {
					reaches = true
				}
				if _, ok := parents[p]; ok && !visited[p] {
					visited[p] = true
					stack = append(stack, p)
				}
			}
		}
		if reaches {
			for c := range visited {
				h.ahead[c] = true
			}
		}
	}
	return nil
}
