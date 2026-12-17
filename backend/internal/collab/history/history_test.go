package history

import (
	"os"
	"path/filepath"
	"testing"

	"kidra/internal/collab/status"
)

// UT-35: a pair on an ancestor of HEAD is exact; one on another branch only is
// ignored; after a reset the base falls back to the older pair.
func TestUT35Graph(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	c1 := r.commitPart("v1")
	p1 := r.pairAt("p1", c1, "v1", "o1", 1)
	r.commitOther("a")

	// A pair on another branch only.
	r.git("switch", "-q", "-c", "side")
	cs := r.commitPart("vs")
	ps := r.pairAt("ps", cs, "vs", "os", 5)
	r.git("switch", "-q", "main")

	wantBase(t, r.pick([]status.Pair{p1, ps}, "v1"), "p1", status.ExactCommit)
	if p := r.pick([]status.Pair{ps}, "v1"); p.Base != nil {
		t.Fatalf("pair on another branch only: base %+v, want none", p.Base)
	}

	// A newer pair on main, then reset away.
	c2 := r.commitPart("v2")
	p2 := r.pairAt("p2", c2, "v2", "o2", 9)
	wantBase(t, r.pick([]status.Pair{p1, p2, ps}, "v2"), "p2", status.ExactCommit)
	r.git("reset", "-q", "--hard", "HEAD~1")
	wantBase(t, r.pick([]status.Pair{p1, p2, ps}, "v1"), "p1", status.ExactCommit)
}

// UT-36: two merged branches with one pair each: the pair equal to the merged result
// is the exact base; equal to neither → weak.
func TestUT36MergedBranches(t *testing.T) {
	setup := func(t *testing.T, result string) (*testRepo, []status.Pair) {
		r := newRepo(t)
		r.commitOther("init")
		r.commitPart("v0")
		r.git("switch", "-q", "-c", "a")
		ca := r.commitPart("va")
		r.git("switch", "-q", "main")
		r.git("switch", "-q", "-c", "b")
		r.commitOther("b-only") // the branches touch different files first
		r.git("switch", "-q", "main")
		r.git("merge", "-q", "--no-ff", "-m", "merge a", "a")
		// b changes the part as well; merge it with a conflict resolved to result.
		r.git("switch", "-q", "b")
		cb := r.commitPart("vb")
		r.git("switch", "-q", "main")
		cmd := []string{"merge", "-q", "--no-ff", "-m", "merge b", "-s", "ours", "b"}
		r.git(cmd...)
		r.setPart(folder, result)
		r.git("add", "-A")
		r.git("commit", "-q", "--amend", "--no-edit")
		pairs := []status.Pair{r.pairAt("pa", ca, "va", "oa", 1), r.pairAt("pb", cb, "vb", "ob", 2)}
		return r, pairs
	}
	t.Run("equals one", func(t *testing.T) {
		r, pairs := setup(t, "va")
		wantBase(t, r.pick(pairs, "va"), "pa", status.ExactCommit)
	})
	t.Run("equals neither", func(t *testing.T) {
		r, pairs := setup(t, "vm")
		wantBase(t, r.pick(pairs, "vm"), "pb", status.Weak) // the newest of the maxima
	})
}

// UT-102: two merged branches whose pairs hold the same versions on different commits:
// one exact base.
func TestUT102EqualMaxima(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	r.commitPart("v0")
	r.git("switch", "-q", "-c", "a")
	ca := r.commitPart("v1")
	r.git("switch", "-q", "main")
	r.git("switch", "-q", "-c", "b")
	r.commitOther("b")
	cb := r.commitPart("v1")
	r.git("switch", "-q", "main")
	r.git("merge", "-q", "--no-ff", "-m", "merge a", "a")
	r.git("merge", "-q", "--no-ff", "-m", "merge b", "b")
	pa, pb := r.pairAt("pa", ca, "v1", "kd1:v1", 1), r.pairAt("pb", cb, "v1", "kd1:v1", 2)
	p := r.pick([]status.Pair{pa, pb}, "v1")
	wantBase(t, p, "pb", status.ExactCommit)
	// The status evaluation lets auto-follow act on it.
	res := status.Evaluate(status.Input{Mapped: true, OwnActive: true, Project: &pa.Project, Own: "o2",
		Base: p.Base, AutoFollow: true, GitWritable: true})
	if !res.AutoPush {
		t.Fatalf("auto-follow blocked: %+v", res)
	}
}

