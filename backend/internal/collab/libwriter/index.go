package libwriter

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"kidra/internal/kicad/fplib"
	"kidra/internal/kicad/sexpr"
	"kidra/internal/kicad/symlib"
	"kidra/internal/library/modelsource"
)

type libKind int

const (
	kindSymFile libKind = iota // symbols/<name>.kicad_sym
	kindSymDir                 // symbols/<name>.kicad_symdir/
	kindPretty                 // footprints/<name>.pretty/
)

// entry is one symbol or footprint of a library.
type entry struct {
	Name string
	File string // repo-relative file holding it
	Hash string // canonical hash; "" if it can't be computed
	// Models are the footprint's raw model paths in order.
	Models []string
}

// library is one library of the repository.
type library struct {
	Name    string
	Kind    libKind
	Path    string // repo-relative: symbols/X.kicad_sym, symbols/X.kicad_symdir, footprints/X.pretty
	Exists  bool
	Err     error // unreadable: never a target, never matched
	Entries []entry
}

// takenName reports whether name is used in the library, case-insensitively (entry
// names, and for folders the file stems too).
func (l *library) takenName(name string) bool {
	for _, e := range l.Entries {
		if strings.EqualFold(e.Name, name) {
			return true
		}
		if l.Kind != kindSymFile && strings.EqualFold(strings.TrimSuffix(path.Base(e.File), path.Ext(e.File)), name) {
			return true
		}
	}
	return false
}

func (l *library) entry(name string) *entry {
	for i := range l.Entries {
		if l.Entries[i].Name == name {
			return &l.Entries[i]
		}
	}
	return nil
}

// index is a scan of the library repository at one point.
type index struct {
	root     string
	symbols  map[string]*library // by name
	prints   map[string]*library
	resolver modelsource.Resolver
	// modelIDs caches model identities by raw path.
	modelIDs map[string]string
}

// scan reads every library of the repository at root.
func scan(root string, resolver modelsource.Resolver) (*index, error) {
	ix := &index{root: root, symbols: map[string]*library{}, prints: map[string]*library{}, resolver: resolver, modelIDs: map[string]string{}}
	symbolEntries, err := readDirSorted(filepath.Join(root, SymbolsDir))
	if err != nil {
		return nil, err
	}
	for _, de := range symbolEntries {
		var lib *library
		switch {
		case !de.IsDir() && strings.HasSuffix(de.Name(), ".kicad_sym"):
			lib = ix.readSymFile(de.Name())
		case de.IsDir() && strings.HasSuffix(de.Name(), ".kicad_symdir"):
			lib = ix.readSymDir(de.Name())
		default:
			continue
		}
		if _, dup := ix.symbols[lib.Name]; !dup { // same name as file and folder: the first counts
			ix.symbols[lib.Name] = lib
		}
	}
	printEntries, err := readDirSorted(filepath.Join(root, FootprintsDir))
	if err != nil {
		return nil, err
	}
	for _, de := range printEntries {
		if de.IsDir() && strings.HasSuffix(de.Name(), ".pretty") {
			lib := ix.readPretty(de.Name())
			ix.prints[lib.Name] = lib
		}
	}
	return ix, nil
}

func readDirSorted(dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return entries, err // os.ReadDir sorts by name
}

func (ix *index) readSymFile(fileName string) *library {
	lib := &library{Name: strings.TrimSuffix(fileName, ".kicad_sym"), Kind: kindSymFile, Path: path.Join(SymbolsDir, fileName), Exists: true}
	content, err := os.ReadFile(filepath.Join(ix.root, SymbolsDir, fileName))
	if err != nil {
		lib.Err = err
		return lib
	}
	parsed, err := symlib.Parse(fileName, content)
	if err != nil {
		lib.Err = err
		return lib
	}
	for _, symbol := range parsed.Symbols {
		lib.Entries = append(lib.Entries, entry{Name: symbol.Name, File: lib.Path, Hash: symbol.CanonicalHash})
	}
	return lib
}

func (ix *index) readSymDir(dirName string) *library {
	lib := &library{Name: strings.TrimSuffix(dirName, ".kicad_symdir"), Kind: kindSymDir, Path: path.Join(SymbolsDir, dirName), Exists: true}
	dir := filepath.Join(ix.root, SymbolsDir, dirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		lib.Err = err
		return lib
	}
	var files []symlib.File
	fileOf := map[string]string{}
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".kicad_sym") {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, de.Name()))
		if err != nil {
			lib.Err = err
			return lib
		}
		files = append(files, symlib.File{Name: de.Name(), Content: content})
		root, err := sexpr.ParseOne(content)
		if err != nil {
			lib.Err = fmt.Errorf("parse %s/%s: %w", dirName, de.Name(), err)
			return lib
		}
		for _, symbol := range sexpr.Children(root, "symbol") {
			fileOf[sexpr.Arg(symbol, 1)] = path.Join(lib.Path, de.Name())
		}
	}
	parsed, err := symlib.ParseDir(dirName, files)
	if err != nil {
		lib.Err = err
		return lib
	}
	for _, symbol := range parsed.Symbols {
		lib.Entries = append(lib.Entries, entry{Name: symbol.Name, File: fileOf[symbol.Name], Hash: symbol.CanonicalHash})
	}
	return lib
}

