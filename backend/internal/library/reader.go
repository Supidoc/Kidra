package library

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"kidra/internal/gitrepo"
	"kidra/internal/kicad/sexpr"
)

// LibraryReader reads symbols and footprints from the library repository by library and
// element name, as the database knows them. A missing library, symbol or footprint is an
// error wrapping fs.ErrNotExist.
//
// Symbol returns a complete symbol library file that contains the symbol and, for a
// derived symbol, its extends chain, so the bytes can be passed to canon.Symbol(content,
// name) as they are:
//   - symbols/<library>.kicad_sym: the whole file (KiCad keeps a parent in the same file).
//   - symbols/<library>.kicad_symdir: the file that holds the symbol. For a derived
//     symbol, the parents' (symbol …) blocks from their own files are inserted before the
//     symbol, root parent first, because KiCad only loads a derived symbol whose parent
//     came first. The file is otherwise unchanged, so its header and the symbol's own
//     bytes stay as committed.
//
// Footprint returns the bytes of footprints/<library>.pretty/<name>.kicad_mod.
//
// When a library exists both as .kicad_sym and .kicad_symdir, the .kicad_sym is read,
// like the sync does.
type LibraryReader interface {
	Symbol(library, name string) ([]byte, error)
	Footprint(library, name string) ([]byte, error)
}

// NewWorkingTreeReader reads the files as they are on disk: the server mirror, or the
// standalone working tree including uncommitted edits. It is what the UI shows.
func NewWorkingTreeReader(manager *gitrepo.Manager) LibraryReader {
	return workingTreeReader{manager: manager}
}

// NewCommittedReader reads the last commit of the library branch through the git CLI, so
// uncommitted library edits never reach an export. Each call resolves the branch once and
// reads everything from that commit.
func NewCommittedReader(manager *gitrepo.Manager) LibraryReader {
	return committedReader{manager: manager}
}

// libraryFiles is the file access the readers share; paths are repo-relative with slashes.
type libraryFiles interface {
	readFile(name string) ([]byte, error)
	readDir(name string) ([]gitrepo.CommittedEntry, error)
}

type workingTreeReader struct {
	manager *gitrepo.Manager
}

func (r workingTreeReader) Symbol(library, name string) ([]byte, error) {
	r.manager.RLock()
	defer r.manager.RUnlock()
	return readSymbol(workingTreeFiles(r.manager.RepoPath()), library, name)
}

func (r workingTreeReader) Footprint(library, name string) ([]byte, error) {
	r.manager.RLock()
	defer r.manager.RUnlock()
	return readFootprint(workingTreeFiles(r.manager.RepoPath()), library, name)
}

type workingTreeFiles string

func (root workingTreeFiles) readFile(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(root), filepath.FromSlash(name)))
}

func (root workingTreeFiles) readDir(name string) ([]gitrepo.CommittedEntry, error) {
	entries, err := os.ReadDir(filepath.Join(string(root), filepath.FromSlash(name)))
	if err != nil {
		return nil, err
	}
	result := make([]gitrepo.CommittedEntry, len(entries))
	for i, entry := range entries {
		result[i] = gitrepo.CommittedEntry{Name: entry.Name(), IsDir: entry.IsDir()}
	}
	return result, nil
}

type committedReader struct {
	manager *gitrepo.Manager
}

func (r committedReader) Symbol(library, name string) ([]byte, error) {
	files, err := r.files()
	if err != nil {
		return nil, err
	}
	return readSymbol(files, library, name)
}

func (r committedReader) Footprint(library, name string) ([]byte, error) {
	files, err := r.files()
	if err != nil {
		return nil, err
	}
	return readFootprint(files, library, name)
}

// files pins the reads of one call to the branch's current commit. The manager takes
// its read lock per git call.
func (r committedReader) files() (libraryFiles, error) {
	commit, err := r.manager.LibraryCommit()
	if err != nil {
		return nil, err
	}
	return committedFiles{manager: r.manager, commit: commit}, nil
}

type committedFiles struct {
	manager *gitrepo.Manager
	commit  string
}

func (c committedFiles) readFile(name string) ([]byte, error) {
	return c.manager.CommittedFile(c.commit, name)
}

func (c committedFiles) readDir(name string) ([]gitrepo.CommittedEntry, error) {
	return c.manager.CommittedDir(c.commit, name)
}

// checkName refuses names that would leave their directory.
func checkName(kind, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return fmt.Errorf("invalid %s name %q: %w", kind, name, fs.ErrNotExist)
	}
	return nil
}

func readFootprint(files libraryFiles, library, name string) ([]byte, error) {
	if err := checkName("footprint library", library); err != nil {
		return nil, err
	}
	if err := checkName("footprint", name); err != nil {
		return nil, err
	}
	content, err := files.readFile(path.Join("footprints", library+".pretty", name+".kicad_mod"))
	if err != nil {
		return nil, fmt.Errorf("footprint %s:%s: %w", library, name, err)
	}
	return content, nil
}

