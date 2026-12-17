package libwriter

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"kidra/internal/collab/writepath"
	"kidra/internal/kicad/fplib"
	"kidra/internal/kicad/sexpr"
	"kidra/internal/kicad/symlib"
)

// StructuralError is a formatted library that changed more than the expected entries;
// it is discarded.
type StructuralError struct {
	Path   string
	Reason string
}

func (e *StructuralError) Error() string {
	return fmt.Sprintf("structural check of %s failed: %s; nothing was written", e.Path, e.Reason)
}

// built is the result of Apply steps 1 to 4: the files to write and the entries.
type built struct {
	targets []writepath.Target
	entries map[string]Imported
	private []PrivateModel
}

// build formats the new entries of a plan made on the library at root and checks the
// result structurally. It writes only temp files.
func (s *Service) build(ctx context.Context, root string, pl *planned) (*built, error) {
	b := &built{entries: map[string]Imported{}}
	tmp, err := os.MkdirTemp("", "kidra-libwriter-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	// Symbols into .kicad_sym files are inserted together, one formatting run per file.
	fileInserts := map[string][]string{} // library name -> mappings, in item order
	var fileOrder []string
	for _, item := range pl.plan.Items {
		p := pl.pulled[item.Mapping]
		decision := pl.plan.Decisions[item.Mapping]
		link := pl.plan.Identical[item.Mapping]
		imported := Imported{Link: link, SymbolHash: p.symbolHash, FootprintHash: p.footprintHash, FootprintModels: p.modelIdentities()}

		if decision.SymbolTarget != "" {
			lib := pl.ix.symbolLibrary(decision.SymbolTarget)
			imported.Symbol = joinLink(lib.Name, decision.SymbolName)
			imported.SymbolWritten = true
			if lib.Kind == kindSymFile {
				if _, seen := fileInserts[lib.Name]; !seen {
					fileOrder = append(fileOrder, lib.Name)
				}
				fileInserts[lib.Name] = append(fileInserts[lib.Name], item.Mapping)
			} else {
				target, err := s.symdirFile(ctx, root, tmp, lib, p, decision)
				if err != nil {
					return nil, err
				}
				b.targets = append(b.targets, target)
			}
		}

		if decision.FootprintTarget != "" {
			lib := pl.ix.footprintLibrary(decision.FootprintTarget)
			imported.Footprint = joinLink(lib.Name, decision.FootprintName)
			imported.FootprintWritten = true
			target, err := s.footprintFile(ctx, root, tmp, lib, p, decision, pl.plan.Models[item.Mapping])
			if err != nil {
				return nil, err
			}
			b.targets = append(b.targets, target)
			for _, c := range pl.copies[item.Mapping] {
				content, err := os.ReadFile(c.from)
				if err != nil {
					return nil, err
				}
				b.targets = append(b.targets, writepath.Target{Path: c.repoPath, New: content})
			}
			b.private = append(b.private, pl.private[item.Mapping]...)
		}
		b.entries[item.Mapping] = imported
	}

	for _, name := range fileOrder {
		target, err := s.symbolFileInsert(ctx, root, tmp, pl.ix.symbols[name], pl, fileInserts[name])
		if err != nil {
			return nil, err
		}
		b.targets = append(b.targets, target)
	}
	return b, nil
}

// symbolText returns the part's symbol renamed to name, with unit sub-symbols renamed
// and properties reduced to Reference and Value (= name): the own part supplies every
// other field through the HTTP library.
func symbolText(p *pulled, name string) (string, error) {
	oldName := sexpr.Arg(p.symbol, 1)
	edits := []sexpr.Edit{{Start: p.symbol.List[1].Start, End: p.symbol.List[1].End, Text: sexpr.Quote(name)}}
	for _, unit := range sexpr.Children(p.symbol, "symbol") {
		unitName := sexpr.Arg(unit, 1)
		if suffix, ok := strings.CutPrefix(unitName, oldName+"_"); ok {
			edits = append(edits, sexpr.Edit{Start: unit.List[1].Start, End: unit.List[1].End, Text: sexpr.Quote(name + "_" + suffix)})
		}
	}
	for _, property := range sexpr.Children(p.symbol, "property") {
		switch sexpr.Arg(property, 1) {
		case "Reference":
		case "Value":
			if len(property.List) > 2 && !property.List[2].IsList {
				edits = append(edits, sexpr.Edit{Start: property.List[2].Start, End: property.List[2].End, Text: sexpr.Quote(name)})
			}
		default:
			edits = append(edits, sexpr.Edit{Start: property.Start, End: property.End})
		}
	}
	edited, err := sexpr.ApplyEdits(p.symbolSrc, edits)
	if err != nil {
		return "", err
	}
	root, err := sexpr.ParseOne(edited)
	if err != nil {
		return "", err
	}
	for _, symbol := range sexpr.Children(root, "symbol") {
		if sexpr.Arg(symbol, 1) == name {
			return string(edited[symbol.Start:symbol.End]), nil
		}
	}
	return "", fmt.Errorf("renamed symbol %q not found", name)
}

// symbolFileInsert appends the symbols to a temp copy of a .kicad_sym library, formats
// it with `kicad-cli sym upgrade --force` and checks that only the new symbols changed.
func (s *Service) symbolFileInsert(ctx context.Context, root, tmp string, lib *library, pl *planned, mappings []string) (writepath.Target, error) {
	original, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(lib.Path)))
	if err != nil {
		return writepath.Target{}, err
	}
	libRoot, err := sexpr.ParseOne(original)
	if err != nil {
		return writepath.Target{}, err
	}
	expected := map[string]string{}
	var insert strings.Builder
	for _, mapping := range mappings {
		p, decision := pl.pulled[mapping], pl.plan.Decisions[mapping]
		text, err := symbolText(p, decision.SymbolName)
		if err != nil {
			return writepath.Target{}, err
		}
		insert.WriteString("\n" + text)
		expected[decision.SymbolName] = p.symbolHash
	}
	insert.WriteString("\n")
	content, err := sexpr.ApplyEdits(original, []sexpr.Edit{{Start: libRoot.End - 1, End: libRoot.End - 1, Text: insert.String()}})
	if err != nil {
		return writepath.Target{}, err
	}
	file := filepath.Join(tmp, "insert-"+lib.Name+".kicad_sym")
	if err := os.WriteFile(file, content, 0o644); err != nil {
		return writepath.Target{}, err
	}
	if err := s.upgrade(ctx, "sym", file); err != nil {
		return writepath.Target{}, err
	}
	formatted, err := os.ReadFile(file)
	if err != nil {
		return writepath.Target{}, err
	}
	formatted = s.hook(lib.Path, formatted)
	if err := checkSymbolLibrary(lib.Path, original, formatted, expected); err != nil {
		return writepath.Target{}, err
	}
	return writepath.Target{Path: lib.Path, New: formatted}, nil
}

