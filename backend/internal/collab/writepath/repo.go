package writepath

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"kidra/internal/gitrepo"
)

const (
	modeAgent  = "agent"
	modeMember = "member"
)

// repo is a working tree with the folders the write path uses.
type repo struct {
	git       *gitrepo.Git
	top       string // working tree root
	gitDir    string // per-worktree git dir
	commonDir string // shared git dir (objects, refs, outbox)
	kidraDir  string // <git dir>/kidra, per worktree
}

func openRepo(ctx context.Context, g *gitrepo.Git, dir string) (*repo, error) {
	out, err := g.Exec(ctx, gitrepo.Cmd{Dir: dir, Args: []string{
		"rev-parse", "--path-format=absolute",
		"--show-toplevel", "--absolute-git-dir", "--git-common-dir", "--git-path", "kidra",
	}})
	if err != nil {
		return nil, fmt.Errorf("%s is not a git working tree: %w", dir, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 4 || lines[0] == "" {
		return nil, fmt.Errorf("%s: not a git working tree with a work folder", dir)
	}
	r := &repo{git: g, top: lines[0], gitDir: lines[1], commonDir: lines[2], kidraDir: lines[3]}
	if err := os.MkdirAll(r.noHooksDir(), 0o755); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *repo) tmpDir(id string) string { return filepath.Join(r.kidraDir, "tmp", id) }
func (r *repo) noHooksDir() string      { return filepath.Join(r.kidraDir, "nohooks") }
func (r *repo) outboxDir() string       { return filepath.Join(r.commonDir, "kidra", "outbox") }
func (r *repo) abs(p string) string     { return filepath.Join(r.top, filepath.FromSlash(p)) }

// call runs git in the working tree root with hooks switched off (core.hooksPath
// points at an empty folder) and literal pathspecs.
type call struct {
	env     []string
	stdin   io.Reader
	timeout time.Duration
	noTTY   bool
	// globPathspecs leaves GIT_LITERAL_PATHSPECS unset; check-ignore refuses it
	// ("pathspec magic not supported by this command: 'literal'").
	globPathspecs bool
	waitDelay     time.Duration
}

func (r *repo) exec(ctx context.Context, c call, args ...string) ([]byte, error) {
	full := append([]string{"-c", "core.hooksPath=" + r.noHooksDir()}, args...)
	cmd := gitrepo.Cmd{
		Dir:       r.top,
		Args:      full,
		Env:       c.env,
		Stdin:     c.stdin,
		Timeout:   c.timeout,
		WaitDelay: c.waitDelay,
	}
	if !c.globPathspecs {
		cmd.Env = append([]string{"GIT_LITERAL_PATHSPECS=1"}, cmd.Env...)
	}
	if c.noTTY {
		cmd.SysProcAttr = noTTYAttr()
	}
	return r.git.Exec(ctx, cmd)
}

func (r *repo) output(ctx context.Context, args ...string) ([]byte, error) {
	return r.exec(ctx, call{}, args...)
}

// fsyncObjects makes hash-object -w sync the loose object it writes (git's default,
// core.fsync=committed,-loose-object, doesn't); core.fsyncObjectFiles is the same for
// git before 2.36 (newer git prints a deprecation warning on stderr only).
var fsyncObjects = []string{"-c", "core.fsync=loose-object", "-c", "core.fsyncObjectFiles=true"}

// hashWrite stores content in the object database durably and returns its id.
func (r *repo) hashWrite(ctx context.Context, args ...string) (string, error) {
	full := append(append([]string{}, fsyncObjects...), "hash-object", "-w")
	return r.run(ctx, append(full, args...)...)
}

func (r *repo) run(ctx context.Context, args ...string) (string, error) {
	out, err := r.output(ctx, args...)
	return strings.TrimSpace(string(out)), err
}

func exitCode(err error) int {
	var ge *gitrepo.GitError
	if errors.As(err, &ge) {
		return ge.ExitCode
	}
	return -1
}

func (r *repo) resolveCommit(ctx context.Context, rev string) (string, error) {
	if rev == "" || strings.HasPrefix(rev, "-") {
		return "", errors.New("empty revision")
	}
	return r.run(ctx, "rev-parse", "-q", "--verify", rev+"^{commit}")
}

// refAt returns the commit a ref points at, empty when it doesn't exist.
func (r *repo) refAt(ctx context.Context, ref string) string {
	out, err := r.run(ctx, "rev-parse", "-q", "--verify", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return out
}

// symbolicHead returns the branch HEAD points at, empty when detached.
func (r *repo) symbolicHead(ctx context.Context) string {
	out, err := r.run(ctx, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return ""
	}
	return out
}

var busyMarkers = []struct{ name, what string }{
	{"MERGE_HEAD", "a merge is in progress"},
	{"CHERRY_PICK_HEAD", "a cherry-pick is in progress"},
	{"REVERT_HEAD", "a revert is in progress"},
	{"BISECT_LOG", "a bisect is in progress"},
	{"rebase-merge", "a rebase is in progress"},
	{"rebase-apply", "a rebase or am is in progress"},
	{"index.lock", "the index is locked (index.lock; another git command running, or left by a crash)"},
}

// busy returns why the worktree is in the middle of a git operation, or "".
func (r *repo) busy() string {
	for _, m := range busyMarkers {
		if _, err := os.Lstat(filepath.Join(r.gitDir, m.name)); err == nil {
			return m.what
		}
	}
	return ""
}

// checkState is step 2.
func (r *repo) checkState(ctx context.Context, branch, head string) error {
	sym := r.symbolicHead(ctx)
	if sym == "" {
		return refused("HEAD is detached")
	}
	if sym != branch {
		return refused("checked out branch is %s, expected %s", sym, branch)
	}
	if now := r.refAt(ctx, "HEAD"); now != head {
		return refused("branch %s is at %s, expected %s", branch, short(now), short(head))
	}
	if why := r.busy(); why != "" {
		return refused("%s", why)
	}
	return nil
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	if id == "" {
		return "(none)"
	}
	return id
}

const localFilesDir = ".kidra/files/local"

// validPath checks a target path's form.
func validPath(p string) error {
	// A leading ':' would be pathspec magic for check-ignore, which can't take
	// literal pathspecs.
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, ":") || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return fmt.Errorf("invalid target path %q", p)
	}
	if path.Clean(p) != p {
		return fmt.Errorf("target path %q is not clean", p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." || part == "." || strings.EqualFold(part, ".git") {
			return fmt.Errorf("invalid target path %q", p)
		}
	}
	return nil
}

// checkAllowed is step 3.
func (r *repo) checkAllowed(ctx context.Context, paths []string) error {
	seen := map[string]bool{}
	var in bytes.Buffer
	for _, p := range paths {
		if err := validPath(p); err != nil {
			return refused("%v", err)
		}
		if seen[p] {
			return refused("target %s given twice", p)
		}
		seen[p] = true
		if p == localFilesDir || strings.HasPrefix(p, localFilesDir+"/") {
			return refused("%s is a local file; local files are never written by a journaled write", p)
		}
		in.WriteString(p)
		in.WriteByte(0)
	}
	out, err := r.exec(ctx, call{stdin: &in, globPathspecs: true}, "check-ignore", "--no-index", "--stdin", "-z")
	if err != nil && exitCode(err) != 1 { // 1: none ignored
		return err
	}
	if ignored := splitZ(out); len(ignored) > 0 {
		return refused("ignored by .gitignore: %s", strings.Join(ignored, ", "))
	}
	return nil
}

func splitZ(b []byte) []string {
	var out []string
	for _, s := range strings.Split(string(b), "\x00") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// old is a target's state before the write.
type old struct {
	oid  string // blob id; empty when the target doesn't exist
	exec bool
}

// treeEntry is one ls-tree line.
type treeEntry struct {
	mode, oid string
}

// lsTree lists the entries of paths in a commit.
func (r *repo) lsTree(ctx context.Context, commit string, paths []string) (map[string]treeEntry, error) {
	args := append([]string{"ls-tree", "-z", "--full-tree", commit, "--"}, paths...)
	out, err := r.output(ctx, args...)
	if err != nil {
		return nil, err
	}
	entries := map[string]treeEntry{}
	for _, line := range splitZ(out) {
		meta, p, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(meta)
		if len(f) != 3 {
			continue
		}
		entries[p] = treeEntry{mode: f[0], oid: f[2]}
	}
	return entries, nil
}

// checkParents refuses a target whose parent folders are symlinks or files, so a
// write can't leave the working tree.
func (r *repo) checkParents(p string) error {
	dir := path.Dir(p)
	if dir == "." {
		return nil
	}
	cur := ""
	for _, part := range strings.Split(dir, "/") {
		cur = path.Join(cur, part)
		fi, err := os.Lstat(r.abs(cur))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return refused("%s: %s is not a folder", p, cur)
		}
	}
	return nil
}

// inspect is step 4: it checks the targets are as expected and returns their old
// state. In agent mode old is the HEAD blob; in member mode the current content,
// stored unfiltered in the object database.
func (r *repo) inspect(ctx context.Context, mode, head string, paths []string) ([]old, error) {
	for _, p := range paths {
		if err := r.checkParents(p); err != nil {
			return nil, err
		}
	}
	olds := make([]old, len(paths))
	if mode == modeAgent {
		args := append([]string{"--no-optional-locks", "status", "--porcelain=v2", "-z", "--untracked-files=all", "--"}, paths...)
		out, err := r.output(ctx, args...)
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(out)) > 0 {
			return nil, refused("targets differ from HEAD (modified, staged or untracked): %s", statusPaths(out))
		}
		// git status hides local edits of files marked assume-unchanged or
		// skip-worktree: refuse those, and compare the working files below too.
		args = append([]string{"ls-files", "-v", "-z", "--"}, paths...)
		out, err = r.output(ctx, args...)
		if err != nil {
			return nil, err
		}
		for _, rec := range splitZ(out) {
			if len(rec) > 2 && (rec[0] == 'S' || (rec[0] >= 'a' && rec[0] <= 'z')) {
				return nil, refused("%s is marked assume-unchanged or skip-worktree", rec[2:])
			}
		}
		entries, err := r.lsTree(ctx, head, paths)
		if err != nil {
			return nil, err
		}
		for i, p := range paths {
			e, ok := entries[p]
			if !ok {
				if _, err := os.Lstat(r.abs(p)); err == nil {
					return nil, refused("%s already exists on disk", p)
				} else if !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
				continue
			}
			if e.mode != "100644" && e.mode != "100755" {
				return nil, refused("%s is not a regular file in HEAD (mode %s)", p, e.mode)
			}
			if cur, regular, err := r.currentBlob(ctx, p); err != nil {
				return nil, err
			} else if !regular || (cur != "" && cur != e.oid) {
				return nil, refused("%s differs from HEAD", p)
			}
			olds[i] = old{oid: e.oid, exec: e.mode == "100755"}
		}
		return olds, nil
	}
	for i, p := range paths {
		fi, err := os.Lstat(r.abs(p))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			return nil, refused("%s is not a regular file", p)
		}
		oid, err := r.hashWrite(ctx, "--no-filters", "--", p)
		if err != nil {
			return nil, err
		}
		olds[i] = old{oid: oid, exec: fi.Mode()&0o111 != 0}
	}
	return olds, nil
}