func readSymbol(files libraryFiles, library, name string) ([]byte, error) {
	if err := checkName("symbol library", library); err != nil {
		return nil, err
	}
	if name == "" {
		return nil, fmt.Errorf("empty symbol name: %w", fs.ErrNotExist)
	}

	content, err := files.readFile(path.Join("symbols", library+".kicad_sym"))
	switch {
	case err == nil:
		root, err := parseSymbolFile(content)
		if err != nil {
			return nil, fmt.Errorf("symbol library %s: %w", library, err)
		}
		if topSymbol(root, name) == nil {
			return nil, fmt.Errorf("symbol %s:%s: %w", library, name, fs.ErrNotExist)
		}
		return content, nil
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("symbol library %s: %w", library, err)
	}

	dir := symbolDir{files: files, dir: path.Join("symbols", library+".kicad_symdir")}
	return dir.symbol(library, name)
}

// symbolDir finds symbols in the files of a .kicad_symdir, reading each file at most once.
type symbolDir struct {
	files  libraryFiles
	dir    string
	names  []string // .kicad_sym files, sorted; nil until listed
	parsed map[string]*symdirFile
}

type symdirFile struct {
	content []byte
	root    *sexpr.Node
}

const maxReaderExtendsDepth = 16 // as canon.maxExtendsDepth

func (d *symbolDir) symbol(library, name string) ([]byte, error) {
	file, node, err := d.find(name)
	if err != nil {
		return nil, fmt.Errorf("symbol %s:%s: %w", library, name, err)
	}

	// Collect the parents that live in other files, direct parent first.
	var parents [][]byte
	seen := map[string]bool{name: true}
	current, currentFile := node, file
	for depth := 0; ; depth++ {
		parentName := extendsName(current)
		if parentName == "" {
			break
		}
		if seen[parentName] || depth >= maxReaderExtendsDepth {
			return nil, fmt.Errorf("symbol %s:%s: extends chain too deep or cyclic", library, name)
		}
		seen[parentName] = true
		// A parent in the same file as its child is already in the output when that
		// file is the symbol's own; otherwise it comes with its block below.
		if parent := topSymbol(currentFile.root, parentName); parent != nil && currentFile == file {
			current = parent
			continue
		}
		parentFile, parent, err := d.find(parentName)
		if err != nil {
			return nil, fmt.Errorf("symbol %s:%s: parent %q: %w", library, name, parentName, err)
		}
		parents = append(parents, parentFile.content[parent.Start:parent.End])
		current, currentFile = parent, parentFile
	}
	if len(parents) == 0 {
		return file.content, nil
	}

	var out bytes.Buffer
	out.Write(file.content[:node.Start])
	for _, parent := range slices.Backward(parents) {
		out.Write(parent)
		out.WriteString("\n\t")
	}
	out.Write(file.content[node.Start:])
	return out.Bytes(), nil
}

// find returns the file holding the top-level symbol name. KiCad names the file after
// the symbol, so <name>.kicad_sym is tried first; names that need escaping in a file
// name fall back to scanning every file.
func (d *symbolDir) find(name string) (*symdirFile, *sexpr.Node, error) {
	if checkName("symbol", name) == nil {
		file, err := d.load(name + ".kicad_sym")
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, err
		}
		if file != nil {
			if node := topSymbol(file.root, name); node != nil {
				return file, node, nil
			}
		}
	}
	if d.names == nil {
		entries, err := d.files.readDir(d.dir)
		if err != nil {
			return nil, nil, err
		}
		d.names = []string{}
		for _, entry := range entries {
			if !entry.IsDir && path.Ext(entry.Name) == ".kicad_sym" {
				d.names = append(d.names, entry.Name)
			}
		}
		slices.Sort(d.names)
	}
	for _, fileName := range d.names {
		file, err := d.load(fileName)
		if err != nil {
			return nil, nil, err
		}
		if node := topSymbol(file.root, name); node != nil {
			return file, node, nil
		}
	}
	return nil, nil, fs.ErrNotExist
}

func (d *symbolDir) load(fileName string) (*symdirFile, error) {
	if file, ok := d.parsed[fileName]; ok {
		return file, nil
	}
	if d.parsed == nil {
		d.parsed = map[string]*symdirFile{}
	}
	content, err := d.files.readFile(path.Join(d.dir, fileName))
	if err != nil {
		return nil, err
	}
	root, err := parseSymbolFile(content)
	if err != nil {
		return nil, fmt.Errorf("%s/%s: %w", d.dir, fileName, err)
	}
	file := &symdirFile{content: content, root: root}
	d.parsed[fileName] = file
	return file, nil
}

func parseSymbolFile(content []byte) (*sexpr.Node, error) {
	root, err := sexpr.ParseOne(content)
	if err != nil {
		return nil, err
	}
	if sexpr.Head(root) != "kicad_symbol_lib" {
		return nil, fmt.Errorf("not a symbol library: (%s …)", sexpr.Head(root))
	}
	return root, nil
}

func topSymbol(root *sexpr.Node, name string) *sexpr.Node {
	for _, symbol := range sexpr.Children(root, "symbol") {
		if sexpr.Arg(symbol, 1) == name {
			return symbol
		}
	}
	return nil
}

func extendsName(symbol *sexpr.Node) string {
	for _, extends := range sexpr.Children(symbol, "extends") {
		return sexpr.Arg(extends, 1)
	}
	return ""
}