// UT-37: the agent's commit rebased or cherry-picked is found by its fingerprint.
func TestUT37Fingerprint(t *testing.T) {
	for _, how := range []string{"rebase", "cherry-pick"} {
		t.Run(how, func(t *testing.T) {
			r := newRepo(t)
			r.commitOther("init")
			r.commitPart("v1")
			r.git("switch", "-q", "-c", "feature")
			ck := r.commitPart("v2") // the agent's commit
			pk := r.pairAt("pk", ck, "v2", "o2", 1)
			r.git("switch", "-q", "main")
			r.commitOther("upstream")
			if how == "rebase" {
				r.git("switch", "-q", "feature")
				r.git("rebase", "-q", "main")
			} else {
				r.git("cherry-pick", ck)
			}
			if r.head() == ck {
				t.Fatal("commit not rewritten")
			}
			wantBase(t, r.pick([]status.Pair{pk}, "v2"), "pk", status.ExactFingerprint)
		})
	}
}

// UT-101: an old pair reachable from HEAD and a newer pair whose commit was rebased
// onto a commit after the old one: the newer pair is the base, exact.
func TestUT101FingerprintBeforeMaxima(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	c1 := r.commitPart("v1")
	p1 := r.pairAt("p1", c1, "v1", "o1", 1)
	r.git("switch", "-q", "-c", "feature")
	ck := r.commitPart("v2")
	pk := r.pairAt("pk", ck, "v2", "o2", 2)
	r.git("switch", "-q", "main")
	r.commitOther("upstream")
	r.git("switch", "-q", "feature")
	r.git("rebase", "-q", "main")
	wantBase(t, r.pick([]status.Pair{p1, pk}, "v2"), "pk", status.ExactFingerprint)
}

// UT-38: a squash merge of several commits that changed the part gives a weak base.
func TestUT38Squash(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	r.git("switch", "-q", "-c", "feature")
	c1 := r.commitPart("v1")
	c2 := r.commitPart("v2")
	p1, p2 := r.pairAt("p1", c1, "v1", "o1", 1), r.pairAt("p2", c2, "v2", "o2", 2)
	r.git("switch", "-q", "main")
	r.git("merge", "-q", "--squash", "feature")
	r.git("commit", "-q", "-m", "squash")
	r.git("branch", "-q", "-D", "feature")
	p := r.pick([]status.Pair{p1, p2}, "v2")
	wantBase(t, p, "p2", status.Weak)
	res := status.Evaluate(status.Input{Mapped: true, OwnActive: true, Project: &p2.Project, Own: "o3",
		Base: p.Base, AutoFollow: true, GitWritable: true})
	if res.Status != status.OwnAhead || res.AutoPush || !res.Paused {
		t.Fatalf("got %+v, want own ahead, paused", res)
	}
	// A squash of only the agent's commit keeps the fingerprint: exact.
	r2 := newRepo(t)
	r2.commitOther("init")
	r2.commitPart("v1")
	r2.git("switch", "-q", "-c", "feature")
	ck := r2.commitPart("v2")
	pk := r2.pairAt("pk", ck, "v2", "o2", 1)
	r2.git("switch", "-q", "main")
	r2.git("merge", "-q", "--squash", "feature")
	r2.git("commit", "-q", "-m", "squash")
	r2.git("branch", "-q", "-D", "feature")
	wantBase(t, r2.pick([]status.Pair{pk}, "v2"), "pk", status.ExactFingerprint)
}

