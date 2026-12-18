package validate

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"kidra/internal/gitrepo"
)

// Git file modes as git ls-files -s and trees write them.
const (
	ModeRegular    uint32 = 0o100644
	ModeExecutable uint32 = 0o100755
	ModeSymlink    uint32 = 0o120000
	ModeGitlink    uint32 = 0o160000
)

// Modes maps slash paths relative to the project root to their git file mode. The
// executable bit is read from it, never from the file system, which gives wrong answers
// on exFAT, NTFS and Windows.
type Modes map[string]uint32

// Source is what validate reads: the project root as a file system, the git modes of its
// paths, and whether it is the git index.
type Source struct {
	FS    fs.FS
	Modes Modes
	// Unmerged lists the paths with a merge conflict in the index (stages 1–3).
	Unmerged []string
	// Staged is true for the git index (Staged), false for the working tree.
	Staged bool

	closer io.Closer
}

// Close releases the source (WorkTree holds the project folder open).
func (s Source) Close() error {
	if s.closer == nil {
		return nil
	}
	return s.closer.Close()
}

// Options returns validate options for the source; set the other fields on the result.
func (s Source) Options() Options {
	return Options{Modes: s.Modes, Unmerged: s.Unmerged, Staged: s.Staged}
}

// indexEntry is one line of git ls-files -s.
type indexEntry struct {
	mode  uint32
	oid   string
	stage int
	path  string
}

// listIndex runs git ls-files -s -z in dir: the index entries below dir with paths
// relative to it.
func listIndex(ctx context.Context, g *gitrepo.Git, dir string) ([]indexEntry, error) {
	out, err := g.Exec(ctx, gitrepo.Cmd{Dir: dir, Args: []string{"ls-files", "-s", "-z"}})
	if err != nil {
		return nil, err
	}
	var entries []indexEntry
	for record := range bytes.SplitSeq(out, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		meta, name, ok := strings.Cut(string(record), "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("git ls-files: unexpected line %q", record)
		}
		mode, err := strconv.ParseUint(fields[0], 8, 32)
		if err != nil {
			return nil, fmt.Errorf("git ls-files: mode %q: %w", fields[0], err)
		}
		stage, err := strconv.Atoi(fields[2])
		if err != nil {
			return nil, fmt.Errorf("git ls-files: stage %q: %w", fields[2], err)
		}
		entries = append(entries, indexEntry{mode: uint32(mode), oid: fields[1], stage: stage, path: name})
	}
	return entries, nil
}

// modesOf returns the modes of the stage 0 entries and the unmerged paths.
func modesOf(entries []indexEntry) (Modes, []string) {
	modes := Modes{}
	var unmerged []string
	for _, entry := range entries {
		if entry.stage == 0 {
			modes[entry.path] = entry.mode
		} else if !slices.Contains(unmerged, entry.path) {
			unmerged = append(unmerged, entry.path)
		}
	}
	slices.Sort(unmerged)
	return modes, unmerged
}

// WorkTree returns the working tree of the project at dir (the folder holding .kidra) as
// a source: the files from the file system through os.Root, which refuses every path and
// symlink leading out of dir, and the modes from git ls-files -s. Untracked files have
// no mode. Close the source when done.
func WorkTree(ctx context.Context, g *gitrepo.Git, dir string) (Source, error) {
	entries, err := listIndex(ctx, g, dir)
	if err != nil {
		return Source{}, err
	}
	modes, unmerged := modesOf(entries)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Source{}, err
	}
	return Source{FS: root.FS(), Modes: modes, Unmerged: unmerged, closer: root}, nil
}

// Staged returns the git index below dir (the folder holding .kidra) as a source, for
// kidra project validate --staged: paths and modes from git ls-files -s, content from
// git cat-file --batch. Content is read as git stores it, so a file tracked by Git LFS is
// its pointer file. Files of .kidra, schematics, KiCad project files and library tables
// are read at once; others when opened. Unmerged paths are left out of the file system.
func Staged(ctx context.Context, g *gitrepo.Git, dir string) (Source, error) {
	entries, err := listIndex(ctx, g, dir)
	if err != nil {
		return Source{}, err
	}
	modes, unmerged := modesOf(entries)
	index := &indexFS{git: g, dir: dir, ctx: context.WithoutCancel(ctx), files: map[string]*indexFile{}, dirs: map[string][]string{".": nil}}
	var blobs, prefetch []string
	for _, entry := range entries {
		if entry.stage != 0 {
			continue
		}
		index.add(entry)
		if entry.mode != ModeGitlink {
			blobs = append(blobs, entry.oid)
			if prefetched(entry.path) {
				prefetch = append(prefetch, entry.oid)
			}
		}
	}
	sizes, err := catFileBatch(ctx, g, dir, blobs, false)
	if err != nil {
		return Source{}, err
	}
	contents, err := catFileBatch(ctx, g, dir, prefetch, true)
	if err != nil {
		return Source{}, err
	}
	for _, file := range index.files {
		if object, ok := sizes[file.oid]; ok {
			file.size = object.size
		}
		if object, ok := contents[file.oid]; ok {
			file.data, file.loaded = object.data, true
		}
	}
	for dir := range index.dirs {
		slices.Sort(index.dirs[dir])
	}
	return Source{FS: index, Modes: modes, Unmerged: unmerged, Staged: true}, nil
}

