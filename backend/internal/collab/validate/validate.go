// Package validate is the assembled validate of a Kidra project (detailed design, module
// 7, Assembled validate): the one check that kidra project validate (working tree and
// --staged), CI, the agent and the instance run. It reads the project through an fs.FS,
// so the working tree, the git index (Staged) and an agent's result in memory are
// checked alike, and wires the checks of the other modules together: partfile and
// dataform (module 1), generate (module 3), schematic and relink (module 4).
package validate

import (
	"cmp"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// Severity of a finding. Errors fail validate; warnings don't.
type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
)

// Finding is one result of validate. Path is a slash path relative to the project root;
// Code is stable and machine-readable; Message is for people.
type Finding struct {
	Severity Severity `json:"severity"`
	Path     string   `json:"path"`
	Code     string   `json:"code"`
	Message  string   `json:"message"`
}

func (f Finding) String() string {
	return fmt.Sprintf("%s: %s: %s: %s", f.Severity, f.Path, f.Code, f.Message)
}

// Report is the result of Run: the findings in the order of the checks, within a check
// by path. Its JSON form is {"findings": [...]}.
type Report struct {
	Findings []Finding `json:"findings"`
}

// HasErrors reports whether a finding is an error.
func (r Report) HasErrors() bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Severity == SeverityError })
}

// ExitCode is the exit code of kidra project validate: 0 with warnings only, 1 with any
// error.
func (r Report) ExitCode() int {
	if r.HasErrors() {
		return 1
	}
	return 0
}

// Has reports whether a finding has the code.
func (r Report) Has(code string) bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Code == code })
}

// InvalidParts returns the ids (folder names) of the part folders with an error finding
// in them, sorted: these parts are Invalid in module 2.
func (r Report) InvalidParts() []string {
	var ids []string
	for _, finding := range r.Findings {
		rest, ok := strings.CutPrefix(finding.Path, partsDir+"/")
		if !ok || finding.Severity != SeverityError {
			continue
		}
		id, _, _ := strings.Cut(rest, "/")
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// Options are the inputs validate can't read from the file system.
type Options struct {
	// Modes are the git modes of the project's paths (Source.Modes); the executable bit
	// and symlinks recorded in git are read from here. Nil: no git modes known.
	Modes Modes
	// Unmerged are paths with a merge conflict in the index.
	Unmerged []string
	// Staged is set when the source is the git index (--staged).
	Staged bool
	// KidraLibraries are the nicknames of the member's own Kidra HTTP libraries
	// (schematic.KidraNicknames). Without them a lib_id whose item is a part id counts as
	// an own Kidra library part.
	KidraLibraries map[string]bool
	// StockLibraries are the stock symbol library nicknames; nil uses KiCad 10's list.
	StockLibraries []string
	// PrivateModel reports whether a content hash (sha256 hex) is a private model on the
	// instance. Only the agent sets it: a shared file with such a hash fails.
	PrivateModel func(hash string) bool
}

// Folders and files of a project, relative to the project root.
const (
	kidraDir    = ".kidra"
	partsDir    = kidraDir + "/parts"
	filesDir    = kidraDir + "/files"
	sharedDir   = filesDir + "/shared"
	kicadDir    = kidraDir + "/kicad"
	projectFile = kidraDir + "/project.json"
)

// Run validates the project whose root (the folder holding .kidra) is root. The checks
// run in the order of the design: 1 paths and 2 case before any file is parsed (with an
// error there, validate stops), then 3 size, 4 part files, 5 shared files,
// 6 duplicates, 7 output and 8 schematics.
func Run(root fs.FS, opt Options) Report {
	r := &run{root: root, opt: opt, folders: map[string]*partState{}, entries: map[string]entry{}, collided: map[string]bool{}}
	r.check()
	if r.findings == nil {
		r.findings = []Finding{}
	}
	return Report{Findings: r.findings}
}

// run holds the state of one validate.
type run struct {
	root     fs.FS
	opt      Options
	findings []Finding
	step     []Finding // findings of the running check, sorted when it ends

	entries   map[string]entry // every path under .kidra (file system and git modes)
	folders   map[string]*partState
	collided  map[string]bool // part folders with a symbol name collision, kept out of generate
	order     []string        // part folder names, sorted
	limit     int64
	allowed   []string
	pointers  map[string]lfsPointer // shared files that are Git LFS pointers
	schematic *schematics
	deferred  []Finding // findings of loading the schematics, reported in check 8
}

// entry is a path under .kidra.
type entry struct {
	inFS bool
	mode fs.FileMode // file system type (fs.ModeType bits); 0 for a regular file
	size int64
}

func (r *run) add(severity Severity, path, code, format string, args ...any) {
	r.step = append(r.step, Finding{Severity: severity, Path: path, Code: code, Message: fmt.Sprintf(format, args...)})
}

func (r *run) errorf(path, code, format string, args ...any) {
	r.add(SeverityError, path, code, format, args...)
}

func (r *run) warnf(path, code, format string, args ...any) {
	r.add(SeverityWarning, path, code, format, args...)
}

// endStep sorts the running check's findings by path and code and appends them to the
// report, leaving out a finding whose path and code an earlier check already reported
// (a too-large file is found by checks 3 and 4) and exact repeats.
func (r *run) endStep() {
	slices.SortStableFunc(r.step, func(a, b Finding) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Code, b.Code))
	})
	type key struct{ path, code string }
	earlier := map[key]bool{}
	for _, finding := range r.findings {
		earlier[key{finding.Path, finding.Code}] = true
	}
	seen := map[Finding]bool{}
	for _, finding := range r.step {
		if earlier[key{finding.Path, finding.Code}] || seen[finding] {
			continue
		}
		seen[finding] = true
		r.findings = append(r.findings, finding)
	}
	r.step = nil
}

func (r *run) failed() bool {
	return slices.ContainsFunc(r.findings, func(f Finding) bool { return f.Severity == SeverityError })
}

func (r *run) check() {
	if !r.checkRoot() {
		r.endStep()
		return
	}
	r.checkPaths()
	r.endStep()
	r.checkCase()
	r.endStep()
	if r.failed() {
		return
	}
	r.readProject()
	r.checkSizes()
	r.endStep()
	r.checkParts()
	r.endStep()
	r.checkLocal()
	r.checkShared()
	r.endStep()
	r.checkDuplicates()
	r.endStep()
	r.schematic = r.loadSchematics()
	r.checkOutput()
	r.endStep()
	r.checkTables()
	r.checkSchematics()
	r.endStep()
}
