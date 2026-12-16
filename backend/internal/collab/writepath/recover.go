package writepath

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Outcome of a recovery.
const (
	OutcomeNone       = ""           // no journal
	OutcomeFinished   = "finished"   // the write was completed
	OutcomeRolledBack = "rolledBack" // the write was undone
	OutcomeDropped    = "dropped"    // Kidra's commit landed but the member moved the branch on; nothing to do
)

// Report says what Recover found and did.
type Report struct {
	JournalID string
	Phase     string // the journal's phase when found
	Outcome   string
	// Changed lists targets the member changed after the crash, left alone by a roll
	// back.
	Changed []string
	Notes   []string
	// StaleTemps counts temp folders without a journal (a kill before step 6) that
	// were deleted.
	StaleTemps int
}

// Recover finishes or rolls back a write left by a crash. It takes the worktree's
// lock; Write runs it itself before every write.
func (w *Writer) Recover(ctx context.Context, repoDir string) (Report, error) {
	g, err := w.git()
	if err != nil {
		return Report{}, err
	}
	r, err := openRepo(ctx, g, repoDir)
	if err != nil {
		return Report{}, err
	}
	lock, err := acquireLock(ctx, filepath.Join(r.kidraDir, "lock"))
	if err != nil {
		return Report{}, err
	}
	defer lock.release()
	return w.recoverLocked(ctx, r)
}

func (w *Writer) recoverLocked(ctx context.Context, r *repo) (Report, error) {
	var rep Report
	j, err := r.loadJournal()
	if err != nil {
		return rep, err
	}
	// Temp folders without a journal.
	if entries, err := os.ReadDir(filepath.Join(r.kidraDir, "tmp")); err == nil {
		for _, e := range entries {
			if j != nil && e.Name() == j.ID {
				continue
			}
			_ = os.RemoveAll(filepath.Join(r.kidraDir, "tmp", e.Name()))
			rep.StaleTemps++
		}
	}
	if j == nil {
		return rep, nil
	}
	rep.JournalID = j.ID
	rep.Phase = j.Phase

	branchAt := r.refAt(ctx, j.Branch)
	onBranch := r.symbolicHead(ctx) == j.Branch
	var res Result

	// Kidra's commit landed: continue at step 10 whatever the phase says.
	if j.NewCommit != "" && branchAt == j.NewCommit {
		if j.Phase != phaseIndexSynced {
			j.Phase = phaseCommitted
			if err := w.indexSync(ctx, r, j, &rep); err != nil {
				return rep, err
			}
		}
		if err := w.pair(ctx, r, j, &res); err != nil {
			return rep, err
		}
		rep.Outcome = OutcomeFinished
		return rep, nil
	}

	// The member committed on top of Kidra's commit before recovery ran: it landed.
	// Rolling back would put a revert into the working tree.
	if j.NewCommit != "" && branchAt != "" && r.isAncestor(ctx, j.NewCommit, branchAt) {
		if j.Phase != phaseIndexSynced {
			rep.Notes = append(rep.Notes, fmt.Sprintf("branch %s moved on from Kidra's commit %s; index not synced", j.Branch, short(j.NewCommit)))
		}
		if err := w.pair(ctx, r, j, &res); err != nil {
			return rep, err
		}
		rep.Outcome = OutcomeFinished
		return rep, nil
	}

	switch j.Phase {
	case phaseIndexSynced:
		// Branch already moved on after the index sync; only the pair is left.
		if err := w.pair(ctx, r, j, &res); err != nil {
			return rep, err
		}
		rep.Outcome = OutcomeFinished
		return rep, nil
	case phaseCommitted:
		r.dropJournal(j.ID)
		rep.Outcome = OutcomeDropped
		rep.Notes = append(rep.Notes, fmt.Sprintf("branch %s moved after Kidra's commit %s; nothing to finish", j.Branch, short(j.NewCommit)))
		return rep, nil
	case phasePrepared, phaseRenamed, phaseCommitting:
	default:
		return rep, fmt.Errorf("journal %s has unknown phase %q", j.ID, j.Phase)
	}

	if branchAt == j.Head && onBranch {
		if why := r.busy(); why != "" {
			return rep, fmt.Errorf("recovery of journal %s postponed: %s", j.ID, why)
		}
		if j.Phase == phasePrepared {
			if err := w.rollForward(ctx, r, j); err != nil {
				changed, rbErr := w.rollback(ctx, r, j)
				if rbErr != nil {
					return rep, rbErr
				}
				rep.Changed = changed
				rep.Outcome = OutcomeRolledBack
				rep.Notes = append(rep.Notes, "roll forward refused: "+err.Error())
				return rep, nil
			}
		}
		if err := w.finish(ctx, r, j, &res, &rep); err != nil {
			if rb, ok := err.(*RolledBackError); ok {
				rep.Changed = rb.Changed
				rep.Outcome = OutcomeRolledBack
				rep.Notes = append(rep.Notes, rb.Err.Error())
				return rep, nil
			}
			return rep, err
		}
		rep.Outcome = OutcomeFinished
		return rep, nil
	}

	changed, err := w.rollback(ctx, r, j)
	if err != nil {
		return rep, err
	}
	rep.Changed = changed
	rep.Outcome = OutcomeRolledBack
	return rep, nil
}

