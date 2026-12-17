package libwriter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
	"kidra/internal/library/modelsource"
)

// planned is a plan with what building it needs.
type planned struct {
	plan   Plan
	ix     *index
	pulled map[string]*pulled
	// copies: mapping -> model files to write into the repository.
	copies map[string][]modelCopy
	// private: mapping -> models that became private models.
	private map[string][]PrivateModel
}

// modelCopy is one model file to copy into the library repository.
type modelCopy struct {
	repoPath string
	from     string // local file
}

// Plan computes the pull dialog's data on the library as it is now. It writes nothing.
//
// In server mode it plans on the library branch as the remote has it (Config.Branch,
// fetched into a temporary worktree), never on whatever the mirror has checked out.
func (s *Service) Plan(ctx context.Context, items []Item) (Plan, error) {
	var result *planned
	err := s.onLibrary(ctx, func(root string) error {
		var err error
		result, err = s.plan(ctx, root, items, nil)
		return err
	})
	if err != nil {
		return Plan{}, err
	}
	return result.plan, nil
}

// plan computes a plan on the library at root. With decisions (the dialog's choices),
// they are checked instead of computed; a decision that doesn't hold is a problem.
func (s *Service) plan(ctx context.Context, root string, items []Item, decisions map[string]Decision) (*planned, error) {
	ix, err := scan(root, s.config.Resolver)
	if err != nil {
		return nil, err
	}
	result := &planned{
		plan: Plan{
			Items:     items,
			Identical: map[string]Link{},
			Decisions: map[string]Decision{},
			Refused:   map[string]string{},
			Problems:  map[string][]string{},
			Models:    map[string][]ModelPlan{},
		},
		ix:      ix,
		pulled:  map[string]*pulled{},
		copies:  map[string][]modelCopy{},
		private: map[string][]PrivateModel{},
	}
	if out, err := s.git(ctx, root, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		result.plan.Base = out
	}

	claimedNames := map[string]bool{}  // "<library path>\x00<lower name>" claimed by an earlier item
	claimedFiles := map[string]claim{} // lower-case model repo path -> file planned
	confirm := map[string]bool{}
	running := !s.config.Server && s.config.KiCadRunning != nil && s.config.KiCadRunning(ctx)

	for _, item := range items {
		if item.Mapping == "" {
			return nil, errors.New("libwriter: item without mapping")
		}
		if _, dup := result.pulled[item.Mapping]; dup {
			return nil, fmt.Errorf("libwriter: mapping %s given twice", item.Mapping)
		}
		p, err := prepare(item, s.config.Resolver)
		if err != nil {
			return nil, err
		}
		result.pulled[item.Mapping] = p

		given, hasGiven := decisions[item.Mapping]
		var decision Decision
		var link Link
		var problems []string
		problem := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

		// Symbol.
		identical := ix.findSymbol(p.symbolHash, item.DefaultSymbolLibrary)
		switch {
		case hasGiven && given.SymbolTarget == "":
			if identical == "" {
				problem("no identical symbol in the library to link")
			}
			link.Symbol = identical
		case hasGiven:
			decision.SymbolTarget, decision.SymbolName, decision.ReplaceSymbol = given.SymbolTarget, given.SymbolName, given.ReplaceSymbol
		case identical != "":
			link.Symbol = identical
		default:
			decision.SymbolTarget, decision.SymbolName, decision.ReplaceSymbol = s.proposeSymbol(ctx, ix, item, result.plan.Refused)
		}
		if decision.SymbolTarget != "" {
			lib := ix.symbolLibrary(decision.SymbolTarget)
			if s.checkTarget(ctx, root, lib, decision.SymbolTarget, "symbol", result.plan.Refused, problem) {
				s.checkEntry(lib, decision.SymbolName, decision.ReplaceSymbol, item.Existing, true, claimedNames, problem)
				if running && decision.SymbolTarget != ImportLibrary {
					confirm[lib.Path] = true
				}
			}
		}

		// Footprint.
		if p.footprintRoot != nil {
			identical := ix.findFootprint(p.footprintHash, p.modelIdentities(), item.DefaultFootprintLibrary)
			switch {
			case hasGiven && given.FootprintTarget == "":
				if identical == "" {
					problem("no identical footprint (with the same 3D models) in the library to link")
				}
				link.Footprint = identical
			case hasGiven:
				decision.FootprintTarget, decision.FootprintName, decision.ReplaceFootprint = given.FootprintTarget, given.FootprintName, given.ReplaceFootprint
			case identical != "":
				link.Footprint = identical
			default:
				decision.FootprintTarget, decision.FootprintName, decision.ReplaceFootprint = s.proposeFootprint(ix, item)
			}
			if decision.FootprintTarget != "" {
				lib := ix.footprintLibrary(decision.FootprintTarget)
				if s.checkTarget(ctx, root, lib, decision.FootprintTarget, "footprint", result.plan.Refused, problem) {
					s.checkEntry(lib, decision.FootprintName, decision.ReplaceFootprint, item.Existing, false, claimedNames, problem)
					if running && decision.FootprintTarget != ImportLibrary {
						confirm[lib.Path] = true
					}
					models, copies, private, err := s.placeModels(ix, lib, p, claimedFiles)
					if err != nil {
						problem("%v", err)
					}
					result.plan.Models[item.Mapping] = models
					result.copies[item.Mapping] = copies
					result.private[item.Mapping] = private
				}
			}
		}

		result.plan.Identical[item.Mapping] = link
		result.plan.Decisions[item.Mapping] = decision
		if len(problems) > 0 {
			result.plan.Problems[item.Mapping] = problems
		}
	}
	result.plan.SymbolLibraries = sortedNames(ix.symbols)
	result.plan.FootprintLibraries = sortedNames(ix.prints)
	for libPath := range confirm {
		result.plan.ConfirmUnsaved = append(result.plan.ConfirmUnsaved, libPath)
	}
	sort.Strings(result.plan.ConfirmUnsaved)
	return result, nil
}

