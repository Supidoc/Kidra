package dataform

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"

	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/canon"
	"kidra/internal/parts"
)

// FootprintLibrary is the nickname of the generated project footprint library; a part's
// Footprint field is "<FootprintLibrary>:<symbolName>".
const FootprintLibrary = "kidra-prj-fp"

// FilesDir is the project folder of files referenced by hash:
// .kidra/files/<visibility>/<sha256>.<ext>.
const FilesDir = ".kidra/files"

// SymbolError and FootprintError wrap a failure to read or canonicalise the part
// folder's symbol or footprint.
type (
	SymbolError    struct{ Err error }
	FootprintError struct{ Err error }
)

func (e *SymbolError) Error() string    { return partfile.SymbolFileName + ": " + e.Err.Error() }
func (e *SymbolError) Unwrap() error    { return e.Err }
func (e *FootprintError) Error() string { return partfile.FootprintFileName + ": " + e.Err.Error() }
func (e *FootprintError) Unwrap() error { return e.Err }

// FromPartFolder reads a part folder (partfile.Read) and returns its data form: kidra
// and files from part.json, and the canonical hashes of symbol.kicad_sym and
// footprint.kicad_mod. A missing or blank footprint file gives an empty footprint hash.
// It doesn't compare the stored hashes; Validate does.
func FromPartFolder(dir string) (DataForm, error) {
	part, err := partfile.Read(dir)
	if err != nil {
		return DataForm{}, err
	}
	return FromPart(part, dir)
}

// FromPart is FromPartFolder for an already read part.json.
func FromPart(p partfile.Part, dir string) (DataForm, error) {
	return fromPart(p, osReader(dir))
}

// FromPartFS is FromPart for a part folder in a file system; dir is its slash path in
// fsys.
func FromPartFS(p partfile.Part, fsys fs.FS, dir string) (DataForm, error) {
	return fromPart(p, fsReader(fsys, dir))
}

// reader reads a file of a part folder (partfile.ReadRegular or ReadRegularFS).
type reader func(name string, limit int64) ([]byte, error)

func osReader(dir string) reader {
	return func(name string, limit int64) ([]byte, error) {
		return partfile.ReadRegular(filepath.Join(dir, name), limit)
	}
}

func fsReader(fsys fs.FS, dir string) reader {
	return func(name string, limit int64) ([]byte, error) {
		return partfile.ReadRegularFS(fsys, path.Join(dir, name), limit)
	}
}

func fromPart(p partfile.Part, read reader) (DataForm, error) {
	form := DataForm{V: Version, Kidra: p.Kidra}
	for _, file := range p.Files {
		form.Files = append(form.Files, FileRefOf(file))
	}

	symbol, err := read(partfile.SymbolFileName, partfile.MaxSymbolSize)
	if err != nil {
		return DataForm{}, &SymbolError{err}
	}
	symbolForm, err := canon.Symbol(symbol, p.SymbolName)
	if err != nil {
		return DataForm{}, &SymbolError{err}
	}
	form.Symbol = symbolForm.Hash

	footprint, err := read(partfile.FootprintFileName, partfile.MaxFootprintSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return DataForm{}, &FootprintError{err}
	case len(bytes.TrimSpace(footprint)) > 0:
		footprintForm, err := canon.Footprint(footprint)
		if err != nil {
			return DataForm{}, &FootprintError{err}
		}
		form.Footprint = footprintForm.Hash
	}
	return form, nil
}

// Read reads a part folder and runs every check: partfile's (Read), then Validate's.
// An unknown format returns partfile.ErrUnknownFormat; problems a *partfile.ProblemsError.
func Read(dir string) (partfile.Part, error) {
	part, err := partfile.Read(dir)
	if err != nil {
		return part, err
	}
	if problems := Validate(part, dir); len(problems) > 0 {
		return part, &partfile.ProblemsError{Problems: problems}
	}
	return part, nil
}

// Validate runs partfile.Validate and adds the checks that need the canonical forms and
// the field builder: the symbol and footprint parse, hash.data and hash.display equal
// the recomputed values, and kicad.fields equal what the field builder derives from
// kidra.* and files[] (all but the stored Value text and the visibilities, REQ-CON-4).
func Validate(p partfile.Part, dir string) []partfile.Problem {
	problems := partfile.Validate(p, dir)
	if dir == "" {
		return problems
	}
	return validate(p, problems, osReader(dir))
}

// ValidateFS is Validate for a part folder in a file system; dir is its slash path in
// fsys (partfile.ValidateFS).
func ValidateFS(p partfile.Part, fsys fs.FS, dir string) []partfile.Problem {
	return validate(p, partfile.ValidateFS(p, fsys, dir), fsReader(fsys, dir))
}

