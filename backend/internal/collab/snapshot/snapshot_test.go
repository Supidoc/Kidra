package snapshot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kidra/internal/collab/status"
	"kidra/internal/collab/writepath"
)

// In sync found on a committed folder records an equal pair anchored at the last
// commit with the write path's fingerprint; on an uncommitted folder it doesn't (UT-31).
func TestFoundEqual(t *testing.T) {
	e := newEnv(t)
	v := e.r.writePart("10k")
	e.own["own1"] = Own{Exists: true, Active: true, Version: v.Data}

	en := e.collect()
	wantStatus(t, en, status.InSync)
	if en.Input.FolderState != status.Uncommitted || len(en.Append) != 0 {
		t.Fatalf("uncommitted: state %v, append %+v", en.Input.FolderState, en.Append)
	}

	c := e.r.commit("add part")
	e.r.write("other.txt", "later") // a later commit that doesn't touch the part
	e.r.commit("other")
	en = e.collect()
	wantStatus(t, en, status.InSync)
	if len(en.Append) != 1 {
		t.Fatalf("append %+v, want the equal pair", en.Append)
	}
	p := en.Append[0]
	if p.Source != status.SourceEqual || p.Commit != c || p.Fingerprint != e.fp(c) || p.Mapping != "m1" ||
		p.Project != v || p.Own != v.Data || p.Created.IsZero() {
		t.Fatalf("pair %+v", p)
	}
	// Once the instance holds it, it is the base and nothing more is added.
	p.ID = "p1"
	e.pairs["m1"] = []status.Pair{p}
	en = e.collect()
	wantStatus(t, en, status.InSync)
	if len(en.Append) != 0 || en.Input.Base == nil || en.Input.Base.Pair.ID != "p1" {
		t.Fatalf("append %+v, base %+v", en.Append, en.Input.Base)
	}
}

// UT-39 (snapshot half): adopt pair before and after the member's commit.
func TestUT39Adopt(t *testing.T) {
	e := newEnv(t)
	v := e.r.writePart("10k")
	e.own["own1"] = Own{Exists: true, Active: true, Version: "kd1:own"}
	// The adopt pair carries the folder's tree id (member mode of the write path).
	e.r.git("add", "-A")
	tree := e.r.git("write-tree", "--prefix="+folder+"/")
	e.r.git("reset", "-q")
	e.pairs["m1"] = []status.Pair{{ID: "pa", Project: v, Own: "kd1:own", TreeID: tree, Source: status.SourceAdopt, Created: clock}}

	en := e.collect()
	wantStatus(t, en, status.AdoptedNotCommitted)
	if len(en.Append) != 0 {
		t.Fatalf("append before commit: %+v", en.Append)
	}

	c := e.r.commit("adopt")
	en = e.collect()
	wantStatus(t, en, status.InSync)
	if len(en.Append) != 1 || en.Append[0].Commit != c || en.Append[0].TreeID != tree || en.Append[0].Mapping != "m1" {
		t.Fatalf("append %+v", en.Append)
	}
	copied := en.Append[0]
	copied.ID = "pa2"
	e.pairs["m1"] = append(e.pairs["m1"], copied)
	en = e.collect()
	if len(en.Append) != 0 {
		t.Fatalf("appended twice: %+v", en.Append)
	}
	wantStatus(t, en, status.InSync)
}

// UT-42: an outbox pair the instance doesn't hold yet counts as a candidate.
func TestUT42Outbox(t *testing.T) {
	e := newEnv(t)
	v := e.r.writePart("10k")
	c := e.r.commit("pull")
	e.own["own1"] = Own{Exists: true, Active: true, Version: "kd1:own-other-instance"}

	wantStatus(t, e.collect(), status.Diverged) // no base without the pair

	e.writeOutbox("01JF000000000000000000000A", writepath.PairRecord{Action: "a1", Folder: folder, Commit: c, Fingerprint: e.fp(c)},
		OutboxData{Mapping: "m1", Project: v, Own: "kd1:own-other-instance", Source: status.SourcePull, Created: clock})
	// a broken outbox file is skipped
	e.r.write(".git/kidra/outbox/01JF000000000000000000000B.json", "{")
	en := e.collect()
	wantStatus(t, en, status.InSync)
	if en.Input.Base == nil || !strings.HasPrefix(en.Input.Base.Pair.ID, "outbox:") {
		t.Fatalf("base %+v", en.Input.Base)
	}
	// The same pair on the instance is not counted twice.
	e.pairs["m1"] = []status.Pair{{ID: "p1", Project: v, Own: "kd1:own-other-instance", Commit: c, Source: status.SourcePull, Created: clock}}
	en = e.collect()
	if en.Input.Base == nil || en.Input.Base.Pair.ID != "p1" {
		t.Fatalf("base %+v, want the instance's", en.Input.Base)
	}
}