// isAncestor reports whether commit is an ancestor of tip.
func (r *repo) isAncestor(ctx context.Context, commit, tip string) bool {
	_, err := r.run(ctx, "merge-base", "--is-ancestor", commit, tip)
	return err == nil
}

// rollForward finishes step 8 of a journal in phase prepared after checking step 4
// again for the targets not yet renamed.
func (w *Writer) rollForward(ctx context.Context, r *repo, j *journal) error {
	var pending []jtarget
	for _, t := range j.Targets {
		if t.Tmp != "" {
			if _, err := os.Lstat(filepath.Join(r.tmpDir(j.ID), t.Tmp)); err == nil {
				pending = append(pending, t)
			}
		} else if _, err := os.Lstat(r.abs(t.Path)); err == nil {
			pending = append(pending, t)
		}
	}
	if err := w.recheck(ctx, r, j, pending); err != nil {
		return err
	}
	if err := w.renameAll(ctx, r, j, false); err != nil {
		return err
	}
	j.Phase = phaseRenamed
	return r.saveJournal(j)
}

// rollback restores the targets that still hold the journal's new content from old,
// deletes the journal and the temp folder, and returns the targets the member changed
// meanwhile (left alone).
func (w *Writer) rollback(ctx context.Context, r *repo, j *journal) ([]string, error) {
	var changed []string
	headNow := r.refAt(ctx, "HEAD")
	var then, now map[string]treeEntry
	if headNow != "" && headNow != j.Head {
		paths := make([]string, len(j.Targets))
		for i, t := range j.Targets {
			paths[i] = t.Path
		}
		var err error
		if then, err = r.lsTree(ctx, j.Head, paths); err != nil {
			return nil, err
		}
		if now, err = r.lsTree(ctx, headNow, paths); err != nil {
			return nil, err
		}
	}
	for _, t := range j.Targets {
		// The member committed Kidra's change (git commit -a) before recovery ran.
		if now != nil && now[t.Path].oid != then[t.Path].oid && now[t.Path].oid == t.New {
			continue
		}
		cur, regular, err := r.currentBlob(ctx, t.Path)
		if err != nil {
			return nil, err
		}
		if regular && cur == t.New {
			if err := r.restore(ctx, j, t); err != nil {
				return nil, fmt.Errorf("restore %s: %w", t.Path, err)
			}
			continue
		}
		if regular && j.Mode == modeAgent && cur == t.Old {
			continue // untouched
		}
		if regular && j.Mode == modeMember {
			raw, err := r.rawBlob(ctx, t.Path)
			if err != nil {
				return nil, err
			}
			if raw == t.Old {
				continue // untouched
			}
		}
		changed = append(changed, t.Path)
	}
	r.dropJournal(j.ID)
	return changed, nil
}

// restore puts a target's old content back: filtered in agent mode (the file as it
// was checked out), raw in member mode (old holds the exact bytes). No old: deleted.
func (r *repo) restore(ctx context.Context, j *journal, t jtarget) error {
	dst := r.abs(t.Path)
	if t.Old == "" {
		if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	var content []byte
	var err error
	if j.Mode == modeAgent {
		content, err = r.output(ctx, "cat-file", "--filters", "--path="+t.Path, t.Old)
	} else {
		content, err = r.output(ctx, "cat-file", "blob", t.Old)
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(r.tmpDir(j.ID), 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(r.tmpDir(j.ID), "restore")
	if err := writeFileSync(tmp, content, t.OldExec); err != nil {
		return err
	}
	if err := moveFile(tmp, dst, filepath.Join(filepath.Dir(dst), ".kidra-"+j.ID+"-restore.tmp")); err != nil {
		return err
	}
	return syncDir(filepath.Dir(dst))
}
