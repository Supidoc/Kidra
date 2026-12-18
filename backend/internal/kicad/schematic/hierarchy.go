package schematic

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// SheetPath returns a Sheetfile value with forward slashes: KiCad on Windows may write
// backslashes, and KiCad reads either on every platform. The file itself is not changed.
func SheetPath(file string) string {
	return strings.ReplaceAll(file, `\`, "/")
}

var windowsAbs = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// IsAbsSheetPath reports whether a Sheetfile value is absolute on any platform: a POSIX
// path (/…), a Windows drive path (C:\… or C:/…) or a UNC path (\\server\… or //server/…).
func IsAbsSheetPath(file string) bool {
	return strings.HasPrefix(file, "/") || strings.HasPrefix(file, `\`) || windowsAbs.MatchString(file)
}

// Hierarchy is a project's schematic files: the root sheet and every file reached through
// Sheetfile, each loaded once even when several sheets use it.
type Hierarchy struct {
	// Root is the cleaned absolute path of the root schematic.
	Root string
	// Files holds every file once, root first, then in the order they are first reached.
	Files []*File
	// Uses counts the sheet instances of each file (by Path): 1 for the root, 2 for a
	// file used by two sheets, and so on through the levels.
	Uses map[string]int
}

// LoadHierarchy loads the root schematic and every sheet file below it. A Sheetfile path is
// relative to the directory of the file that holds the sheet, as KiCad resolves it. A
// sheet that includes itself, directly or through others, is an error, as in KiCad.
func LoadHierarchy(rootPath string) (*Hierarchy, error) {
	root, err := filepath.Abs(rootPath)
	if err != nil {
		return nil, err
	}
	root = filepath.Clean(root)
	h := &Hierarchy{Root: root, Uses: map[string]int{}}
	loaded := map[string]*File{}
	var walk func(path string, uses int, stack []string) error
	walk = func(path string, uses int, stack []string) error {
		for _, open := range stack {
			if open == path {
				return fmt.Errorf("schematic hierarchy loops back to %s", path)
			}
		}
		file := loaded[path]
		if file == nil {
			file, err = Load(path)
			if err != nil {
				return err
			}
			loaded[path] = file
			h.Files = append(h.Files, file)
		}
		h.Uses[path] += uses
		for _, sheet := range file.Sheets {
			child := filepath.FromSlash(SheetPath(sheet.File))
			if !filepath.IsAbs(child) {
				child = filepath.Join(filepath.Dir(path), child)
			}
			if err := walk(filepath.Clean(child), uses, append(stack, path)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(root, 1, nil); err != nil {
		return nil, err
	}
	return h, nil
}

// MaxSchematicSize is the largest schematic file LoadHierarchyFS reads.
const MaxSchematicSize = 64 << 20

// Reasons a sheet file can't be loaded by LoadHierarchyFS. A *SheetError wraps one of
// them, or a parse or read error.
var (
	ErrSheetNotRegular = errors.New("not a regular file (a symlink, folder or device); not followed")
	ErrSheetTooLarge   = fmt.Errorf("larger than %d bytes", MaxSchematicSize)
	ErrSheetAbsolute   = errors.New("the sheet references its file by an absolute path")
	ErrSheetOutside    = errors.New("the sheet file lies outside the project")
	ErrSheetLoop       = errors.New("the schematic hierarchy loops back to this file")
	ErrSheetParse      = errors.New("not a readable KiCad schematic")
)

// SheetError is a sheet file LoadHierarchyFS couldn't load. Path is the file (as the
// sheet names it, joined to the referencing file's folder); From is the file holding the
// sheet, empty for the root. The error text never quotes the file's content.
type SheetError struct {
	Path string
	From string
	Err  error
}

func (e *SheetError) Error() string { return e.Path + ": " + e.Err.Error() }
func (e *SheetError) Unwrap() error { return e.Err }

// LoadHierarchyFS is LoadHierarchy in a file system (for example the git index): root is
// the slash path of the root schematic in fsys; Root and every File.Path are slash paths
// in fsys. Every file is checked with fs.Lstat first: a symlink or anything but a regular
// file is never read, nor is a file over MaxSchematicSize. A sheet that can't be loaded
// (missing, not regular, too large, unparsable, an absolute path, outside fsys, a loop)
// is returned as a *SheetError, and the rest of the hierarchy is still loaded; a parse
// error is reported as ErrSheetParse, so no content of the file reaches the message.
func LoadHierarchyFS(fsys fs.FS, root string) (*Hierarchy, []*SheetError) {
	root = path.Clean(root)
	h := &Hierarchy{Root: root, Uses: map[string]int{}}
	loaded := map[string]*File{}
	failed := map[string]bool{}
	var problems []*SheetError
	fail := func(name, from string, err error) {
		if !failed[name+"\x00"+from] {
			failed[name+"\x00"+from] = true
			problems = append(problems, &SheetError{Path: name, From: from, Err: err})
		}
	}
	var walk func(name, from string, uses int, stack []string)
	walk = func(name, from string, uses int, stack []string) {
		if slices.Contains(stack, name) {
			fail(name, from, ErrSheetLoop)
			return
		}
		file := loaded[name]
		if file == nil {
			if failed[name] {
				return
			}
			src, err := readSheet(fsys, name)
			if err == nil {
				if file, err = Parse(name, src); err != nil {
					err = ErrSheetParse
				}
			}
			if err != nil {
				failed[name] = true
				fail(name, from, err)
				return
			}
			loaded[name] = file
			h.Files = append(h.Files, file)
		}
		h.Uses[name] += uses
		for _, sheet := range file.Sheets {
			if IsAbsSheetPath(sheet.File) {
				fail(SheetPath(sheet.File), name, ErrSheetAbsolute)
				continue
			}
			child := path.Join(path.Dir(name), SheetPath(sheet.File))
			if !fs.ValidPath(child) {
				fail(child, name, ErrSheetOutside)
				continue
			}
			walk(child, name, uses, append(stack, name))
		}
	}
	walk(root, "", 1, nil)
	return h, problems
}

// readSheet reads a schematic only when Lstat shows a regular file within the limit.
func readSheet(fsys fs.FS, name string) ([]byte, error) {
	info, err := fs.Lstat(fsys, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrSheetNotRegular
	}
	if info.Size() > MaxSchematicSize {
		return nil, ErrSheetTooLarge
	}
	file, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxSchematicSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxSchematicSize {
		return nil, ErrSheetTooLarge
	}
	return data, nil
}
