// Package gitrepo owns the KiCad library repository: a mirror clone (server mode) or the
// member's own repository used in place (standalone mode). All git access goes through the
// git command-line tool (see Git).
package gitrepo

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Manager owns the KiCad library repository. This comment describes server mode; for
// standalone mode see NewStandalone.
//
// Kidra only reads the library, so the clone is a mirror of one remote branch:
// Pull() fetches that branch and hard-resets the worktree to it. This also follows
// force-pushes and lets the configured branch change between restarts (e.g. dev
// tracks "dev", prod tracks "main"). An empty branch means the branch that is
// checked out, i.e. the remote's default branch after the first clone.
//
// When git-lfs is installed, the clone is set up for Git LFS, so LFS files are checked
// out with their content; without it they stay pointer files.
//
// The repository may not exist yet (e.g. no network at start-up); Pull() then
// retries the clone. mu is a RWMutex: Pull/clone take the write lock, readers
// (parsers, renderer, 3D model route) take short read locks.
type Manager struct {
	mu          sync.RWMutex
	git         *Git
	gitErr      error // why git can't be used; reported by every Pull
	ready       bool
	mode        Mode
	repoURL     string
	repoPath    string
	branch      string
	fingerprint string // standalone: working tree fingerprint at the last Pull
}

// New creates a manager without touching the network. branch may be
// empty to follow the remote's default branch. A missing git binary is not an
// error here: Pull reports it, so the server still starts.
func New(gitRepoURL string, gitRepoPath string, branch string) (*Manager, error) {
	absPath, err := filepath.Abs(gitRepoPath)
	if err != nil {
		return nil, fmt.Errorf("resolve repository path: %w", err)
	}
	git, gitErr := LookupGit()
	return &Manager{git: git, gitErr: gitErr, mode: ModeServer, repoURL: gitRepoURL, repoPath: absPath, branch: branch}, nil
}

// Mode returns the deployment mode the manager runs in.
func (manager *Manager) Mode() Mode {
	return manager.mode
}

// RepoPath returns the absolute on-disk path of the worktree.
func (manager *Manager) RepoPath() string {
	return manager.repoPath
}

// RLock takes the read lock on the worktree. Readers (parsers, renderer, 3D model
// route) hold it while they read files, so a pull never changes them mid-read.
func (manager *Manager) RLock() { manager.mu.RLock() }

// RUnlock releases the read lock taken by RLock.
func (manager *Manager) RUnlock() { manager.mu.RUnlock() }

// Ready reports whether the repository has been opened or cloned.
func (manager *Manager) Ready() bool {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return manager.ready
}

// lfsConfig is what `git lfs install --local` writes; set per repository, so the
// container's user needs no global git configuration.
var lfsConfig = [][2]string{
	{"filter.lfs.clean", "git-lfs clean -- %f"},
	{"filter.lfs.smudge", "git-lfs smudge -- %f"},
	{"filter.lfs.process", "git-lfs filter-process"},
	{"filter.lfs.required", "true"},
}

// isRepoRoot reports whether repoPath is the top level of a git worktree. A directory
// inside another repository (e.g. a data dir inside a source checkout) is not.
func (manager *Manager) isRepoRoot(ctx context.Context) bool {
	return manager.repoRootError(ctx) == nil
}

// ensureLocked opens the repository or clones it. It returns true when a clone
// happened. The caller must hold the write lock.
func (manager *Manager) ensureLocked(ctx context.Context) (bool, error) {
	if manager.ready {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(manager.repoPath), 0o755); err != nil {
		return false, fmt.Errorf("create repository parent directory: %w", err)
	}
	lfs := manager.git.HasLFS(ctx)

	if manager.isRepoRoot(ctx) {
		if err := manager.syncOriginURL(ctx); err != nil {
			return false, err
		}
		if lfs {
			for _, entry := range lfsConfig {
				if _, err := manager.git.run(ctx, manager.repoPath, "config", "--local", entry[0], entry[1]); err != nil {
					return false, fmt.Errorf("set up Git LFS: %w", err)
				}
			}
		}
		manager.ready = true
		return false, nil
	}

	_, statErr := os.Stat(manager.repoPath)
	existedBefore := statErr == nil

	args := []string{"clone", "--no-tags", "--quiet"}
	if manager.branch != "" {
		args = append(args, "--branch", manager.branch, "--single-branch")
	}
	if lfs {
		for _, entry := range lfsConfig {
			args = append(args, "--config", entry[0]+"="+entry[1])
		}
	}
	args = append(args, "--", manager.repoURL, manager.repoPath)
	if _, err := manager.git.run(ctx, filepath.Dir(manager.repoPath), args...); err != nil {
		// Don't leave a half-cloned directory behind so the next attempt clones
		// again, but never delete a directory that existed before.
		if !existedBefore {
			_ = os.RemoveAll(manager.repoPath)
		}
		return false, fmt.Errorf("clone repository %s (branch %q): %w", manager.repoURL, manager.branch, err)
	}
	manager.ready = true
	return true, nil
}

