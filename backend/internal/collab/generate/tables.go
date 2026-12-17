package generate

import "kidra/internal/kicad/libtable"

// LibraryEntries returns the project library table entries kidra project init adds: the
// symbol library kidra-prj to sym-lib-table and the footprint library kidra-prj-fp to
// fp-lib-table (libtable.Ensure adds them, keeping the rest of each file).
func LibraryEntries() map[libtable.Kind]libtable.Entry {
	return map[libtable.Kind]libtable.Entry{
		libtable.Symbol: {Name: SymbolLibrary, Type: "KiCad",
			URI: "${KIPRJMOD}/.kidra/" + KiCadDir + "/" + SymbolDir},
		libtable.Footprint: {Name: FootprintLibrary, Type: "KiCad",
			URI: "${KIPRJMOD}/.kidra/" + KiCadDir + "/" + FootprintDir},
	}
}
