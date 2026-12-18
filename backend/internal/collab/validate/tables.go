package validate

import (
	"errors"
	"fmt"
	"io/fs"

	"kidra/internal/collab/generate"
	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/libtable"
)

// Codes of the library table check (part of check 8).
const (
	CodeLibraryTableMissing = "library-table-missing"
	CodeLibraryTableInvalid = "library-table-invalid"
	CodeLibraryTableEntry   = "library-table-entry"
)

// maxLibraryTable bounds the size of a library table validate reads.
const maxLibraryTable = 4 << 20

// checkTables checks the project's sym-lib-table and fp-lib-table: the kidra-prj and
// kidra-prj-fp entries must be exactly what kidra project init writes
// (generate.LibraryEntries), else KiCad would load libraries validate never compared. A
// missing table or entry warns; a wrong entry, a table that isn't a regular file or
// can't be read as a table fails.
func (r *run) checkTables() {
	for _, kind := range []libtable.Kind{libtable.Symbol, libtable.Footprint} {
		want := generate.LibraryEntries()[kind]
		name := kind.FileName()
		data, err := partfile.ReadRegularFS(r.root, name, maxLibraryTable)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			r.warnf(name, CodeLibraryTableMissing, "missing; kidra project init adds the %s library", want.Name)
			continue
		case errors.Is(err, partfile.ErrNotRegular):
			r.errorf(name, CodeLibraryTableInvalid, "not a regular file (a symlink, folder or device); not followed")
			continue
		case err != nil:
			r.errorf(name, CodeLibraryTableInvalid, "%v", err)
			continue
		}
		table, err := libtable.Parse(data)
		if err != nil || table.Kind != kind {
			// The parser's message may quote the file; it isn't repeated.
			r.errorf(name, CodeLibraryTableInvalid, "not a readable KiCad %s", name)
			continue
		}
		var found []libtable.Entry
		for _, entry := range table.Entries {
			if entry.Name == want.Name {
				found = append(found, entry)
			}
		}
		switch {
		case len(found) == 0:
			r.warnf(name, CodeLibraryTableMissing, "no %s library; kidra project init adds it", want.Name)
		case len(found) > 1:
			r.errorf(name, CodeLibraryTableEntry, "the library %s is listed %d times", want.Name, len(found))
		case found[0].URI != want.URI || found[0].Type != want.Type || found[0].Disabled:
			r.errorf(name, CodeLibraryTableEntry, "%s", fmt.Sprintf("the library %s must be (type %q) (uri %q), enabled; it is (type %q) (uri %q)%s",
				want.Name, want.Type, want.URI, found[0].Type, found[0].URI, disabled(found[0])))
		}
	}
}

func disabled(entry libtable.Entry) string {
	if entry.Disabled {
		return ", disabled"
	}
	return ""
}
