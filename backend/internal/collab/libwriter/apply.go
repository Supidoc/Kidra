package libwriter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"kidra/internal/collab/writepath"
	"kidra/internal/gitrepo"
)

// ErrNotConfirmed: KiCad runs and the member hasn't confirmed that no unsaved edits to
// the target libraries are open.
var ErrNotConfirmed = errors.New("libwriter: KiCad is running; confirm that no unsaved edits to the target libraries are open")

// ProblemsError is a plan that doesn't hold (any more) on the current library.
type ProblemsError struct {
	Problems map[string][]string
}

func (e *ProblemsError) Error() string {
	var parts []string
	for mapping, problems := range e.Problems {
		parts = append(parts, mapping+": "+strings.Join(problems, "; "))
	}
	return "libwriter: plan doesn't hold: " + strings.Join(parts, " | ")
}

// MaxDirectPushTries bounds the rebuilds of a rejected direct push.
const MaxDirectPushTries = 3

// Apply writes a plan: standalone, a journaled commit on the library branch; server, a
// commit on kidra/pull/<action> in a separate worktree, pushed, and a pull request (or
// a direct push to the library branch). The plan is computed again with its decisions
// on the current library first.
func (s *Service) Apply(ctx context.Context, plan Plan) (Result, error) {
	if !plan.OK() {
		return Result{}, &ProblemsError{Problems: plan.Problems}
	}
	if len(plan.ConfirmUnsaved) > 0 && !plan.Confirmed {
		return Result{}, ErrNotConfirmed
	}
	if s.config.Server {
		return s.applyServer(ctx, plan)
	}
	return s.applyStandalone(ctx, plan)
}

func (s *Service) applyStandalone(ctx context.Context, plan Plan) (Result, error) {
	root := s.config.Root
	branch, err := s.git(ctx, root, "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return Result{}, fmt.Errorf("libwriter: library repository: HEAD is detached")
	}
	if s.config.Branch != "" && branch != "refs/heads/"+s.config.Branch {
		return Result{}, fmt.Errorf("libwriter: library repository is on %s, expected %s", strings.TrimPrefix(branch, "refs/heads/"), s.config.Branch)
	}
	head, err := s.git(ctx, root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return Result{}, err
	}
	pl, b, err := s.prepareBuild(ctx, root, plan)
	if err != nil {
		return Result{}, err
	}
	if len(pl.plan.ConfirmUnsaved) > 0 && !plan.Confirmed {
		return Result{}, ErrNotConfirmed
	}
	result := Result{Entries: b.entries, PrivateModels: b.private}
	if len(b.targets) == 0 {
		return result, nil
	}
	written, err := s.config.Write.Write(ctx, writepath.Request{
		Repo:     root,
		Branch:   branch,
		Head:     head,
		Targets:  b.targets,
		Commit:   &writepath.CommitSpec{Message: commitMessage(plan)},
		ActionID: plan.Action,
	})
	if err != nil {
		return Result{}, err
	}
	result.Commit = written.Commit
	return result, nil
}

// prepareBuild re-plans with the plan's decisions on the library at root and builds.
func (s *Service) prepareBuild(ctx context.Context, root string, plan Plan) (*planned, *built, error) {
	pl, err := s.plan(ctx, root, plan.Items, plan.Decisions)
	if err != nil {
		return nil, nil, err
	}
	if !pl.plan.OK() {
		return nil, nil, &ProblemsError{Problems: pl.plan.Problems}
	}
	b, err := s.build(ctx, root, pl)
	if err != nil {
		return nil, nil, err
	}
	return pl, b, nil
}

