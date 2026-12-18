package validate_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"kidra/internal/collab/validate"
	"kidra/internal/gitrepo"
)

// gitRepo creates a repository holding the clean project in its folder "board", with the
// local files ignored and everything staged; it returns the repository and project paths.
func gitRepo(t *testing.T) (*gitrepo.Git, string, string) {
	t.Helper()
	g, err := gitrepo.LookupGit()
	if err != nil {
		t.Skip(err)
	}
	repo := t.TempDir()
	project := filepath.Join(repo, "board")
	writeProject(t, project, "{}\n",
		exportPart(t, partSpec{id: idR, mpn: "RC0603FR-0710KL"}),
		exportPart(t, partSpec{id: idC, mpn: "RC0603FR-0722KL"}))
	writeFile(t, filepath.Join(project, ".gitignore"), ".kidra/files/local/\n")
	git(t, repo, "init", "-q")
	git(t, repo, "add", "-A")
	return g, repo, project
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestStagedSource(t *testing.T) {
	g, repo, project := gitRepo(t)
	ctx := context.Background()

	source, err := validate.Staged(ctx, g, project)
	if err != nil {
		t.Fatal(err)
	}
	if !source.Staged || source.Modes[".kidra/parts/"+idR+"/part.json"] != validate.ModeRegular {
		t.Fatalf("source %+v", source.Modes)
	}
	if err := fstest.TestFS(source.FS, ".kidra/project.json", ".kidra/parts/"+idR+"/part.json", "proj.kicad_sch", ".gitignore"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.FS.Open(".kidra/files/local"); err == nil {
		t.Fatal("ignored local files must not be in the index")
	}
	requireClean(t, validate.Run(source.FS, source.Options()))

	// An unstaged edit: the index stays clean, the working tree fails.
	partJSON := filepath.Join(project, ".kidra/parts", idR, "part.json")
	content, err := os.ReadFile(partJSON)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, partJSON, strings.Replace(string(content), `"Resistors"`, `"Capacitors"`, 1))
	source, err = validate.Staged(ctx, g, project)
	if err != nil {
		t.Fatal(err)
	}
	requireClean(t, validate.Run(source.FS, source.Options()))
	work, err := validate.WorkTree(ctx, g, project)
	if err != nil {
		t.Fatal(err)
	}
	requireCode(t, validate.Run(work.FS, work.Options()), "data-hash-mismatch", validate.SeverityError)
	writeFile(t, partJSON, string(content))

	// The executable bit comes from git, not from the file system.
	git(t, project, "update-index", "--chmod=+x", ".kidra/parts/"+idR+"/part.json")
	for name, load := range map[string]func(context.Context, *gitrepo.Git, string) (validate.Source, error){
		"staged": validate.Staged, "work tree": validate.WorkTree,
	} {
		source, err := load(ctx, g, project)
		if err != nil {
			t.Fatal(err)
		}
		report := validate.Run(source.FS, source.Options())
		if f := requireCode(t, report, validate.CodeExecutable, validate.SeverityError); f.Path != ".kidra/parts/"+idR+"/part.json" {
			t.Fatalf("%s: %v", name, f)
		}
	}
	info, err := os.Stat(partJSON)
	if err != nil || info.Mode()&0o111 != 0 {
		t.Fatalf("the file itself must stay non-executable: %v %v", info.Mode(), err)
	}
	git(t, project, "update-index", "--chmod=-x", ".kidra/parts/"+idR+"/part.json")

	// A symlink staged under .kidra.
	oid := git(t, repo, "hash-object", "-w", "--stdin")
	git(t, repo, "update-index", "--add", "--cacheinfo", "120000,"+oid+",board/.kidra/files/shared/link")
	source, err = validate.Staged(ctx, g, project)
	if err != nil {
		t.Fatal(err)
	}
	requireCode(t, validate.Run(source.FS, source.Options()), validate.CodeSymlink, validate.SeverityError)
}

// With --staged, a schematic staged without the part folder of a part it places fails.
func TestStagedWithoutPartFolder(t *testing.T) {
	g, _, project := gitRepo(t)
	git(t, project, "rm", "-r", "-q", "--cached", ".kidra/parts/"+idC)
	source, err := validate.Staged(context.Background(), g, project)
	if err != nil {
		t.Fatal(err)
	}
	report := validate.Run(source.FS, source.Options())
	if f := requireCode(t, report, validate.CodePartNotStaged, validate.SeverityError); f.Path != "proj.kicad_sch" || !strings.Contains(f.Message, "c0ffee001111") {
		t.Fatal(f)
	}
	requireNoCode(t, report, validate.CodeUnknownProjectPart)
}

// A Git LFS pointer in the index (git add of a file tracked by LFS stores the pointer).
func TestStagedLFSPointer(t *testing.T) {
	g, _, project := gitRepo(t)
	writeFile(t, filepath.Join(project, sharedModel()), lfsPointer(sha(librarySTEP), len(librarySTEP)))
	git(t, project, "add", sharedModel())
	source, err := validate.Staged(context.Background(), g, project)
	if err != nil {
		t.Fatal(err)
	}
	report := validate.Run(source.FS, source.Options())
	requireCode(t, report, validate.CodeLFSPointer, validate.SeverityWarning)
	if report.ExitCode() != 0 {
		t.Fatal(report.Findings)
	}
}
