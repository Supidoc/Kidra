package writepath

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var ctx = context.Background()

func TestCleanAgentWrite(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	s := &fakeSender{}
	w := &Writer{Sender: s, Instance: "inst-1"}
	res, err := w.Write(ctx, agentRequest(dir, h))
	if err != nil {
		t.Fatal(err)
	}
	assertAgentDone(t, dir, h)
	if res.Commit != head(t, dir) || res.PairQueued || s.count() != 1 {
		t.Fatalf("result %+v, sent %d", res, s.count())
	}
	p := s.sent[0]
	if p.Commit != res.Commit || p.Fingerprint == "" || p.Action != "act-1" || p.Folder != "parts/p1" {
		t.Fatalf("pair %+v", p)
	}
}

// UT-81 agent mode: a kill after each step, then Recover with the branch unchanged.
func TestUT81KillAgent(t *testing.T) {
	for _, point := range []string{"prepared", "checked", "rename:0", "rename:1", "renamed", "committing", "updateRef", "committed", "indexSynced", "paired"} {
		t.Run(point, func(t *testing.T) {
			dir := newRepo(t)
			h := head(t, dir)
			s := &fakeSender{}
			w := &Writer{Sender: s, Instance: "inst-1", hook: killAt(point)}
			if _, err := w.Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
				t.Fatalf("want kill, got %v", err)
			}
			w2 := &Writer{Sender: s, Instance: "inst-1"}
			rep, err := w2.Recover(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Outcome != OutcomeFinished {
				t.Fatalf("outcome %q %+v", rep.Outcome, rep)
			}
			assertAgentDone(t, dir, h)
			if s.count() != 1 {
				t.Fatalf("pair sent %d times", s.count())
			}
		})
	}
}