// UT-39 (history half): an adopt pair is anchored once the member commits, at the
// oldest commit of the latest run with its tree id; the copy is appended once.
func TestUT39AdoptAnchor(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	r.setPart(folder, "v1")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "first life")
	treeID := r.git("rev-parse", "HEAD:"+folder)
	r.git("rm", "-q", "-r", folder)
	r.git("commit", "-q", "-m", "removed")

	adopt := status.Pair{ID: "pa", Project: ver("v1"), Own: "o1", TreeID: treeID, Source: status.SourceAdopt, Created: clock}

	// Before the member's commit: nothing to anchor (the first life doesn't count); at
	// most a weak base from the first life's version.
	r.setPart(folder, "v1")
	p := r.pick([]status.Pair{adopt}, "v1")
	if len(p.Append) != 0 || p.Base != nil && p.Base.Exactness != status.Weak {
		t.Fatalf("before commit: %+v", p)
	}

	r.git("add", "-A")
	r.git("commit", "-q", "-m", "adopt")
	readd := r.head()
	r.commitOther("later") // the run continues through commits that don't touch it
	p = r.pick([]status.Pair{adopt}, "v1")
	if len(p.Append) != 1 || p.Append[0].Commit != readd || p.Append[0].TreeID != treeID || p.Append[0].Fingerprint == "" {
		t.Fatalf("append = %+v, want one copy at the re-add %s", p.Append, readd)
	}
	if p.Base == nil || p.Base.Pair.Commit != readd || p.Base.Exactness != status.ExactCommit {
		t.Fatalf("base = %+v", p.Base)
	}
	// With the copy recorded, nothing more is appended.
	copied := p.Append[0]
	copied.ID = "pa2"
	p = r.pick([]status.Pair{adopt, copied}, "v1")
	if len(p.Append) != 0 {
		t.Fatalf("appended again: %+v", p.Append)
	}
	wantBase(t, p, "pa2", status.ExactCommit)
}

// UT-40: a branch behind a branch with a newer pair is project older; once the branch
// has moved on, own ahead.
func TestUT40Behind(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	c1 := r.commitPart("v1")
	p1 := r.pairAt("p1", c1, "v1", "o1", 1)
	r.git("switch", "-q", "-c", "feature")
	c2 := r.commitPart("v2")
	p2 := r.pairAt("p2", c2, "v2", "o2", 2)
	r.git("switch", "-q", "main")

	pairs := []status.Pair{p1, p2}
	h := r.history()
	behind, err := h.Behind(ctx, pairs, ver("v1"))
	if err != nil {
		t.Fatal(err)
	}
	if !behind {
		t.Fatal("main not behind feature")
	}
	base := r.pick(pairs, "v1")
	wantBase(t, base, "p1", status.ExactCommit)
	in := status.Input{Mapped: true, OwnActive: true, Project: &p1.Project, Own: "o2", Base: base.Base,
		Behind: behind, AutoFollow: true, GitWritable: true}
	if s := status.Evaluate(in).Status; s != status.ProjectOlder {
		t.Fatalf("status %s, want project older", s)
	}

	// The same through a remote-tracking branch only.
	r.git("update-ref", "refs/remotes/origin/feature", c2)
	r.git("branch", "-q", "-D", "feature")
	if b, _ := r.history().Behind(ctx, pairs, ver("v1")); !b {
		t.Fatal("not behind the remote-tracking branch")
	}
	// Tags and stashes don't count.
	r.git("update-ref", "-d", "refs/remotes/origin/feature")
	r.git("tag", "t2", c2)
	if b, _ := r.history().Behind(ctx, pairs, ver("v1")); b {
		t.Fatal("behind a tag")
	}

	// main moves on: feature is no longer ahead of HEAD.
	r.git("branch", "-q", "feature", c2)
	r.commitOther("main moved")
	h = r.history()
	if b, _ := h.Behind(ctx, pairs, ver("v1")); b {
		t.Fatal("behind a branch that moved on")
	}
	in.Behind = false
	if s := status.Evaluate(in).Status; s != status.OwnAhead {
		t.Fatalf("status %s, want own ahead", s)
	}
}

// UT-41: a shallow clone where the status would be own ahead is project older.
func TestUT41Shallow(t *testing.T) {
	src := newRepo(t)
	src.commitOther("init")
	c1 := src.commitPart("v1")
	src.commitOther("a")
	src.commitOther("b")
	dst := &testRepo{t: t, dir: filepath.Join(t.TempDir(), "clone")}
	cmd := []string{"clone", "-q", "--depth", "1", "file://" + src.dir, dst.dir}
	src.git(cmd...)
	h := dst.history()
	if !h.Shallow() {
		t.Fatal("not shallow")
	}
	p1 := status.Pair{ID: "p1", Project: ver("v1"), Own: "o1", Commit: c1, Created: clock}
	pick, err := h.PickBase(ctx, Mapping{Folder: folder, Pairs: []status.Pair{p1}, Project: &p1.Project})
	if err != nil {
		t.Fatal(err)
	}
	if pick.Base == nil {
		t.Fatal("no base")
	}
	in := status.Input{Mapped: true, OwnActive: true, Project: &p1.Project, Own: "o2", Base: pick.Base,
		Shallow: h.Shallow(), AutoFollow: true, GitWritable: true}
	if s := status.Evaluate(in).Status; s != status.ProjectOlder {
		t.Fatalf("status %s, want project older", s)
	}
}

