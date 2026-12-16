// Package writepath is the one way Kidra writes into a git working tree (a project
// checkout, or the library repository in standalone mode).
//
// A write runs under an operating-system lock on <git dir>/kidra/lock and is
// journaled in <git dir>/kidra/journal, so a crash at any point is either finished
// or rolled back by Recover. Agent mode (Request.Commit set) commits the targets
// with a plumbing commit on a private index and moves the branch with a
// compare-and-swap update-ref; member mode leaves the files uncommitted for the
// member's own commit. No git hooks run.
package writepath

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"kidra/internal/gitrepo"
)

// Target is one file of a write.
type Target struct {
	Path string // repo-relative, forward slashes
	New  []byte // nil = delete; an empty slice is an empty file
	Exec bool
	// Expect is used in member mode only: the blob id of the content the member
	// approved, as ContentID returns it (git hash-object --no-filters); empty means
	// the file must not exist.
	Expect string
}

// CommitSpec makes a write an agent-mode write that Kidra commits.
type CommitSpec struct {
	Message string `json:"message"` // "kidra: follow 8f3c1e2a5b7d (own ahead)"
}

// Request is one write.
type Request struct {
	Repo     string // any folder inside the working tree
	Branch   string // expected, e.g. refs/heads/feature
	Head     string // expected commit
	Targets  []Target
	Commit   *CommitSpec // nil: leave uncommitted (member actions)
	Pair     *PairRecord // recorded after a successful write
	ActionID string
}

// Result describes a finished write.
type Result struct {
	JournalID   string
	Commit      string // the new commit, agent mode
	Fingerprint string // the pair's change fingerprint, agent mode with a pair
	Tree        string // the pair folder's tree id, member mode with a pair
	// PairQueued is true when the pair could not be sent and waits in the outbox.
	PairQueued bool
	// Recovered is the report of a journal left from before, nil when there was none.
	Recovered *Report
}

// Writer runs writes. The zero value works: git from KIDRA_GIT or the PATH, pairs
// kept in the outbox until a sender is set.
type Writer struct {
	Git      *gitrepo.Git
	Sender   PairSender
	Instance string // value of the Kidra-Instance trailer; omitted when empty

	// hook is a fault-injection point for tests: called with a point name between
	// steps; an error stops the write right there, as a kill would.
	hook func(point string) error

	once   sync.Once
	gitErr error
}

// RefusedError is a write refused before anything was written to the working tree.
type RefusedError struct {
	Reason string
}

func (e *RefusedError) Error() string { return "write refused: " + e.Reason }

func refused(format string, args ...any) error {
	return &RefusedError{Reason: fmt.Sprintf(format, args...)}
}

// ErrSigning is the failure of a commit that has to be signed but can't be without
// a prompt; the write is rolled back.
var ErrSigning = errors.New("commit signing needs a prompt; Kidra can't sign")

// RolledBackError is a write that failed after it started changing the working tree
// and was rolled back.
type RolledBackError struct {
	Err error
	// Changed lists targets the member changed in between, left alone.
	Changed []string
}

func (e *RolledBackError) Error() string {
	msg := "write rolled back: " + e.Err.Error()
	if len(e.Changed) > 0 {
		msg += "; left alone (changed meanwhile): " + strings.Join(e.Changed, ", ")
	}
	return msg
}

func (e *RolledBackError) Unwrap() error { return e.Err }

func (w *Writer) git() (*gitrepo.Git, error) {
	w.once.Do(func() {
		if w.Git == nil {
			w.Git, w.gitErr = gitrepo.LookupGit()
		}
	})
	return w.Git, w.gitErr
}

func (w *Writer) at(point string) error {
	if w.hook == nil {
		return nil
	}
	return w.hook(point)
}