// UT-81 member mode.
func TestUT81KillMember(t *testing.T) {
	for _, point := range []string{"prepared", "checked", "rename:0", "renamed", "paired"} {
		t.Run(point, func(t *testing.T) {
			dir := newRepo(t)
			h := head(t, dir)
			writeFile(t, dir, "parts/p1/part.json", "{\"v\":1,\"mine\":true}\n") // uncommitted member edit
			req := memberRequest(t, dir, h)
			s := &fakeSender{}
			w := &Writer{Sender: s, hook: killAt(point)}
			if _, err := w.Write(ctx, req); !errors.Is(err, errKill) {
				t.Fatalf("want kill, got %v", err)
			}
			rep, err := (&Writer{Sender: s}).Recover(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Outcome != OutcomeFinished {
				t.Fatalf("outcome %+v", rep)
			}
			assertMemberDone(t, dir, h)
			if s.count() != 1 || s.sent[0].Tree == "" || s.sent[0].Commit != "" {
				t.Fatalf("pairs %+v", s.sent)
			}
		})
	}
}

func memberRequest(t *testing.T, dir, at string) Request {
	t.Helper()
	w := &Writer{}
	g, _ := w.git()
	exp := func(p string) string {
		id, err := ContentID(ctx, g, dir, p)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	return Request{
		Repo:   dir,
		Branch: mainRef,
		Head:   at,
		Targets: []Target{
			{Path: "parts/p1/part.json", New: []byte("{\"v\":3}\n"), Expect: exp("parts/p1/part.json")},
			{Path: "parts/p1/added.txt", New: []byte("added\n")},
		},
		Pair:     &PairRecord{Folder: "parts/p1"},
		ActionID: "adopt-1",
	}
}

func assertMemberDone(t *testing.T, dir, h string) {
	t.Helper()
	if head(t, dir) != h {
		t.Fatalf("member mode moved the branch")
	}
	if readFile(t, dir, "parts/p1/part.json") != "{\"v\":3}\n" || readFile(t, dir, "parts/p1/added.txt") != "added\n" {
		t.Fatalf("files not written")
	}
	if st := git(t, dir, "diff", "--cached", "--name-only"); st != "" {
		t.Fatalf("member mode staged %q", st)
	}
	assertNoJournal(t, dir)
}

func TestCleanMemberWriteTree(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	s := &fakeSender{}
	res, err := (&Writer{Sender: s}).Write(ctx, memberRequest(t, dir, h))
	if err != nil {
		t.Fatal(err)
	}
	assertMemberDone(t, dir, h)
	// The tree id is what the member's own commit of the files gives.
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "member commit")
	if want := git(t, dir, "rev-parse", "HEAD:parts/p1"); res.Tree != want || s.sent[0].Tree != want {
		t.Fatalf("tree %s, want %s", res.Tree, want)
	}
}

// UT-82: kill after step 6 and 8, member commits something else, then Recover.
func TestUT82BranchMovedRollsBack(t *testing.T) {
	for _, mode := range []string{"agent", "member"} {
		for _, point := range []string{"prepared", "renamed"} {
			t.Run(mode+"/"+point, func(t *testing.T) {
				dir := newRepo(t)
				h := head(t, dir)
				var req Request
				before := map[string]string{}
				if mode == "agent" {
					req = agentRequest(dir, h)
				} else {
					writeFile(t, dir, "parts/p1/part.json", "uncommitted edit\n")
					req = memberRequest(t, dir, h)
				}
				for _, p := range []string{"parts/p1/part.json", "parts/p1/old.txt"} {
					before[p] = readFile(t, dir, p)
				}
				w := &Writer{Instance: "inst-1", hook: killAt(point)}
				if _, err := w.Write(ctx, req); !errors.Is(err, errKill) {
					t.Fatal(err)
				}
				member := commitOther(t, dir, "member change\n")
				rep, err := (&Writer{}).Recover(ctx, dir)
				if err != nil {
					t.Fatal(err)
				}
				if rep.Outcome != OutcomeRolledBack || len(rep.Changed) != 0 {
					t.Fatalf("report %+v", rep)
				}
				if head(t, dir) != member {
					t.Fatalf("member's commit lost")
				}
				for p, c := range before {
					if got := readFile(t, dir, p); got != c {
						t.Fatalf("%s = %q, want %q", p, got, c)
					}
				}
				if exists(dir, "parts/p1/new.txt") || exists(dir, "parts/p1/added.txt") {
					t.Fatalf("new file left")
				}
				assertNoJournal(t, dir)
			})
		}
	}
}

// rot13Filter sets up a clean/smudge filter standing in for Git LFS: the blob in git
// differs from the file on disk.
func rot13Filter(t *testing.T, dir, pattern string) {
	t.Helper()
	if _, err := exec.LookPath("tr"); err != nil {
		t.Skip("tr not available")
	}
	git(t, dir, "config", "filter.rot.clean", "tr a-zA-Z n-za-mN-ZA-M")
	git(t, dir, "config", "filter.rot.smudge", "tr a-zA-Z n-za-mN-ZA-M")
	git(t, dir, "config", "filter.rot.required", "true")
	writeFile(t, dir, ".gitattributes", pattern+" filter=rot\n")
}

// UT-83: one target edited between kill and Recover is left alone and reported; the
// filtered target gets its real content back, not the stored blob.
func TestUT83MemberEditAndFilteredTarget(t *testing.T) {
	dir := newRepo(t)
	rot13Filter(t, dir, "*.step")
	writeFile(t, dir, "parts/p1/model.step", "real model\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "model")
	if blob := git(t, dir, "show", "HEAD:parts/p1/model.step"); blob != "erny zbqry" {
		t.Fatalf("filter not active: %q", blob)
	}
	h := head(t, dir)
	req := Request{
		Repo: dir, Branch: mainRef, Head: h,
		Targets: []Target{
			{Path: "parts/p1/model.step", New: []byte("new model\n")},
			{Path: "parts/p1/part.json", New: []byte("{\"v\":2}\n")},
		},
		Commit:   &CommitSpec{Message: "kidra: push"},
		ActionID: "act-83",
	}
	if _, err := (&Writer{hook: killAt("renamed")}).Write(ctx, req); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	writeFile(t, dir, "parts/p1/part.json", "member edit\n")
	commitOther(t, dir, "moved\n")
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Outcome != OutcomeRolledBack || len(rep.Changed) != 1 || rep.Changed[0] != "parts/p1/part.json" {
		t.Fatalf("report %+v", rep)
	}
	if got := readFile(t, dir, "parts/p1/part.json"); got != "member edit\n" {
		t.Fatalf("member edit overwritten: %q", got)
	}
	if got := readFile(t, dir, "parts/p1/model.step"); got != "real model\n" {
		t.Fatalf("filtered target restored as %q", got)
	}
}

// UT-83 with real Git LFS.
func TestUT83LFS(t *testing.T) {
	dir := lfsRepo(t)
	h := head(t, dir)
	req := Request{
		Repo: dir, Branch: mainRef, Head: h,
		Targets:  []Target{{Path: "parts/p1/model.step", New: []byte("new model\n")}},
		Commit:   &CommitSpec{Message: "kidra: push"},
		ActionID: "act-lfs",
	}
	if _, err := (&Writer{hook: killAt("renamed")}).Write(ctx, req); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	commitOther(t, dir, "moved\n")
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil || rep.Outcome != OutcomeRolledBack {
		t.Fatalf("%v %+v", err, rep)
	}
	if got := readFile(t, dir, "parts/p1/model.step"); got != "real model\n" {
		t.Fatalf("LFS target restored as %q", got)
	}
}

func lfsRepo(t *testing.T) string {
	t.Helper()
	if err := exec.Command("git", "lfs", "version").Run(); err != nil {
		t.Skip("git-lfs not installed")
	}
	dir := newRepo(t)
	git(t, dir, "lfs", "install", "--local")
	writeFile(t, dir, ".gitattributes", "*.step filter=lfs diff=lfs merge=lfs -text\n")
	writeFile(t, dir, "parts/p1/model.step", "real model\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "model")
	return dir
}

// UT-84: branch moved between step 4 and step 7.
func TestUT84BranchMovedBeforeRename(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	w := &Writer{}
	w.hook = func(p string) error {
		if p == "prepared" {
			commitOther(t, dir, "concurrent\n")
		}
		return nil
	}
	_, err := w.Write(ctx, agentRequest(dir, h))
	var ref *RefusedError
	if !errors.As(err, &ref) {
		t.Fatalf("want refusal, got %v", err)
	}
	if readFile(t, dir, "parts/p1/part.json") != "{\"v\":1}\n" || exists(dir, "parts/p1/new.txt") || !exists(dir, "parts/p1/old.txt") {
		t.Fatalf("something was written")
	}
	assertNoJournal(t, dir)
}

// UT-85: a concurrent commit makes update-ref fail.
func TestUT85UpdateRefFails(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	var concurrent string
	w := &Writer{}
	w.hook = func(p string) error {
		if p == "committing" {
			concurrent = commitOther(t, dir, "concurrent\n")
		}
		return nil
	}
	_, err := w.Write(ctx, agentRequest(dir, h))
	var rb *RolledBackError
	if !errors.As(err, &rb) {
		t.Fatalf("want roll back, got %v", err)
	}
	if head(t, dir) != concurrent {
		t.Fatalf("concurrent commit lost")
	}
	if readFile(t, dir, "parts/p1/part.json") != "{\"v\":1}\n" || exists(dir, "parts/p1/new.txt") || readFile(t, dir, "parts/p1/old.txt") != "remove me\n" {
		t.Fatalf("not rolled back")
	}
	if st := git(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("status %q", st)
	}
	assertNoJournal(t, dir)
}

func assertRefused(t *testing.T, dir string, err error) {
	t.Helper()
	var ref *RefusedError
	if !errors.As(err, &ref) {
		t.Fatalf("want refusal, got %v", err)
	}
	if _, serr := os.Stat(filepath.Join(kidraDir(t, dir), "journal")); serr == nil {
		t.Fatalf("journal written")
	}
}

// UT-86: target dirty, staged, or new file already present untracked.
func TestUT86TargetNotAsExpected(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"dirty": func(t *testing.T, dir string) { writeFile(t, dir, "parts/p1/part.json", "dirty\n") },
		"staged": func(t *testing.T, dir string) {
			writeFile(t, dir, "parts/p1/part.json", "staged\n")
			git(t, dir, "add", "parts/p1/part.json")
			writeFile(t, dir, "parts/p1/part.json", "{\"v\":1}\n")
		},
		"untracked": func(t *testing.T, dir string) { writeFile(t, dir, "parts/p1/new.txt", "mine\n") },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			h := head(t, dir)
			setup(t, dir)
			before := git(t, dir, "status", "--porcelain")
			_, err := (&Writer{}).Write(ctx, agentRequest(dir, h))
			assertRefused(t, dir, err)
			if after := git(t, dir, "status", "--porcelain"); after != before || head(t, dir) != h {
				t.Fatalf("state changed: %q -> %q", before, after)
			}
		})
	}
}

