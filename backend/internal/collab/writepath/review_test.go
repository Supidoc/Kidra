package writepath

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A local edit of a target marked assume-unchanged or skip-worktree is hidden from
// git status; the write must still refuse it and leave the edit alone.
func TestRefuseAssumeUnchangedAndSkipWorktree(t *testing.T) {
	for _, flag := range []string{"--assume-unchanged", "--skip-worktree"} {
		t.Run(flag, func(t *testing.T) {
			dir := newRepo(t)
			h := head(t, dir)
			writeFile(t, dir, "parts/p1/part.json", "MEMBER LOCAL EDIT\n")
			git(t, dir, "update-index", flag, "parts/p1/part.json")
			_, err := (&Writer{Instance: "inst-1"}).Write(ctx, agentRequest(dir, h))
			assertRefused(t, dir, err)
			if got := readFile(t, dir, "parts/p1/part.json"); got != "MEMBER LOCAL EDIT\n" {
				t.Fatalf("local edit overwritten: %q", got)
			}
		})
	}
	// Marked but unchanged: still refused, the flag means git doesn't look.
	t.Run("flag only", func(t *testing.T) {
		dir := newRepo(t)
		h := head(t, dir)
		git(t, dir, "update-index", "--skip-worktree", "parts/p1/part.json")
		_, err := (&Writer{}).Write(ctx, agentRequest(dir, h))
		assertRefused(t, dir, err)
	})
}

// A kill after index sync, and a kill between the reset and saving phase
// indexSynced (journal still committed): recovery finishes either way.
func TestIndexSyncRerun(t *testing.T) {
	for _, rewind := range []bool{false, true} {
		name := "indexSynced"
		if rewind {
			name = "rewound to committed"
		}
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			h := head(t, dir)
			if _, err := (&Writer{Instance: "inst-1", hook: killAt("indexSynced")}).Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
				t.Fatal(err)
			}
			if rewind {
				path := filepath.Join(kidraDir(t, dir), "journal")
				var j journal
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &j); err != nil {
					t.Fatal(err)
				}
				j.Phase = phaseCommitted
				data, _ = json.Marshal(j)
				if err := os.WriteFile(path, data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			rep, err := (&Writer{Instance: "inst-1"}).Recover(ctx, dir)
			if err != nil || rep.Outcome != OutcomeFinished {
				t.Fatalf("%v %+v", err, rep)
			}
			assertAgentDone(t, dir, h)
		})
	}
}

// A target inside an ignored folder is refused.
func TestRefuseTargetInIgnoredDir(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	req := agentRequest(dir, h)
	req.Targets = []Target{{Path: "ignored/sub/x.txt", New: []byte("x\n")}}
	_, err := (&Writer{}).Write(ctx, req)
	assertRefused(t, dir, err)
	if exists(dir, "ignored/sub/x.txt") {
		t.Fatal("written")
	}
}

// The member committed on top of Kidra's commit before recovery ran: the write
// landed; no roll back, the pair is recorded, the index isn't touched.
func TestRecoverMemberCommittedOnTop(t *testing.T) {
	for _, point := range []string{"updateRef", "committed"} {
		t.Run(point, func(t *testing.T) {
			dir := newRepo(t)
			h := head(t, dir)
			s := &fakeSender{}
			if _, err := (&Writer{Sender: s, Instance: "inst-1", hook: killAt(point)}).Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
				t.Fatal(err)
			}
			kidra := git(t, dir, "rev-parse", "HEAD")
			// Commit on top with the working tree as it is (Kidra's files included).
			git(t, dir, "add", "-A")
			writeFile(t, dir, "other.txt", "on top\n")
			git(t, dir, "commit", "-q", "-am", "member on top")
			top := head(t, dir)
			rep, err := (&Writer{Sender: s}).Recover(ctx, dir)
			if err != nil || rep.Outcome != OutcomeFinished || len(rep.Notes) == 0 || !strings.Contains(rep.Notes[0], "index not synced") {
				t.Fatalf("%v %+v", err, rep)
			}
			if head(t, dir) != top || readFile(t, dir, "parts/p1/part.json") != "{\"v\":2}\n" || exists(dir, "parts/p1/old.txt") {
				t.Fatal("rolled back over the member's commit")
			}
			if st := git(t, dir, "status", "--porcelain"); st != "" {
				t.Fatalf("status %q", st)
			}
			if s.count() != 1 || s.sent[0].Commit != kidra {
				t.Fatalf("pairs %+v", s.sent)
			}
			assertNoJournal(t, dir)
		})
	}
}

// A temp file lost before the rename (not on disk after a crash) with the target not
// holding the new content: roll back instead of counting it as renamed.
func TestRecoverLostTempFile(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	if _, err := (&Writer{hook: killAt("prepared")}).Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(kidraDir(t, dir), "tmp"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("tmp: %v %d", err, len(entries))
	}
	if err := os.Remove(filepath.Join(kidraDir(t, dir), "tmp", entries[0].Name(), "0")); err != nil {
		t.Fatal(err)
	}
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil || rep.Outcome != OutcomeRolledBack {
		t.Fatalf("%v %+v", err, rep)
	}
	if head(t, dir) != h || readFile(t, dir, "parts/p1/part.json") != "{\"v\":1}\n" || exists(dir, "parts/p1/new.txt") || !exists(dir, "parts/p1/old.txt") {
		t.Fatal("not rolled back")
	}
	if st := git(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("status %q", st)
	}
	assertNoJournal(t, dir)
}

// Phase committed and the branch moved somewhere that doesn't contain Kidra's commit
// (reset away): dropped.
func TestRecoverCommittedResetAway(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	if _, err := (&Writer{hook: killAt("committed")}).Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	git(t, dir, "reset", "-q", "--hard", h)
	commitOther(t, dir, "elsewhere\n")
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil || rep.Outcome != OutcomeDropped {
		t.Fatalf("%v %+v", err, rep)
	}
	assertNoJournal(t, dir)
}