// statusPaths extracts the paths of a porcelain v2 -z listing for a message.
func statusPaths(out []byte) string {
	var paths []string
	recs := strings.Split(string(out), "\x00")
	for i := 0; i < len(recs); i++ {
		rec := recs[i]
		if rec == "" {
			continue
		}
		switch rec[0] {
		case '1':
			paths = append(paths, lastField(rec, 8))
		case '2':
			paths = append(paths, lastField(rec, 9))
			i++ // original path follows
		case 'u':
			paths = append(paths, lastField(rec, 10))
		case '?', '!':
			paths = append(paths, rec[2:])
		}
	}
	return strings.Join(paths, ", ")
}

func lastField(rec string, n int) string {
	f := strings.SplitN(rec, " ", n+1)
	if len(f) == n+1 {
		return f[n]
	}
	return rec
}

// currentBlob returns the blob id the file at p has, hashed the filtered way new was
// made; empty when it doesn't exist. ok is false for something that isn't a regular
// file.
func (r *repo) currentBlob(ctx context.Context, p string) (oid string, ok bool, err error) {
	fi, err := os.Lstat(r.abs(p))
	if errors.Is(err, fs.ErrNotExist) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	if !fi.Mode().IsRegular() {
		return "", false, nil
	}
	oid, err = r.run(ctx, "hash-object", "--path="+p, "--", p)
	return oid, err == nil, err
}

