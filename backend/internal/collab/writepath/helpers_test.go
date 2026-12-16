package writepath

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const mainRef = "refs/heads/main"

var errKill = errors.New("killed by test")

func TestMain(m *testing.M) {
	// Never read the developer's git configuration.
	home, err := os.MkdirTemp("", "writepath-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", home)
	os.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Unsetenv("GIT_DIR")
	os.Unsetenv("GIT_INDEX_FILE")
	os.Unsetenv("GIT_WORK_TREE")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitFails(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return cmd.Run()
}

func writeFile(t *testing.T, dir, p, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, dir, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(dir, p string) bool {
	_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(p)))
	return err == nil
}

// newRepo makes a repository on main with a few committed files.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "user.name", "Member")
	git(t, dir, "config", "user.email", "member@example.com")
	git(t, dir, "config", "core.autocrlf", "false")
	writeFile(t, dir, "parts/p1/part.json", "{\"v\":1}\n")
	writeFile(t, dir, "parts/p1/old.txt", "remove me\n")
	writeFile(t, dir, "other.txt", "other\n")
	writeFile(t, dir, ".gitignore", "ignored/\n*.log\n.kidra/files/local/\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "init")
	return dir
}

func head(t *testing.T, dir string) string { return git(t, dir, "rev-parse", "HEAD") }

// commitOther makes a member commit that touches only other.txt.
func commitOther(t *testing.T, dir, content string) string {
	t.Helper()
	writeFile(t, dir, "other.txt", content)
	git(t, dir, "add", "other.txt")
	git(t, dir, "commit", "-q", "-m", "member: other")
	return head(t, dir)
}

type fakeSender struct {
	mu   sync.Mutex
	down bool
	sent []PairRecord
	seen map[string]bool
}

func (s *fakeSender) Send(_ context.Context, p PairRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		return errors.New("instance unreachable")
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	if s.seen[p.Action] {
		return ErrDuplicate
	}
	s.seen[p.Action] = true
	s.sent = append(s.sent, p)
	return nil
}

func (s *fakeSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

// agentRequest changes part.json, adds new.txt and deletes old.txt in parts/p1.
func agentRequest(dir, at string) Request {
	return Request{
		Repo:   dir,
		Branch: mainRef,
		Head:   at,
		Targets: []Target{
			{Path: "parts/p1/part.json", New: []byte("{\"v\":2}\n")},
			{Path: "parts/p1/new.txt", New: []byte("new\n")},
			{Path: "parts/p1/old.txt"},
		},
		Commit:   &CommitSpec{Message: "kidra: follow 8f3c1e2a5b7d (own ahead)"},
		Pair:     &PairRecord{Folder: "parts/p1"},
		ActionID: "act-1",
	}
}

func killAt(point string) func(string) error {
	return func(p string) error {
		if p == point {
			return errKill
		}
		return nil
	}
}

func kidraDir(t *testing.T, dir string) string {
	return git(t, dir, "rev-parse", "--path-format=absolute", "--git-path", "kidra")
}

func assertNoJournal(t *testing.T, dir string) {
	t.Helper()
	k := kidraDir(t, dir)
	if _, err := os.Stat(filepath.Join(k, "journal")); err == nil {
		t.Fatalf("journal still present")
	}
	entries, _ := os.ReadDir(filepath.Join(k, "tmp"))
	if len(entries) != 0 {
		t.Fatalf("temp folders left: %d", len(entries))
	}
}

// assertAgentDone checks the repository is as after a clean agentRequest write.
func assertAgentDone(t *testing.T, dir, oldHead string) {
	t.Helper()
	now := head(t, dir)
	if now == oldHead {
		t.Fatalf("branch did not move")
	}
	if p := git(t, dir, "rev-parse", "HEAD^"); p != oldHead {
		t.Fatalf("parent %s, want %s", p, oldHead)
	}
	if got := git(t, dir, "show", "HEAD:parts/p1/part.json"); got != "{\"v\":2}" {
		t.Fatalf("committed part.json %q", got)
	}
	if got := git(t, dir, "show", "HEAD:parts/p1/new.txt"); got != "new" {
		t.Fatalf("committed new.txt %q", got)
	}
	if gitFails(dir, "cat-file", "-e", "HEAD:parts/p1/old.txt") == nil {
		t.Fatalf("old.txt still in the commit")
	}
	if readFile(t, dir, "parts/p1/part.json") != "{\"v\":2}\n" || readFile(t, dir, "parts/p1/new.txt") != "new\n" || exists(dir, "parts/p1/old.txt") {
		t.Fatalf("working tree not as written")
	}
	if st := git(t, dir, "status", "--porcelain"); st != "" {
		t.Fatalf("status not clean:\n%s", st)
	}
	msg := git(t, dir, "log", "-1", "--format=%B")
	if !strings.Contains(msg, "Kidra-Action: act-1") || !strings.Contains(msg, "Kidra-Instance: inst-1") {
		t.Fatalf("trailers missing:\n%s", msg)
	}
	if n := git(t, dir, "rev-list", "--count", oldHead+"..HEAD"); n != "1" {
		t.Fatalf("%s commits, want 1", n)
	}
	assertNoJournal(t, dir)
}