// prefetched reports the paths Staged reads at once and keeps: the files validate parses
// (part.json, symbol and footprint, project.json, the generated output, schematics and
// library tables). Everything else, shared files above all, is streamed from git when
// opened and never kept.
func prefetched(name string) bool {
	base := path.Base(name)
	if rest, ok := strings.CutPrefix(name, ".kidra/"); ok {
		parts := strings.Split(rest, "/")
		switch {
		case rest == "project.json", parts[0] == "kicad":
			return true
		case len(parts) == 3 && parts[0] == "parts":
			return base == "part.json" || base == "symbol.kicad_sym" || base == "footprint.kicad_mod"
		}
		return false
	}
	return strings.HasSuffix(base, ".kicad_sch") || strings.HasSuffix(base, ".kicad_pro") ||
		base == "sym-lib-table" || base == "fp-lib-table"
}

type object struct {
	size int64
	data []byte
}

// catFileBatch runs git cat-file --batch (with content) or --batch-check (sizes only)
// for the object ids.
func catFileBatch(ctx context.Context, g *gitrepo.Git, dir string, oids []string, content bool) (map[string]object, error) {
	objects := map[string]object{}
	if len(oids) == 0 {
		return objects, nil
	}
	slices.Sort(oids)
	oids = slices.Compact(oids)
	mode := "--batch-check"
	if content {
		mode = "--batch"
	}
	out, err := g.Exec(ctx, gitrepo.Cmd{Dir: dir, Args: []string{"cat-file", mode},
		Stdin: strings.NewReader(strings.Join(oids, "\n") + "\n")})
	if err != nil {
		return nil, err
	}
	reader := bufio.NewReader(bytes.NewReader(out))
	for range oids {
		header, err := reader.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file %s: %w", mode, err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 {
			return nil, fmt.Errorf("git cat-file %s: %s", mode, strings.TrimSpace(header))
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("git cat-file %s: size %q: %w", mode, fields[2], err)
		}
		obj := object{size: size}
		if content {
			obj.data = make([]byte, size)
			if _, err := io.ReadFull(reader, obj.data); err != nil {
				return nil, fmt.Errorf("git cat-file %s: %w", mode, err)
			}
			if _, err := reader.Discard(1); err != nil { // the newline after the content
				return nil, fmt.Errorf("git cat-file %s: %w", mode, err)
			}
		}
		objects[fields[0]] = obj
	}
	return objects, nil
}

// indexFS is a read-only fs.FS over the git index. A symlink entry is reported by Lstat
// and ReadLink and never followed: Open and Stat refuse it.
type indexFS struct {
	git *gitrepo.Git
	dir string
	ctx context.Context

	files map[string]*indexFile
	dirs  map[string][]string // folder → names of its entries
}

type indexFile struct {
	mode   uint32
	oid    string
	size   int64
	data   []byte
	loaded bool
}

var (
	_ fs.ReadDirFS   = (*indexFS)(nil)
	_ fs.ReadFileFS  = (*indexFS)(nil)
	_ fs.StatFS      = (*indexFS)(nil)
	_ fs.ReadLinkFS  = (*indexFS)(nil)
	_ fs.ReadDirFile = (*indexDir)(nil)
)

func (x *indexFS) add(entry indexEntry) {
	x.files[entry.path] = &indexFile{mode: entry.mode, oid: entry.oid}
	child := entry.path
	for {
		parent := path.Dir(child)
		names, known := x.dirs[parent]
		x.dirs[parent] = append(names, path.Base(child))
		if known || parent == "." {
			return
		}
		child = parent
	}
}

