package history

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kidra/internal/collab/status"
	"kidra/internal/collab/writepath"
	"kidra/internal/gitrepo"
)

var ctx = context.Background()

func TestMain(m *testing.M) {
	// Never read the developer's git configuration.
	home, err := os.MkdirTemp("", "history-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", home)
	os.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Setenv("GIT_AUTHOR_NAME", "t")
	os.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	os.Setenv("GIT_COMMITTER_NAME", "t")
	os.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
	for _, k := range []string{"GIT_DIR", "GIT_INDEX_FILE", "GIT_WORK_TREE"} {
		os.Unsetenv(k)
	}
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

type testRepo struct {
	t   testing.TB
	dir string
}

func newRepo(t testing.TB) *testRepo {
	t.Helper()
	r := &testRepo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *testRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r *testRepo) write(p, content string) {
	r.t.Helper()
	full := filepath.Join(r.dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

const folder = ".kidra/parts/p1"

// ver is a project version named n.
func ver(n string) status.Version { return status.Version{Data: "kd1:" + n, Display: "kp1:" + n} }

// setPart writes the part folder with project version n (and a body line so the
// content differs per version).
func (r *testRepo) setPart(f, n string) {
	r.t.Helper()
	v := ver(n)
	r.write(f+"/part.json", fmt.Sprintf("{\n  \"hash\": {\"data\": %q, \"display\": %q},\n  \"body\": %q\n}\n", v.Data, v.Display, n))
	r.write(f+"/symbol.kicad_sym", "(kicad_symbol_lib)\n")
}

// commitPart sets the part to n and commits; it returns the commit.
func (r *testRepo) commitPart(n string) string {
	r.t.Helper()
	r.setPart(folder, n)
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "part "+n)
	return r.head()
}

func (r *testRepo) commitOther(name string) string {
	r.t.Helper()
	r.write("other/"+name, name)
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "other "+name)
	return r.head()
}

func (r *testRepo) head() string { return r.git("rev-parse", "HEAD") }

func (r *testRepo) history() *History {
	r.t.Helper()
	g, err := gitrepo.LookupGit()
	if err != nil {
		r.t.Fatal(err)
	}
	h, err := Open(ctx, CLI{G: g, Dir: r.dir})
	if err != nil {
		r.t.Fatal(err)
	}
	return h
}

// fp is the fingerprint the write path records for commit (against its first parent).
func (r *testRepo) fp(commit string) string {
	r.t.Helper()
	g, _ := gitrepo.LookupGit()
	fp, err := writepath.Fingerprint(ctx, g, r.dir, commit+"^", commit, folder)
	if err != nil {
		r.t.Fatal(err)
	}
	return fp
}

var clock = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// pairAt is a push pair for project version n and own own at commit, created at minute
// min.
func (r *testRepo) pairAt(id, commit, n, own string, min int) status.Pair {
	return status.Pair{ID: id, Project: ver(n), Own: own, Commit: commit, Fingerprint: r.fp(commit),
		Source: status.SourcePush, Created: clock.Add(time.Duration(min) * time.Minute)}
}

func (r *testRepo) pick(pairs []status.Pair, current string) Pick {
	r.t.Helper()
	v := ver(current)
	p, err := r.history().PickBase(ctx, Mapping{Folder: folder, Pairs: pairs, Project: &v})
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

func wantBase(t *testing.T, p Pick, id string, ex status.Exactness) {
	t.Helper()
	if p.Base == nil {
		t.Fatalf("no base, want %s (%s)", id, ex)
	}
	if p.Base.Pair.ID != id || p.Base.Exactness != ex {
		t.Fatalf("base = %s (%s), want %s (%s)", p.Base.Pair.ID, p.Base.Exactness, id, ex)
	}
}
