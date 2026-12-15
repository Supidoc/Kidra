package gitrepo

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseMode(t *testing.T) {
	for value, want := range map[string]Mode{"": ModeServer, "server": ModeServer, " Standalone ": ModeStandalone} {
		got, err := ParseMode(value)
		if err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", value, got, err, want)
		}
	}
	if _, err := ParseMode("standlone"); err == nil {
		t.Error("ParseMode accepted a typo")
	}
}

func writeFile(t *testing.T, root string, name string, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// memberRepo is a member's library repository with a commit on main.
func memberRepo(t *testing.T) string {
	t.Helper()
	path := t.TempDir()
	gitIn(t, path, "init", "--quiet", "--initial-branch=main")
	gitIn(t, path, "config", "user.name", "test")
	gitIn(t, path, "config", "user.email", "test@example.com")
	gitIn(t, path, "config", "commit.gpgsign", "false")
	writeFile(t, path, "symbols/A.kicad_sym", "committed")
	writeFile(t, path, "footprints/F.pretty/X.kicad_mod", "fp")
	writeFile(t, path, "README.md", "readme")
	gitIn(t, path, "add", ".")
	gitIn(t, path, "commit", "--quiet", "-m", "init")
	return path
}

func mustPullStandalone(t *testing.T, manager *Manager, wantChanged bool) {
	t.Helper()
	changed, err := manager.Pull()
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if changed != wantChanged {
		t.Fatalf("Pull changed = %v, want %v", changed, wantChanged)
	}
}

func TestStandaloneNeverChangesTheRepository(t *testing.T) {
	path := memberRepo(t)
	gitIn(t, path, "remote", "add", "origin", "https://example.invalid/lib.git")
	// Uncommitted work of the member: a modified, an untracked and an ignored file.
	writeFile(t, path, "symbols/A.kicad_sym", "edited")
	writeFile(t, path, "symbols/New.kicad_sym", "new")
	writeFile(t, path, ".gitignore", "*.bak\n")
	writeFile(t, path, "symbols/A.bak", "backup")
	statusBefore := gitIn(t, path, "status", "--porcelain", "--ignored")
	configBefore := gitIn(t, path, "config", "--local", "--list")
	headBefore := gitIn(t, path, "rev-parse", "HEAD")

	manager, err := NewStandalone(path, "")
	if err != nil {
		t.Fatal(err)
	}
	mustPullStandalone(t, manager, true)
	if !manager.Ready() {
		t.Fatal("not ready")
	}
	mustPullStandalone(t, manager, false)

	if got := gitIn(t, path, "status", "--porcelain", "--ignored"); got != statusBefore {
		t.Errorf("status changed:\n%s\nwant\n%s", got, statusBefore)
	}
	if got := gitIn(t, path, "config", "--local", "--list"); got != configBefore {
		t.Errorf("config changed:\n%s\nwant\n%s", got, configBefore)
	}
	if got := gitIn(t, path, "rev-parse", "HEAD"); got != headBefore {
		t.Errorf("HEAD moved to %s", got)
	}
}

func TestStandaloneDetectsWorkingTreeChanges(t *testing.T) {
	path := memberRepo(t)
	manager, err := NewStandalone(path, "")
	if err != nil {
		t.Fatal(err)
	}
	mustPullStandalone(t, manager, true)

	// Outside the watched directories: no re-parse.
	writeFile(t, path, "README.md", "changed")
	mustPullStandalone(t, manager, false)

	// Saving an already modified file again changes the fingerprint too.
	writeFile(t, path, "symbols/A.kicad_sym", "edit 1")
	mustPullStandalone(t, manager, true)
	before, _ := manager.Fingerprint()
	if !manager.Seen(before) {
		t.Fatal("Seen is false right after Pull")
	}
	time.Sleep(10 * time.Millisecond)
	writeFile(t, path, "symbols/A.kicad_sym", "edit 2")
	after, _ := manager.Fingerprint()
	if after == before || manager.Seen(after) {
		t.Fatal("second save of a modified file not detected")
	}
	mustPullStandalone(t, manager, true)

	if err := os.Remove(filepath.Join(path, "footprints", "F.pretty", "X.kicad_mod")); err != nil {
		t.Fatal(err)
	}
	mustPullStandalone(t, manager, true)
}

func TestStandaloneRefusesNonRepositories(t *testing.T) {
	plain := t.TempDir()
	writeFile(t, plain, "symbols/A.kicad_sym", "x")
	inside := filepath.Join(memberRepo(t), "symbols")

	for name, path := range map[string]string{"plain folder": plain, "subdirectory": inside, "missing": filepath.Join(plain, "nope")} {
		manager, err := NewStandalone(path, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := manager.Pull(); err == nil {
			t.Errorf("%s: Pull succeeded", name)
		}
		if manager.Ready() {
			t.Errorf("%s: ready", name)
		}
	}
	if _, err := os.Stat(filepath.Join(plain, ".git")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("standalone initialised a repository")
	}
}

func TestStandaloneStopsBeingReadyWhenTheRepositoryGoes(t *testing.T) {
	path := memberRepo(t)
	manager, _ := NewStandalone(path, "")
	mustPullStandalone(t, manager, true)
	moved := path + "-moved"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(moved) })
	if _, err := manager.Pull(); err == nil || manager.Ready() {
		t.Fatalf("Pull = %v, ready = %v; want an error and not ready", err, manager.Ready())
	}
}

func TestCommittedReads(t *testing.T) {
	path := memberRepo(t)
	gitIn(t, path, "checkout", "--quiet", "-b", "feature")
	writeFile(t, path, "symbols/A.kicad_sym", "on feature")
	gitIn(t, path, "commit", "--quiet", "-am", "feature")
	writeFile(t, path, "symbols/A.kicad_sym", "uncommitted\n\n")

	read := func(manager *Manager, file string) string {
		t.Helper()
		commit, err := manager.LibraryCommit()
		if err != nil {
			t.Fatal(err)
		}
		content, err := manager.CommittedFile(commit, file)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}

	checkedOut, _ := NewStandalone(path, "")
	if got := read(checkedOut, "symbols/A.kicad_sym"); got != "on feature" {
		t.Errorf("checked-out branch: %q", got)
	}
	main, _ := NewStandalone(path, "main")
	if got := read(main, "symbols/A.kicad_sym"); got != "committed" {
		t.Errorf("main: %q", got)
	}

	commit, _ := main.LibraryCommit()
	if _, err := main.CommittedFile(commit, "symbols/Missing.kicad_sym"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	if _, err := main.CommittedDir(commit, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing dir: %v", err)
	}
	entries, err := main.CommittedDir(commit, "footprints")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0] != (CommittedEntry{Name: "F.pretty", IsDir: true}) {
		t.Errorf("footprints = %+v", entries)
	}
	entries, _ = main.CommittedDir(commit, "footprints/F.pretty")
	if len(entries) != 1 || entries[0] != (CommittedEntry{Name: "X.kicad_mod"}) {
		t.Errorf("F.pretty = %+v", entries)
	}

	unknown, _ := NewStandalone(path, "nope")
	if _, err := unknown.LibraryCommit(); err == nil {
		t.Error("unknown branch resolved")
	}
}
