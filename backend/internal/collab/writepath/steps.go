package writepath

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// signTimeout bounds a signed commit-tree: an agent with a cached key answers at
// once, anything slower is a prompt nobody can answer.
var signTimeout = 10 * time.Second

// renameAll is step 8: every temp file still present is renamed over its target and
// every deletion applied. With hooks, a kill point follows each rename.
func (w *Writer) renameAll(ctx context.Context, r *repo, j *journal, hooks bool) error {
	dirs := map[string]bool{}
	for i, t := range j.Targets {
		dst := r.abs(t.Path)
		if t.Tmp == "" {
			if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			dirs[filepath.Dir(dst)] = true
			continue
		}
		src := filepath.Join(r.tmpDir(j.ID), t.Tmp)
		if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
			// Renamed before a crash, if the target holds the new content; otherwise
			// the temp file was lost and the write must be rolled back.
			cur, regular, err := r.currentBlob(ctx, t.Path)
			if err != nil {
				return err
			}
			if !regular || cur != t.New {
				return fmt.Errorf("temp file of %s is missing and the target doesn't hold the new content", t.Path)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := moveFile(src, dst, filepath.Join(filepath.Dir(dst), ".kidra-"+j.ID+"-"+t.Tmp+".tmp")); err != nil {
			return fmt.Errorf("rename %s: %w", t.Path, err)
		}
		dirs[filepath.Dir(dst)] = true
		if hooks {
			if err := w.at(fmt.Sprintf("rename:%d", i)); err != nil {
				return &killed{err}
			}
		}
	}
	for d := range dirs {
		_ = syncDir(d)
	}
	return nil
}

// signing reports whether commit.gpgsign is true for the repository.
func (r *repo) signing(ctx context.Context) bool {
	out, err := r.run(ctx, "config", "--type=bool", "--get", "commit.gpgsign")
	return err == nil && out == "true"
}

// writeTree builds the tree of head with the journal's blobs on a private index.
func (r *repo) writeTree(ctx context.Context, j *journal) (string, error) {
	if err := os.MkdirAll(r.tmpDir(j.ID), 0o755); err != nil {
		return "", err
	}
	index := filepath.Join(r.tmpDir(j.ID), "index")
	_ = os.Remove(index)
	env := call{env: []string{"GIT_INDEX_FILE=" + index}}
	if _, err := r.exec(ctx, env, "read-tree", j.Head); err != nil {
		return "", err
	}
	for _, t := range j.Targets {
		var err error
		if t.New == "" {
			_, err = r.exec(ctx, env, "update-index", "--force-remove", "--", t.Path)
		} else {
			mode := "100644"
			if t.Exec {
				mode = "100755"
			}
			_, err = r.exec(ctx, env, "update-index", "--add", "--cacheinfo", mode+","+t.New+","+t.Path)
		}
		if err != nil {
			return "", err
		}
	}
	out, err := r.exec(ctx, env, "write-tree")
	return strings.TrimSpace(string(out)), err
}

// commitMessage adds the trailers to the message.
func (w *Writer) commitMessage(j *journal) string {
	msg := strings.TrimRight(j.Commit.Message, "\n") + "\n\n"
	if j.Action != "" {
		msg += "Kidra-Action: " + j.Action + "\n"
	}
	if w.Instance != "" {
		msg += "Kidra-Instance: " + w.Instance + "\n"
	}
	return msg
}

// commit is step 9: plumbing commit on a private index, then update-ref moves the
// branch only if it still points at head. A journal in phase committing only re-runs
// update-ref with the commit it holds.
func (w *Writer) commit(ctx context.Context, r *repo, j *journal) error {
	if j.Phase != phaseCommitting || j.NewCommit == "" {
		tree, err := r.writeTree(ctx, j)
		if err != nil {
			return err
		}
		c := call{stdin: strings.NewReader(w.commitMessage(j))}
		args := []string{"commit-tree", tree, "-p", j.Head, "-F", "-"}
		sign := r.signing(ctx)
		if sign {
			args = []string{"commit-tree", "-S", tree, "-p", j.Head, "-F", "-"}
			c.timeout = signTimeout
			c.waitDelay = 2 * time.Second // gpg or pinentry may keep stderr open
			c.noTTY = true
			c.env = []string{"GPG_TTY=", "PINENTRY_USER_DATA=", "GIT_TERMINAL_PROMPT=0"}
		}
		out, err := r.exec(ctx, c, args...)
		if err != nil {
			if sign {
				return fmt.Errorf("%w (%v)", ErrSigning, err)
			}
			return err
		}
		j.NewCommit = strings.TrimSpace(string(out))
		j.Phase = phaseCommitting
		if err := r.saveJournal(j); err != nil {
			return err
		}
		if err := w.at("committing"); err != nil {
			return &killed{err}
		}
	}
	action := j.Action
	if action == "" {
		action = j.ID
	}
	if _, err := r.run(ctx, "update-ref", "-m", "kidra: "+action, j.Branch, j.NewCommit, j.Head); err != nil {
		return fmt.Errorf("branch %s moved, commit not applied: %w", j.Branch, err)
	}
	if err := w.at("updateRef"); err != nil {
		return &killed{err}
	}
	j.Phase = phaseCommitted
	if err := r.saveJournal(j); err != nil {
		return &killed{err} // the commit landed; recovery continues from it
	}
	if err := w.at("committed"); err != nil {
		return &killed{err}
	}
	return nil
}

// killed wraps a stop after which no roll back may run: a test kill point, or a
// failure once the branch moved.
type killed struct{ err error }

func (k *killed) Error() string { return k.err.Error() }
func (k *killed) Unwrap() error { return k.err }

// indexSync is step 10: only the targets' entries in the member's index follow the
// new commit; other staged changes stay.
func (w *Writer) indexSync(ctx context.Context, r *repo, j *journal, rep *Report) error {
	if sym := r.symbolicHead(ctx); sym != j.Branch {
		// The member checked out something else since; the index belongs to it.
		if rep != nil {
			rep.Notes = append(rep.Notes, fmt.Sprintf("index not synced: HEAD is no longer on %s", j.Branch))
		}
	} else {
		paths := make([]string, len(j.Targets))
		for i, t := range j.Targets {
			paths[i] = t.Path
		}
		args := append([]string{"reset", "-q", j.NewCommit, "--"}, paths...)
		if _, err := r.run(ctx, args...); err != nil {
			return fmt.Errorf("index sync: %w (journal %s kept for recovery)", err, j.ID)
		}
		args = append([]string{"diff", "--cached", "--quiet", "--"}, paths...)
		if _, err := r.run(ctx, args...); err != nil {
			return fmt.Errorf("index sync left targets staged differently: %w (journal %s kept)", err, j.ID)
		}
	}
	j.Phase = phaseIndexSynced
	if err := r.saveJournal(j); err != nil {
		return err
	}
	return w.at("indexSynced")
}

// pair is step 11: the pair goes to the outbox and the outbox is flushed; then the
// journal and the temp folder are deleted.
func (w *Writer) pair(ctx context.Context, r *repo, j *journal, res *Result) error {
	if j.Pair != nil {
		p := *j.Pair
		p.Action = j.Action
		if j.Mode == modeAgent {
			p.Commit = j.NewCommit
			fp, err := r.fingerprint(ctx, j.Head, j.NewCommit, p.Folder)
			if err != nil {
				return fmt.Errorf("fingerprint: %w (journal %s kept)", err, j.ID)
			}
			p.Fingerprint = fp
			res.Fingerprint = fp
		} else {
			tree, err := r.writeTree(ctx, j)
			if err != nil {
				return fmt.Errorf("tree id: %w (journal %s kept)", err, j.ID)
			}
			if p.Folder != "" {
				tree, err = r.run(ctx, "rev-parse", "-q", "--verify", tree+":"+p.Folder)
				if err != nil {
					tree = "" // folder empty after the write
				}
			}
			p.Tree = tree
			res.Tree = tree
		}
		if err := r.queuePair(j.ID, p); err != nil {
			return fmt.Errorf("outbox: %w (journal %s kept)", err, j.ID)
		}
		if err := w.at("paired"); err != nil {
			return err
		}
		w.flush(ctx, r)
		_, err := os.Stat(r.outboxFile(j.ID))
		res.PairQueued = err == nil
	}
	r.dropJournal(j.ID)
	return nil
}
