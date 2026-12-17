package export_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/export"
	"kidra/internal/collab/export/exporttest"
	"kidra/internal/collab/generate"
	"kidra/internal/collab/writepath"
)

// UT-105: an auto-follow push of part A while part B's folder and output have uncommitted
// edits commits only A's folder, A's output files and A's shared files; B's edits stay
// uncommitted, and A's local files are not committed.
func TestUT105PushCommitsOnlyThePart(t *testing.T) {
	isolateGit(t)
	repo := t.TempDir()
	runGit(t, repo, "init", "--quiet", "--initial-branch=main")
	runGit(t, repo, "config", "user.name", "test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	kidra := filepath.Join(repo, ".kidra")

	f := newFixture(t, "kicad9")
	a := f.build(t, export.Options{})
	b := f.build(t, export.Options{ID: "b0000000-0000-4000-8000-000000000000", Origin: testOrigin})
	for _, e := range []export.Export{a, b} {
		if _, err := exporttest.WriteFolder(kidra, e); err != nil {
			t.Fatal(err)
		}
	}
	outputs, err := generate.Generate(os.DirFS(kidra))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := generate.Write(filepath.Join(kidra, "kicad"), outputs); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "--quiet", "-m", "parts")

	// B edited by the member, not committed.
	bJSON := filepath.Join(kidra, "parts", b.Part.ID, "part.json")
	bOutput := filepath.Join(kidra, "kicad", generate.SymbolPath(b.Part.SymbolName))
	for _, name := range []string{bJSON, bOutput} {
		content, _ := os.ReadFile(name)
		if err := os.WriteFile(name, []byte(strings.Replace(string(content), "Thick film resistor", "edited by hand", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// The own part of A changed: a new description.
	f.own.Form.Kidra.Description = "Thick film resistor, AEC-Q200"
	existing := a.Part
	pushed := f.build(t, export.Options{Existing: &existing})
	push, err := pushed.PushTargets("", os.DirFS(repo))
	if err != nil {
		t.Fatal(err)
	}
	head := runGit(t, repo, "rev-parse", "HEAD")
	writer := &writepath.Writer{}
	if _, err := writer.Write(context.Background(), writepath.Request{Repo: repo, Branch: "refs/heads/main", Head: head,
		Targets: push.Commit, Commit: &writepath.CommitSpec{Message: "kidra: follow " + pushed.Part.SymbolName}}); err != nil {
		t.Fatalf("write: %v", err)
	}

	changed := strings.Fields(runGit(t, repo, "show", "--name-only", "--format=", "HEAD"))
	for _, name := range changed {
		if !strings.Contains(name, a.Part.ID) && !strings.Contains(name, a.Part.SymbolName) {
			t.Errorf("commit contains %s, not part A's", name)
		}
	}
	for _, want := range []string{".kidra/parts/" + a.Part.ID + "/part.json", ".kidra/kicad/" + generate.SymbolPath(a.Part.SymbolName)} {
		if !slices.Contains(changed, want) {
			t.Errorf("commit %v lacks %s", changed, want)
		}
	}
	status := runGit(t, repo, "status", "--porcelain")
	for _, name := range []string{".kidra/parts/" + b.Part.ID + "/part.json", ".kidra/kicad/" + generate.SymbolPath(b.Part.SymbolName)} {
		if !strings.Contains(status, name) {
			t.Errorf("B's edit of %s no longer uncommitted:\n%s", name, status)
		}
	}
	if len(push.Local) == 0 {
		t.Error("no local files")
	}
	for _, target := range push.Commit {
		if strings.Contains(target.Path, "/files/local/") {
			t.Errorf("local file %s in the commit", target.Path)
		}
	}
}

// A push after the own part lost its footprint deletes the folder's footprint.kicad_mod
// and every footprint output of the part, alias outputs included; validate passes after.
func TestPushAfterFootprintRemoved(t *testing.T) {
	isolateGit(t)
	repo := t.TempDir()
	runGit(t, repo, "init", "--quiet", "--initial-branch=main")
	runGit(t, repo, "config", "user.name", "test")
	runGit(t, repo, "config", "user.email", "test@example.com")
	kidra := filepath.Join(repo, ".kidra")

	f := newFixture(t, "kicad9")
	first := f.build(t, export.Options{})
	first.Part.Aliases = []string{"11111111-2222-4333-8444-555555555555"} // in no hash
	if _, err := exporttest.WriteFolder(kidra, first); err != nil {
		t.Fatal(err)
	}
	outputs, err := generate.Generate(os.DirFS(kidra))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := generate.Write(filepath.Join(kidra, "kicad"), outputs); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "--quiet", "-m", "part")

	f.own.Footprint = export.Element{}
	f.own.Form.Files = slices.DeleteFunc(f.own.Form.Files, func(r dataform.FileRef) bool { return r.Role == "3d-model" })
	existing := first.Part
	second := f.build(t, export.Options{Existing: &existing})
	push, err := second.PushTargets("", os.DirFS(repo))
	if err != nil {
		t.Fatal(err)
	}
	var deleted []string
	for _, target := range push.Commit {
		if target.New == nil {
			deleted = append(deleted, target.Path)
		}
	}
	want := []string{
		".kidra/parts/" + first.Part.ID + "/footprint.kicad_mod",
		".kidra/kicad/kidra-prj.pretty/8f3c1e2a5b7d.kicad_mod",
		".kidra/kicad/kidra-prj.pretty/111111112222.kicad_mod",
	}
	if !slices.Equal(deleted, want) {
		t.Errorf("deleted %v\nwant %v", deleted, want)
	}
	head := runGit(t, repo, "rev-parse", "HEAD")
	if _, err := (&writepath.Writer{}).Write(context.Background(), writepath.Request{Repo: repo, Branch: "refs/heads/main", Head: head,
		Targets: push.Commit, Commit: &writepath.CommitSpec{Message: "kidra: push"}}); err != nil {
		t.Fatalf("write: %v", err)
	}
	report, err := generate.Validate(kidra)
	if err != nil || !report.OK() {
		t.Errorf("validate after the push: %v\n%s", err, report.Error())
	}
	// Without the files in the checkout, no delete targets.
	push, _ = second.PushTargets("", os.DirFS(repo))
	for _, target := range push.Commit {
		if target.New == nil {
			t.Errorf("delete target %s for a missing file", target.Path)
		}
	}
}