func validate(p partfile.Part, problems []partfile.Problem, read reader) []partfile.Problem {
	add := func(code, path, format string, args ...any) {
		problems = append(problems, partfile.Problem{Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
	}

	// A symbol or footprint file partfile already reported (missing, not a regular file,
	// too large) is not read.
	for _, problem := range problems {
		if problem.Path == partfile.SymbolFileName || problem.Path == partfile.FootprintFileName {
			if display := DisplayHash(p); display != p.Hash.Display {
				add(partfile.CodeDisplayHashMismatch, "hash.display", "stored %s, recomputed %s", p.Hash.Display, display)
			}
			return problems
		}
	}

	form, err := fromPart(p, read)
	var symbolErr *SymbolError
	var footprintErr *FootprintError
	switch {
	case errors.As(err, &symbolErr):
		add(partfile.CodeBadSymbol, partfile.SymbolFileName, "%v", symbolErr.Err)
	case errors.As(err, &footprintErr):
		add(partfile.CodeBadFootprint, partfile.FootprintFileName, "%v", footprintErr.Err)
	case err != nil:
		add(partfile.CodeBadSymbol, partfile.SymbolFileName, "%v", err)
	default:
		data, err := DataHash(form)
		switch {
		case err != nil:
			add(partfile.CodeBadValue, "kidra.value", "%v", err)
		case data != p.Hash.Data:
			add(partfile.CodeDataHashMismatch, "hash.data", "stored %s, recomputed %s", p.Hash.Data, data)
		}
		want := ExpectedFields(p, form.Footprint != "")
		if !sameFields(p.KiCad.Fields, want) {
			add(partfile.CodeFieldsMismatch, "kicad.fields", "fields differ from what kidra.* gives: %v", fieldList(want))
		}
	}
	if display := DisplayHash(p); display != p.Hash.Display {
		add(partfile.CodeDisplayHashMismatch, "hash.display", "stored %s, recomputed %s", p.Hash.Display, display)
	}
	return problems
}

// ExpectedFields returns the fields the field builder derives from the part: kidra.*,
// the Footprint field when the folder has a footprint, and the Datasheet fields from the
// part's datasheet (a part has at most one files[] entry of role datasheet: a stored file as ${KIPRJMOD}/.kidra/files/…, a
// URL-only one as its URL). The Value text is taken from the stored Value field; the
// visibilities are the builder's defaults.
func ExpectedFields(p partfile.Part, hasFootprint bool) parts.Fields {
	k := p.Kidra
	in := parts.FieldInput{
		Description:        k.Description,
		Tags:               k.Tags,
		Manufacturer:       k.Manufacturer,
		ManufacturerNumber: k.MPN,
		Status:             k.Status,
	}
	for _, field := range p.KiCad.Fields {
		if field.Name == parts.FieldValue {
			in.Value = field.Value
			break
		}
	}
	if hasFootprint {
		in.Footprint = FootprintLibrary + ":" + p.SymbolName
	}
	in.Datasheet, in.DatasheetURL = DatasheetFields(p.Files)
	for _, rating := range k.Ratings {
		in.Ratings = append(in.Ratings, parts.KeyValue{Key: rating.Key, Value: rating.Value})
	}
	for _, distributor := range k.Distributors {
		in.Distributors = append(in.Distributors, parts.DistributorNumber{Name: distributor.Name, Number: distributor.Number})
	}
	return parts.BuildFields(in)
}

// DatasheetFields returns the Datasheet and Datasheet URL field values of the part's one
// datasheet entry (the first in files[] order if Validate wasn't run), or "" when there
// is none.
func DatasheetFields(files []partfile.File) (datasheet, datasheetURL string) {
	sorted := slices.Clone(files)
	slices.SortStableFunc(sorted, partfile.CompareFiles)
	for _, file := range sorted {
		if file.Role != partfile.RoleDatasheet {
			continue
		}
		if file.Hash == "" {
			return file.SourceURL, file.SourceURL
		}
		return "${KIPRJMOD}/" + FilesDir + "/" + file.Visibility + "/" + file.Hash + "." + file.Ext, file.SourceURL
	}
	return "", ""
}

// sameFields compares names and values in order; visibilities don't count.
func sameFields(got []partfile.Field, want parts.Fields) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Name != want[i].Name || got[i].Value != want[i].Value {
			return false
		}
	}
	return true
}

func fieldList(fields parts.Fields) []string {
	list := make([]string, len(fields))
	for i, field := range fields {
		list[i] = fmt.Sprintf("%s=%q", field.Name, field.Value)
	}
	return list
}