// UT-43: a rejected pull, then an older pair, then a newer pair.
func TestUT43Rejected(t *testing.T) {
	e := newEnv(t)
	v := e.r.writePart("10k")
	c := e.r.commit("part")
	e.own["own1"] = Own{Exists: true, Active: true, Version: "kd1:own2"}
	rejected := clock.Add(10 * 60e9)
	e.pulls["m1"] = Pull{State: status.PullRejected, RejectedAt: rejected}
	wantStatus(t, e.collect(), status.PullRejectedStatus)

	old := status.Pair{ID: "old", Project: v, Own: "kd1:own1", Commit: c, Source: status.SourcePush, Created: clock}
	e.pairs["m1"] = []status.Pair{old}
	wantStatus(t, e.collect(), status.PullRejectedStatus)

	newer := status.Pair{ID: "new", Project: v, Own: "kd1:own2", Commit: c, Source: status.SourcePull, Created: rejected.Add(60e9)}
	e.pairs["m1"] = []status.Pair{old, newer}
	wantStatus(t, e.collect(), status.InSync)
}

func TestPullPendingAndOwnMissing(t *testing.T) {
	e := newEnv(t)
	e.r.writePart("10k")
	e.r.commit("part")
	wantStatus(t, e.collect(), status.OwnMissing)
	e.own["own1"] = Own{Exists: true, Active: false, Version: "kd1:x"}
	wantStatus(t, e.collect(), status.OwnMissing)
	e.pulls["m1"] = Pull{State: status.PullPending}
	wantStatus(t, e.collect(), status.PullPendingStatus)
}

func TestInvalidUnmappedNotInCheckout(t *testing.T) {
	e := newEnv(t)
	e.own["own1"] = Own{Exists: true, Active: true, Version: "kd1:x"}
	wantStatus(t, e.collect(), status.NotInCheckout)

	e.r.writePart("10k")
	e.r.commit("part")
	// Break part.json in the working tree.
	pj := filepath.Join(e.r.dir, filepath.FromSlash(folder), "part.json")
	data, _ := os.ReadFile(pj)
	os.WriteFile(pj, []byte(strings.Replace(string(data), `"10k"`, `"10 k"`, 1)), 0o644)
	en := e.collect()
	wantStatus(t, en, status.InvalidStatus)
	if len(en.Problems) == 0 || en.Input.Project != nil {
		t.Fatalf("problems %+v, project %+v", en.Problems, en.Input.Project)
	}

	// A folder without a mapping is listed as unmapped.
	e.r.git("checkout", "--", ".")
	e.opt.Mappings = nil
	snap, err := Collect(ctx, e.opt)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Entries) != 1 || snap.Entries[0].Result.Status != status.Unmapped || snap.Entries[0].ProjectPartID != partID {
		t.Fatalf("entries %+v", snap.Entries)
	}
	if snap.Branch != "refs/heads/main" || snap.Head == "" {
		t.Fatalf("head %q branch %q", snap.Head, snap.Branch)
	}
}

// Auto-follow end to end: own ahead pushes on a writable branch, is excluded on a
// release branch and waits for git on a detached HEAD.
func TestAutoFollowGate(t *testing.T) {
	e := newEnv(t)
	v := e.r.writePart("10k")
	c := e.r.commit("push")
	e.own["own1"] = Own{Exists: true, Active: true, Version: "kd1:newer"}
	e.pairs["m1"] = []status.Pair{{ID: "p1", Project: v, Own: v.Data, Commit: c, Fingerprint: e.fp(c), Source: status.SourcePush, Created: clock}}
	e.opt.AutoFollow = true
	e.opt.ExcludedBranches = []string{"release/*"}

	en := e.collect()
	if en.Result.Status != status.OwnAhead || !en.Result.AutoPush {
		t.Fatalf("got %+v", en.Result)
	}
	e.r.git("switch", "-q", "-c", "release/1.0")
	if en := e.collect(); en.Result.AutoPush || en.Input.AutoFollow {
		t.Fatalf("excluded branch: %+v", en.Result)
	}
	e.r.git("switch", "-q", "--detach")
	if en := e.collect(); en.Result.AutoPush || !en.Result.WaitingForGit {
		t.Fatalf("detached: %+v", en.Result)
	}
	// An uncommitted edit of the folder closes the gate.
	e.r.git("switch", "-q", "main")
	e.r.writePart("changed")
	if en := e.collect(); en.Result.AutoPush || en.Input.FolderState != status.Uncommitted {
		t.Fatalf("uncommitted: %+v", en)
	}
}

