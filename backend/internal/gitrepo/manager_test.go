package gitrepo

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// sourceRepo is a local "remote" with a main and a dev branch.
type sourceRepo struct {
	t    *testing.T
	path string
}

// gitIn runs git in dir for test setup.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	git, err := LookupGit()
	if err != nil {
		t.Skip(err)
	}
	out, err := git.run(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func newSourceRepo(t *testing.T) *sourceRepo {
	t.Helper()
	path := t.TempDir()
	gitIn(t, path, "init", "--quiet", "--initial-branch=main")
	gitIn(t, path, "config", "user.name", "test")
	gitIn(t, path, "config", "user.email", "test@example.com")
	gitIn(t, path, "config", "commit.gpgsign", "false")
	source := &sourceRepo{t: t, path: path}
	source.commit("lib.txt", "main v1")
	// dev starts from main, then diverges.
	gitIn(t, path, "branch", "dev")
	source.checkout("dev")
	source.commit("lib.txt", "dev v1")
	source.checkout("main")
	return source
}

func (source *sourceRepo) checkout(branch string) {
	source.t.Helper()
	gitIn(source.t, source.path, "checkout", "--quiet", "--force", branch)
}

func (source *sourceRepo) commit(file string, content string) string {
	source.t.Helper()
	if err := os.WriteFile(filepath.Join(source.path, file), []byte(content), 0o644); err != nil {
		source.t.Fatal(err)
	}
	gitIn(source.t, source.path, "add", file)
	gitIn(source.t, source.path, "commit", "--quiet", "-m", content)
	return gitIn(source.t, source.path, "rev-parse", "HEAD")
}

func readLib(t *testing.T, manager *Manager) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(manager.RepoPath(), "lib.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func mustPull(t *testing.T, manager *Manager, wantChanged bool) {
	t.Helper()
	changed, err := manager.Pull()
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if changed != wantChanged {
		t.Fatalf("Pull changed = %v, want %v", changed, wantChanged)
	}
}

func TestGitManagerDefaultBranch(t *testing.T) {
	source := newSourceRepo(t)
	manager, _ := New(source.path, filepath.Join(t.TempDir(), "clone"), "")

	mustPull(t, manager, true) // clone
	if got := readLib(t, manager); got != "main v1" {
		t.Fatalf("lib = %q, want main v1", got)
	}
	mustPull(t, manager, false) // up to date

	source.commit("lib.txt", "main v2")
	mustPull(t, manager, true)
	if got := readLib(t, manager); got != "main v2" {
		t.Fatalf("lib = %q, want main v2", got)
	}
}

func TestGitManagerBranchAndForcePush(t *testing.T) {
	source := newSourceRepo(t)
	clonePath := filepath.Join(t.TempDir(), "clone")
	manager, _ := New(source.path, clonePath, "dev")

	mustPull(t, manager, true)
	if got := readLib(t, manager); got != "dev v1" {
		t.Fatalf("lib = %q, want dev v1", got)
	}

	// New commit on dev.
	source.checkout("dev")
	devV2 := source.commit("lib.txt", "dev v2")
	mustPull(t, manager, true)
	if got := readLib(t, manager); got != "dev v2" {
		t.Fatalf("lib = %q, want dev v2", got)
	}

	// Force-push: dev is rewritten to a commit that is not a descendant.
	gitIn(t, source.path, "checkout", "--quiet", "--force", "-B", "dev", "main")
	rewritten := source.commit("lib.txt", "dev rewritten")
	if rewritten == devV2 {
		t.Fatal("expected a different commit")
	}
	mustPull(t, manager, true)
	if got := readLib(t, manager); got != "dev rewritten" {
		t.Fatalf("lib = %q, want dev rewritten", got)
	}

	// Local edits in the mirror are discarded.
	if err := os.WriteFile(filepath.Join(clonePath, "lib.txt"), []byte("local edit"), 0o644); err != nil {
		t.Fatal(err)
	}
	source.commit("lib.txt", "dev v3")
	mustPull(t, manager, true)
	if got := readLib(t, manager); got != "dev v3" {
		t.Fatalf("lib = %q, want dev v3", got)
	}
}

func TestGitManagerSwitchBranchOnExistingClone(t *testing.T) {
	source := newSourceRepo(t)
	clonePath := filepath.Join(t.TempDir(), "clone")

	// First run: a single-branch clone of dev.
	devManager, _ := New(source.path, clonePath, "dev")
	mustPull(t, devManager, true)

	// Restart with KIDRA_LIBRARY_BRANCH=main on the same clone.
	mainManager, _ := New(source.path, clonePath, "main")
	mustPull(t, mainManager, true)
	if got := readLib(t, mainManager); got != "main v1" {
		t.Fatalf("lib = %q, want main v1", got)
	}
	if head := gitIn(t, clonePath, "symbolic-ref", "HEAD"); head != "refs/heads/main" {
		t.Fatalf("HEAD = %s, want refs/heads/main", head)
	}
	mustPull(t, mainManager, false)
}

func TestGitManagerChangedRepoURL(t *testing.T) {
	oldSource := newSourceRepo(t)
	clonePath := filepath.Join(t.TempDir(), "clone")
	oldManager, _ := New(oldSource.path, clonePath, "dev")
	mustPull(t, oldManager, true)

	// Restart with KIDRA_LIBRARY_REPO pointing at an unrelated repository.
	newSource := newSourceRepo(t)
	newSource.checkout("dev")
	newSource.commit("lib.txt", "new repo dev")
	newManager, _ := New(newSource.path, clonePath, "dev")
	mustPull(t, newManager, true)
	if got := readLib(t, newManager); got != "new repo dev" {
		t.Fatalf("lib = %q, want new repo dev", got)
	}
	if origin := gitIn(t, clonePath, "remote", "get-url", "origin"); origin != newSource.path {
		t.Fatalf("origin = %s, want %s", origin, newSource.path)
	}
	mustPull(t, newManager, false)
}

func TestGitManagerMissingBranch(t *testing.T) {
	source := newSourceRepo(t)
	manager, _ := New(source.path, filepath.Join(t.TempDir(), "clone"), "nope")
	if _, err := manager.Pull(); err == nil {
		t.Fatal("expected an error for a missing branch")
	}
	if manager.Ready() {
		t.Fatal("failed clone must not leave a ready repository")
	}
}

// Untracked files in the mirror are removed with the next change.
func TestGitManagerCleansUntrackedFiles(t *testing.T) {
	source := newSourceRepo(t)
	clonePath := filepath.Join(t.TempDir(), "clone")
	manager, _ := New(source.path, clonePath, "main")
	mustPull(t, manager, true)

	stray := filepath.Join(clonePath, "stray.txt")
	if err := os.WriteFile(stray, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	source.commit("lib.txt", "main v2")
	mustPull(t, manager, true)
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Fatalf("stray file still there: %v", err)
	}
}

// A clone path inside another repository (a data dir in a source checkout) is cloned,
// not mistaken for that repository.
func TestGitManagerClonePathInsideAnotherRepo(t *testing.T) {
	source := newSourceRepo(t)
	outer := t.TempDir()
	gitIn(t, outer, "init", "--quiet")
	clonePath := filepath.Join(outer, "pb_data", "repositories", "project")
	manager, _ := New(source.path, clonePath, "main")
	mustPull(t, manager, true)
	if got := readLib(t, manager); got != "main v1" {
		t.Fatalf("lib = %q, want main v1", got)
	}
	if top := gitIn(t, clonePath, "rev-parse", "--show-toplevel"); top != clonePath {
		t.Fatalf("toplevel = %s, want %s", top, clonePath)
	}
}

// A missing git binary is reported by Pull, not by New.
func TestGitManagerWithoutGit(t *testing.T) {
	t.Setenv("KIDRA_GIT", filepath.Join(t.TempDir(), "no-git"))
	manager, err := New("https://example.invalid/lib.git", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Pull(); err == nil {
		t.Fatal("expected an error without git")
	}
}

// With git-lfs installed, a clone is set up for LFS.
func TestGitManagerLFSConfig(t *testing.T) {
	git, err := LookupGit()
	if err != nil || !git.HasLFS(context.Background()) {
		t.Skip("git-lfs not installed")
	}
	source := newSourceRepo(t)
	clonePath := filepath.Join(t.TempDir(), "clone")
	manager, _ := New(source.path, clonePath, "")
	mustPull(t, manager, true)
	if got := gitIn(t, clonePath, "config", "--local", "filter.lfs.process"); got != "git-lfs filter-process" {
		t.Fatalf("filter.lfs.process = %q", got)
	}
}

// With git-lfs installed, LFS files are checked out with their content, on clone and
// on later pulls (file:// remotes need no LFS server).
func TestGitManagerLFSContent(t *testing.T) {
	git, err := LookupGit()
	if err != nil || !git.HasLFS(context.Background()) {
		t.Skip("git-lfs not installed")
	}
	source := newSourceRepo(t)
	for _, entry := range lfsConfig {
		gitIn(t, source.path, "config", entry[0], entry[1])
	}
	gitIn(t, source.path, "lfs", "track", "*.step")
	gitIn(t, source.path, "add", ".gitattributes")
	source.commit("model.step", "solid model v1")

	clonePath := filepath.Join(t.TempDir(), "clone")
	manager, _ := New("file://"+source.path, clonePath, "main")
	mustPull(t, manager, true)
	readModel := func() string {
		data, err := os.ReadFile(filepath.Join(clonePath, "model.step"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := readModel(); got != "solid model v1" {
		t.Fatalf("model after clone = %q", got)
	}
	source.commit("model.step", "solid model v2")
	mustPull(t, manager, true)
	if got := readModel(); got != "solid model v2" {
		t.Fatalf("model after pull = %q", got)
	}
}
