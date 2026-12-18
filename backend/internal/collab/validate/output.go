package validate

import (
	"errors"
	"io/fs"
	"slices"
	"strings"

	"kidra/internal/collab/generate"
	"kidra/internal/collab/partfile"
	"kidra/internal/collab/relink"
	"kidra/internal/kicad/schematic"
)

// Codes of checks 7 (output) and 8 (schematics).
const (
	CodeGenerate            = generate.CodeGenerate // a part folder the generator can't use
	CodeGenerateFailed      = "generate-failed"
	CodeOutputChanged       = "output-changed"
	CodeOutputMissing       = "output-missing"
	CodeOutputExtra         = "output-extra"
	CodeUnusedAlias         = "unused-alias"
	CodeNoSchematic         = "no-schematic"
	CodeSchematicUnreadable = "schematic-unreadable"
	CodeSchematicNotRegular = "schematic-not-regular"
	CodeUnknownProjectPart  = "unknown-project-part"
	CodePartNotStaged       = "part-not-staged"
	CodeOwnLibraryPart      = "own-library-part"
	CodeLibraryNotAllowed   = "library-not-allowed"
)

// checkOutput is check 7: .kidra/kicad/ must equal a fresh generate (generate.Generate
// and generate.CompareFS); aliases no sheet uses warn. A part check 4 already failed
// isn't reported again, and its outputs aren't judged.
func (r *run) checkOutput() {
	kidraFS, err := fs.Sub(r.root, kidraDir)
	if err != nil {
		r.errorf(kidraDir, CodeReadError, "%v", err)
		return
	}
	var keep []string
	for folder := range r.collided {
		if state := r.folders[folder]; state.decoded {
			keep = append(keep, generate.PartPaths(state.part, true)...)
		}
	}
	outputs, err := generate.Generate(withoutParts{kidraFS, r.collided})
	var failed *generate.PartsError
	switch {
	case errors.As(err, &failed):
		for _, part := range failed.Parts {
			dir := partsDir + "/" + part.Folder
			if !r.hasError(dir + "/") {
				r.errorf(dir, CodeGenerate, "%v", part.Err)
			}
		}
		keep = append(keep, failed.Keep()...)
	case err != nil:
		r.errorf(partsDir, CodeGenerateFailed, "%v", err)
		return
	}

	if info, err := fs.Lstat(r.root, kicadDir); err == nil && !info.IsDir() {
		r.errorf(kicadDir, CodeNotRegular, "not a folder")
		return
	}
	kicadFS, err := fs.Sub(kidraFS, generate.KiCadDir)
	if err != nil {
		r.errorf(kicadDir, CodeReadError, "%v", err)
		return
	}
	diffs, err := generate.CompareFS(kicadFS, outputs)
	if err != nil {
		r.errorf(kicadDir, CodeReadError, "%v", err)
		return
	}
	for _, diff := range diffs {
		if slices.Contains(keep, diff.Path) {
			continue
		}
		name := kicadDir + "/" + diff.Path
		switch diff.Kind {
		case generate.DiffChanged:
			r.errorf(name, CodeOutputChanged, "differs from a fresh generate; %s", generate.Hint)
		case generate.DiffMissing:
			r.errorf(name, CodeOutputMissing, "missing; %s", generate.Hint)
		default:
			r.errorf(name, CodeOutputExtra, "no part generates it; %s", generate.Hint)
		}
	}

	if r.schematic == nil || !r.schematic.complete {
		return
	}
	for _, folder := range r.order {
		state := r.folders[folder]
		if !state.decoded {
			continue
		}
		for i, name := range generate.OutputNames(state.part)[1:] {
			if !r.schematic.used[name] {
				r.warnf(partsDir+"/"+folder+"/"+partfile.FileName, CodeUnusedAlias,
					"alias %s (symbol %s:%s) is used by no sheet; merge duplicates removes it", state.part.Aliases[i], relink.ProjectNickname, name)
			}
		}
	}
}

// hasError reports whether an error finding so far has a path with the prefix.
func (r *run) hasError(prefix string) bool {
	return slices.ContainsFunc(append(r.findings, r.step...), func(f Finding) bool {
		return f.Severity == SeverityError && strings.HasPrefix(f.Path, prefix)
	})
}

// schematics are the project's loaded schematic files.
type schematics struct {
	files []*schematic.File
	used  map[string]bool // symbol names of kidra-prj placed in any sheet
	// complete is false when a sheet couldn't be loaded: unused aliases aren't reported.
	complete bool
}

