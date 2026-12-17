package libwriter

import (
	"fmt"
	"path"

	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
	"kidra/internal/library/modelsource"
)

// pulled is an item with its parsed symbol and footprint.
type pulled struct {
	item       Item
	symbolSrc  []byte
	symbolRoot *sexpr.Node // (kicad_symbol_lib …)
	symbol     *sexpr.Node // the part's symbol
	symbolHash string

	footprintRoot *sexpr.Node // nil without a footprint
	footprintHash string
	models        []pulledModel
}

// pulledModel is one (model …) of the pulled footprint with its files[] entry.
type pulledModel struct {
	node     *sexpr.Node // the (model "path" …) list
	path     string
	source   string
	file     *FileRef // nil for a stock model without an entry
	identity string   // stock source, or sha256:<hash>
}

func (p *pulled) modelIdentities() []string {
	ids := make([]string, len(p.models))
	for i, m := range p.models {
		ids[i] = m.identity
	}
	return ids
}

// prepare parses an item and matches its footprint's models to files[] entries by
// normalised source path (falling back to the file name, for a pushing member whose
// KIDRA_3DMODEL_DIR differs).
func prepare(item Item, resolver modelsource.Resolver) (*pulled, error) {
	p := &pulled{item: item, symbolSrc: item.Symbol}
	root, err := sexpr.ParseOne(item.Symbol)
	if err != nil || sexpr.Head(root) != "kicad_symbol_lib" {
		return nil, fmt.Errorf("%s: %s is not a symbol library: %v", item.Mapping, partfile.SymbolFileName, err)
	}
	p.symbolRoot = root
	symbols := sexpr.Children(root, "symbol")
	for _, symbol := range symbols {
		if sexpr.Arg(symbol, 1) == item.ProjectPart.SymbolName {
			p.symbol = symbol
		}
	}
	if p.symbol == nil && len(symbols) == 1 {
		p.symbol = symbols[0]
	}
	if p.symbol == nil {
		return nil, fmt.Errorf("%s: %s has no symbol %q", item.Mapping, partfile.SymbolFileName, item.ProjectPart.SymbolName)
	}
	if len(sexpr.Children(p.symbol, "extends")) > 0 {
		return nil, fmt.Errorf("%s: the project symbol is derived; part folders hold flattened symbols", item.Mapping)
	}
	form, err := canon.LibrarySymbol(root, sexpr.Arg(p.symbol, 1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", item.Mapping, err)
	}
	p.symbolHash = form.Hash

	if len(item.Footprint) == 0 {
		return p, nil
	}
	fpRoot, err := sexpr.ParseOne(item.Footprint)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", item.Mapping, partfile.FootprintFileName, err)
	}
	fpForm, err := canon.FootprintNode(fpRoot)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", item.Mapping, partfile.FootprintFileName, err)
	}
	p.footprintRoot, p.footprintHash = fpRoot, fpForm.Hash

	used := make([]bool, len(item.Files))
	for _, model := range sexpr.Children(fpRoot, "model") {
		modelPath := sexpr.Arg(model, 1)
		source, err := resolver.Parse(modelPath)
		if err != nil {
			return nil, fmt.Errorf("%s: model %q: %w", item.Mapping, modelPath, err)
		}
		m := pulledModel{node: model, path: modelPath, source: source.Source}
		index := -1
		for pass := 0; pass < 2 && index < 0; pass++ {
			for i, file := range item.Files {
				if used[i] || file.Role != partfile.Role3DModel {
					continue
				}
				if (pass == 0 && file.Source == source.Source) ||
					(pass == 1 && path.Base(file.Source) == path.Base(source.Source)) {
					index = i
					break
				}
			}
		}
		switch {
		case index >= 0:
			used[index] = true
			m.file = &item.Files[index]
			m.source = m.file.Source
			if m.file.IsStockModel() {
				m.identity = m.file.Source
			} else {
				if m.file.Hash == "" {
					return nil, fmt.Errorf("%s: model %q: files[] entry without hash", item.Mapping, modelPath)
				}
				m.identity = "sha256:" + m.file.Hash
			}
		case source.Kind == modelsource.KindKicadStock:
			m.identity = source.Source
		default:
			return nil, fmt.Errorf("%s: model %q matches no files[] entry", item.Mapping, modelPath)
		}
		p.models = append(p.models, m)
	}
	return p, nil
}
