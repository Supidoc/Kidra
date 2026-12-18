package validate

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math/bits"
	"path"
	"slices"
	"strings"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
)

// Codes of checks 3 (size), 4 (part files) and 6 (duplicates). Problems found by
// partfile and dataform keep their own codes (partfile.Code*), for example
// data-hash-mismatch or bad-extension.
const (
	CodeMissingProjectFile = "missing-project-file"
	CodeBadProjectFile     = "bad-project-file"
	CodeTooLarge           = partfile.CodeTooLarge
	CodeUnexpectedEntry    = "unexpected-entry"
	CodeConflictMarker     = "conflict-marker"
	CodeDuplicatePart      = "duplicate-part"
)

// partState is a part folder as check 4 read it.
type partState struct {
	part    partfile.Part
	decoded bool // part.json was parsed (it may still have problems)
}

// readProject reads .kidra/project.json: the shared file limit and allowed libraries.
// Without it, or with problems in it, the defaults are used.
func (r *run) readProject() {
	r.limit = partfile.DefaultSharedFileLimit
	data, err := partfile.ReadRegularFS(r.root, projectFile, partfile.MaxProjectSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.errorf(projectFile, CodeMissingProjectFile, "missing; kidra project init writes it")
		return
	case err != nil:
		r.errorf(projectFile, CodeBadProjectFile, "%v", err)
		return
	}
	project, problems := partfile.DecodeProject(data)
	for _, problem := range problems {
		r.errorf(projectFile, CodeBadProjectFile, "%s", problemText(problem))
	}
	r.limit = project.Limit()
	r.allowed = project.AllowedLibraries
}

// partFileLimits are the per-file limits of module 1.
var partFileLimits = map[string]int64{
	partfile.FileName:          partfile.MaxPartSize,
	partfile.SymbolFileName:    partfile.MaxSymbolSize,
	partfile.FootprintFileName: partfile.MaxFootprintSize,
}

// checkSizes is check 3: the per-file limits of module 1 fail; a shared file above the
// project's sharedFileLimit fails, one above 80 % of it warns. A Git LFS pointer counts
// with the size it names.
func (r *run) checkSizes() {
	r.pointers = map[string]lfsPointer{}
	for _, name := range r.sortedEntries() {
		e := r.entries[name]
		if !e.inFS || !e.mode.IsRegular() {
			continue
		}
		dir, base := path.Split(name)
		dir = strings.TrimSuffix(dir, "/")
		if path.Dir(dir) == partsDir {
			if limit, ok := partFileLimits[base]; ok && e.size > limit {
				r.errorf(name, CodeTooLarge, "%d bytes, more than the limit of %d", e.size, limit)
			}
			continue
		}
		if dir != sharedDir {
			continue
		}
		size := e.size
		if pointer, ok := r.readPointer(name, e.size); ok {
			r.pointers[name] = pointer
			size = pointer.size
		}
		switch {
		case size > r.limit:
			r.errorf(name, CodeSharedFileTooLarge, "%d bytes, more than the project's shared file limit of %d", size, r.limit)
		case aboveFourFifths(size, r.limit):
			r.warnf(name, CodeSharedFileNearLimit, "%d bytes, more than 80 %% of the project's shared file limit of %d", size, r.limit)
		}
	}
}

func (r *run) sortedEntries() []string {
	names := make([]string, 0, len(r.entries))
	for name := range r.entries {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// checkParts is check 4: module 1's validation of every part folder (dataform.ValidateFS:
// schema, extensions per role, hashes, recomputed kd1/kp1, re-derived fields) and
// conflict markers in any file of the folder.
func (r *run) checkParts() {
	entries, err := fs.ReadDir(r.root, partsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		r.errorf(partsDir, CodeReadError, "%v", err)
		return
	}
	for _, item := range entries {
		dir := partsDir + "/" + item.Name()
		if !item.IsDir() {
			continue // reported by checkUnexpected
		}
		state := &partState{}
		r.folders[item.Name()] = state
		r.order = append(r.order, item.Name())
		r.checkPart(dir, state)
		r.checkConflictMarkers(dir)
	}
	r.checkAliasCollisions()
	r.checkUnexpected()
}

func (r *run) checkPart(dir string, state *partState) {
	partPath := dir + "/" + partfile.FileName
	data, err := partfile.ReadRegularFS(r.root, partPath, partfile.MaxPartSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.errorf(partPath, partfile.CodeMissingFile, "missing")
		return
	case errors.Is(err, partfile.ErrTooLarge):
		r.errorf(partPath, CodeTooLarge, "%v", err)
		return
	case err != nil:
		r.errorf(partPath, CodeReadError, "%v", err)
		return
	}
	part, err := partfile.Decode(data)
	var problems *partfile.ProblemsError
	switch {
	case errors.Is(err, partfile.ErrUnknownFormat):
		r.errorf(partPath, partfile.CodeUnknownFormat, "%v; this Kidra can't read the part, update Kidra", err)
		return
	case errors.As(err, &problems):
		r.addProblems(dir, problems.Problems)
		return
	case err != nil:
		r.errorf(partPath, partfile.CodeInvalidJSON, "%v", err)
		return
	}
	state.part, state.decoded = part, true
	r.addProblems(dir, dataform.ValidateFS(part, r.root, dir))
}

// addProblems maps partfile problems of a part folder to findings: a problem about one of
// the folder's files gets that file's path, every other the path of part.json with the
// key in the message.
func (r *run) addProblems(dir string, problems []partfile.Problem) {
	for _, problem := range problems {
		if _, isFile := partFileLimits[problem.Path]; isFile {
			r.errorf(dir+"/"+problem.Path, problem.Code, "%s", problem.Message)
			continue
		}
		r.errorf(dir+"/"+partfile.FileName, problem.Code, "%s", problemText(problem))
	}
}

func problemText(problem partfile.Problem) string {
	if problem.Path == "" {
		return problem.Message
	}
	return problem.Path + ": " + problem.Message
}

// conflictMarkerLimit bounds what is scanned of a file that has no limit of its own.
const conflictMarkerLimit = 2 << 20

// checkConflictMarkers reports a git conflict marker line (<<<<<<<, |||||||, =======,
// >>>>>>>) in any regular file of the part folder.
func (r *run) checkConflictMarkers(dir string) {
	entries, err := fs.ReadDir(r.root, dir)
	if err != nil {
		r.errorf(dir, CodeReadError, "%v", err)
		return
	}
	for _, item := range entries {
		if !item.Type().IsRegular() {
			continue
		}
		name := dir + "/" + item.Name()
		limit, ok := partFileLimits[item.Name()]
		if !ok {
			limit = conflictMarkerLimit
		}
		data, err := partfile.ReadRegularFS(r.root, name, limit)
		if err != nil {
			continue // too large or unreadable: reported elsewhere
		}
		if line, ok := conflictMarker(data); ok {
			r.errorf(name, CodeConflictMarker, "line %d is a merge conflict marker; resolve the conflict", line)
		}
	}
}

// conflictMarker returns the first line that is a git conflict marker.
func conflictMarker(data []byte) (int, bool) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), len(data)+1)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSuffix(scanner.Text(), "\r")
		if text == "=======" {
			return line, true
		}
		for _, marker := range []string{"<<<<<<<", "|||||||", ">>>>>>>"} {
			if rest, ok := strings.CutPrefix(text, marker); ok && (rest == "" || rest[0] == ' ') {
				return line, true
			}
		}
	}
	return 0, false
}

