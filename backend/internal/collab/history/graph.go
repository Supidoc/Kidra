package history

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PartsDir is the folder of the project part folders; every part folder is
// PartsDir/<id>.
const PartsDir = ".kidra/parts"

// graph is HEAD's commit graph in memory: every commit reachable from HEAD with its
// parents, and per part folder the commits whose first-parent diff changed it.
type graph struct {
	head    string
	shallow bool
	ids     []string
	index   map[string]int32
	parents [][]int32
	gen     []int32            // generation number: 1 + the largest of the parents'
	changed map[string][]int32 // part folder → commits that changed it

	fpPos []int32 // position on HEAD's first-parent chain (0 = HEAD), -1 off it

	// visit marks for ancestry walks: visited[i] == epoch means seen in this walk.
	visited []uint32
	epoch   uint32
}

func newGraph(head string, shallow bool) *graph {
	return &graph{head: head, shallow: shallow, index: map[string]int32{}, changed: map[string][]int32{}}
}

// add records a commit; parents are linked in finish, so commits can come in any order.
func (g *graph) add(id string) int32 {
	if i, ok := g.index[id]; ok {
		return i
	}
	i := int32(len(g.ids))
	g.ids = append(g.ids, id)
	g.index[id] = i
	g.parents = append(g.parents, nil)
	return i
}

// rawParents keeps the parent ids until finish resolves them.
type rawGraph struct {
	*graph
	raw map[int32][]string
}

func (r *rawGraph) commit(fields []string) {
	i := r.add(fields[0])
	if len(fields) > 1 {
		r.raw[i] = fields[1:]
	}
}

// finish resolves parents (a parent outside the graph, as at a shallow boundary, is
// dropped), computes generation numbers and the first-parent chain.
func (r *rawGraph) finish() {
	g := r.graph
	for i, ps := range r.raw {
		g.parents[i] = g.parents[i][:0]
		for _, p := range ps {
			if j, ok := g.index[p]; ok {
				g.parents[i] = append(g.parents[i], j)
			}
		}
	}
	n := len(g.ids)
	g.gen = make([]int32, n)
	// Iterative post-order: a commit's generation needs its parents' first.
	stack := make([]int32, 0, 64)
	for start := 0; start < n; start++ {
		if g.gen[start] != 0 {
			continue
		}
		stack = append(stack[:0], int32(start))
		for len(stack) > 0 {
			c := stack[len(stack)-1]
			if g.gen[c] != 0 {
				stack = stack[:len(stack)-1]
				continue
			}
			ready := true
			var max int32
			for _, p := range g.parents[c] {
				switch {
				case g.gen[p] == 0:
					ready = false
					stack = append(stack, p)
				case g.gen[p] > max:
					max = g.gen[p]
				}
			}
			if ready {
				g.gen[c] = max + 1
				stack = stack[:len(stack)-1]
			}
		}
	}
	g.fpPos = make([]int32, n)
	for i := range g.fpPos {
		g.fpPos[i] = -1
	}
	if h, ok := g.index[g.head]; ok {
		for pos := int32(0); ; pos++ {
			g.fpPos[h] = pos
			if len(g.parents[h]) == 0 {
				break
			}
			h = g.parents[h][0]
		}
	}
	g.visited = make([]uint32, n)
	for f, cs := range g.changed {
		g.changed[f] = dedupe(cs)
	}
}

