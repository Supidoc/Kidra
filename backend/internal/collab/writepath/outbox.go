package writepath

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// PairRecord links a library part record to the project change that a write made
// (module 7 stores it on the instance). The write path fills Action and, by mode,
// Commit and Fingerprint (agent mode) or Tree (member mode); the caller sets Folder
// and Data.
type PairRecord struct {
	// Action is the write's action id (Request.ActionID).
	Action string `json:"action"`
	// Folder is the repo-relative folder of the part (.kidra/parts/<id>); the
	// fingerprint and the tree id are taken over it. Empty: the whole repository.
	Folder string `json:"folder,omitempty"`
	// Commit is Kidra's commit (agent mode).
	Commit string `json:"commit,omitempty"`
	// Fingerprint is git diff-tree -p <head> <commit> -- <folder> | git patch-id
	// --stable of that commit (agent mode), see Fingerprint.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Tree is the folder's tree id with the written blobs (member mode); module 2
	// anchors the pair to a commit once the member commits.
	Tree string `json:"tree,omitempty"`
	// Data carries the caller's fields (part id, record version, ...) untouched.
	Data json.RawMessage `json:"data,omitempty"`
}

// PairSender sends a pair to the instance.
type PairSender interface {
	Send(ctx context.Context, p PairRecord) error
}

// ErrDuplicate is returned by a PairSender when the instance already holds the pair
// (unique constraint); it counts as sent.
var ErrDuplicate = errors.New("pair already recorded")

func (r *repo) outboxFile(id string) string { return filepath.Join(r.outboxDir(), id+".json") }

// queuePair writes the pair to <common dir>/kidra/outbox/<journal id>.json.
func (r *repo) queuePair(id string, p PairRecord) error {
	if err := os.MkdirAll(r.outboxDir(), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(r.outboxDir(), "."+id+".json.tmp")
	if err := writeFileSync(tmp, data, false); err != nil {
		return err
	}
	if err := renameRetry(tmp, r.outboxFile(id)); err != nil {
		return err
	}
	return syncDir(r.outboxDir())
}

// flush sends the outbox oldest first and stops at the first failure, so the order is
// kept. It returns how many pairs are still waiting.
func (w *Writer) flush(ctx context.Context, r *repo) int {
	entries, err := os.ReadDir(r.outboxDir())
	if err != nil {
		return 0
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names) // ULIDs sort by time
	if w.Sender == nil {
		return len(names)
	}
	for i, name := range names {
		file := filepath.Join(r.outboxDir(), name)
		data, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue // sent by another worktree meanwhile
		}
		var p PairRecord
		if err == nil {
			err = json.Unmarshal(data, &p)
		}
		if err != nil {
			return len(names) - i
		}
		if err := w.Sender.Send(ctx, p); err != nil && !errors.Is(err, ErrDuplicate) {
			return len(names) - i
		}
		_ = os.Remove(file)
	}
	return 0
}

// Flush sends the pairs waiting in the repository's outbox, oldest first, as on a
// reconnect to the instance. It returns how many are still waiting.
func (w *Writer) Flush(ctx context.Context, repoDir string) (int, error) {
	g, err := w.git()
	if err != nil {
		return 0, err
	}
	r, err := openRepo(ctx, g, repoDir)
	if err != nil {
		return 0, err
	}
	return w.flush(ctx, r), nil
}