// checkAliasCollisions is the part of check 2 that needs part.json: an alias whose
// symbol name equals (after case folding) the part's own symbol name, another alias of
// the part, or another part's symbol name or alias. Every part involved fails and is
// left out of check 7's generate, so the other parts are still compared.
func (r *run) checkAliasCollisions() {
	fold := foldKey()
	owner := map[string]string{}
	for _, folder := range r.order {
		owner[fold(partfile.SymbolNameFor(folder))] = folder
	}
	for _, folder := range r.order {
		state := r.folders[folder]
		if !state.decoded {
			continue
		}
		at := partsDir + "/" + folder + "/" + partfile.FileName
		own := fold(partfile.SymbolNameFor(folder))
		mine := map[string]bool{}
		for _, alias := range state.part.Aliases {
			name := partfile.SymbolNameFor(alias)
			key := fold(name)
			switch other, taken := owner[key]; {
			case key == own:
				r.errorf(at, CodeSymbolNameCollision, "alias %s has the part's own symbol name %s", alias, name)
			case mine[key]:
				r.errorf(at, CodeSymbolNameCollision, "two aliases have the symbol name %s", name)
			case taken:
				r.errorf(at, CodeSymbolNameCollision, "alias %s has the symbol name %s, which part %s uses too", alias, name, other)
				r.errorf(partsDir+"/"+other+"/"+partfile.FileName, CodeSymbolNameCollision,
					"part %s has an alias %s with this part's symbol name %s", folder, alias, name)
				r.collided[other] = true
			default:
				owner[key] = folder
				mine[key] = true
				continue
			}
			r.collided[folder] = true
		}
	}
}

// checkDuplicates is check 6: two parts with the same manufacturer and MPN, compared
// case-insensitively, fail; parts with an empty MPN are skipped.
func (r *run) checkDuplicates() {
	fold := foldKey()
	groups := map[string][]string{}
	var keys []string
	for _, folder := range r.order {
		state := r.folders[folder]
		mpn := strings.TrimSpace(state.part.Kidra.MPN)
		if !state.decoded || mpn == "" {
			continue
		}
		key := fold(strings.TrimSpace(state.part.Kidra.Manufacturer)) + "\x00" + fold(mpn)
		if _, ok := groups[key]; !ok {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], folder)
	}
	for _, key := range keys {
		group := groups[key]
		if len(group) < 2 {
			continue
		}
		for _, folder := range group {
			k := r.folders[folder].part.Kidra
			others := slices.DeleteFunc(slices.Clone(group), func(s string) bool { return s == folder })
			r.errorf(partsDir+"/"+folder+"/"+partfile.FileName, CodeDuplicatePart,
				"%s", fmt.Sprintf("same manufacturer and MPN (%s %s) as part %s; merge the duplicates", k.Manufacturer, k.MPN, strings.Join(others, ", ")))
		}
	}
}

// aboveFourFifths reports size > 80 % of limit (5·size > 4·limit) without overflow.
func aboveFourFifths(size, limit int64) bool {
	if size < 0 || limit < 0 {
		return size > limit
	}
	hiSize, loSize := bits.Mul64(uint64(size), 5)
	hiLimit, loLimit := bits.Mul64(uint64(limit), 4)
	return hiSize > hiLimit || (hiSize == hiLimit && loSize > loLimit)
}