// rawBlob is currentBlob without filters (member mode's old).
func (r *repo) rawBlob(ctx context.Context, p string) (string, error) {
	fi, err := os.Lstat(r.abs(p))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "?", nil
	}
	return r.run(ctx, "hash-object", "--no-filters", "--", p)
}

// ContentID returns the blob id of the file at path (repo-relative) as stored
// unfiltered (git hash-object --no-filters), or "" when it doesn't exist. Member-mode
// callers record it when the member approves a plan and pass it as Target.Expect.
func ContentID(ctx context.Context, g *gitrepo.Git, repoDir, p string) (string, error) {
	r, err := openRepo(ctx, g, repoDir)
	if err != nil {
		return "", err
	}
	if err := validPath(p); err != nil {
		return "", err
	}
	return r.rawBlob(ctx, p)
}

// Fingerprint returns the change fingerprint of folder between two commits:
// git diff-tree -p <parent> <commit> -- <folder> | git patch-id --stable. Empty when
// the folder didn't change. Module 2 computes the same for a commit it finds.
func Fingerprint(ctx context.Context, g *gitrepo.Git, repoDir, parent, commit, folder string) (string, error) {
	r, err := openRepo(ctx, g, repoDir)
	if err != nil {
		return "", err
	}
	return r.fingerprint(ctx, parent, commit, folder)
}

func (r *repo) fingerprint(ctx context.Context, parent, commit, folder string) (string, error) {
	args := []string{"diff-tree", "-p", parent, commit}
	if folder != "" {
		args = append(args, "--", folder)
	}
	diff, err := r.output(ctx, args...)
	if err != nil {
		return "", err
	}
	if len(diff) == 0 {
		return "", nil
	}
	out, err := r.exec(ctx, call{stdin: bytes.NewReader(diff)}, "patch-id", "--stable")
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", nil
	}
	return f[0], nil
}