func (ix *index) readPretty(dirName string) *library {
	lib := &library{Name: strings.TrimSuffix(dirName, ".pretty"), Kind: kindPretty, Path: path.Join(FootprintsDir, dirName), Exists: true}
	dir := filepath.Join(ix.root, FootprintsDir, dirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		lib.Err = err
		return lib
	}
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".kicad_mod") {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, de.Name()))
		if err != nil {
			lib.Err = err
			return lib
		}
		footprint, err := fplib.ParseFootprint(de.Name(), content)
		if err != nil {
			// One broken footprint doesn't make the library unusable; it just never
			// matches. Its name still counts as taken.
			lib.Entries = append(lib.Entries, entry{Name: strings.TrimSuffix(de.Name(), ".kicad_mod"), File: path.Join(lib.Path, de.Name())})
			continue
		}
		root, _ := sexpr.ParseOne(content)
		lib.Entries = append(lib.Entries, entry{
			Name:   footprint.FileStem, // KiCad identifies footprints by file name
			File:   path.Join(lib.Path, de.Name()),
			Hash:   footprint.CanonicalHash,
			Models: modelPaths(root),
		})
	}
	return lib
}

// modelPaths returns the paths of a footprint's (model …) lists in order.
func modelPaths(footprint *sexpr.Node) []string {
	var paths []string
	for _, model := range sexpr.Children(footprint, "model") {
		paths = append(paths, sexpr.Arg(model, 1))
	}
	return paths
}

// symbolLibrary returns the symbol library of that name, or a not yet existing one: the
// import library as a .kicad_symdir, another name as nil.
func (ix *index) symbolLibrary(name string) *library {
	if lib := ix.symbols[name]; lib != nil {
		return lib
	}
	if name == ImportLibrary {
		lib := &library{Name: name, Kind: kindSymDir, Path: path.Join(SymbolsDir, name+".kicad_symdir")}
		ix.symbols[name] = lib
		return lib
	}
	return nil
}

// footprintLibrary is symbolLibrary for .pretty folders.
func (ix *index) footprintLibrary(name string) *library {
	if lib := ix.prints[name]; lib != nil {
		return lib
	}
	if name == ImportLibrary {
		lib := &library{Name: name, Kind: kindPretty, Path: path.Join(FootprintsDir, name+".pretty")}
		ix.prints[name] = lib
		return lib
	}
	return nil
}

func sortedNames(libs map[string]*library) []string {
	var names []string
	for name, lib := range libs {
		if lib.Err == nil {
			names = append(names, name)
		}
	}
	if !slices.Contains(names, ImportLibrary) {
		names = append(names, ImportLibrary)
	}
	sort.Strings(names)
	return names
}

// findSymbol returns "lib:name" of a symbol with the canonical hash, preferring the
// library prefer, then the first library and name in sorted order; "" if none.
func (ix *index) findSymbol(hash, prefer string) string {
	return ix.find(ix.symbols, prefer, func(_ *library, e entry) bool { return e.Hash == hash })
}

// findFootprint is findSymbol for footprints; the models must have the identities too.
func (ix *index) findFootprint(hash string, models []string, prefer string) string {
	return ix.find(ix.prints, prefer, func(_ *library, e entry) bool {
		return e.Hash == hash && slices.Equal(ix.modelIdentities(e.Models), models)
	})
}

func (ix *index) find(libs map[string]*library, prefer string, match func(*library, entry) bool) string {
	if prefer != "" {
		if lib := libs[prefer]; lib != nil && lib.Err == nil {
			for _, e := range lib.Entries {
				if e.Hash != "" && match(lib, e) {
					return joinLink(lib.Name, e.Name)
				}
			}
		}
	}
	names := make([]string, 0, len(libs))
	for name := range libs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		lib := libs[name]
		if lib.Err != nil {
			continue
		}
		entries := slices.Clone(lib.Entries)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
		for _, e := range entries {
			if e.Hash != "" && match(lib, e) {
				return joinLink(lib.Name, e.Name)
			}
		}
	}
	return ""
}

// modelIdentities returns the identity of each model path of a library footprint:
// stock models by their normalised source, every other model by the sha256 of its
// content (private models by the hash in their name); a model that can't be read is
// "missing:<source>" and matches nothing.
func (ix *index) modelIdentities(paths []string) []string {
	ids := make([]string, len(paths))
	for i, p := range paths {
		ids[i] = ix.modelIdentity(p)
	}
	return ids
}

func (ix *index) modelIdentity(modelPath string) string {
	if id, ok := ix.modelIDs[modelPath]; ok {
		return id
	}
	id := ix.computeModelIdentity(modelPath)
	ix.modelIDs[modelPath] = id
	return id
}

func (ix *index) computeModelIdentity(modelPath string) string {
	source, err := ix.resolver.Parse(modelPath)
	if err != nil {
		return "invalid:" + modelPath
	}
	switch source.Kind {
	case modelsource.KindKicadStock:
		return source.Source
	case modelsource.KindPrivate:
		return "sha256:" + source.Hash
	case modelsource.KindLibrary:
		resolved, err := ix.resolver.Resolve(ix.root, modelPath)
		if err != nil {
			return "missing:" + source.Source
		}
		sum, err := fileSHA256(resolved.File)
		if err != nil {
			return "missing:" + source.Source
		}
		return "sha256:" + sum
	default:
		return source.Source
	}
}

func fileSHA256(name string) (string, error) {
	content, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	return sha256Hex(content), nil
}

func sha256Hex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// blobID is the git blob id (SHA-1 object format) of content: the cache key of the order
// check, so a library is checked once per change.
func blobID(content []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(content))
	h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}