func (s *Service) applyServer(ctx context.Context, plan Plan) (Result, error) {
	if plan.Action == "" {
		return Result{}, errors.New("libwriter: server pull without action id")
	}
	if !s.config.DirectPush && s.config.Host == nil {
		return Result{}, errors.New("libwriter: no git host for pull requests")
	}
	branch := BranchPrefix + plan.Action
	// The base is the library branch as the remote has it, never the mirror's HEAD: the
	// mirror may have another branch checked out. All work happens in a separate
	// worktree, so the mirror's checkout doesn't matter.
	base, err := s.fetchBase(ctx)
	if err != nil {
		return Result{}, err
	}

	if s.config.DirectPush {
		var lastErr error
		for try := 1; try <= MaxDirectPushTries; try++ {
			commit, b, err := s.commitOnBranch(ctx, plan, base, branch)
			if err != nil {
				return Result{}, err
			}
			result := Result{Commit: commit, Entries: b.entries, PrivateModels: b.private}
			if commit == base { // nothing to write
				result.Commit = ""
				return result, nil
			}
			lastErr = s.push(ctx, commit+":refs/heads/"+s.config.Branch)
			if lastErr == nil {
				result.Pushed = true
				return result, nil
			}
			if !isRejected(lastErr) {
				return Result{}, lastErr
			}
			if base, err = s.fetchBase(ctx); err != nil {
				return Result{}, err
			}
		}
		return Result{}, fmt.Errorf("libwriter: direct push to %s rejected %d times: %w", s.config.Branch, MaxDirectPushTries, lastErr)
	}

	commit, b, err := s.commitOnBranch(ctx, plan, base, branch)
	if err != nil {
		return Result{}, err
	}
	result := Result{Entries: b.entries, PrivateModels: b.private}
	if commit == base {
		return result, nil
	}
	if err := s.push(ctx, "+"+commit+":refs/heads/"+branch); err != nil {
		return Result{}, err
	}
	// If opening the pull request fails after the push, the branch stays on the remote
	// without one; the pull reports the error and a retry rebuilds and force-pushes the
	// same branch, then opens the pull request.
	pr, err := s.config.Host.OpenPullRequest(ctx, branch, s.config.Branch, commitMessage(plan), pullRequestBody(plan, b))
	if err != nil {
		return Result{}, err
	}
	result.Commit, result.Branch, result.PR = commit, branch, &pr
	return result, nil
}

// Rebuild rebuilds a pull request branch from the current library branch when the pull
// request can't merge (the library branch moved): Apply steps 1 to 4 again on the new
// base, then a force push of kidra/pull/<action>. The pull request stays open.
func (s *Service) Rebuild(ctx context.Context, plan Plan) (Result, error) {
	if !s.config.Server || plan.Action == "" {
		return Result{}, errors.New("libwriter: rebuild is for server pulls with an action id")
	}
	base, err := s.fetchBase(ctx)
	if err != nil {
		return Result{}, err
	}
	branch := BranchPrefix + plan.Action
	commit, b, err := s.commitOnBranch(ctx, plan, base, branch)
	if err != nil {
		return Result{}, err
	}
	result := Result{Branch: branch, Entries: b.entries, PrivateModels: b.private}
	if commit == base {
		return result, nil // already in the library: nothing left to add
	}
	if err := s.push(ctx, "+"+commit+":refs/heads/"+branch); err != nil {
		return Result{}, err
	}
	result.Commit = commit
	return result, nil
}

