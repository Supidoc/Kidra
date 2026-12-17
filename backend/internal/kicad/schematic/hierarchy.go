package schematic

import (
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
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

// LoadHierarchyFS is LoadHierarchy in a file system (for example the git index): root is
// the slash path of the root schematic in fsys, Root and every File.Path are slash paths
// in fsys. A Sheetfile with an absolute path, or one that leads out of fsys, is an error,
// since it can't be read there.
func LoadHierarchyFS(fsys fs.FS, root string) (*Hierarchy, error) {
	root = path.Clean(root)
	h := &Hierarchy{Root: root, Uses: map[string]int{}}
	loaded := map[string]*File{}
	var walk func(name string, uses int, stack []string) error
	walk = func(name string, uses int, stack []string) error {
		for _, open := range stack {
			if open == name {
				return fmt.Errorf("schematic hierarchy loops back to %s", name)
			}
		}
		file := loaded[name]
		if file == nil {
			src, err := fs.ReadFile(fsys, name)
			if err != nil {
				return err
			}
			if file, err = Parse(name, src); err != nil {
				return err
			}
			loaded[name] = file
			h.Files = append(h.Files, file)
		}
		h.Uses[name] += uses
		for _, sheet := range file.Sheets {
			if IsAbsSheetPath(sheet.File) {
				return fmt.Errorf("%s: sheet %q uses the absolute path %s", name, sheet.Name, sheet.File)
			}
			child := path.Join(path.Dir(name), SheetPath(sheet.File))
			if !fs.ValidPath(child) {
				return fmt.Errorf("%s: sheet %q leads out of the project: %s", name, sheet.Name, sheet.File)
			}
			if err := walk(child, uses, append(stack, name)); err != nil {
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
