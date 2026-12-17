package libwriter

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"kidra/internal/githost"
	"kidra/internal/kicad/symlib"
)

type fakeHost struct {
	opened []githost.PR
	titles []string
}

func (h *fakeHost) OpenPullRequest(_ context.Context, branch, base, title, _ string) (githost.PR, error) {
	pr := githost.PR{Number: len(h.opened) + 1, URL: "https://example.com/pr", Branch: branch, Base: base}
	h.opened = append(h.opened, pr)
	h.titles = append(h.titles, title)
	return pr, nil
}

func (h *fakeHost) State(context.Context, githost.PR) (githost.PRState, error) {
	return githost.PRState{State: githost.StateOpen}, nil
}

// remoteSetup is a bare origin, a member clone ("dev") and the instance's mirror.
type remoteSetup struct {
	origin, dev, mirror string
}

func newRemote(t *testing.T, branch string, files map[string]string) remoteSetup {
	t.Helper()
	needGit(t)
	base := t.TempDir()
	r := remoteSetup{origin: filepath.Join(base, "origin.git"), dev: filepath.Join(base, "dev"), mirror: filepath.Join(base, "mirror")}
	git(t, base, "init", "-q", "--bare", "-b", branch, r.origin)
	git(t, base, "clone", "-q", r.origin, r.dev)
	git(t, r.dev, "checkout", "-q", "-b", branch)
	writeFile(t, r.dev, "README", "library\n")
	for p, content := range files {
		writeFile(t, r.dev, p, content)
	}
	git(t, r.dev, "add", "-A")
	git(t, r.dev, "commit", "-q", "-m", "init")
	git(t, r.dev, "push", "-q", "origin", branch)
	git(t, base, "clone", "-q", "-b", branch, r.origin, r.mirror)
	return r
}

// pullMirror updates the mirror as gitrepo.Manager.Pull does.
func (r remoteSetup) pullMirror(t *testing.T, branch string) {
	git(t, r.mirror, "fetch", "-q", "origin", branch)
	git(t, r.mirror, "reset", "-q", "--hard", "FETCH_HEAD")
}