// loadSchematics loads the sheet hierarchy of every .kicad_pro in the project root
// (root sheet <name>.kicad_sch); nil when there is none. A sheet file that is a symlink
// or not a regular file is an error and never read; one that can't be loaded otherwise
// warns. Either way the sheets that loaded are still checked.
func (r *run) loadSchematics() *schematics {
	projects, err := fs.Glob(r.root, "*.kicad_pro")
	if err != nil || len(projects) == 0 {
		r.deferred = append(r.deferred, Finding{SeverityWarning, ".", CodeNoSchematic,
			"no KiCad project (.kicad_pro) next to .kidra; schematic checks skipped"})
		return nil
	}
	s := &schematics{used: map[string]bool{}, complete: true}
	seen := map[string]bool{}
	for _, project := range projects {
		root := strings.TrimSuffix(project, ".kicad_pro") + ".kicad_sch"
		h, problems := schematic.LoadHierarchyFS(r.root, root)
		for _, problem := range problems {
			s.complete = false
			finding := Finding{SeverityWarning, problem.Path, CodeSchematicUnreadable, problem.Err.Error()}
			if errors.Is(problem.Err, schematic.ErrSheetNotRegular) {
				finding.Severity, finding.Code = SeverityError, CodeSchematicNotRegular
			}
			if problem.From != "" {
				finding.Message += " (sheet in " + problem.From + ")"
			}
			finding.Message += "; this file's checks are skipped"
			r.deferred = append(r.deferred, finding)
		}
		for _, file := range h.Files {
			if !seen[file.Path] {
				seen[file.Path] = true
				s.files = append(s.files, file)
			}
		}
	}
	for _, file := range s.files {
		for _, placed := range file.Symbols {
			if nick, item, ok := strings.Cut(placed.LibID, ":"); ok && nick == relink.ProjectNickname {
				s.used[item] = true
			}
		}
	}
	return s
}

// checkSchematics is check 8: a placed kidra-prj symbol without a project part fails
// (with --staged: its part folder isn't staged); a placed symbol from a member's own
// Kidra library warns; a lib_id from a library that is neither stock nor allowed in
// project.json warns (relink.LibraryWarnings).
func (r *run) checkSchematics() {
	r.step = append(r.step, r.deferred...)
	if r.schematic == nil {
		return
	}
	known := map[string]bool{}
	for _, folder := range r.order {
		known[partfile.SymbolNameFor(folder)] = true
		if state := r.folders[folder]; state.decoded {
			for _, name := range generate.OutputNames(state.part)[1:] {
				known[name] = true
			}
		}
	}
	allowed := map[string]bool{}
	stock := r.opt.StockLibraries
	if stock == nil {
		stock = stockSymbolLibraries
	}
	for _, list := range [][]string{stock, r.allowed} {
		for _, name := range list {
			allowed[name] = true
		}
	}
	kidra := map[string]bool{}
	for name, ok := range r.opt.KidraLibraries {
		kidra[name] = ok
	}
	for _, file := range r.schematic.files {
		for _, placed := range file.Symbols {
			nick, item, _ := strings.Cut(placed.LibID, ":")
			if r.opt.KidraLibraries == nil && nick != relink.ProjectNickname && relink.IsPartID(item) {
				kidra[nick] = true
			}
		}
	}

	for _, file := range r.schematic.files {
		for _, placed := range file.Symbols {
			who := symbolName(placed)
			switch relink.Classify(placed.LibID, kidra) {
			case relink.KindProject:
				_, item, _ := strings.Cut(placed.LibID, ":")
				if known[item] {
					continue
				}
				if r.opt.Staged {
					r.errorf(file.Path, CodePartNotStaged, "%s (%s) has no part folder in the index; stage its folder under %s together with the schematic", who, placed.LibID, partsDir)
				} else {
					r.errorf(file.Path, CodeUnknownProjectPart, "%s (%s) has no project part in %s", who, placed.LibID, partsDir)
				}
			case relink.KindOwn:
				r.warnf(file.Path, CodeOwnLibraryPart, "%s (%s) comes from your own Kidra library; adopt it into the project", who, placed.LibID)
			}
		}
	}
	for _, warning := range relink.LibraryWarnings(r.schematic.files, kidra, allowed) {
		r.warnf(warning.File, CodeLibraryNotAllowed, "%s", warning.Message)
	}
}

func symbolName(placed schematic.Placed) string {
	refs := slices.Clone(placed.References)
	slices.Sort(refs)
	refs = slices.Compact(refs)
	if len(refs) == 0 {
		return "a symbol"
	}
	return "symbol " + strings.Join(refs, ", ")
}

// withoutParts hides part folders from the generator: ReadDir of parts/ leaves them out.
type withoutParts struct {
	fs.FS
	hidden map[string]bool
}

func (w withoutParts) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(w.FS, name)
	if err != nil || name != generate.PartsDir || len(w.hidden) == 0 {
		return entries, err
	}
	return slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return w.hidden[e.Name()] }), nil
}

func (w withoutParts) Stat(name string) (fs.FileInfo, error) { return fs.Stat(w.FS, name) }

func (w withoutParts) ReadFile(name string) ([]byte, error) { return fs.ReadFile(w.FS, name) }
