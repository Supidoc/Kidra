package relink

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	rID    = "3f6c2a1e-8b4d-4c7a-9e2f-1a2b3c4d5e6f"
	dualID = "7b1e9d24-5c3a-4f8e-a6b2-0c9d8e7f6a5b"
	rOwn   = "Kidra:" + rID
	dualOw = "Kidra:" + dualID
)

var fixtures = filepath.Join("..", "..", "kicad", "schematic", "testdata", "projects")

// setupRepo copies a fixture project into <repo>/hw/<name> of a new git repository and
// returns the repository and the project folder.
func setupRepo(t *testing.T, name string) (string, string) {
	t.Helper()
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	project := filepath.Join(repo, "hw", name)
	src := filepath.Join(fixtures, name)
	err := filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return writeFile(filepath.Join(project, rel), data)
	})
	if err != nil {
		t.Fatal(err)
	}
	return repo, project
}

// directWriter is a fake write path in member mode: checks the expected hashes, then
// writes the files.
type directWriter struct {
	calls   int
	targets []Target
}

func (w *directWriter) WriteMember(_ context.Context, repo string, targets []Target, expected map[string]string) error {
	w.calls++
	w.targets = targets
	for _, target := range targets {
		current, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(target.Path)))
		if err != nil {
			return err
		}
		if HashContent(current) != expected[target.Path] {
			return fmt.Errorf("write path: %s changed", target.Path)
		}
	}
	for _, target := range targets {
		if err := os.WriteFile(filepath.Join(repo, filepath.FromSlash(target.Path)), target.New, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// sameNetlist is a fake netlist runner that reports the same circuit for every file, and
// records the schematics it was given.
type sameNetlist struct {
	seen []string
	fail string // fail when the path contains this
}

func (n *sameNetlist) Netlist(_ context.Context, schematic string) ([]byte, error) {
	n.seen = append(n.seen, schematic)
	if n.fail != "" && strings.Contains(schematic, n.fail) {
		return nil, fmt.Errorf("failed to load schematic")
	}
	return []byte(`<export version="E"><components/><nets/></export>`), nil
}

func noProcesses(context.Context) ([]string, error) { return nil, nil }

func clock() func() time.Time {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	return func() time.Time {
		now = now.Add(time.Second)
		return now
	}
}

func newFiles(writer Writer, netlist NetlistRunner) *Files {
	return &Files{Writer: writer, Netlist: netlist, Processes: noProcesses, Now: clock()}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// changedLines returns the lines that differ between two texts with the same number of
// lines, or fails.
func changedLines(t *testing.T, before, after []byte) []string {
	t.Helper()
	a := strings.Split(string(before), "\n")
	b := strings.Split(string(after), "\n")
	if len(a) != len(b) {
		t.Fatalf("line count changed: %d -> %d", len(a), len(b))
	}
	var changed []string
	for i := range a {
		if a[i] != b[i] {
			changed = append(changed, strings.TrimSpace(a[i])+" => "+strings.TrimSpace(b[i]))
		}
	}
	return changed
}