// symdirFile writes the symbol as the one file of a temp .kicad_symdir, formats that
// folder and returns the new (or replaced) file of the target folder.
func (s *Service) symdirFile(ctx context.Context, root, tmp string, lib *library, p *pulled, decision Decision) (writepath.Target, error) {
	text, err := symbolText(p, decision.SymbolName)
	if err != nil {
		return writepath.Target{}, err
	}
	dir := filepath.Join(tmp, "symdir-"+p.item.Mapping, lib.Name+".kicad_symdir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return writepath.Target{}, err
	}
	content := "(kicad_symbol_lib\n\t(version " + SymbolLibVersion + ")\n\t(generator \"kidra\")\n" + text + "\n)\n"
	if err := os.WriteFile(filepath.Join(dir, decision.SymbolName+".kicad_sym"), []byte(content), 0o644); err != nil {
		return writepath.Target{}, err
	}
	if err := s.upgrade(ctx, "sym", dir); err != nil {
		return writepath.Target{}, err
	}
	fileName, formatted, err := onlyFile(dir, ".kicad_sym")
	if err != nil {
		return writepath.Target{}, err
	}
	targetPath := path.Join(lib.Path, fileName)
	if decision.ReplaceSymbol {
		targetPath = lib.entry(decision.SymbolName).File
	} else if err := mustNotExist(root, targetPath); err != nil {
		return writepath.Target{}, err
	}
	formatted = s.hook(targetPath, formatted)
	parsed, err := symlib.Parse(fileName, formatted)
	if err != nil {
		return writepath.Target{}, &StructuralError{Path: targetPath, Reason: err.Error()}
	}
	if len(parsed.Symbols) != 1 || parsed.Symbols[0].Name != decision.SymbolName || parsed.Symbols[0].CanonicalHash != p.symbolHash {
		return writepath.Target{}, &StructuralError{Path: targetPath, Reason: "the file doesn't hold exactly the imported symbol"}
	}
	return writepath.Target{Path: targetPath, New: formatted}, nil
}