func symbolNames(t *testing.T, content string) []string {
	t.Helper()
	lib, err := symlib.Parse("x.kicad_sym", []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range lib.Symbols {
		names = append(names, s.Name)
	}
	return names
}

func show(t *testing.T, dir, rev, p string) string {
	return git(t, dir, "show", rev+":"+p)
}

// UT-78: server: the library branch moved and the pull request branch conflicts: the
// branch is rebuilt on the new branch head, the inserts redone.
func TestUT78RebuildOnConflict(t *testing.T) {
	r := newRemote(t, "main", map[string]string{
		"symbols/Regulators.kicad_sym": kicadSymLib(t, rawSymbol("A", "A", "1.27"), rawSymbol("C", "C", "2.54")),
	})
	host := &fakeHost{}
	s := newService(t, r.mirror, func(c *Config) { c.Server, c.Branch, c.Host = true, "main", host })
	it := item("m1", "B", "TO-220")
	it.DefaultSymbolLibrary = "Regulators"
	plan := mustPlan(t, s, it)
	plan.Action, plan.Project = "act1", "Board"
	result := mustApply(t, s, plan)
	if result.PR == nil || result.Branch != "kidra/pull/act1" || len(host.opened) != 1 || host.opened[0].Base != "main" {
		t.Fatalf("result = %+v, opened %+v", result, host.opened)
	}
	if host.titles[0] != "kidra: import B from Board" {
		t.Fatalf("title = %q", host.titles[0])
	}
	if got := git(t, r.origin, "rev-parse", "refs/heads/kidra/pull/act1"); got != result.Commit {
		t.Fatalf("branch at %s, want %s", got, result.Commit)
	}
	if out := git(t, r.mirror, "worktree", "list"); strings.Count(out, "\n") != 0 {
		t.Fatalf("worktree left behind:\n%s", out)
	}

	// Meanwhile a librarian adds BB right where B goes.
	git(t, r.dev, "pull", "-q", "origin", "main")
	writeFile(t, r.dev, "symbols/Regulators.kicad_sym", kicadSymLib(t, rawSymbol("A", "A", "1.27"), rawSymbol("BB", "BB", "3.81"), rawSymbol("C", "C", "2.54")))
	git(t, r.dev, "commit", "-q", "-am", "add BB")
	git(t, r.dev, "push", "-q", "origin", "main")
	cmd := exec.Command("git", "merge-tree", "--write-tree", "main", "kidra/pull/act1")
	cmd.Dir = r.origin
	if err := cmd.Run(); err == nil {
		t.Fatal("expected the pull request branch to conflict")
	}

	rebuilt, err := s.Rebuild(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	main := git(t, r.origin, "rev-parse", "refs/heads/main")
	if parent := git(t, r.origin, "rev-parse", "kidra/pull/act1^"); parent != main || rebuilt.Commit != git(t, r.origin, "rev-parse", "kidra/pull/act1") {
		t.Fatalf("branch parent %s, main %s", parent, main)
	}
	if got := strings.Join(symbolNames(t, show(t, r.origin, "kidra/pull/act1", "symbols/Regulators.kicad_sym")), ","); got != "A,B,BB,C" {
		t.Fatalf("symbols = %s", got)
	}
	if len(host.opened) != 1 {
		t.Fatal("rebuild opened another pull request")
	}
}

// UT-79 (library side): after the merge the entries are found by hash although the
// librarian renamed them; a removed entry is reported missing.
func TestUT79MatchAfterMerge(t *testing.T) {
	r := newRemote(t, "main", map[string]string{
		"symbols/Regulators.kicad_sym": kicadSymLib(t, rawSymbol("A", "A", "1.27"), rawSymbol("C", "C", "2.54")),
	})
	s := newService(t, r.mirror, func(c *Config) { c.Server, c.Branch, c.Host = true, "main", &fakeHost{} })
	it := item("m1", "B", "TO-220")
	it.DefaultSymbolLibrary = "Regulators"
	plan := mustPlan(t, s, it)
	plan.Action = "act2"
	result := mustApply(t, s, plan)

	// The librarian renames both entries in the pull request, then merges it.
	git(t, r.dev, "fetch", "-q", "origin")
	git(t, r.dev, "checkout", "-q", "-b", "review", "origin/kidra/pull/act2")
	lib := readFile(t, r.dev, "symbols/Regulators.kicad_sym")
	lib = strings.NewReplacer(`(symbol "B"`, `(symbol "LM317_TI"`, `(symbol "B_`, `(symbol "LM317_TI_`).Replace(lib)
	writeFile(t, r.dev, "symbols/Regulators.kicad_sym", lib)
	git(t, r.dev, "mv", "footprints/kidra-imports.pretty/TO-220.kicad_mod", "footprints/kidra-imports.pretty/TO-220-3.kicad_mod")
	fp := strings.Replace(readFile(t, r.dev, "footprints/kidra-imports.pretty/TO-220-3.kicad_mod"), `(footprint "TO-220"`, `(footprint "TO-220-3"`, 1)
	writeFile(t, r.dev, "footprints/kidra-imports.pretty/TO-220-3.kicad_mod", fp)
	git(t, r.dev, "commit", "-q", "-am", "rename")
	git(t, r.dev, "checkout", "-q", "main")
	git(t, r.dev, "pull", "-q", "origin", "main")
	git(t, r.dev, "merge", "-q", "--no-ff", "-m", "merge", "review")
	git(t, r.dev, "push", "-q", "origin", "main")
	r.pullMirror(t, "main")

	links, missing, err := s.Match(context.Background(), result.Entries)
	if err != nil {
		t.Fatal(err)
	}
	if links["m1"] != (Link{Symbol: "Regulators:LM317_TI", Footprint: "kidra-imports:TO-220-3"}) || len(missing) != 0 {
		t.Fatalf("links = %+v, missing %v", links, missing)
	}

	// The footprint removed: the pull is rejected.
	git(t, r.dev, "rm", "-q", "footprints/kidra-imports.pretty/TO-220-3.kicad_mod")
	git(t, r.dev, "commit", "-q", "-m", "drop")
	git(t, r.dev, "push", "-q", "origin", "main")
	r.pullMirror(t, "main")
	_, missing, err = s.Match(context.Background(), result.Entries)
	if err != nil || strings.Join(missing["m1"], ",") != "footprint kidra-imports:TO-220" {
		t.Fatalf("missing = %v, %v", missing, err)
	}
}

// UT-110: empty MPN; "lm317" with "LM317" in the target; server pull with direct push to
// a configured branch "library".
func TestUT110(t *testing.T) {
	r := newRemote(t, "library", map[string]string{
		"symbols/kidra-imports.kicad_symdir/LM317.kicad_sym": kicadSymLib(t, rawSymbol("LM317", "LM317", "1.27")),
	})
	s := newService(t, r.mirror, func(c *Config) { c.Server, c.Branch, c.DirectPush = true, "library", true })

	noMPN := item("m1", "", "TO-220")
	plan := mustPlan(t, s, noMPN)
	if d := plan.Decisions["m1"]; d.SymbolName != partSymbolName {
		t.Fatalf("name = %q, want the symbolName", d.SymbolName)
	}

	taken := item("m2", "lm317", "TO-220")
	if plan := mustPlan(t, s, taken); plan.OK() || !strings.Contains(strings.Join(plan.Problems["m2"], ";"), "taken") {
		t.Fatalf("problems = %v", plan.Problems)
	}

	plan.Action = "act3"
	before := git(t, r.origin, "rev-parse", "refs/heads/library")
	result := mustApply(t, s, plan)
	if !result.Pushed || result.PR != nil || result.Commit == "" {
		t.Fatalf("result = %+v", result)
	}
	if got := git(t, r.origin, "rev-parse", "refs/heads/library"); got != result.Commit || git(t, r.origin, "rev-parse", "library^") != before {
		t.Fatalf("library at %s, want %s on %s", got, result.Commit, before)
	}
	if out := git(t, r.origin, "branch", "--list", "kidra/*"); out != "" {
		t.Fatalf("pull branch pushed: %s", out)
	}
	if !strings.Contains(show(t, r.origin, "library", "symbols/kidra-imports.kicad_symdir/"+partSymbolName+".kicad_sym"), partSymbolName) {
		t.Fatal("symbol missing on library")
	}
}

// A rejected direct push is rebuilt on the moved branch, up to three times, then
// reported.
func TestDirectPushRejected(t *testing.T) {
	r := newRemote(t, "main", nil)
	counter := filepath.Join(t.TempDir(), "count")
	hook := "#!/bin/sh\necho x >> " + counter + "\necho 'branch moved' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(r.origin, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	s := newService(t, r.mirror, func(c *Config) { c.Server, c.Branch, c.DirectPush = true, "main", true })
	plan := mustPlan(t, s, item("m1", "LM317", "TO-220"))
	plan.Action = "act4"
	_, err := s.Apply(context.Background(), plan)
	if err == nil || !strings.Contains(err.Error(), "rejected 3 times") {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Count(readFile(t, filepath.Dir(counter), "count"), "x"); got != MaxDirectPushTries {
		t.Fatalf("pushes = %d", got)
	}
}

// The server builds on the configured library branch as the remote has it, never on
// the mirror's checkout: with the mirror on main and Branch "library", nothing from main
// reaches library or the pull request branch, and the pull request's base is library.
func TestServerBaseIsLibraryBranch(t *testing.T) {
	r := newRemote(t, "library", nil)
	git(t, r.dev, "checkout", "-q", "-b", "main")
	writeFile(t, r.dev, "UNRELATED", "main only\n")
	git(t, r.dev, "add", "-A")
	git(t, r.dev, "commit", "-q", "-m", "main only")
	git(t, r.dev, "push", "-q", "origin", "main")
	git(t, r.mirror, "fetch", "-q", "origin", "main")
	git(t, r.mirror, "checkout", "-q", "-b", "main", "FETCH_HEAD")
	library := git(t, r.origin, "rev-parse", "refs/heads/library")

	host := &fakeHost{}
	s := newService(t, r.mirror, func(c *Config) { c.Server, c.Branch, c.Host = true, "library", host })
	plan := mustPlan(t, s, item("m1", "LM317", "TO-220"))
	if plan.Base != library {
		t.Fatalf("planned on %s, want library %s", plan.Base, library)
	}
	plan.Action = "pr"
	result := mustApply(t, s, plan)
	if host.opened[0].Base != "library" || git(t, r.origin, "rev-parse", "kidra/pull/pr^") != library {
		t.Fatalf("PR %+v, branch parent %s", host.opened[0], git(t, r.origin, "rev-parse", "kidra/pull/pr^"))
	}
	if strings.Contains(git(t, r.origin, "ls-tree", "-r", "--name-only", result.Commit), "UNRELATED") {
		t.Fatal("main-only file in the pull request branch")
	}

	direct := newService(t, r.mirror, func(c *Config) { c.Server, c.Branch, c.DirectPush = true, "library", true })
	other := item("m2", "LM337", "TO-220")
	other.Symbol = []byte(rawSymbolLib(rawSymbol(partSymbolName, "LM337", "2.54")))
	other.Footprint = []byte(rawFootprint(partSymbolName, "-2"))
	other.Files = nil
	plan = mustPlan(t, direct, other)
	plan.Action = "direct"
	mustApply(t, direct, plan)
	if git(t, r.origin, "rev-parse", "library^") != library || strings.Contains(git(t, r.origin, "ls-tree", "-r", "--name-only", "library"), "UNRELATED") {
		t.Fatal("main leaked into library")
	}
	if git(t, r.mirror, "rev-parse", "--abbrev-ref", "HEAD") != "main" {
		t.Fatal("mirror checkout changed")
	}
}

// A worktree a crashed run left on kidra/pull/<action> doesn't block the next run.
func TestStaleWorktree(t *testing.T) {
	r := newRemote(t, "main", nil)
	host := &fakeHost{}
	s := newService(t, r.mirror, func(c *Config) { c.Server, c.Branch, c.Host = true, "main", host })
	plan := mustPlan(t, s, item("m1", "LM317", "TO-220"))
	plan.Action = "a2"
	stale := filepath.Join(t.TempDir(), "wt")
	git(t, r.mirror, "worktree", "add", "-q", "-B", "kidra/pull/a2", stale, "HEAD")
	gone := filepath.Join(t.TempDir(), "gone")
	git(t, r.mirror, "worktree", "add", "-q", "--detach", gone, "HEAD")
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if out := git(t, r.mirror, "worktree", "list"); strings.Count(out, "\n") != 0 {
		t.Fatalf("worktrees left:\n%s", out)
	}
}
