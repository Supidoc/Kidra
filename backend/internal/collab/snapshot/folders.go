package snapshot

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/history"
	"kidra/internal/collab/partfile"
	"kidra/internal/collab/status"
)

// partFolder is one part folder in the working tree.
type partFolder struct {
	tree     string // working-tree tree id, "" when git sees no file in it
	inHead   bool
	state    status.FolderState
	version  status.Version
	problems []partfile.Problem
}

// readFolders reads every folder under .kidra/parts in the working tree: its tree id,
// whether it matches HEAD, and its project version (from the cache by tree id, else
// read and validated with module 1).
func readFolders(ctx context.Context, repo history.Repo, h *history.History) (map[string]*partFolder, error) {
	root := filepath.Join(h.Top(), filepath.FromSlash(history.PartsDir))
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]*partFolder{}, nil
	}
	if err != nil {
		return nil, err
	}
	folders := map[string]*partFolder{}
	for _, e := range entries {
		// Lstat type: a symlink is not a folder (module 7 refuses it in validate).
		if e.IsDir() {
			folders[e.Name()] = &partFolder{}
		}
	}
	if len(folders) == 0 {
		return folders, nil
	}

	headTrees := map[string]string{}
	staged := map[string]bool{}
	if h.Head() != "" {
		if headTrees, err = lsTree(ctx, repo, "HEAD"); err != nil {
			return nil, err
		}
		out, err := repo.Git(ctx, history.Call{}, "diff-index", "--cached", "--name-only", "-z", "HEAD", "--", history.PartsDir+"/")
		if err != nil {
			return nil, fmt.Errorf("diff-index: %w", err)
		}
		for p := range strings.SplitSeq(string(out), "\x00") {
			if id := partIDOf(p); id != "" {
				staged[id] = true
			}
		}
	}
	wtTrees, err := workingTrees(ctx, repo, h)
	if err != nil {
		return nil, err
	}
	ignored, err := ignoredFiles(ctx, repo)
	if err != nil {
		return nil, err
	}

	cache := versionCache{file: filepath.Join(h.GitDir(), "kidra", "cache", "versions")}
	newEntries := map[string]string{}
	for id, f := range folders {
		f.tree = wtTrees[id]
		head, ok := headTrees[id]
		f.inHead = ok
		if ok && head == f.tree && !staged[id] {
			f.state = status.Committed
		} else {
			f.state = status.Uncommitted
		}
		if files := ignored[id]; len(files) > 0 {
			// git leaves ignored files out of the tree id (so the cache can't see them
			// change) and out of every commit (so the part could never be shared).
			f.state = status.Invalid
			for _, name := range files {
				f.problems = append(f.problems, partfile.Problem{Code: CodeIgnoredFile, Path: name,
					Message: name + " is ignored by git (.gitignore or info/exclude), so it is never committed or shared"})
			}
			continue
		}
		key := cacheKey(id, f.tree)
		cacheable := f.tree != "" && !strings.ContainsAny(id, " \t\n")
		if cacheable {
			if v, ok := cache.get(key); ok {
				if d, p, ok := strings.Cut(v, " "); ok {
					f.version = status.Version{Data: d, Display: p}
					continue
				}
			}
		}
		part, err := dataform.Read(filepath.Join(root, id))
		if err != nil {
			f.state = status.Invalid
			var pe *partfile.ProblemsError
			if errors.As(err, &pe) {
				f.problems = pe.Problems
			} else {
				f.problems = []partfile.Problem{{Code: "unreadable", Message: err.Error()}}
			}
			continue
		}
		f.version = status.Version{Data: part.Hash.Data, Display: part.Hash.Display}
		if cacheable {
			newEntries[key] = part.Hash.Data + " " + part.Hash.Display
		}
	}
	cache.put(newEntries)
	return folders, nil
}

// CodeIgnoredFile is the problem code of a part folder holding a file git ignores.
const CodeIgnoredFile = "ignored-file"

// cacheKey ties a cached version to the folder name, the tree id and the part format
// and data form version. The folder name is in the key because validation checks it
// against part.json's id: the same tree under another folder name (a copied folder)
// must be validated again, not served another part's version. A Kidra upgrade that
// changes the format or the data form doesn't reuse old results.
func cacheKey(id, tree string) string {
	return fmt.Sprintf("f%d.d%d.%s.%s", partfile.Format, dataform.Version, id, tree)
}

