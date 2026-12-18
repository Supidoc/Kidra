package validate

import (
	"errors"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"kidra/internal/collab/partfile"
)

// Codes of checks 1 (paths) and 2 (case).
const (
	CodeNotKidraProject     = "not-kidra-project"
	CodeSymlink             = "symlink"
	CodeAbsolutePath        = "absolute-path"
	CodePathTraversal       = "path-traversal"
	CodeExecutable          = "executable"
	CodeWindowsName         = "windows-name"
	CodeWindowsReservedName = "windows-reserved-name"
	CodeNotRegular          = "not-regular-file"
	CodeUnmerged            = "unmerged"
	CodeReadError           = "read-error"
	CodeCaseCollision       = "case-collision"
	CodeSymbolNameCollision = "symbol-name-collision"
)

// checkRoot checks .kidra itself: a real folder.
func (r *run) checkRoot() bool {
	info, err := fs.Lstat(r.root, kidraDir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.errorf(kidraDir, CodeNotKidraProject, "no .kidra folder: not a Kidra project")
	case err != nil:
		r.errorf(kidraDir, CodeReadError, "%v", err)
	case info.Mode()&fs.ModeSymlink != 0:
		r.errorf(kidraDir, CodeSymlink, "a symlink; .kidra must be a real folder")
	case !info.IsDir():
		r.errorf(kidraDir, CodeNotRegular, "not a folder")
	default:
		return true
	}
	return false
}

// checkPaths is check 1: every entry under .kidra, from the file system (read with
// Lstat, never following a symlink) and from git's modes. A symlink, an absolute path, a
// "..", "." or empty segment, an executable file (git mode 100755), a name Windows
// refuses and anything but a file or folder fail, as does an unmerged path.
func (r *run) checkPaths() {
	r.walk(kidraDir)
	for name, mode := range r.opt.Modes {
		if !underKidra(name) {
			continue
		}
		e, seen := r.entries[name]
		if !seen {
			r.entries[name] = entry{}
			r.checkName(name)
		}
		switch mode {
		case ModeExecutable:
			r.errorf(name, CodeExecutable, "the executable bit is set in git (mode 100755); run git update-index --chmod=-x")
		case ModeSymlink:
			if e.mode&fs.ModeSymlink != 0 {
				continue // found in the file system already
			}
			r.errorf(name, CodeSymlink, "a symlink in git; Kidra files must be regular files")
		case ModeRegular:
		default:
			if e.inFS && !e.mode.IsDir() && !e.mode.IsRegular() && e.mode&fs.ModeSymlink == 0 {
				continue // found in the file system already
			}
			r.errorf(name, CodeNotRegular, "git mode %o is not a regular file", mode)
		}
	}
	for _, name := range r.opt.Unmerged {
		if underKidra(name) {
			r.errorf(name, CodeUnmerged, "unresolved merge conflict in the index")
		}
	}
}

func underKidra(name string) bool {
	return strings.HasPrefix(name, kidraDir+"/") || strings.HasPrefix(name, "/") || windowsAbs.MatchString(name) ||
		strings.HasPrefix(name, `\`)
}

// walk records and checks every entry below dir; it doesn't enter symlinks.
func (r *run) walk(dir string) {
	entries, err := fs.ReadDir(r.root, dir)
	if err != nil {
		r.errorf(dir, CodeReadError, "%v", err)
		return
	}
	for _, item := range entries {
		name := dir + "/" + item.Name()
		e := entry{inFS: true, mode: item.Type()}
		if info, err := item.Info(); err == nil {
			e.size = info.Size()
		}
		r.entries[name] = e
		if !r.checkName(name) {
			continue
		}
		switch {
		case item.Type()&fs.ModeSymlink != 0:
			r.errorf(name, CodeSymlink, "a symlink; Kidra files and folders must be real")
		case item.IsDir():
			r.walk(name)
		case !item.Type().IsRegular():
			r.errorf(name, CodeNotRegular, "not a regular file (%s)", item.Type())
		}
	}
}

var windowsAbs = regexp.MustCompile(`^[A-Za-z]:([\\/]|$)`)

// checkName checks a path's form and the Windows rules for every name in it; false when
// the path itself is unusable (absolute or with a "..", "." or empty segment).
func (r *run) checkName(name string) bool {
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) || windowsAbs.MatchString(name) {
		r.errorf(name, CodeAbsolutePath, "an absolute path")
		return false
	}
	segments := strings.Split(name, "/")
	for _, segment := range segments {
		if segment == "" || segment == "." || segment == ".." {
			r.errorf(name, CodePathTraversal, "the path has a %q segment", segment)
			return false
		}
	}
	for _, segment := range segments[1:] {
		if reason := windowsNameProblem(segment); reason != "" {
			r.errorf(name, CodeWindowsName, "Windows refuses the name %q: %s", segment, reason)
		}
		if partfile.IsWindowsReservedName(segment) {
			r.errorf(name, CodeWindowsReservedName, "%q is a device name Windows reserves", segment)
		}
	}
	return true
}

// windowsNameProblem returns why Windows refuses a file name, or "".
func windowsNameProblem(name string) string {
	if !utf8.ValidString(name) {
		return "it isn't valid UTF-8"
	}
	if i := strings.IndexAny(name, `<>:"/\|?*`); i >= 0 {
		return "it holds " + string(name[i])
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "it holds a control character"
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return "it ends with a dot or a space"
	}
	return ""
}

// folder returns the case-insensitive key of a name: NFC, then Unicode case folding.
func foldKey() func(string) string {
	caser := cases.Fold()
	return func(s string) string { return caser.String(norm.NFC.String(s)) }
}

// checkCase is check 2: names in one folder under .kidra that are equal after NFC and
// case folding collide on Windows and macOS; so do part folders whose symbol names (the
// first 12 hex characters of the id) are equal. symbolName itself is checked against
// the folder name in check 4, aliases once part.json is read (checkAliasCollisions).
func (r *run) checkCase() {
	fold := foldKey()
	children := map[string][]string{}
	for name := range r.entries {
		for name != kidraDir && strings.Contains(name, "/") {
			parent, base := path.Dir(name), path.Base(name)
			if !slices.Contains(children[parent], base) {
				children[parent] = append(children[parent], base)
			}
			name = parent
		}
	}
	for parent, names := range children {
		slices.Sort(names)
		first := map[string]string{}
		for _, name := range names {
			key := fold(name)
			if other, taken := first[key]; taken {
				r.errorf(parent+"/"+name, CodeCaseCollision, "differs from %s only in case or Unicode form; they collide on Windows and macOS", parent+"/"+other)
				continue
			}
			first[key] = name
		}
	}
	symbols := map[string]string{}
	for _, name := range children[partsDir] {
		if e := r.entries[partsDir+"/"+name]; !e.mode.IsDir() {
			continue
		}
		key := fold(partfile.SymbolNameFor(name))
		if other, taken := symbols[key]; taken {
			r.errorf(partsDir+"/"+name, CodeSymbolNameCollision, "has the same symbol name %s as part %s", partfile.SymbolNameFor(name), other)
			continue
		}
		symbols[key] = name
	}
}