// The graph cache is reused, extended when HEAD moves forward and rebuilt otherwise.
func TestGraphCache(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	c1 := r.commitPart("v1")
	h := r.history()
	cache := filepath.Join(h.GitDir(), "kidra", "cache", "graph")
	if _, err := os.Stat(cache); err != nil {
		t.Fatal(err)
	}
	c2 := r.commitPart("v2")
	h = r.history() // extended
	if last, _ := h.LastChange(folder); last != c2 {
		t.Fatalf("last change %s, want %s", last, c2)
	}
	if _, ok := h.g.has(c1); !ok {
		t.Fatal("old commit lost on extension")
	}
	r.git("reset", "-q", "--hard", c1)
	h = r.history() // rebuilt
	if _, ok := h.g.has(c2); ok {
		t.Fatal("reset commit still in the graph")
	}
	if last, _ := h.LastChange(folder); last != c1 {
		t.Fatalf("last change %s, want %s", last, c1)
	}
	// A torn cache file is rebuilt.
	if err := os.WriteFile(cache, []byte(graphMagic+"\nhead "+c1+" 0\nc "+c1), 0o644); err != nil {
		t.Fatal(err)
	}
	if last, _ := r.history().LastChange(folder); last != c1 {
		t.Fatalf("after torn cache: %s", last)
	}
	// History fingerprint equals the write path's.
	fp, err := h.Fingerprint(ctx, c1, folder)
	if err != nil || fp != r.fp(c1) || fp == "" {
		t.Fatalf("fingerprint %q (%v), want %q", fp, err, r.fp(c1))
	}
}

func TestWritable(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	c := r.commitOther("b")
	if !r.history().Writable() {
		t.Fatal("not writable on a branch")
	}
	r.git("switch", "-q", "--detach", c)
	if r.history().Writable() {
		t.Fatal("writable with a detached HEAD")
	}
	r.git("switch", "-q", "main")
	r.write(".git/MERGE_HEAD", c+"\n")
	if r.history().Writable() {
		t.Fatal("writable during a merge")
	}
}

func TestUnbornHead(t *testing.T) {
	r := newRepo(t)
	h := r.history()
	p, err := h.PickBase(ctx, Mapping{Folder: folder, Pairs: []status.Pair{{ID: "x", Commit: "abc", Project: ver("v1")}}})
	if err != nil || p.Base != nil {
		t.Fatalf("%+v %v", p, err)
	}
}

// A merge's fingerprint is taken against its first parent, as the write path does.
func TestMergeFingerprint(t *testing.T) {
	r := newRepo(t)
	r.commitOther("init")
	r.commitPart("v1")
	r.git("switch", "-q", "-c", "side")
	r.commitPart("v2")
	r.git("switch", "-q", "main")
	r.commitOther("main")
	r.git("merge", "-q", "--no-ff", "-m", "merge", "side")
	m := r.head()
	h := r.history()
	fp, err := h.Fingerprint(ctx, m, folder)
	if err != nil || fp == "" || fp != r.fp(m) {
		t.Fatalf("merge fingerprint %q (%v), want %q", fp, err, r.fp(m))
	}
	// The whole folder index agrees too (several commits in one diff-tree call).
	os.Remove(h.fingerprints.file)
	h = r.history()
	idx, err := h.fingerprintIndex(ctx, folder)
	if err != nil {
		t.Fatal(err)
	}
	// The side commit and the merge make the same change; the newest wins.
	if c, ok := idx[r.fp(m)]; !ok || h.g.ids[c] != m {
		t.Fatalf("index for the merge fingerprint: %v %v", ok, c)
	}
}