// proposeSymbol picks target, name and replace for a symbol that isn't in the library.
func (s *Service) proposeSymbol(ctx context.Context, ix *index, item Item, refused map[string]string) (target, name string, replace bool) {
	if lib := ix.symbols[ImportLibrary]; item.Existing != nil && lib != nil && lib.Err == nil {
		if _, entryName := splitLink(item.Existing.Symbol); replaceRefusal(lib, entryName, item.Existing, true) == "" {
			return ImportLibrary, entryName, true
		}
	}
	target = ImportLibrary
	if lib := ix.symbols[item.DefaultSymbolLibrary]; item.DefaultSymbolLibrary != "" && lib != nil && lib.Err == nil {
		target = item.DefaultSymbolLibrary
		if reason := s.symbolRefusal(ctx, ix.root, lib); reason != "" {
			refused[lib.Path] = reason
			target = ImportLibrary
		}
	}
	name = SuggestedSymbolName(item.ProjectPart)
	if item.Existing != nil {
		name = freeName(ix.symbolLibrary(target), name)
	}
	return target, name, false
}

// proposeFootprint is proposeSymbol for the footprint; .pretty targets have no version
// or order check, since only the new file is written.
func (s *Service) proposeFootprint(ix *index, item Item) (target, name string, replace bool) {
	if lib := ix.prints[ImportLibrary]; item.Existing != nil && lib != nil && lib.Err == nil {
		if _, entryName := splitLink(item.Existing.Footprint); replaceRefusal(lib, entryName, item.Existing, false) == "" {
			return ImportLibrary, entryName, true
		}
	}
	target = ImportLibrary
	if lib := ix.prints[item.DefaultFootprintLibrary]; item.DefaultFootprintLibrary != "" && lib != nil && lib.Err == nil {
		target = item.DefaultFootprintLibrary
	}
	name = SuggestedFootprintName(item.ProjectPart)
	if item.Existing != nil {
		name = freeName(ix.footprintLibrary(target), name)
	}
	return target, name, false
}

// freeName returns name, or name_2, name_3 … when it is taken: a pull whose earlier
// import can't be replaced in place adds the entry under a new name.
func freeName(lib *library, name string) string {
	if lib == nil || !lib.takenName(name) {
		return name
	}
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s_%d", name, n)
		if !lib.takenName(candidate) {
			return candidate
		}
	}
}

// symbolRefusal returns why a symbol library can't take an insert: version and order of
// a .kicad_sym; a .kicad_symdir is checked per file it would touch, and Kidra only
// writes new files there.
func (s *Service) symbolRefusal(ctx context.Context, root string, lib *library) string {
	if lib.Kind != kindSymFile || !lib.Exists {
		return ""
	}
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(lib.Path)))
	if err != nil {
		return "unreadable: " + err.Error()
	}
	reason, err := s.checkSymbolFile(ctx, content)
	if err != nil {
		return "can't be checked: " + err.Error()
	}
	return reason
}