// UT-87: a failing pre-commit hook (and other hooks) don't run.
func TestUT87HooksNotRun(t *testing.T) {
	dir := newRepo(t)
	hooks := filepath.Join(dir, ".git", "hooks")
	for _, name := range []string{"pre-commit", "commit-msg", "reference-transaction", "post-index-change", "post-commit"} {
		if err := os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\necho ran >> \""+filepath.Join(dir, ".git", "hookran")+"\"\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if gitFails(dir, "commit", "--allow-empty", "-q", "-m", "x") == nil {
		t.Fatalf("hook not active")
	}
	os.Remove(filepath.Join(dir, ".git", "hookran"))
	h := head(t, dir)
	if _, err := (&Writer{Instance: "inst-1"}).Write(ctx, agentRequest(dir, h)); err != nil {
		t.Fatal(err)
	}
	if exists(dir, ".git/hookran") {
		t.Fatalf("a hook ran")
	}
	assertAgentDone(t, dir, h)
}

// UT-88: a filtered target: the committed blob is the cleaned form, the file on disk
// the model. With git-lfs: the blob is an LFS pointer.
func TestUT88FilteredCommit(t *testing.T) {
	t.Run("filter", func(t *testing.T) {
		dir := newRepo(t)
		rot13Filter(t, dir, "*.step")
		git(t, dir, "add", "-A")
		git(t, dir, "commit", "-q", "-m", "attrs")
		h := head(t, dir)
		req := Request{Repo: dir, Branch: mainRef, Head: h, ActionID: "a",
			Targets: []Target{{Path: "parts/p1/model.step", New: []byte("model\n")}},
			Commit:  &CommitSpec{Message: "kidra: push"}}
		if _, err := (&Writer{}).Write(ctx, req); err != nil {
			t.Fatal(err)
		}
		if got := git(t, dir, "show", "HEAD:parts/p1/model.step"); got != "zbqry" {
			t.Fatalf("blob %q", got)
		}
		if readFile(t, dir, "parts/p1/model.step") != "model\n" {
			t.Fatalf("disk wrong")
		}
		if st := git(t, dir, "status", "--porcelain"); st != "" {
			t.Fatalf("status %q", st)
		}
	})
	t.Run("lfs", func(t *testing.T) {
		dir := lfsRepo(t)
		h := head(t, dir)
		req := Request{Repo: dir, Branch: mainRef, Head: h, ActionID: "a",
			Targets: []Target{{Path: "parts/p1/model.step", New: []byte("new model\n")}},
			Commit:  &CommitSpec{Message: "kidra: push"}}
		if _, err := (&Writer{}).Write(ctx, req); err != nil {
			t.Fatal(err)
		}
		if got := git(t, dir, "show", "HEAD:parts/p1/model.step"); !strings.HasPrefix(got, "version https://git-lfs") {
			t.Fatalf("blob is not a pointer: %q", got)
		}
		if readFile(t, dir, "parts/p1/model.step") != "new model\n" {
			t.Fatalf("disk wrong")
		}
	})
}

