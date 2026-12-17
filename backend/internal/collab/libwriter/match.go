package libwriter

import (
	"context"
	"slices"
)

// Match finds imported entries in the library after the merge (server): by canonical
// hash, and for footprints by the identities of their 3D models too, never by name, so
// a librarian may rename them in the pull request. An entry still at its recorded name
// with the recorded hash is preferred. Missing lists, per mapping, what wasn't found;
// the pull is then rejected.
//
// In server mode it reads the library branch as the remote has it (see Plan).
func (s *Service) Match(ctx context.Context, entries map[string]Imported) (links map[string]Link, missing map[string][]string, err error) {
	err = s.onLibrary(ctx, func(root string) error {
		links, missing, err = s.match(root, entries)
		return err
	})
	return links, missing, err
}

func (s *Service) match(root string, entries map[string]Imported) (links map[string]Link, missing map[string][]string, err error) {
	ix, err := scan(root, s.config.Resolver)
	if err != nil {
		return nil, nil, err
	}
	links, missing = map[string]Link{}, map[string][]string{}
	for mapping, imported := range entries {
		var link Link
		if imported.Symbol != "" {
			lib, name := splitLink(imported.Symbol)
			if found := ix.symbols[lib]; found != nil && found.Err == nil {
				if e := found.entry(name); e != nil && e.Hash == imported.SymbolHash {
					link.Symbol = imported.Symbol
				}
			}
			if link.Symbol == "" {
				link.Symbol = ix.findSymbol(imported.SymbolHash, lib)
			}
			if link.Symbol == "" {
				missing[mapping] = append(missing[mapping], "symbol "+imported.Symbol)
			}
		}
		if imported.Footprint != "" {
			lib, name := splitLink(imported.Footprint)
			if found := ix.prints[lib]; found != nil && found.Err == nil {
				if e := found.entry(name); e != nil && e.Hash == imported.FootprintHash &&
					slices.Equal(ix.modelIdentities(e.Models), imported.FootprintModels) {
					link.Footprint = imported.Footprint
				}
			}
			if link.Footprint == "" {
				link.Footprint = ix.findFootprint(imported.FootprintHash, imported.FootprintModels, lib)
			}
			if link.Footprint == "" {
				missing[mapping] = append(missing[mapping], "footprint "+imported.Footprint)
			}
		}
		links[mapping] = link
	}
	return links, missing, nil
}
