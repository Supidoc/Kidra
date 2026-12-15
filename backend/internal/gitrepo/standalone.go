package gitrepo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Mode is the deployment mode of the library repository (KIDRA_LIBRARY_MODE).
type Mode string

const (
	// ModeServer mirrors a remote branch into a clone Kidra owns (fetch + hard reset).
	ModeServer Mode = "server"
	// ModeStandalone uses the member's local repository in place and never changes it.
	ModeStandalone Mode = "standalone"
)

// ParseMode parses KIDRA_LIBRARY_MODE; empty means server. An unknown value is an error
// rather than a fallback: falling back to server mode would hard-reset a member's
// repository that was meant to be used in place.
func ParseMode(value string) (Mode, error) {
	switch Mode(strings.ToLower(strings.TrimSpace(value))) {
	case "", ModeServer:
		return ModeServer, nil
	case ModeStandalone:
		return ModeStandalone, nil
	}
	return "", fmt.Errorf("unknown library mode %q (want %q or %q)", value, ModeServer, ModeStandalone)
}

// WatchedDirs are the repo-relative directories whose files the library parse reads. In
// standalone mode a change below them means a re-parse.
var WatchedDirs = []string{"symbols", "footprints"}

// NewStandalone creates a manager that uses the git repository at repoPath in place: Pull
// never clones, fetches, resets, cleans or configures anything, it only checks that
// repoPath is the root of a git repository and reports whether the working tree below
// WatchedDirs changed since the previous Pull. branch is the library branch whose last
// commit the committed reads use; empty means the branch that is checked out.
func NewStandalone(repoPath string, branch string) (*Manager, error) {
	absPath, err := filepath.Abs(repoPath)
	if err != nil {
		return nil, fmt.Errorf("resolve repository path: %w", err)
	}
	git, gitErr := LookupGit()
	return &Manager{git: git, gitErr: gitErr, mode: ModeStandalone, repoPath: absPath, branch: branch}, nil
}

// pullStandaloneLocked is Pull in standalone mode. The repository is checked on every
// call: when it disappears (e.g. an unmounted volume) the manager stops being ready, so
// the sync doesn't mark every library unavailable. The caller holds the write lock.
func (manager *Manager) pullStandaloneLocked(ctx context.Context) (bool, error) {
	if err := manager.repoRootError(ctx); err != nil {
		manager.ready = false
		return false, err
	}
	manager.ready = true
	fingerprint, err := manager.fingerprintLocked()
	if err != nil {
		return false, err
	}
	changed := fingerprint != manager.fingerprint
	manager.fingerprint = fingerprint
	return changed, nil
}

// repoRootError explains why repoPath is not the top level of a git worktree, or returns nil.
func (manager *Manager) repoRootError(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(manager.repoPath, ".git")); err != nil {
		return fmt.Errorf("%s is not the root of a git repository (standalone mode never clones or initialises it): %w", manager.repoPath, err)
	}
	top, err := manager.git.run(ctx, manager.repoPath, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("%s is not a usable git repository: %w", manager.repoPath, err)
	}
	want, err1 := filepath.EvalSymlinks(manager.repoPath)
	got, err2 := filepath.EvalSymlinks(top)
	if err1 != nil || err2 != nil || want != got {
		return fmt.Errorf("%s is not the root of a git repository (top level is %s)", manager.repoPath, top)
	}
	return nil
}

// Fingerprint returns a hash of the paths, types, sizes and modification times of
// everything below WatchedDirs in the working tree. It only stats files, so polling it is
// cheap; unlike `git status` it also changes when an already modified file is saved again.
func (manager *Manager) Fingerprint() (string, error) {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return manager.fingerprintLocked()
}

// Seen reports whether fingerprint is the one the last Pull saw, i.e. whether the
// working tree is unchanged since the last parse was decided.
func (manager *Manager) Seen(fingerprint string) bool {
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return manager.fingerprint == fingerprint
}

func (manager *Manager) fingerprintLocked() (string, error) {
	hash := sha256.New()
	for _, dir := range WatchedDirs {
		root := filepath.Join(manager.repoPath, dir)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				if path == root && errors.Is(err, fs.ErrNotExist) {
					return nil // no such directory: nothing to parse either
				}
				return err
			}
			info, err := entry.Info()
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil // removed while walking; the next poll sees it
				}
				return err
			}
			relative, _ := filepath.Rel(manager.repoPath, path)
			fmt.Fprintf(hash, "%s\x00%s\x00%d\x00%d\n", filepath.ToSlash(relative), info.Mode().Type(), info.Size(), info.ModTime().UnixNano())
			return nil
		})
		if err != nil {
			return "", fmt.Errorf("scan %s: %w", dir, err)
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// LibraryCommit resolves the library branch (the configured one, else the branch checked
// out) to its last commit. Committed reads take the commit id, so a sequence of reads
// sees one snapshot even if the branch moves meanwhile.
func (manager *Manager) LibraryCommit() (string, error) {
	if manager.gitErr != nil {
		return "", manager.gitErr
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	ctx := context.Background()
	branch, err := manager.targetBranchLocked(ctx)
	if err != nil {
		return "", err
	}
	commit, err := manager.git.run(ctx, manager.repoPath, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("library branch %q has no commit: %w", branch, err)
	}
	return commit, nil
}

// CommittedFile returns the content of the repo-relative, slash-separated path in commit.
// A missing path is an error wrapping fs.ErrNotExist.
func (manager *Manager) CommittedFile(commit string, path string) ([]byte, error) {
	if manager.gitErr != nil {
		return nil, manager.gitErr
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	ctx := context.Background()
	object, err := manager.committedObjectLocked(ctx, commit, path)
	if err != nil {
		return nil, err
	}
	content, err := manager.git.output(ctx, manager.repoPath, "cat-file", "blob", object)
	if err != nil {
		return nil, fmt.Errorf("read %s at %s: %w", path, commit, err)
	}
	return content, nil
}

// CommittedEntry is one entry of a directory in a commit.
type CommittedEntry struct {
	Name  string
	IsDir bool
}

// CommittedDir lists the repo-relative, slash-separated directory dir in commit. A
// missing directory is an error wrapping fs.ErrNotExist.
func (manager *Manager) CommittedDir(commit string, dir string) ([]CommittedEntry, error) {
	if manager.gitErr != nil {
		return nil, manager.gitErr
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	ctx := context.Background()
	object, err := manager.committedObjectLocked(ctx, commit, dir)
	if err != nil {
		return nil, err
	}
	// <mode> SP <type> SP <object> TAB <name> NUL
	out, err := manager.git.output(ctx, manager.repoPath, "ls-tree", "-z", object)
	if err != nil {
		return nil, fmt.Errorf("list %s at %s: %w", dir, commit, err)
	}
	var entries []CommittedEntry
	for _, record := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(record, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		entries = append(entries, CommittedEntry{Name: name, IsDir: len(fields) > 1 && fields[1] == "tree"})
	}
	return entries, nil
}

// committedObjectLocked resolves <commit>:<path> to an object id.
func (manager *Manager) committedObjectLocked(ctx context.Context, commit string, path string) (string, error) {
	object, err := manager.git.run(ctx, manager.repoPath, "rev-parse", "--verify", "--quiet", commit+":"+path)
	if err != nil {
		if exitCode(err) == 1 {
			return "", fmt.Errorf("%s at %s: %w", path, commit, fs.ErrNotExist)
		}
		return "", fmt.Errorf("resolve %s at %s: %w", path, commit, err)
	}
	return object, nil
}