// UT-89: commit.gpgsign=true without a usable key, and a signer that waits for a
// prompt.
func TestUT89Signing(t *testing.T) {
	sleeper := filepath.Join(t.TempDir(), "gpg-wait")
	if err := os.WriteFile(sleeper, []byte("#!/bin/sh\nsleep 3\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, program := range map[string]string{"no key": "false", "prompt": sleeper} {
		t.Run(name, func(t *testing.T) {
			old := signTimeout
			signTimeout = 500 * time.Millisecond
			defer func() { signTimeout = old }()
			dir := newRepo(t)
			git(t, dir, "config", "commit.gpgsign", "true")
			git(t, dir, "config", "user.signingkey", "NOPE")
			git(t, dir, "config", "gpg.program", program)
			h := head(t, dir)
			start := time.Now()
			_, err := (&Writer{}).Write(ctx, agentRequest(dir, h))
			if !errors.Is(err, ErrSigning) {
				t.Fatalf("want signing error, got %v", err)
			}
			if !strings.Contains(err.Error(), "commit signing needs a prompt; Kidra can't sign") {
				t.Fatalf("message %q", err)
			}
			if time.Since(start) > 8*time.Second {
				t.Fatalf("took %s", time.Since(start))
			}
			if head(t, dir) != h || readFile(t, dir, "parts/p1/part.json") != "{\"v\":1}\n" || exists(dir, "parts/p1/new.txt") || !exists(dir, "parts/p1/old.txt") {
				t.Fatalf("not rolled back")
			}
			assertNoJournal(t, dir)
		})
	}
}

// UT-90: the member's other staged files stay staged, unchanged.
func TestUT90OtherStagedStay(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	writeFile(t, dir, "other.txt", "staged change\n")
	writeFile(t, dir, "staged-new.txt", "new staged\n")
	git(t, dir, "add", "other.txt", "staged-new.txt")
	writeFile(t, dir, "other.txt", "staged change\nplus unstaged\n")
	before := git(t, dir, "diff", "--cached", h, "--", "other.txt", "staged-new.txt")
	if _, err := (&Writer{Instance: "inst-1"}).Write(ctx, agentRequest(dir, h)); err != nil {
		t.Fatal(err)
	}
	if after := git(t, dir, "diff", "--cached", h, "--", "other.txt", "staged-new.txt"); after != before {
		t.Fatalf("staged changes differ:\n%s\n---\n%s", before, after)
	}
	if got := git(t, dir, "status", "--porcelain", "--", "other.txt", "staged-new.txt"); got != "MM other.txt\nA  staged-new.txt" {
		t.Fatalf("status %q", got)
	}
	if gitFails(dir, "cat-file", "-e", "HEAD:staged-new.txt") == nil {
		t.Fatalf("member's staged file entered Kidra's commit")
	}
	if st := git(t, dir, "status", "--porcelain", "--", "parts"); st != "" {
		t.Fatalf("targets not clean: %q", st)
	}
}

// UT-91: new file and deletion in one write.
func TestUT91NewAndDelete(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	if _, err := (&Writer{Instance: "inst-1"}).Write(ctx, agentRequest(dir, h)); err != nil {
		t.Fatal(err)
	}
	if got := git(t, dir, "diff-tree", "--no-commit-id", "--name-status", "-r", "HEAD"); got != "A\tparts/p1/new.txt\nD\tparts/p1/old.txt\nM\tparts/p1/part.json" {
		t.Fatalf("commit %q", got)
	}
	if st := git(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("index not clean: %q", st)
	}
}

// UT-92: instance unreachable; two worktrees share the outbox, journals are separate,
// each pair is sent once on reconnect.
func TestUT92OutboxTwoWorktrees(t *testing.T) {
	dir := newRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, dir, "worktree", "add", "-q", "-b", "feature", wt)
	s := &fakeSender{down: true}

	// Journals are per worktree.
	k1, k2 := kidraDir(t, dir), kidraDir(t, wt)
	if k1 == k2 {
		t.Fatalf("same kidra dir for both worktrees")
	}
	w := &Writer{Sender: s, Instance: "inst-1", hook: killAt("renamed")}
	wreq := agentRequest(wt, head(t, wt))
	wreq.Branch = "refs/heads/feature"
	wreq.ActionID = "act-wt"
	if _, err := w.Write(ctx, wreq); !errors.Is(err, errKill) {
		t.Fatalf("want kill, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(k2, "journal")); err != nil {
		t.Fatalf("worktree journal missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(k1, "journal")); err == nil {
		t.Fatalf("journal leaked into the main worktree")
	}
	// A write in the main worktree doesn't touch the other worktree's journal.
	w = &Writer{Sender: s, Instance: "inst-1"}
	r1, err := w.Write(ctx, agentRequest(dir, head(t, dir)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(k2, "journal")); err != nil {
		t.Fatalf("worktree journal gone: %v", err)
	}
	if _, err := w.Recover(ctx, wt); err != nil {
		t.Fatal(err)
	}
	if git(t, wt, "rev-parse", "--abbrev-ref", "HEAD") != "feature" || git(t, wt, "show", "HEAD:parts/p1/new.txt") != "new" {
		t.Fatalf("worktree write not finished")
	}
	if !r1.PairQueued {
		t.Fatalf("pair not queued")
	}
	common := git(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	entries, _ := os.ReadDir(filepath.Join(common, "kidra", "outbox"))
	if len(entries) != 2 || s.count() != 0 {
		t.Fatalf("outbox %d, sent %d", len(entries), s.count())
	}
	s.mu.Lock()
	s.down = false
	s.mu.Unlock()
	left, err := w.Flush(ctx, wt)
	if err != nil || left != 0 || s.count() != 2 {
		t.Fatalf("flush left %d sent %d err %v", left, s.count(), err)
	}
	if left, _ := w.Flush(ctx, dir); left != 0 || s.count() != 2 {
		t.Fatalf("sent twice")
	}
	// The worktree's journal is the older one, so its pair goes first.
	if s.sent[0].Action != "act-wt" || s.sent[1].Commit != r1.Commit {
		t.Fatalf("not oldest first: %+v", s.sent)
	}
}

// UT-93: merge in progress, detached HEAD, index.lock present are refused; the
// journal-less atomic write still writes.
func TestUT93GitStateRefused(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"merge": func(t *testing.T, dir string) {
			git(t, dir, "switch", "-q", "-c", "side")
			commitOther(t, dir, "side\n")
			git(t, dir, "switch", "-q", "main")
			writeFile(t, dir, "other.txt", "main\n")
			git(t, dir, "commit", "-q", "-am", "main")
			_ = gitFails(dir, "merge", "-q", "side")
			if !exists(dir, ".git/MERGE_HEAD") {
				t.Fatal("no merge in progress")
			}
		},
		"detached": func(t *testing.T, dir string) { git(t, dir, "switch", "-q", "--detach") },
		"index.lock": func(t *testing.T, dir string) {
			writeFile(t, dir, ".git/index.lock", "")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			setup(t, dir)
			_, err := (&Writer{}).Write(ctx, agentRequest(dir, head(t, dir)))
			assertRefused(t, dir, err)
			_, err = (&Writer{}).Write(ctx, memberRequest(t, dir, head(t, dir)))
			assertRefused(t, dir, err)
			gen := filepath.Join(dir, "kicad", "lib.kicad_sym")
			if err := WriteFileAtomic(gen, []byte("generated"), false); err != nil {
				t.Fatal(err)
			}
			if readFile(t, dir, "kicad/lib.kicad_sym") != "generated" {
				t.Fatal("generate did not write")
			}
		})
	}
}

// UT-94 needs Windows file sharing semantics.
func TestUT94WindowsRenameRetry(t *testing.T) {
	t.Skip("Windows only: a rename blocked by another program; renameRetry is compiled for Windows, tested there")
}

// UT-95: member-mode relink of a schematic with uncommitted edits, killed after step
// 8, branch moved: rolled back byte for byte; also under a line-ending rule.
func TestUT95MemberRollbackExactBytes(t *testing.T) {
	for _, eol := range []bool{false, true} {
		name := "plain"
		if eol {
			name = "eol-crlf"
		}
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			if eol {
				writeFile(t, dir, ".gitattributes", "*.kicad_sch text eol=crlf\n")
			}
			writeFile(t, dir, "board.kicad_sch", "(kicad_sch\n  (version 1)\n)\n")
			git(t, dir, "add", "-A")
			git(t, dir, "commit", "-q", "-m", "sch")
			edited := "(kicad_sch\r\n  (version 1)\r\n  (uncommitted edit)\n)\r\n" // mixed endings, not what git would write
			writeFile(t, dir, "board.kicad_sch", edited)
			h := head(t, dir)
			g, _ := (&Writer{}).git()
			exp, err := ContentID(ctx, g, dir, "board.kicad_sch")
			if err != nil {
				t.Fatal(err)
			}
			req := Request{Repo: dir, Branch: mainRef, Head: h, ActionID: "relink",
				Targets: []Target{{Path: "board.kicad_sch", New: []byte("(kicad_sch relinked)\n"), Expect: exp}}}
			if _, err := (&Writer{hook: killAt("renamed")}).Write(ctx, req); !errors.Is(err, errKill) {
				t.Fatal(err)
			}
			commitOther(t, dir, "moved\n")
			rep, err := (&Writer{}).Recover(ctx, dir)
			if err != nil || rep.Outcome != OutcomeRolledBack || len(rep.Changed) != 0 {
				t.Fatalf("%v %+v", err, rep)
			}
			if got := readFile(t, dir, "board.kicad_sch"); got != edited {
				t.Fatalf("restored %q, want %q", got, edited)
			}
		})
	}
}