// checkTarget checks a chosen target library; false stops further checks of it.
func (s *Service) checkTarget(ctx context.Context, root string, lib *library, name, kind string, refused map[string]string, problem func(string, ...any)) bool {
	if lib == nil {
		problem("no %s library %q", kind, name)
		return false
	}
	if lib.Err != nil {
		problem("%s library %s is unreadable: %v", kind, name, lib.Err)
		return false
	}
	if kind == "symbol" {
		if reason := s.symbolRefusal(ctx, root, lib); reason != "" {
			refused[lib.Path] = reason
			problem("%s: %s", lib.Path, reason)
			return false
		}
	}
	return true
}

// checkEntry checks the name of a new entry, or the conditions of a replacement.
func (s *Service) checkEntry(lib *library, name string, replace bool, existing *Existing, symbol bool, claimed map[string]bool, problem func(string, ...any)) {
	key := lib.Path + "\x00" + strings.ToLower(name)
	if claimed[key] {
		problem("name %q is already used by another part of this pull in %s", name, lib.Name)
		return
	}
	claimed[key] = true
	if name == "" || CleanName(name) != name {
		problem("invalid name %q", name)
		return
	}
	if replace {
		if reason := replaceRefusal(lib, name, existing, symbol); reason != "" {
			problem("can't replace %s:%s in place: %s", lib.Name, name, reason)
		}
		return
	}
	if lib.takenName(name) {
		problem("name %q is taken in %s (names are compared ignoring case)", name, lib.Name)
	}
}

// replaceRefusal checks the three conditions of a replacement in place.
func replaceRefusal(lib *library, name string, existing *Existing, symbol bool) string {
	if existing == nil {
		return "the part was never imported"
	}
	link, shared, hash := existing.Footprint, existing.FootprintShared, existing.FootprintHash
	if symbol {
		link, shared, hash = existing.Symbol, existing.SymbolShared, existing.SymbolHash
	}
	switch {
	case lib.Name != ImportLibrary:
		return "only entries of the import library are replaced"
	case link != joinLink(lib.Name, name):
		return "it is not the entry the own part uses"
	case shared:
		return "another own part uses it"
	}
	entry := lib.entry(name)
	if entry == nil || hash == "" || entry.Hash != hash {
		return "it was changed since Kidra wrote it"
	}
	for _, other := range lib.Entries {
		if other.Name != entry.Name && other.File == entry.File {
			return "its file holds other entries too"
		}
	}
	return ""
}