// Write runs one write: recover, check, prepare, journal, rename, and in agent mode
// commit and index sync, then record the pair.
func (w *Writer) Write(ctx context.Context, req Request) (Result, error) {
	var res Result
	g, err := w.git()
	if err != nil {
		return res, err
	}
	r, err := openRepo(ctx, g, req.Repo)
	if err != nil {
		return res, err
	}
	lock, err := acquireLock(ctx, filepath.Join(r.kidraDir, "lock"))
	if err != nil {
		return res, err
	}
	defer lock.release()

	// Step 1: recover.
	rep, err := w.recoverLocked(ctx, r)
	if err != nil {
		return res, fmt.Errorf("recover: %w", err)
	}
	if rep.JournalID != "" || rep.StaleTemps > 0 {
		res.Recovered = &rep
	}

	if len(req.Targets) == 0 {
		return res, refused("no targets")
	}
	mode := modeMember
	if req.Commit != nil {
		mode = modeAgent
		if strings.TrimSpace(req.Commit.Message) == "" {
			return res, refused("empty commit message")
		}
	}
	head, err := r.resolveCommit(ctx, req.Head)
	if err != nil {
		return res, refused("head %q is not a commit", req.Head)
	}

	// Step 2: git state.
	if err := r.checkState(ctx, req.Branch, head); err != nil {
		return res, err
	}
	// Step 3: targets allowed.
	paths := make([]string, len(req.Targets))
	for i, t := range req.Targets {
		paths[i] = t.Path
	}
	if err := r.checkAllowed(ctx, paths); err != nil {
		return res, err
	}
	// Step 4: targets as expected.
	olds, err := r.inspect(ctx, mode, head, paths)
	if err != nil {
		return res, err
	}
	if mode == modeAgent {
		for i, t := range req.Targets {
			if t.New == nil && olds[i].oid == "" {
				return res, refused("%s: nothing to delete", t.Path)
			}
		}
	} else {
		for i, t := range req.Targets {
			if olds[i].oid != t.Expect {
				return res, refused("%s changed since the plan was approved", t.Path)
			}
		}
	}

	// Step 5: prepare.
	j := &journal{
		V:      1,
		ID:     newID(),
		Phase:  phasePrepared,
		Mode:   mode,
		Branch: req.Branch,
		Head:   head,
		Commit: req.Commit,
		Pair:   req.Pair,
		Action: req.ActionID,
	}
	res.JournalID = j.ID
	tmpDir := r.tmpDir(j.ID)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return res, err
	}
	for i, t := range req.Targets {
		jt := jtarget{Path: t.Path, Old: olds[i].oid, OldExec: olds[i].exec, Exec: t.Exec}
		if t.New != nil {
			jt.Tmp = fmt.Sprint(i)
			tmp := filepath.Join(tmpDir, jt.Tmp)
			if err := writeFileSync(tmp, t.New, t.Exec); err != nil {
				_ = os.RemoveAll(tmpDir)
				return res, err
			}
			jt.New, err = r.hashWrite(ctx, "--path="+t.Path, "--", tmp)
			if err != nil {
				_ = os.RemoveAll(tmpDir)
				return res, err
			}
		}
		j.Targets = append(j.Targets, jt)
	}

	// Step 6: journal, phase prepared, once the temp files' folder is on disk.
	if err := syncDir(tmpDir); err != nil {
		_ = os.RemoveAll(tmpDir)
		return res, err
	}
	if err := r.saveJournal(j); err != nil {
		_ = os.RemoveAll(tmpDir)
		return res, err
	}
	if err := w.at("prepared"); err != nil {
		return res, err
	}

	// Step 7: check again, right before the first rename.
	if err := w.recheck(ctx, r, j, j.Targets); err != nil {
		r.dropJournal(j.ID)
		return res, err
	}
	if err := w.at("checked"); err != nil {
		return res, err
	}

	// Step 8: rename.
	if err := w.renameAll(ctx, r, j, true); err != nil {
		var k *killed
		if errors.As(err, &k) {
			return res, k.err
		}
		return res, w.rollbackErr(ctx, r, j, err)
	}
	j.Phase = phaseRenamed
	if err := r.saveJournal(j); err != nil {
		return res, w.rollbackErr(ctx, r, j, err)
	}
	if err := w.at("renamed"); err != nil {
		return res, err
	}

	if err := w.finish(ctx, r, j, &res, nil); err != nil {
		return res, err
	}
	return res, nil
}

// recheck repeats steps 2 and 4 for the given targets and compares with the journal.
func (w *Writer) recheck(ctx context.Context, r *repo, j *journal, targets []jtarget) error {
	if err := r.checkState(ctx, j.Branch, j.Head); err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	paths := make([]string, len(targets))
	for i, t := range targets {
		paths[i] = t.Path
	}
	now, err := r.inspect(ctx, j.Mode, j.Head, paths)
	if err != nil {
		return err
	}
	for i, t := range targets {
		if now[i].oid != t.Old {
			return refused("%s changed while preparing the write", t.Path)
		}
	}
	return nil
}

// finish runs the steps after the rename: commit (from phase renamed or
// committing), index sync and pair. rep collects notes during recovery.
func (w *Writer) finish(ctx context.Context, r *repo, j *journal, res *Result, rep *Report) error {
	if j.Mode == modeAgent {
		if j.Phase == phaseRenamed || j.Phase == phaseCommitting {
			if err := w.commit(ctx, r, j); err != nil {
				var k *killed
				if errors.As(err, &k) {
					return k.err
				}
				return w.rollbackErr(ctx, r, j, err)
			}
		}
		if j.Phase == phaseCommitted {
			if err := w.indexSync(ctx, r, j, rep); err != nil {
				return err
			}
		}
		res.Commit = j.NewCommit
	}
	return w.pair(ctx, r, j, res)
}

// rollbackErr rolls the write back after err and returns the error to report.
func (w *Writer) rollbackErr(ctx context.Context, r *repo, j *journal, cause error) error {
	changed, err := w.rollback(ctx, r, j)
	if err != nil {
		return fmt.Errorf("%w; roll back failed: %v (journal %s kept for recovery)", cause, err, j.ID)
	}
	return &RolledBackError{Err: cause, Changed: changed}
}