// UT-96: schematic changed after the member approved the plan.
func TestUT96MemberExpectMismatch(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	req := memberRequest(t, dir, h)
	writeFile(t, dir, "parts/p1/part.json", "changed after approval\n")
	_, err := (&Writer{}).Write(ctx, req)
	assertRefused(t, dir, err)
	if readFile(t, dir, "parts/p1/part.json") != "changed after approval\n" || exists(dir, "parts/p1/added.txt") {
		t.Fatal("written")
	}
}

// UT-97: kill between update-ref and phase committed, with a working file edited
// between rename and commit.
func TestUT97KillAfterUpdateRefWithEdit(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	w := &Writer{Instance: "inst-1"}
	w.hook = func(p string) error {
		switch p {
		case "renamed":
			writeFile(t, dir, "parts/p1/part.json", "edited after rename\n")
		case "updateRef":
			return errKill
		}
		return nil
	}
	if _, err := w.Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil || rep.Outcome != OutcomeFinished || rep.Phase != phaseCommitting {
		t.Fatalf("%v %+v", err, rep)
	}
	if got := git(t, dir, "show", "HEAD:parts/p1/part.json"); got != "{\"v\":2}" {
		t.Fatalf("commit holds %q", got)
	}
	if st := git(t, dir, "diff", "--cached", "--name-only"); st != "" {
		t.Fatalf("staged revert: %q", st)
	}
	if st := git(t, dir, "diff", "--name-only"); st != "parts/p1/part.json" {
		t.Fatalf("unstaged %q", st)
	}
	if readFile(t, dir, "parts/p1/part.json") != "edited after rename\n" {
		t.Fatal("member edit lost")
	}
	assertNoJournal(t, dir)
}