// syncOriginURL points the existing clone's origin at the configured URL, so changing
// KIDRA_LIBRARY_REPO takes effect on an existing clone. The next Pull() force-fetches
// the branch from the new URL and hard-resets the worktree to it.
func (manager *Manager) syncOriginURL(ctx context.Context) error {
	if manager.repoURL == "" {
		return nil
	}
	current, err := manager.git.run(ctx, manager.repoPath, "remote", "get-url", "origin")
	switch {
	case err == nil && current == manager.repoURL:
		return nil
	case err == nil:
		_, err = manager.git.run(ctx, manager.repoPath, "remote", "set-url", "origin", manager.repoURL)
	case exitCode(err) == 2: // no such remote
		_, err = manager.git.run(ctx, manager.repoPath, "remote", "add", "origin", manager.repoURL)
	}
	if err != nil {
		return fmt.Errorf("set origin to %s: %w", manager.repoURL, err)
	}
	return nil
}

// targetBranchLocked returns the branch to mirror: the configured one, or the
// branch currently checked out.
func (manager *Manager) targetBranchLocked(ctx context.Context) (string, error) {
	if manager.branch != "" {
		return manager.branch, nil
	}
	branch, err := manager.git.run(ctx, manager.repoPath, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		if exitCode(err) == 1 {
			return "", fmt.Errorf("HEAD of %s is detached; set KIDRA_LIBRARY_BRANCH", manager.repoPath)
		}
		return "", fmt.Errorf("read HEAD: %w", err)
	}
	return branch, nil
}

// Pull clones the repository if needed, then fetches the target branch and resets
// the worktree to it. It returns true when the worktree changed (fresh clone, new
// commits, force-push or a different branch). Even when the fetch fails (offline),
// an existing clone stays usable: check Ready().
//
// In standalone mode it fetches nothing; see pullStandaloneLocked.
func (manager *Manager) Pull() (bool, error) {
	if manager.gitErr != nil {
		return false, manager.gitErr
	}
	manager.mu.Lock()
	defer manager.mu.Unlock()
	ctx := context.Background()
	if manager.mode == ModeStandalone {
		return manager.pullStandaloneLocked(ctx)
	}

	cloned, err := manager.ensureLocked(ctx)
	if err != nil {
		return false, err
	}
	if cloned {
		return true, nil
	}

	branch, err := manager.targetBranchLocked(ctx)
	if err != nil {
		return false, err
	}
	localRef := "refs/heads/" + branch
	remoteRef := "refs/remotes/origin/" + branch

	if _, err := manager.git.run(ctx, manager.repoPath, "fetch", "--quiet", "--force", "--no-tags", "origin", "+"+localRef+":"+remoteRef); err != nil {
		return false, fmt.Errorf("fetch branch %q of %s: %w", branch, manager.repoURL, err)
	}
	remote, err := manager.git.run(ctx, manager.repoPath, "rev-parse", "--verify", "--quiet", remoteRef+"^{commit}")
	if err != nil {
		return false, fmt.Errorf("branch %q not found on %s: %w", branch, manager.repoURL, err)
	}

	headRef, refErr := manager.git.run(ctx, manager.repoPath, "symbolic-ref", "--quiet", "HEAD")
	head, headErr := manager.git.run(ctx, manager.repoPath, "rev-parse", "--verify", "--quiet", "HEAD")
	if refErr == nil && headErr == nil && headRef == localRef && head == remote {
		return false, nil
	}

	// Point the local branch at the remote commit, check it out and discard
	// anything else in the worktree: the clone is a read-only mirror.
	if _, err := manager.git.run(ctx, manager.repoPath, "checkout", "--quiet", "--force", "-B", branch, remote); err != nil {
		return false, fmt.Errorf("checkout branch %q: %w", branch, err)
	}
	if _, err := manager.git.run(ctx, manager.repoPath, "clean", "-ffdq"); err != nil {
		return false, fmt.Errorf("clean worktree: %w", err)
	}
	return true, nil
}
