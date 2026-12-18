package generate

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
)

// Output difference kinds.
const (
	DiffChanged = "changed" // on disk, but other bytes than a fresh generate
	DiffMissing = "missing" // a fresh generate writes it, it isn't on disk
	DiffExtra   = "extra"   // on disk in an output folder, no part produces it
)

// OutputDiff is one output file that differs from a fresh generate.
type OutputDiff struct {
	Path string // relative to .kidra/kicad/
	Kind string
}

// Report is the result of Validate.
type Report struct {
	// Parts holds the problems of each invalid part folder, by folder name.
	Parts map[string][]partfile.Problem
	// Generate is the generator's error; the output was not compared then.
	Generate error
	// Output lists the output files that differ from a fresh generate, by path.
	Output []OutputDiff
}

// OK reports whether nothing was found.
func (r Report) OK() bool {
	return len(r.Parts) == 0 && r.Generate == nil && len(r.Output) == 0
}

// Hint is the advice for output differences.
const Hint = "run kidra project generate"

// Error describes the findings, one per line, or "" when there are none.
func (r Report) Error() string {
	var lines []string
	for _, folder := range sortedKeys(r.Parts) {
		for _, problem := range r.Parts[folder] {
			lines = append(lines, fmt.Sprintf("part %s: %s", folder, problem))
		}
	}
	if r.Generate != nil {
		lines = append(lines, "generate: "+r.Generate.Error())
	}
	for _, diff := range r.Output {
		lines = append(lines, fmt.Sprintf(".kidra/kicad/%s: %s", diff.Path, diff.Kind))
	}
	if len(r.Output) > 0 {
		lines = append(lines, Hint)
	}
	return strings.Join(lines, "\n")
}

// Validate checks the .kidra folder at kidraDir: every part folder as module 1 describes
// (dataform.Read: part.json rules, hashes, kicad.fields re-derived from kidra.*), then the
// output: a fresh Generate must equal .kidra/kicad/ byte for byte; a changed, missing or
// extra file is listed with its path. The error is for failures to read the folders.
func Validate(kidraDir string) (Report, error) {
	report := Report{Parts: map[string][]partfile.Problem{}}
	if err := checkFolder(kidraDir, true); err != nil {
		return report, err
	}
	entries, err := os.ReadDir(filepath.Join(kidraDir, PartsDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return report, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		_, err := dataform.Read(filepath.Join(kidraDir, PartsDir, entry.Name()))
		var problems *partfile.ProblemsError
		switch {
		case errors.As(err, &problems):
			report.Parts[entry.Name()] = problems.Problems
		case err != nil:
			report.Parts[entry.Name()] = []partfile.Problem{{Code: partfile.CodeMissingFile, Message: err.Error()}}
		}
	}

	outputs, err := Generate(os.DirFS(kidraDir))
	var failed *PartsError
	var keep []string
	switch {
	case errors.As(err, &failed):
		for _, part := range failed.Parts {
			report.Parts[part.Folder] = append(report.Parts[part.Folder],
				partfile.Problem{Code: CodeGenerate, Message: part.Err.Error()})
		}
		keep = failed.Keep()
	case err != nil:
		report.Generate = err
		return report, nil
	}
	diffs, err := Compare(filepath.Join(kidraDir, KiCadDir), outputs)
	for _, diff := range diffs {
		if !slices.Contains(keep, diff.Path) { // a failed part's outputs aren't judged
			report.Output = append(report.Output, diff)
		}
	}
	return report, err
}

// CodeGenerate is the problem code of a part folder the generator can't use.
const CodeGenerate = "generate"

// Compare lists the differences between outputs and the files in kicadDir. An output
// path held by a symlink or anything but a regular file counts as changed, unread. The
// folders are checked as Write checks them.
func Compare(kicadDir string, outputs map[string][]byte) ([]OutputDiff, error) {
	if err := checkFolders(kicadDir); err != nil {
		return nil, err
	}
	return CompareFS(os.DirFS(kicadDir), outputs)
}

// CompareFS is Compare for the .kidra/kicad folder as a file system (for example the git
// index): kicadFS is rooted at .kidra/kicad. The output folders must be real folders
// where they exist (fs.Lstat); the caller checks .kidra and .kidra/kicad themselves.
func CompareFS(kicadFS fs.FS, outputs map[string][]byte) ([]OutputDiff, error) {
	if err := checkFoldersFS(kicadFS); err != nil {
		return nil, err
	}
	var diffs []OutputDiff
	for _, name := range SortedPaths(outputs) {
		info, err := fs.Lstat(kicadFS, name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			diffs = append(diffs, OutputDiff{Path: name, Kind: DiffMissing})
			continue
		case err != nil:
			return nil, err
		case !info.Mode().IsRegular():
			diffs = append(diffs, OutputDiff{Path: name, Kind: DiffChanged})
			continue
		}
		current, err := fs.ReadFile(kicadFS, name)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(current, outputs[name]) {
			diffs = append(diffs, OutputDiff{Path: name, Kind: DiffChanged})
		}
	}
	stale, err := staleFS(kicadFS, outputs)
	if err != nil {
		return nil, err
	}
	for _, name := range stale {
		diffs = append(diffs, OutputDiff{Path: name, Kind: DiffExtra})
	}
	slices.SortFunc(diffs, func(a, b OutputDiff) int { return strings.Compare(a.Path, b.Path) })
	return diffs, nil
}

// UnusedAliases returns, for validate's warning, the alias symbol names of the parts under
// kidraDir that used (the symbol names placed sheets reference in the kidra-prj library)
// doesn't contain, sorted.
func UnusedAliases(kidraDir fs.FS, used map[string]bool) ([]string, error) {
	entries, err := fs.ReadDir(kidraDir, PartsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var unused []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := readLimited(kidraDir, PartsDir+"/"+entry.Name()+"/"+partfile.FileName, partfile.MaxPartSize)
		if err != nil {
			return nil, err
		}
		part, err := partfile.Decode(data)
		if err != nil {
			return nil, fmt.Errorf("part %s: %w", entry.Name(), err)
		}
		for _, name := range OutputNames(part)[1:] {
			if !used[name] {
				unused = append(unused, name)
			}
		}
	}
	slices.Sort(unused)
	return unused, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