// UT-98: local files, ignored targets and a new target that exists only as an
// ignored file are refused before any write.
func TestUT98TargetsNotAllowed(t *testing.T) {
	for name, p := range map[string]string{
		"local":         ".kidra/files/local/model.step",
		"gitignore":     "debug.log",
		"ignored-dir":   "ignored/x.txt",
		"ignored-exist": "ignored/present.txt",
		"dotgit":        ".git/config",
		"escape":        "../x",
	} {
		t.Run(name, func(t *testing.T) {
			dir := newRepo(t)
			writeFile(t, dir, "ignored/present.txt", "on disk only\n")
			h := head(t, dir)
			req := agentRequest(dir, h)
			req.Targets = append(req.Targets, Target{Path: p, New: []byte("x")})
			_, err := (&Writer{}).Write(ctx, req)
			assertRefused(t, dir, err)
			if exists(dir, "parts/p1/new.txt") || readFile(t, dir, "ignored/present.txt") != "on disk only\n" {
				t.Fatal("written")
			}
		})
	}
	// A new target that exists only as a file ignored through .git/info/exclude.
	t.Run("exists-on-disk", func(t *testing.T) {
		dir := newRepo(t)
		h := head(t, dir)
		writeFile(t, dir, ".git/info/exclude", "parts/p1/new.txt\n")
		writeFile(t, dir, "parts/p1/new.txt", "ignored by exclude\n")
		_, err := (&Writer{}).Write(ctx, agentRequest(dir, h))
		assertRefused(t, dir, err)
	})
}

