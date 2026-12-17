package snapshot

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/history"
	"kidra/internal/collab/partfile"
	"kidra/internal/collab/status"
	"kidra/internal/collab/writepath"
	"kidra/internal/gitrepo"
)

var ctx = context.Background()

func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "snapshot-home")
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

const (
	partID = "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90"
	folder = ".kidra/parts/" + partID
)

type testRepo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *testRepo {
	t.Helper()
	r := &testRepo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.write("README", "x")
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "init")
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

const symbol = `(kicad_symbol_lib (version 20241209) (generator "kidra")
  (symbol "8f3c1e2a5b7d" (in_bom yes) (on_board yes)
    (property "Reference" "R" (at 0 0 0) (effects (font (size 1.27 1.27))))
    (property "Value" "10k" (at 0 -2.54 0) (effects (font (size 1.27 1.27))))
    (symbol "8f3c1e2a5b7d_1_1"
      (pin passive line (at 0 3.81 270) (length 1.27) (name "~" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27)))))
    )
  )
)
`

// writePart writes a valid part folder whose description is desc and returns its
// project version.
func (r *testRepo) writePart(desc string) status.Version {
	r.t.Helper()
	dir := filepath.Join(r.dir, filepath.FromSlash(folder))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, partfile.SymbolFileName), []byte(symbol), 0o644); err != nil {
		r.t.Fatal(err)
	}
	p := partfile.Part{
		Format: partfile.Format, ID: partID, SymbolName: partfile.SymbolNameFor(partID), Origin: "i-4f9a2c71e0b3",
		Aliases: []string{},
		Kidra: partfile.Kidra{Category: "Resistors", Designator: "R", Description: desc, Tags: []string{},
			Value: partfile.RawValue("10k"), Status: "Active", Ratings: []partfile.Rating{}, Distributors: []partfile.Distributor{}},
		Files: []partfile.File{},
	}
	p.KiCad.Fields = []partfile.Field{{Name: "Value", Value: "10k", Visible: true}}
	for _, f := range dataform.ExpectedFields(p, false) {
		if f.Name != "Value" {
			p.KiCad.Fields = append(p.KiCad.Fields, partfile.Field{Name: f.Name, Value: f.Value, Visible: f.Visible})
		}
	}
	form, err := dataform.FromPart(p, dir)
	if err != nil {
		r.t.Fatal(err)
	}
	if p.Hash.Data, err = dataform.DataHash(form); err != nil {
		r.t.Fatal(err)
	}
	p.Hash.Display = dataform.DisplayHash(p)
	data, err := partfile.Marshal(p)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, partfile.FileName), data, 0o644); err != nil {
		r.t.Fatal(err)
	}
	if _, err := dataform.Read(dir); err != nil {
		r.t.Fatalf("test part invalid: %v", err)
	}
	return status.Version{Data: p.Hash.Data, Display: p.Hash.Display}
}

func (r *testRepo) commit(msg string) string {
	r.t.Helper()
	r.git("add", "-A")
	r.git("commit", "-q", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

// fakes of the instance side

type fakePairs map[string][]status.Pair

func (f fakePairs) Pairs(context.Context) (map[string][]status.Pair, error) { return f, nil }

type fakePulls map[string]Pull

func (f fakePulls) Pulls(context.Context) (map[string]Pull, error) { return f, nil }

type fakeOwn map[string]Own

func (f fakeOwn) Own(_ context.Context, ids []string) (map[string]Own, error) {
	out := map[string]Own{}
	for _, id := range ids {
		if o, ok := f[id]; ok {
			out[id] = o
		}
	}
	return out, nil
}

var clock = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

type env struct {
	r     *testRepo
	pairs fakePairs
	pulls fakePulls
	own   fakeOwn
	opt   Options
}

func newEnv(t *testing.T) *env {
	g, err := gitrepo.LookupGit()
	if err != nil {
		t.Fatal(err)
	}
	e := &env{r: newRepo(t), pairs: fakePairs{}, pulls: fakePulls{}, own: fakeOwn{}}
	e.opt = Options{
		Repo:     history.CLI{G: g, Dir: e.r.dir},
		Mappings: []Mapping{{ID: "m1", ProjectPartID: partID, OwnPartID: "own1"}},
		Pairs:    e.pairs, Pulls: e.pulls, Own: e.own,
		Now: func() time.Time { return clock.Add(time.Hour) },
	}
	return e
}

func (e *env) collect() Entry {
	e.r.t.Helper()
	snap, err := Collect(ctx, e.opt)
	if err != nil {
		e.r.t.Fatal(err)
	}
	for _, en := range snap.Entries {
		if en.MappingID == "m1" {
			return en
		}
	}
	e.r.t.Fatal("no entry for m1")
	return Entry{}
}

func (e *env) fp(commit string) string {
	g, _ := gitrepo.LookupGit()
	fp, err := writepath.Fingerprint(ctx, g, e.r.dir, commit+"^", commit, folder)
	if err != nil {
		e.r.t.Fatal(err)
	}
	return fp
}

// writeOutbox puts a pair in the outbox as the write path does.
func (e *env) writeOutbox(name string, rec writepath.PairRecord, d OutboxData) {
	e.r.t.Helper()
	data, err := json.Marshal(d)
	if err != nil {
		e.r.t.Fatal(err)
	}
	rec.Data = data
	body, err := json.Marshal(rec)
	if err != nil {
		e.r.t.Fatal(err)
	}
	e.r.write(".git/kidra/outbox/"+name+".json", string(body))
}

func wantStatus(t *testing.T, en Entry, s status.Status) {
	t.Helper()
	if en.Result.Status != s {
		t.Fatalf("status %s (rule %d), want %s; input %+v", en.Result.Status, en.Result.Rule, s, en.Input)
	}
}