// ignoredFiles lists, per part folder, the files in it that git ignores, with one
// ls-files call for all folders.
func ignoredFiles(ctx context.Context, repo history.Repo) (map[string][]string, error) {
	out, err := repo.Git(ctx, history.Call{}, "ls-files", "-z", "--others", "--ignored", "--exclude-standard",
		"--", history.PartsDir+"/")
	if err != nil {
		return nil, fmt.Errorf("ls-files: %w", err)
	}
	files := map[string][]string{}
	for p := range strings.SplitSeq(string(out), "\x00") {
		if id := partIDOf(p); id != "" {
			files[id] = append(files[id], strings.TrimPrefix(p, history.PartsDir+"/"+id+"/"))
		}
	}
	return files, nil
}

// partID returns the part folder id of a repository path under .kidra/parts.
func partIDOf(p string) string {
	rest, ok := strings.CutPrefix(p, history.PartsDir+"/")
	if !ok {
		return ""
	}
	id, _, ok := strings.Cut(rest, "/")
	if !ok {
		return ""
	}
	return id
}

// lsTree returns the part folders' tree ids in a tree-ish.
func lsTree(ctx context.Context, repo history.Repo, treeish string, env ...string) (map[string]string, error) {
	out, err := repo.Git(ctx, history.Call{Env: env}, "ls-tree", "-z", treeish, "--", history.PartsDir+"/")
	if err != nil {
		return nil, fmt.Errorf("ls-tree: %w", err)
	}
	trees := map[string]string{}
	for rec := range strings.SplitSeq(string(out), "\x00") {
		meta, p, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		f := strings.Fields(meta)
		if len(f) != 3 || f[1] != "tree" {
			continue
		}
		if id, ok := strings.CutPrefix(p, history.PartsDir+"/"); ok && !strings.Contains(id, "/") {
			trees[id] = f[2]
		}
	}
	return trees, nil
}

// workingTrees computes the working-tree tree id of every part folder with a private
// index: a copy of the real one (so git's stat cache spares re-hashing unchanged files;
// HEAD's tree when there is none), git add -A of .kidra/parts, write-tree.
func workingTrees(ctx context.Context, repo history.Repo, h *history.History) (map[string]string, error) {
	tmpDir := filepath.Join(h.GitDir(), "kidra", "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, err
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	index := filepath.Join(tmpDir, "status-index-"+hex.EncodeToString(rnd[:]))
	defer os.Remove(index)
	env := []string{"GIT_INDEX_FILE=" + index}
	if err := copyFile(filepath.Join(h.GitDir(), "index"), index); err != nil {
		os.Remove(index)
		args := []string{"read-tree", "--empty"}
		if h.Head() != "" {
			args = []string{"read-tree", "HEAD"}
		}
		if _, err := repo.Git(ctx, history.Call{Env: env}, args...); err != nil {
			return nil, fmt.Errorf("read-tree: %w", err)
		}
	}
	if _, err := repo.Git(ctx, history.Call{Env: env}, "add", "-A", "--", history.PartsDir+"/"); err != nil {
		return nil, fmt.Errorf("add: %w", err)
	}
	out, err := repo.Git(ctx, history.Call{Env: env}, "write-tree")
	if err != nil {
		return nil, fmt.Errorf("write-tree: %w", err)
	}
	return lsTree(ctx, repo, strings.TrimSpace(string(out)), env...)
}

func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}

// versionCache keeps project versions by tree id in <git dir>/kidra/cache/versions,
// one "key data display ." line each (append only; a torn line lacks the end mark).
type versionCache struct {
	file   string
	loaded bool
	m      map[string]string
}

func (c *versionCache) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	c.m = map[string]string{}
	f, err := os.Open(c.file)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 4 && fields[3] == "." {
			c.m[fields[0]] = fields[1] + " " + fields[2]
		}
	}
}

func (c *versionCache) get(key string) (string, bool) {
	c.load()
	v, ok := c.m[key]
	return v, ok
}

func (c *versionCache) put(entries map[string]string) {
	c.load()
	if len(entries) == 0 {
		return
	}
	var b strings.Builder
	for k, v := range entries {
		if strings.Count(v, " ") != 1 || strings.ContainsAny(v, "\n\t") {
			continue
		}
		c.m[k] = v
		b.WriteString(k + " " + v + " .\n")
	}
	if err := os.MkdirAll(filepath.Dir(c.file), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(c.file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	_, _ = f.WriteString(b.String())
	_ = f.Close()
}