// UT-113: the pair fingerprint is module 2's fingerprint of the new commit, also
// when the working file was edited after the rename.
func TestUT113Fingerprint(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	s := &fakeSender{}
	w := &Writer{Sender: s}
	w.hook = func(p string) error {
		if p == "renamed" {
			writeFile(t, dir, "parts/p1/part.json", "member edit\n")
		}
		return nil
	}
	res, err := w.Write(ctx, agentRequest(dir, h))
	if err != nil {
		t.Fatal(err)
	}
	g, _ := w.git()
	fp, err := Fingerprint(ctx, g, dir, h, res.Commit, "parts/p1")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", "git diff-tree -p "+h+" "+res.Commit+" -- parts/p1 | git patch-id --stable")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Fields(string(out))[0]
	if res.Fingerprint != want || fp != want || s.sent[0].Fingerprint != want {
		t.Fatalf("fingerprints %s %s %s, want %s", res.Fingerprint, fp, s.sent[0].Fingerprint, want)
	}
}

// Recovery: phase committed with the branch moved on is dropped; temp folders without
// a journal are deleted.
func TestRecoverCommittedBranchMoved(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	if _, err := (&Writer{hook: killAt("committed")}).Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	commitOther(t, dir, "member on top\n")
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil || rep.Outcome != OutcomeDropped {
		t.Fatalf("%v %+v", err, rep)
	}
	assertNoJournal(t, dir)
}