func dedupe(cs []int32) []int32 {
	seen := make(map[int32]bool, len(cs))
	out := cs[:0]
	for _, c := range cs {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

func (g *graph) has(id string) (int32, bool) {
	i, ok := g.index[id]
	return i, ok
}

// isAncestor reports whether a is an ancestor of b (a != b), walking down from b and
// skipping commits whose generation is too low to reach a.
func (g *graph) isAncestor(a, b int32) bool {
	if a == b || g.gen[a] >= g.gen[b] {
		return false
	}
	g.epoch++
	if g.epoch == 0 { // wrapped: clear the marks
		clear(g.visited)
		g.epoch = 1
	}
	stack := []int32{b}
	g.visited[b] = g.epoch
	for len(stack) > 0 {
		c := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, p := range g.parents[c] {
			if p == a {
				return true
			}
			if g.visited[p] == g.epoch || g.gen[p] <= g.gen[a] {
				continue
			}
			g.visited[p] = g.epoch
			stack = append(stack, p)
		}
	}
	return false
}

// lastChange returns the commit nearest to HEAD on the first-parent chain that changed
// the folder.
func (g *graph) lastChange(folder string) (int32, bool) {
	best, pos := int32(-1), int32(-1)
	for _, c := range g.changed[folder] {
		if p := g.fpPos[c]; p >= 0 && (pos < 0 || p < pos) {
			best, pos = c, p
		}
	}
	return best, best >= 0
}

// firstParentChanges lists the commits on the first-parent chain that changed the
// folder, nearest to HEAD first.
func (g *graph) firstParentChanges(folder string) []int32 {
	var out []int32
	for _, c := range g.changed[folder] {
		if g.fpPos[c] >= 0 {
			out = append(out, c)
		}
	}
	sortBy(out, func(c int32) int32 { return g.fpPos[c] })
	return out
}

// newestFirst orders commits by generation, highest first (descendants before
// ancestors), ties by id for a stable result.
func (g *graph) newestFirst(cs []int32) {
	sortBy(cs, func(c int32) int32 { return -g.gen[c] })
}

func sortBy(cs []int32, key func(int32) int32) {
	// insertion sort: lists are short (commits of one part folder)
	for i := 1; i < len(cs); i++ {
		for j := i; j > 0 && key(cs[j]) < key(cs[j-1]); j-- {
			cs[j], cs[j-1] = cs[j-1], cs[j]
		}
	}
}

// ---- loading ----

const graphMagic = "kidra-history-graph 1"

// loadGraph returns HEAD's graph: from the cache when it is for this HEAD, extended
// when HEAD moved forward from the cached one, else rebuilt. The cache is rewritten
// whenever it changed.
func loadGraph(ctx context.Context, repo Repo, cacheFile, head string, shallow bool) (*graph, error) {
	r := &rawGraph{graph: newGraph(head, shallow), raw: map[int32][]string{}}
	oldHead, cachedShallow, ok := readGraphCache(cacheFile, r)
	switch {
	case ok && oldHead == head && !shallow && !cachedShallow:
		r.finish()
		return r.graph, nil
	case ok && !shallow && !cachedShallow && isAncestor(ctx, repo, oldHead, head):
		if err := scan(ctx, repo, r, head, "^"+oldHead); err != nil {
			return nil, err
		}
	default:
		r = &rawGraph{graph: newGraph(head, shallow), raw: map[int32][]string{}}
		if err := scan(ctx, repo, r, head); err != nil {
			return nil, err
		}
	}
	r.finish()
	_ = writeGraphCache(cacheFile, r) // a cache that can't be written is only slower
	return r.graph, nil
}

func isAncestor(ctx context.Context, repo Repo, a, b string) bool {
	_, err := repo.Git(ctx, Call{}, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// scan adds the commits of rev-list <revs> and the part folder changes among them.
func scan(ctx context.Context, repo Repo, r *rawGraph, revs ...string) error {
	out, err := repo.Git(ctx, Call{}, append([]string{"rev-list", "--parents"}, revs...)...)
	if err != nil {
		return fmt.Errorf("rev-list: %w", err)
	}
	for line := range bytes.Lines(out) {
		fields := strings.Fields(string(line))
		if len(fields) > 0 {
			r.commit(fields)
		}
	}
	args := []string{"log", "--format=%x00%H", "-z", "--name-only", "--full-history",
		"--diff-merges=first-parent", "--no-renames"}
	args = append(append(args, revs...), "--", PartsDir+"/")
	out, err = repo.Git(ctx, Call{}, args...)
	if err != nil {
		return fmt.Errorf("log: %w", err)
	}
	parseChanges(out, func(commit, folder string) {
		if i, ok := r.index[commit]; ok {
			r.changed[folder] = append(r.changed[folder], i)
		}
	})
	return nil
}

// parseChanges reads log --format=%x00%H -z --name-only output: records of an empty
// token, the commit id, then the changed paths.
func parseChanges(out []byte, fn func(commit, folder string)) {
	var commit string
	var last string
	for tok := range strings.SplitSeq(string(out), "\x00") {
		tok = strings.TrimLeft(tok, "\n")
		switch {
		case tok == "":
		case isHex(tok) && (len(tok) == 40 || len(tok) == 64) && !strings.Contains(tok, "/"):
			commit, last = tok, ""
		case commit != "":
			if f := folderOf(tok); f != "" && f != last {
				fn(commit, f)
				last = f
			}
		}
	}
}

// folderOf returns the part folder a path is in, "" when it isn't in one.
func folderOf(p string) string {
	rest, ok := strings.CutPrefix(p, PartsDir+"/")
	if !ok {
		return ""
	}
	id, _, ok := strings.Cut(rest, "/")
	if !ok || id == "" {
		return ""
	}
	return PartsDir + "/" + id
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return s != ""
}

// Cache format (text, one record per line):
//
//	kidra-history-graph 1
//	head <id> <shallow 0|1>
//	c <commit> <parent>…
//	f <folder> <commit>…
func readGraphCache(file string, r *rawGraph) (head string, shallow, ok bool) {
	f, err := os.Open(file)
	if err != nil {
		return "", false, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<16), 1<<26)
	if !sc.Scan() || sc.Text() != graphMagic {
		return "", false, false
	}
	if !sc.Scan() {
		return "", false, false
	}
	hf := strings.Fields(sc.Text())
	if len(hf) != 3 || hf[0] != "head" {
		return "", false, false
	}
	head, shallow = hf[1], hf[2] == "1"
	folders := map[string][]string{}
	complete := false
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "c":
			if len(fields) < 2 {
				return "", false, false
			}
			r.commit(fields[1:])
		case "f":
			if len(fields) < 2 {
				return "", false, false
			}
			folders[fields[1]] = fields[2:]
		case "end":
			complete = true
		}
	}
	if sc.Err() != nil || !complete {
		// a torn write: start over
		*r = rawGraph{graph: newGraph(r.head, r.shallow), raw: map[int32][]string{}}
		return "", false, false
	}
	for folder, ids := range folders {
		for _, id := range ids {
			if i, ok := r.index[id]; ok {
				r.changed[folder] = append(r.changed[folder], i)
			}
		}
	}
	return head, shallow, true
}

func writeGraphCache(file string, r *rawGraph) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".graph-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	w := bufio.NewWriterSize(tmp, 1<<16)
	shallow := "0"
	if r.shallow {
		shallow = "1"
	}
	fmt.Fprintf(w, "%s\nhead %s %s\n", graphMagic, r.head, shallow)
	for i, id := range r.ids {
		w.WriteString("c ")
		w.WriteString(id)
		for _, p := range r.parents[i] {
			w.WriteByte(' ')
			w.WriteString(r.ids[p])
		}
		w.WriteByte('\n')
	}
	for folder, cs := range r.changed {
		w.WriteString("f ")
		w.WriteString(folder)
		for _, c := range cs {
			w.WriteByte(' ')
			w.WriteString(r.ids[c])
		}
		w.WriteByte('\n')
	}
	w.WriteString("end\n")
	if err := w.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