// commitOnBranch builds the plan in a new worktree of the mirror at base, on branch,
// and commits it there through the write path. It returns base when nothing is written.
// The worktree and the local branch are removed afterwards; the commit stays reachable
// through the push that follows.
func (s *Service) commitOnBranch(ctx context.Context, plan Plan, base, branch string) (string, *built, error) {
	root := s.config.Root
	parent, err := os.MkdirTemp("", "kidra-pull-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(parent)
	worktree := filepath.Join(parent, "wt")
	if err := s.dropStaleWorktree(ctx, "refs/heads/"+branch); err != nil {
		return "", nil, err
	}
	if _, err := s.git(ctx, root, "worktree", "add", "-q", "-B", branch, worktree, base); err != nil {
		return "", nil, err
	}
	defer func() {
		_, _ = s.git(context.WithoutCancel(ctx), root, "worktree", "remove", "--force", worktree)
		_, _ = s.git(context.WithoutCancel(ctx), root, "branch", "-D", branch)
	}()

	_, b, err := s.prepareBuild(ctx, worktree, plan)
	if err != nil {
		return "", nil, err
	}
	if len(b.targets) == 0 {
		return base, b, nil
	}
	written, err := s.config.Write.Write(ctx, writepath.Request{
		Repo:     worktree,
		Branch:   "refs/heads/" + branch,
		Head:     base,
		Targets:  b.targets,
		Commit:   &writepath.CommitSpec{Message: commitMessage(plan)},
		ActionID: plan.Action,
	})
	if err != nil {
		return "", nil, err
	}
	return written.Commit, b, nil
}

// dropStaleWorktree prunes worktrees whose folders are gone and removes one left on ref
// (refs/heads/kidra/pull/<action>) by a crashed earlier run.
func (s *Service) dropStaleWorktree(ctx context.Context, ref string) error {
	root := s.config.Root
	if _, err := s.git(ctx, root, "worktree", "prune"); err != nil {
		return err
	}
	list, err := s.git(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	current := ""
	for _, line := range strings.Split(list, "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			current = path
		}
		if line == "branch "+ref && current != "" {
			if _, err := s.git(ctx, root, "worktree", "remove", "--force", current); err != nil {
				return err
			}
		}
	}
	return nil
}

// onLibrary runs fn on the library: standalone, the member's checkout; server, a
// temporary detached worktree of the mirror at the fetched library branch.
func (s *Service) onLibrary(ctx context.Context, fn func(root string) error) error {
	if !s.config.Server {
		return fn(s.config.Root)
	}
	base, err := s.fetchBase(ctx)
	if err != nil {
		return err
	}
	parent, err := os.MkdirTemp("", "kidra-library-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(parent)
	worktree := filepath.Join(parent, "wt")
	if _, err := s.git(ctx, s.config.Root, "worktree", "prune"); err != nil {
		return err
	}
	if _, err := s.git(ctx, s.config.Root, "worktree", "add", "-q", "--detach", worktree, base); err != nil {
		return err
	}
	defer func() {
		_, _ = s.git(context.WithoutCancel(ctx), s.config.Root, "worktree", "remove", "--force", worktree)
	}()
	return fn(worktree)
}

// fetchBase fetches the library branch and returns its commit.
// It fetches into refs/kidra/base/<branch>, not FETCH_HEAD, which other fetches of the
// mirror overwrite.
func (s *Service) fetchBase(ctx context.Context) (string, error) {
	ref := "refs/kidra/base/" + s.config.Branch
	if _, err := s.git(ctx, s.config.Root, "fetch", "-q", s.config.Remote, "+refs/heads/"+s.config.Branch+":"+ref); err != nil {
		return "", err
	}
	return s.git(ctx, s.config.Root, "rev-parse", "--verify", ref+"^{commit}")
}

func (s *Service) push(ctx context.Context, refspec string) error {
	_, err := s.git(ctx, s.config.Root, "push", "-q", s.config.Remote, refspec)
	return err
}

// isRejected tells a push the remote refused because the branch moved.
func isRejected(err error) bool {
	var gitErr *gitrepo.GitError
	if !errors.As(err, &gitErr) {
		return false
	}
	text := gitErr.Stderr
	return strings.Contains(text, "rejected") || strings.Contains(text, "non-fast-forward") || strings.Contains(text, "fetch first")
}

func (s *Service) git(ctx context.Context, dir string, args ...string) (string, error) {
	if s.config.Git == nil {
		return "", errNoGit
	}
	out, err := s.config.Git.Exec(ctx, gitrepo.Cmd{Dir: dir, Args: args})
	return strings.TrimSpace(string(out)), err
}

// commitMessage is "kidra: import <MPN>[, <MPN> …] from <project>".
func commitMessage(plan Plan) string {
	var names []string
	for _, item := range plan.Items {
		name := item.ProjectPart.Kidra.MPN
		if name == "" {
			name = item.ProjectPart.SymbolName
		}
		names = append(names, name)
	}
	message := "kidra: import " + strings.Join(names, ", ")
	if plan.Project != "" {
		message += " from " + plan.Project
	}
	return message
}

func pullRequestBody(plan Plan, b *built) string {
	var body strings.Builder
	body.WriteString("Kidra imports these parts")
	if plan.Project != "" {
		body.WriteString(" from project " + plan.Project)
	}
	body.WriteString(". Entries may be renamed here; Kidra finds them by content after the merge.\n\n")
	for _, item := range plan.Items {
		entry := b.entries[item.Mapping]
		name := item.ProjectPart.Kidra.MPN
		if name == "" {
			name = item.ProjectPart.SymbolName
		}
		fmt.Fprintf(&body, "- %s: symbol %s (%s)", name, entry.Symbol, verb(entry.SymbolWritten))
		if entry.Footprint != "" {
			fmt.Fprintf(&body, ", footprint %s (%s)", entry.Footprint, verb(entry.FootprintWritten))
		}
		body.WriteString("\n")
	}
	if plan.Action != "" {
		body.WriteString("\nKidra-Action: " + plan.Action + "\n")
	}
	return body.String()
}

func verb(written bool) string {
	if written {
		return "added"
	}
	return "linked"
}
