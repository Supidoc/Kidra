package history

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kidra/internal/collab/status"
	"kidra/internal/gitrepo"
)

// scaleRepo builds a repository with parts part folders and commits commits (REQ-SCL-1:
// 1000 parts, 10 000 commits) with git fast-import. Commit i changes part i % parts;
// every 50th commit is a merge of a side commit. It returns, per part, three pairs at
// the last commits that changed it and the part's current version.
func scaleRepo(b testing.TB, parts, commits int) (*testRepo, map[string][]status.Pair, map[string]status.Version) {
	b.Helper()
	r := newRepo(b)
	var s bytes.Buffer
	ver := map[string]int{}
	id := func(p int) string { return fmt.Sprintf("%08d-0000-4000-8000-000000000000", p) }
	content := func(p, n int) string {
		v := status.Version{Data: fmt.Sprintf("kd1:%d-%d", p, n), Display: "kp1:x"}
		return fmt.Sprintf("{\"hash\": {\"data\": %q, \"display\": %q}}\n", v.Data, v.Display)
	}
	blob := func(path, c string) {
		fmt.Fprintf(&s, "M 100644 inline %s\ndata %d\n%s\n", path, len(c), c)
	}
	mark := 0
	ts := int64(1700000000)
	commit := func(ref string, from []int, files func()) int {
		mark++
		ts++
		fmt.Fprintf(&s, "commit %s\nmark :%d\ncommitter t <t@example.com> %d +0000\ndata 1\nc\n", ref, mark, ts)
		for i, f := range from {
			if i == 0 {
				fmt.Fprintf(&s, "from :%d\n", f)
			} else {
				fmt.Fprintf(&s, "merge :%d\n", f)
			}
		}
		files()
		s.WriteString("\n")
		return mark
	}
	changes := map[string][]int{} // part → marks
	head := commit("refs/heads/main", nil, func() {
		for p := range parts {
			blob(".kidra/parts/"+id(p)+"/part.json", content(p, 0))
		}
	})
	for i := 1; i < commits; i++ {
		p := i % parts
		ver[id(p)]++
		path := ".kidra/parts/" + id(p) + "/part.json"
		c := content(p, ver[id(p)])
		if i%50 == 0 {
			side := commit("refs/heads/side", []int{head}, func() { blob(path, c) })
			head = commit("refs/heads/main", []int{head, side}, func() { blob(path, c) })
		} else {
			head = commit("refs/heads/main", []int{head}, func() { blob(path, c) })
		}
		changes[id(p)] = append(changes[id(p)], head)
	}
	s.WriteString("get-mark :1\n") // flush; marks are exported below
	cmd := exec.Command("git", "fast-import", "--quiet", "--export-marks="+filepath.Join(r.dir, ".git", "marks"))
	cmd.Dir = r.dir
	cmd.Stdin = &s
	if out, err := cmd.CombinedOutput(); err != nil {
		b.Fatalf("fast-import: %v\n%s", err, out)
	}
	r.git("reset", "-q", "--hard", "main")
	marksRaw, err := os.ReadFile(filepath.Join(r.dir, ".git", "marks"))
	if err != nil {
		b.Fatal(err)
	}
	marks := map[int]string{}
	for line := range strings.Lines(string(marksRaw)) {
		var m int
		var sha string
		if _, err := fmt.Sscanf(line, ":%d %s", &m, &sha); err == nil {
			marks[m] = sha
		}
	}
	pairs := map[string][]status.Pair{}
	current := map[string]status.Version{}
	for p := range parts {
		pid := id(p)
		n := ver[pid]
		current[pid] = status.Version{Data: fmt.Sprintf("kd1:%d-%d", p, n), Display: "kp1:x"}
		cs := changes[pid]
		for k := 0; k < 3 && k < len(cs); k++ {
			c := marks[cs[len(cs)-1-k]]
			pr := status.Pair{ID: fmt.Sprintf("%s-%d", pid, k), Project: status.Version{Data: fmt.Sprintf("kd1:%d-%d", p, n-k), Display: "kp1:x"},
				Own: fmt.Sprintf("kd1:%d-%d", p, n-k), Commit: c, Source: status.SourcePush, Created: clock.Add(time.Duration(-k) * time.Hour)}
			if k == 1 && p%100 == 0 {
				// 1 % of the parts hold a pair whose commit was rewritten away, so
				// their folders' fingerprints are computed
				pr.Commit = strings.Repeat("e", 40)
				pr.Fingerprint = strings.Repeat("f", 40)
			}
			pairs[pid] = append(pairs[pid], pr)
		}
	}
	return r, pairs, current
}

func evaluateAll(b testing.TB, r *testRepo, pairs map[string][]status.Pair, current map[string]status.Version) {
	g, err := gitrepo.LookupGit()
	if err != nil {
		b.Fatal(err)
	}
	h, err := Open(ctx, CLI{G: g, Dir: r.dir})
	if err != nil {
		b.Fatal(err)
	}
	for pid, ps := range pairs {
		v := current[pid]
		pick, err := h.PickBase(ctx, Mapping{Folder: PartsDir + "/" + pid, Pairs: ps, Project: &v})
		if err != nil {
			b.Fatal(err)
		}
		if pick.Base == nil || pick.Base.Exactness != status.ExactCommit {
			b.Fatalf("%s: base %+v", pid, pick.Base)
		}
		if _, err := h.Behind(ctx, ps, v); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSCL1 measures the history half of one evaluation of 1000 mappings in a
// repository with 10 000 commits: cold (no cache), warm (cache for this HEAD) and after
// one new commit (cache extended). The REQ-SCL-1 budget is 2 s for the whole evaluation.
func BenchmarkSCL1(b *testing.B) {
	r, pairs, current := scaleRepo(b, 1000, 10000)
	g, _ := gitrepo.LookupGit()
	gitDir := filepath.Join(r.dir, ".git")
	cache := filepath.Join(gitDir, "kidra", "cache")
	b.Run("cold", func(b *testing.B) {
		for b.Loop() {
			os.RemoveAll(cache)
			evaluateAll(b, r, pairs, current)
		}
	})
	b.Run("warm", func(b *testing.B) {
		evaluateAll(b, r, pairs, current)
		for b.Loop() {
			evaluateAll(b, r, pairs, current)
		}
	})
	b.Run("extended", func(b *testing.B) {
		for b.Loop() {
			b.StopTimer()
			evaluateAll(b, r, pairs, current)
			r.commitOther(fmt.Sprint(time.Now().UnixNano()))
			b.StartTimer()
			evaluateAll(b, r, pairs, current)
		}
	})
	_ = g
}

// TestSCL1Budget runs the cold evaluation once and fails past the REQ-SCL-1 budget.
// It builds a 10 000-commit repository, so it only runs with KIDRA_SCALE_TESTS=1.
func TestSCL1Budget(t *testing.T) {
	if os.Getenv("KIDRA_SCALE_TESTS") == "" {
		t.Skip("set KIDRA_SCALE_TESTS=1")
	}
	r, pairs, current := scaleRepo(t, 1000, 10000)
	start := time.Now()
	evaluateAll(t, r, pairs, current)
	cold := time.Since(start)
	start = time.Now()
	evaluateAll(t, r, pairs, current)
	warm := time.Since(start)
	t.Logf("1000 mappings, 10 000 commits: cold %s, warm %s", cold, warm)
	if cold > 2*time.Second {
		t.Fatalf("cold evaluation took %s, budget 2 s", cold)
	}
}