// placeModels decides where the models of a new footprint go: stock keeps its path; a
// redistributable file is copied into the target library's model folder (never
// overwriting a different file); a not redistributable or missing file becomes a
// private model.
func (s *Service) placeModels(ix *index, lib *library, p *pulled, claimed map[string]claim) ([]ModelPlan, []modelCopy, []PrivateModel, error) {
	var plans []ModelPlan
	var copies []modelCopy
	var private []PrivateModel
	prefix := ""
	for _, m := range p.models {
		if m.file == nil || m.file.IsStockModel() {
			plans = append(plans, ModelPlan{Source: m.source, Action: ModelStock, Path: m.path})
			continue
		}
		file := m.file
		ext := strings.ToLower(file.Ext)
		if ext == "" {
			ext = dataform.SourceExt(file.Source)
		}
		if !partfile.AllowedExtension(partfile.Role3DModel, ext) ||
			(strings.HasPrefix(file.Source, partfile.SourceLibrary) && partfile.ModelFileExt(file.Source) == "") {
			return plans, copies, private, fmt.Errorf("model %s: not a 3D model file (step, stp, wrl)", file.Source)
		}
		redistributable := file.Redistributable != nil && *file.Redistributable
		if !redistributable || file.Path == "" {
			plans = append(plans, ModelPlan{Source: m.source, Action: ModelPrivate,
				Path: "${" + modelsource.PrivateVariable + "}/" + file.Hash + "." + ext, Missing: file.Path == ""})
			private = append(private, PrivateModel{Hash: file.Hash, Ext: ext, Path: file.Path})
			continue
		}
		sum, err := fileSHA256(file.Path)
		if err != nil {
			return plans, copies, private, fmt.Errorf("model %s: %w", file.Source, err)
		}
		if sum != file.Hash {
			return plans, copies, private, fmt.Errorf("model %s: the file's content doesn't match its hash", file.Source)
		}
		if prefix == "" {
			prefix = modelFolder(ix, lib)
		}
		// The copy is named <cleaned stem>.<ext>, ext from the allowlist, so a source
		// can't make Kidra write, say, .gitattributes.
		base := path.Base(strings.TrimPrefix(strings.TrimPrefix(file.Source, partfile.SourceLibrary), partfile.SourcePrivate))
		stem := CleanName(strings.TrimSuffix(base, path.Ext(base)))
		if stem == "" {
			stem = file.Hash[:12]
		}
		placed := false
		for _, candidate := range []string{stem + "." + ext, stem + "_" + file.Hash[:8] + "." + ext} {
			source, err := ix.resolver.Parse(prefix + "/" + candidate)
			if err != nil || source.Kind != modelsource.KindLibrary {
				return plans, copies, private, fmt.Errorf("model folder %q is not inside the library repository", prefix)
			}
			actual, existing, err := ix.existingModel(source.Path, claimed)
			if err != nil {
				return plans, copies, private, err
			}
			switch existing {
			case "":
				claimed[strings.ToLower(source.Path)] = claim{path: source.Path, hash: file.Hash}
				copies = append(copies, modelCopy{repoPath: source.Path, from: file.Path})
				plans = append(plans, ModelPlan{Source: m.source, Action: ModelCopy, Path: prefix + "/" + candidate, RepoPath: source.Path})
				placed = true
			case file.Hash: // the same content, maybe under another case: use that file
				plans = append(plans, ModelPlan{Source: m.source, Action: ModelReuse, Path: prefix + "/" + path.Base(actual), RepoPath: actual})
				placed = true
			}
			if placed {
				break
			}
		}
		if !placed {
			return plans, copies, private, fmt.Errorf("model %s: both %s.%s and its _<hash8> name hold other files", file.Source, stem, ext)
		}
	}
	return plans, copies, private, nil
}

// modelFolder returns the model folder a footprint library uses: the most common folder
// of its footprints' model paths, counting only paths inside the library repository
// (${KIDRA_3DMODEL_DIR}, ${KICAD_USER_3DMODEL_DIR}, relative paths …), never a stock
// variable; ${KIDRA_3DMODEL_DIR} when there is none. Ties go to the smaller text.
func modelFolder(ix *index, lib *library) string {
	counts := map[string]int{}
	for _, e := range lib.Entries {
		for _, modelPath := range e.Models {
			source, err := ix.resolver.Parse(modelPath)
			if err != nil || source.Kind != modelsource.KindLibrary {
				continue
			}
			dir := path.Dir(strings.ReplaceAll(strings.TrimSpace(modelPath), `\`, "/"))
			if dir == "." || dir == "" {
				continue
			}
			counts[dir]++
		}
	}
	best, bestCount := "${KIDRA_3DMODEL_DIR}", 0
	for dir, count := range counts {
		if count > bestCount || (count == bestCount && dir < best) {
			best, bestCount = dir, count
		}
	}
	return best
}

// claim is a model file an earlier model of the same plan writes.
type claim struct {
	path, hash string
}

// existingModel looks for a model file at repoPath, comparing the file name ignoring
// case (a .pretty or model folder on Windows or macOS can't hold two names that differ
// only in case): first among the files this plan writes, then in the folder. It returns
// the file's actual path and content hash, or "" when there is none.
func (ix *index) existingModel(repoPath string, claimed map[string]claim) (string, string, error) {
	if c, ok := claimed[strings.ToLower(repoPath)]; ok {
		return c.path, c.hash, nil
	}
	dir := path.Dir(repoPath)
	entries, err := os.ReadDir(filepath.Join(ix.root, filepath.FromSlash(dir)))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	for _, e := range entries {
		if !strings.EqualFold(e.Name(), path.Base(repoPath)) {
			continue
		}
		actual := path.Join(dir, e.Name())
		if e.IsDir() {
			return actual, "folder", nil // never equal to a content hash
		}
		sum, err := fileSHA256(filepath.Join(ix.root, filepath.FromSlash(actual)))
		if err != nil {
			return "", "", err
		}
		return actual, sum, nil
	}
	return "", "", nil
}
