package validate

import (
	"strings"

	"kidra/internal/collab/generate"
	"kidra/internal/collab/partfile"
)

// CodeLocalFileCommitted: a file under .kidra/files/local is tracked or staged in git.
const CodeLocalFileCommitted = "local-file-committed"

const localDir = filesDir + "/local"

// checkLocal (check 5) fails every file under .kidra/files/local that git tracks or has
// staged: local files (private and not redistributable ones among them) never leave the
// member's machine. Which files git has is read from Options.Modes; a file only on disk,
// ignored by git, is fine, and without modes nothing is known.
func (r *run) checkLocal() {
	for name := range r.opt.Modes {
		if strings.HasPrefix(name, localDir+"/") {
			r.errorf(name, CodeLocalFileCommitted, "a local file is in git; local files are never committed (git rm --cached it)")
		}
	}
}

// checkUnexpected (check 4) warns about every entry under .kidra that Kidra doesn't
// write: only the first unexpected folder of a branch is named. The files under
// files/shared are judged by check 5 and those under files/local by checkLocal.
func (r *run) checkUnexpected() {
	var reported []string
	for _, name := range r.sortedEntries() {
		if !strings.HasPrefix(name, kidraDir+"/") || hasAncestor(reported, name) {
			continue
		}
		e := r.entries[name]
		if reason := unexpected(strings.Split(strings.TrimPrefix(name, kidraDir+"/"), "/"), e.mode.IsDir()); reason != "" {
			r.warnf(name, CodeUnexpectedEntry, "%s", reason)
			reported = append(reported, name)
		}
	}
}

func hasAncestor(dirs []string, name string) bool {
	for _, dir := range dirs {
		if strings.HasPrefix(name, dir+"/") {
			return true
		}
	}
	return false
}

// unexpected returns why a path below .kidra (split into names) is not one Kidra writes,
// or "".
func unexpected(names []string, isDir bool) string {
	const stray = "Kidra doesn't use this; remove it"
	switch {
	case len(names) == 1:
		switch names[0] {
		case partfile.ProjectFileName, ".gitignore":
			if !isDir {
				return ""
			}
		case generate.PartsDir, "files", generate.KiCadDir:
			if isDir {
				return ""
			}
		}
		return stray
	case names[0] == generate.PartsDir:
		if len(names) == 2 {
			if isDir {
				return ""
			}
			return "not a part folder"
		}
		if len(names) == 3 && !isDir {
			if _, ok := partFileLimits[names[2]]; ok {
				return ""
			}
		}
		return "not a part file (part.json, symbol.kicad_sym, footprint.kicad_mod)"
	case names[0] == "files":
		switch {
		case len(names) == 2 && isDir && (names[1] == "shared" || names[1] == "local"):
			return ""
		case len(names) == 2 && !isDir && names[1] == ".gitignore":
			return ""
		case len(names) > 2 && (names[1] == "shared" || names[1] == "local"):
			return ""
		}
		return stray
	case names[0] == generate.KiCadDir:
		switch {
		case len(names) == 2 && isDir && (names[1] == generate.SymbolDir || names[1] == generate.FootprintDir):
			return ""
		case len(names) == 3 && !isDir && names[1] == generate.SymbolDir && strings.HasSuffix(names[2], ".kicad_sym"),
			len(names) == 3 && !isDir && names[1] == generate.FootprintDir && strings.HasSuffix(names[2], ".kicad_mod"):
			return ""
		case len(names) == 3 && !isDir && strings.HasPrefix(names[2], ".kidra-") && strings.HasSuffix(names[2], ".tmp"):
			return "" // the generator's own temp file
		}
		return "not a generated output; kidra project generate doesn't write it"
	}
	return stray
}