// footprintFile renames the footprint, rewrites its model paths, formats it in a temp
// .pretty with `kicad-cli fp upgrade --force` and returns the new (or replaced) file.
func (s *Service) footprintFile(ctx context.Context, root, tmp string, lib *library, p *pulled, decision Decision, models []ModelPlan) (writepath.Target, error) {
	name := decision.FootprintName
	edits := []sexpr.Edit{{Start: p.footprintRoot.List[1].Start, End: p.footprintRoot.List[1].End, Text: sexpr.Quote(name)}}
	if len(models) != len(p.models) {
		return writepath.Target{}, fmt.Errorf("%s: model plan doesn't match the footprint", p.item.Mapping)
	}
	var wantModels []string
	for i, m := range p.models {
		edits = append(edits, sexpr.Edit{Start: m.node.List[1].Start, End: m.node.List[1].End, Text: sexpr.Quote(models[i].Path)})
		wantModels = append(wantModels, models[i].Path)
	}
	content, err := sexpr.ApplyEdits(p.item.Footprint, edits)
	if err != nil {
		return writepath.Target{}, err
	}
	dir := filepath.Join(tmp, "pretty-"+p.item.Mapping, lib.Name+".pretty")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return writepath.Target{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, name+".kicad_mod"), content, 0o644); err != nil {
		return writepath.Target{}, err
	}
	if err := s.upgrade(ctx, "fp", dir); err != nil {
		return writepath.Target{}, err
	}
	fileName, formatted, err := onlyFile(dir, ".kicad_mod")
	if err != nil {
		return writepath.Target{}, err
	}
	targetPath := path.Join(lib.Path, fileName)
	if decision.ReplaceFootprint {
		targetPath = lib.entry(name).File
	} else if err := mustNotExist(root, targetPath); err != nil {
		return writepath.Target{}, err
	}
	formatted = s.hook(targetPath, formatted)
	footprint, err := fplib.ParseFootprint(fileName, formatted)
	if err != nil {
		return writepath.Target{}, &StructuralError{Path: targetPath, Reason: err.Error()}
	}
	fpRoot, _ := sexpr.ParseOne(formatted)
	if footprint.FileStem != name || footprint.CanonicalHash != p.footprintHash || !slices.Equal(modelPaths(fpRoot), wantModels) {
		return writepath.Target{}, &StructuralError{Path: targetPath, Reason: "the file doesn't hold exactly the imported footprint"}
	}
	return writepath.Target{Path: targetPath, New: formatted}, nil
}

func (s *Service) hook(repoPath string, data []byte) []byte {
	if s.afterFormat == nil {
		return data
	}
	return s.afterFormat(repoPath, data)
}

// onlyFile returns the one file with the suffix in dir.
func onlyFile(dir, suffix string) (string, []byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), suffix) {
			names = append(names, e.Name())
		}
	}
	if len(names) != 1 {
		return "", nil, fmt.Errorf("kicad-cli left %d %s files in %s, want 1", len(names), suffix, filepath.Base(dir))
	}
	content, err := os.ReadFile(filepath.Join(dir, names[0]))
	return names[0], content, err
}

// mustNotExist refuses to overwrite a file the name check let through (a file whose
// name differs from its entry's name).
func mustNotExist(root, repoPath string) error {
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(repoPath))); err == nil {
		return fmt.Errorf("%s already exists", repoPath)
	}
	return nil
}

// checkSymbolLibrary is the structural check of a .kicad_sym after an insert: every
// original symbol is still there with the same canonical hash, and the only new
// symbols are the expected ones, with the expected hashes.
func checkSymbolLibrary(libPath string, original, formatted []byte, expected map[string]string) error {
	fail := func(format string, args ...any) error {
		return &StructuralError{Path: libPath, Reason: fmt.Sprintf(format, args...)}
	}
	before, err := symlib.Parse(path.Base(libPath), original)
	if err != nil {
		return fail("original: %v", err)
	}
	after, err := symlib.Parse(path.Base(libPath), formatted)
	if err != nil {
		return fail("result: %v", err)
	}
	afterHashes := map[string]string{}
	for _, symbol := range after.Symbols {
		if _, dup := afterHashes[symbol.Name]; dup {
			return fail("symbol %q twice", symbol.Name)
		}
		afterHashes[symbol.Name] = symbol.CanonicalHash
	}
	for _, symbol := range before.Symbols {
		hash, ok := afterHashes[symbol.Name]
		if !ok {
			return fail("symbol %q is gone", symbol.Name)
		}
		if hash != symbol.CanonicalHash {
			return fail("symbol %q changed", symbol.Name)
		}
		delete(afterHashes, symbol.Name)
	}
	for name, hash := range afterHashes {
		want, ok := expected[name]
		if !ok {
			return fail("unexpected new symbol %q", name)
		}
		if hash != want {
			return fail("new symbol %q differs from the project symbol", name)
		}
	}
	if len(afterHashes) != len(expected) {
		return fail("%d new symbols, want %d", len(afterHashes), len(expected))
	}
	return nil
}