func TestExcluded(t *testing.T) {
	pats := []string{"release/*"}
	for branch, want := range map[string]bool{
		"refs/heads/release/1.0": true, "release/1.0": true, "release/1.0/hotfix": false, "main": false, "": false,
	} {
		if got := Excluded(branch, pats); got != want {
			t.Errorf("Excluded(%q) = %v, want %v", branch, got, want)
		}
	}
}

// The project version cache: a committed folder is read once; an uncommitted change
// gets its own entry.
func TestVersionCache(t *testing.T) {
	e := newEnv(t)
	v1 := e.r.writePart("10k")
	e.r.commit("part")
	e.own["own1"] = Own{Exists: true, Active: true, Version: v1.Data}
	e.collect()
	cache := filepath.Join(e.r.dir, ".git", "kidra", "cache", "versions")
	data, err := os.ReadFile(cache)
	if err != nil || strings.Count(string(data), "\n") != 1 {
		t.Fatalf("cache %q %v", data, err)
	}
	// A cached entry is used: poison it and see the poisoned version come back.
	key := strings.Fields(string(data))[0]
	os.WriteFile(cache, []byte(key+" kd1:cached kp1:cached .\n"), 0o644)
	if en := e.collect(); en.Input.Project == nil || en.Input.Project.Data != "kd1:cached" {
		t.Fatalf("cache not used: %+v", en.Input.Project)
	}
	v2 := e.r.writePart("22k")
	en := e.collect()
	if en.Input.Project == nil || *en.Input.Project != v2 || en.Input.FolderState != status.Uncommitted {
		t.Fatalf("uncommitted: %+v %v", en.Input.Project, en.Input.FolderState)
	}
	// A staged change is uncommitted too.
	e.r.git("add", "-A")
	if en := e.collect(); en.Input.FolderState != status.Uncommitted {
		t.Fatalf("staged: %v", en.Input.FolderState)
	}
}

// A copy of a part folder under another part's name has the same tree id, but its
// part.json id doesn't match the folder: it must be validated again (Invalid), not
// served the first part's cached version.
func TestCacheKeyHasFolderName(t *testing.T) {
	const otherID = "1a2b3c4d-5e6f-4a1b-8c2d-3e4f5a6b7c8d"
	e := newEnv(t)
	v := e.r.writePart("10k")
	e.r.commit("part")
	e.opt.Mappings = append(e.opt.Mappings, Mapping{ID: "m2", ProjectPartID: otherID, OwnPartID: "own2"})
	e.own["own1"] = Own{Exists: true, Active: true, Version: v.Data}
	e.own["own2"] = Own{Exists: true, Active: true, Version: "kd1:other"}
	e.collect() // caches the first part's tree

	src := filepath.Join(e.r.dir, filepath.FromSlash(folder))
	dst := filepath.Join(e.r.dir, ".kidra", "parts", otherID)
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	snap, err := Collect(ctx, e.opt)
	if err != nil {
		t.Fatal(err)
	}
	for _, en := range snap.Entries {
		switch en.MappingID {
		case "m1":
			wantStatus(t, en, status.InSync)
		case "m2":
			wantStatus(t, en, status.InvalidStatus)
			if en.Input.Project != nil || len(en.Problems) == 0 {
				t.Fatalf("copy: project %+v, problems %+v", en.Input.Project, en.Problems)
			}
		}
	}
}

// A part file git ignores is left out of the tree id, so the cache couldn't see it
// change, and it would never be committed: the folder is Invalid.
func TestIgnoredPartFile(t *testing.T) {
	e := newEnv(t)
	v := e.r.writePart("10k")
	e.r.commit("part")
	e.own["own1"] = Own{Exists: true, Active: true, Version: v.Data}
	wantStatus(t, e.collect(), status.InSync) // fills the cache

	e.r.write(".git/info/exclude", "*.kicad_sym\n")
	e.r.git("rm", "-q", "--cached", folder+"/symbol.kicad_sym")
	e.r.commit("symbol now ignored")
	en := e.collect()
	wantStatus(t, en, status.InvalidStatus)
	if len(en.Problems) != 1 || en.Problems[0].Code != CodeIgnoredFile || en.Problems[0].Path != "symbol.kicad_sym" {
		t.Fatalf("problems %+v", en.Problems)
	}
	// An ignored file nobody tracked yet (the reviewer's case) is caught the same way.
	e.r.write(folder+"/symbol.kicad_sym", "(kicad_symbol_lib (version 20241209) (generator \"x\"))\n")
	wantStatus(t, e.collect(), status.InvalidStatus)
}