func (x *indexFS) Lstat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrInvalid}
	}
	if file, ok := x.files[name]; ok {
		return fileInfo{name: path.Base(name), size: file.size, mode: fileMode(file.mode)}, nil
	}
	if _, ok := x.dirs[name]; ok {
		return fileInfo{name: path.Base(name), mode: fs.ModeDir | 0o755}, nil
	}
	return nil, &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrNotExist}
}

func (x *indexFS) Stat(name string) (fs.FileInfo, error) {
	info, err := x.Lstat(name)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: errSymlink}
	}
	return info, err
}

var errSymlink = errors.New("symlink in the git index; not followed")

func (x *indexFS) ReadLink(name string) (string, error) {
	file, ok := x.files[name]
	if !ok || file.mode != ModeSymlink {
		return "", &fs.PathError{Op: "readlink", Path: name, Err: fs.ErrInvalid}
	}
	data, err := x.content(file)
	return string(data), err
}

func (x *indexFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	names, ok := x.dirs[name]
	if !ok {
		if _, isFile := x.files[name]; isFile {
			return nil, &fs.PathError{Op: "readdir", Path: name, Err: errors.New("not a directory")}
		}
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	entries := make([]fs.DirEntry, 0, len(names))
	for _, child := range names {
		info, err := x.Lstat(path.Join(name, child))
		if err != nil {
			return nil, err
		}
		entries = append(entries, fs.FileInfoToDirEntry(info))
	}
	return entries, nil
}

func (x *indexFS) ReadFile(name string) ([]byte, error) {
	info, err := x.Stat(name)
	if err != nil {
		return nil, err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	file, err := x.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, &fs.PathError{Op: "read", Path: name, Err: err}
	}
	return data, nil
}

func (x *indexFS) Open(name string) (fs.File, error) {
	info, err := x.Stat(name)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: errors.Unwrap(err)}
	}
	if info.IsDir() {
		entries, err := x.ReadDir(name)
		if err != nil {
			return nil, err
		}
		return &indexDir{info: info, entries: entries}, nil
	}
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	file := x.files[name]
	if file.loaded {
		return &indexOpenFile{info: info, Reader: bytes.NewReader(file.data)}, nil
	}
	return x.stream(info, file), nil
}

// stream returns a file whose content git cat-file blob writes as it is read; closing
// the file ends git.
func (x *indexFS) stream(info fs.FileInfo, file *indexFile) fs.File {
	reader, writer := io.Pipe()
	go func() {
		_, err := x.git.Exec(x.ctx, gitrepo.Cmd{Dir: x.dir, Args: []string{"cat-file", "blob", file.oid}, Stdout: writer})
		writer.CloseWithError(err)
	}()
	return &streamFile{info: info, PipeReader: reader}
}

// content returns a blob for ReadLink: prefetched, or read with git cat-file.
func (x *indexFS) content(file *indexFile) ([]byte, error) {
	if file.loaded {
		return file.data, nil
	}
	return x.git.Exec(x.ctx, gitrepo.Cmd{Dir: x.dir, Args: []string{"cat-file", "blob", file.oid}})
}

type streamFile struct {
	info fs.FileInfo
	*io.PipeReader
}

func (f *streamFile) Stat() (fs.FileInfo, error) { return f.info, nil }

func fileMode(mode uint32) fs.FileMode {
	switch mode {
	case ModeExecutable:
		return 0o755
	case ModeSymlink:
		return fs.ModeSymlink | 0o777
	case ModeGitlink:
		return fs.ModeIrregular
	default:
		return 0o644
	}
}

type fileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

func (i fileInfo) Name() string       { return i.name }
func (i fileInfo) Size() int64        { return i.size }
func (i fileInfo) Mode() fs.FileMode  { return i.mode }
func (i fileInfo) ModTime() time.Time { return time.Time{} }
func (i fileInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fileInfo) Sys() any           { return nil }

type indexOpenFile struct {
	info fs.FileInfo
	*bytes.Reader
}

func (f *indexOpenFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *indexOpenFile) Close() error               { return nil }

type indexDir struct {
	info    fs.FileInfo
	entries []fs.DirEntry
	offset  int
}

func (d *indexDir) Stat() (fs.FileInfo, error) { return d.info, nil }
func (d *indexDir) Close() error               { return nil }
func (d *indexDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.info.Name(), Err: errors.New("is a directory")}
}

func (d *indexDir) ReadDir(n int) ([]fs.DirEntry, error) {
	rest := d.entries[d.offset:]
	if n <= 0 {
		d.offset = len(d.entries)
		return rest, nil
	}
	if len(rest) == 0 {
		return nil, io.EOF
	}
	n = min(n, len(rest))
	d.offset += n
	return rest[:n], nil
}