func TestRecoverStaleTemp(t *testing.T) {
	dir := newRepo(t)
	stale := filepath.Join(kidraDir(t, dir), "tmp", "01STALE")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil || rep.StaleTemps != 1 || rep.Outcome != OutcomeNone {
		t.Fatalf("%v %+v", err, rep)
	}
	assertNoJournal(t, dir)
}

// Roll forward refused: a target not yet renamed was changed by the member while the
// branch stayed: the write is rolled back.
func TestRecoverRollForwardRefused(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	if _, err := (&Writer{hook: killAt("rename:0")}).Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	writeFile(t, dir, "parts/p1/new.txt", "member's own new file\n")
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil || rep.Outcome != OutcomeRolledBack {
		t.Fatalf("%v %+v", err, rep)
	}
	if readFile(t, dir, "parts/p1/part.json") != "{\"v\":1}\n" || readFile(t, dir, "parts/p1/new.txt") != "member's own new file\n" || head(t, dir) != h {
		t.Fatal("wrong state after roll back")
	}
}

// The member committed Kidra's files with git commit -a before recovery: left as is.
func TestRecoverMemberCommittedKidraFiles(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	if _, err := (&Writer{hook: killAt("renamed")}).Write(ctx, agentRequest(dir, h)); !errors.Is(err, errKill) {
		t.Fatal(err)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "member commit -a")
	rep, err := (&Writer{}).Recover(ctx, dir)
	if err != nil || rep.Outcome != OutcomeRolledBack || len(rep.Changed) != 0 {
		t.Fatalf("%v %+v", err, rep)
	}
	if readFile(t, dir, "parts/p1/part.json") != "{\"v\":2}\n" || exists(dir, "parts/p1/old.txt") {
		t.Fatal("committed files were rolled back")
	}
	if st := git(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("status %q", st)
	}
}

func TestExecBit(t *testing.T) {
	dir := newRepo(t)
	h := head(t, dir)
	req := Request{Repo: dir, Branch: mainRef, Head: h, ActionID: "x",
		Targets: []Target{{Path: "tools/run.sh", New: []byte("#!/bin/sh\n"), Exec: true}},
		Commit:  &CommitSpec{Message: "kidra: tool"}}
	if _, err := (&Writer{}).Write(ctx, req); err != nil {
		t.Fatal(err)
	}
	if got := git(t, dir, "ls-tree", "HEAD", "tools/run.sh"); !strings.HasPrefix(got, "100755") {
		t.Fatalf("mode %q", got)
	}
	if st := git(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("status %q", st)
	}
}

func TestNewIDSorts(t *testing.T) {
	prev := ""
	for i := 0; i < 1000; i++ {
		id := newID()
		if len(id) != 26 || id <= prev {
			t.Fatalf("id %q after %q", id, prev)
		}
		prev = id
	}
}
