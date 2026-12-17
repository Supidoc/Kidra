// Package export turns an own part into a project part: part.json, the symbol and
// footprint files and the files the part references (detailed design, module 3,
// Exporter). It writes nothing; the write path (module 6) puts the result into the
// checkout.
//
// kidra.* and the attachments come from the own data form (ownform), and the symbol and
// footprint are converted with the canonical form's own rules, so the exported part's
// data hash equals the own version by construction.
package export

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/canon"
	"kidra/internal/library"
	"kidra/internal/library/modelsource"
	"kidra/internal/parts"
)

// Element names a symbol or footprint in the library repository.
type Element struct {
	Library string
	Name    string
}

// OwnPart is what Build needs of an own part, without PocketBase types (FromRecord builds
// it from a part record).
type OwnPart struct {
	// Form is the own data form as ownform.DataForm builds it. Build takes kidra.*
	// (including footprintName) and the attachments from it; the symbol, footprint and
	// footprint models are read again through the library.
	Form dataform.DataForm
	// ValueText is the Value field text, rendered once here as the HTTP API renders it.
	ValueText string
	Symbol    Element
	// Footprint has an empty Name when the part has no footprint.
	Footprint Element
}

// Storage reads the instance's stored files.
type Storage interface {
	// Attachment returns the content of a stored attachment by its sha256 hex.
	Attachment(hash string) ([]byte, error)
	// PrivateModel returns a private 3D model (system design: Private 3D models).
	PrivateModel(hash, ext string) ([]byte, error)
}

// ModelFiles reads files of the library repository, at the commit the LibraryReader
// reads.
type ModelFiles interface {
	// ModelFile returns the file at a repository-relative, slash-separated path.
	ModelFile(path string) ([]byte, error)
}

// Sources are where Build reads from.
type Sources struct {
	Library  library.LibraryReader
	Models   ModelFiles
	Storage  Storage
	Resolver modelsource.Resolver // normalises model paths; ModelDir is KIDRA_3DMODEL_DIR
}

// Options control one export.
type Options struct {
	// Existing is the project part being updated; nil for adopt and import.
	Existing *partfile.Part
	// ExistingSymbol and ExistingFootprint are the existing part folder's symbol and
	// footprint text; a partial push that holds back "symbol" or "footprint" keeps them.
	ExistingSymbol, ExistingFootprint []byte
	// Fields are the keys a partial push sends (Keys); nil sends all.
	Fields []string
	// ID and Origin are used for a new part (Existing nil): ID is the project part id
	// (empty: a new UUID v4), Origin the instance id ("i-" and 12 hex).
	ID, Origin string
	// Defaults is the project's fileVisibilityDefaults (project.json) per role; a missing
	// role uses DefaultVisibility.
	Defaults map[string]string
	// Visibility sets the visibility of new files by data form ref (the push dialog);
	// a file that is not redistributable stays local whatever is set.
	Visibility map[string]string
}

// FileSource is one file the part references, to store under .kidra/files/.
type FileSource struct {
	Role       string
	Hash       string
	Ext        string
	Visibility string
	Content    []byte
}

// Path returns the file's path in the project: .kidra/files/<visibility>/<hash>.<ext>.
func (f FileSource) Path() string {
	return dataform.FilesDir + "/" + f.Visibility + "/" + f.Hash + "." + f.Ext
}

// Export is a project part, in memory.
type Export struct {
	Part      partfile.Part
	Symbol    []byte // symbol.kicad_sym
	Footprint []byte // footprint.kicad_mod; empty without a footprint
	// Files are the stored files the part references with their content, one per hash
	// (stock models and URL-only attachments have none). A partial push lists only the
	// files it sends.
	Files []FileSource
	// HeldBack lists the keys (Keys) a partial push did not send although the own part
	// differs there, sorted; the pair records them.
	HeldBack []string
}

// PartFile returns part.json as written to the part folder.
func (e Export) PartFile() ([]byte, error) { return partfile.Marshal(e.Part) }

// Build exports an own part. Existing project parts keep id, symbolName, origin, aliases
// and the visibility of every field and file that still exists.
func Build(ctx context.Context, own OwnPart, src Sources, opt Options) (Export, error) {
	if err := ctx.Err(); err != nil {
		return Export{}, err
	}
	part, err := identity(opt)
	if err != nil {
		return Export{}, err
	}
	full, err := buildOwn(own, src, part.SymbolName)
	if err != nil {
		return Export{}, err
	}
	if err := ctx.Err(); err != nil {
		return Export{}, err
	}

	result := full
	if opt.Fields != nil {
		if opt.Existing == nil {
			return Export{}, errors.New("partial push needs an existing project part")
		}
		result, err = partial(full, opt)
		if err != nil {
			return Export{}, err
		}
	}

	part.Kidra = result.kidra
	part.Files = result.files
	valueText := result.valueText
	setVisibilities(&part, opt)
	partfile.SortLists(&part)
	part.KiCad.Fields = fieldsOf(part, valueText, len(result.footprint) > 0, opt.Existing)

	if err := setHashes(&part, result.symbol, result.footprint); err != nil {
		return Export{}, err
	}
	export := Export{Part: part, Symbol: result.symbol, Footprint: result.footprint, HeldBack: result.heldBack}
	export.Files = fileSources(part.Files, result.contents)
	return export, nil
}

// identity returns the part with id, symbolName, origin and aliases set: kept from the
// existing part, or new.
func identity(opt Options) (partfile.Part, error) {
	part := partfile.Part{Format: partfile.Format, Aliases: []string{}}
	if opt.Existing != nil {
		part.ID, part.SymbolName, part.Origin = opt.Existing.ID, opt.Existing.SymbolName, opt.Existing.Origin
		part.Aliases = append(part.Aliases, opt.Existing.Aliases...)
		return part, nil
	}
	part.ID, part.Origin = opt.ID, opt.Origin
	if part.ID == "" {
		part.ID = NewID()
	}
	if !partfile.IsUUIDv4(part.ID) {
		return part, fmt.Errorf("project part id %q is not a lower-case UUID v4", part.ID)
	}
	part.SymbolName = partfile.SymbolNameFor(part.ID)
	return part, nil
}

// NewID returns a random lower-case UUID v4.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// fieldsOf derives kicad.fields with the field builder (dataform.ExpectedFields, the rule
// validate checks): the Value text as rendered here, Footprint kidra-prj-fp:<symbolName>,
// Datasheet the project path of the datasheet file or its URL. A field the existing part
// has keeps its visibility; a new one gets the builder's default.
func fieldsOf(part partfile.Part, valueText string, hasFootprint bool, existing *partfile.Part) []partfile.Field {
	part.KiCad.Fields = []partfile.Field{{Name: parts.FieldValue, Value: valueText}}
	visible := map[string]bool{}
	if existing != nil {
		for _, field := range existing.KiCad.Fields {
			visible[field.Name] = field.Visible
		}
	}
	var fields []partfile.Field
	for _, field := range dataform.ExpectedFields(part, hasFootprint) {
		show, ok := visible[field.Name]
		if !ok {
			show = field.Visible
		}
		fields = append(fields, partfile.Field{Name: field.Name, Value: field.Value, Visible: show})
	}
	return fields
}

// setHashes sets hash.data from the data form of the result (never copied from the own
// version) and hash.display.
func setHashes(part *partfile.Part, symbol, footprint []byte) error {
	form := dataform.DataForm{V: dataform.Version, Kidra: part.Kidra}
	for _, file := range part.Files {
		form.Files = append(form.Files, dataform.FileRefOf(file))
	}
	symbolForm, err := canon.Symbol(symbol, part.SymbolName)
	if err != nil {
		return fmt.Errorf("exported symbol: %w", err)
	}
	form.Symbol = symbolForm.Hash
	if len(footprint) > 0 {
		footprintForm, err := canon.Footprint(footprint)
		if err != nil {
			return fmt.Errorf("exported footprint: %w", err)
		}
		form.Footprint = footprintForm.Hash
	}
	data, err := dataform.DataHash(form)
	if err != nil {
		return err
	}
	part.Hash = partfile.Hashes{Data: data, Display: dataform.DisplayHash(*part)}
	return nil
}

// fileSources lists the stored files of the part whose content this export read.
func fileSources(files []partfile.File, contents map[string][]byte) []FileSource {
	var sources []FileSource
	seen := map[string]bool{}
	for _, file := range files {
		content, ok := contents[file.Hash]
		if file.Hash == "" || !ok || seen[file.Visibility+"/"+file.Hash+"."+file.Ext] {
			continue
		}
		seen[file.Visibility+"/"+file.Hash+"."+file.Ext] = true
		sources = append(sources, FileSource{Role: file.Role, Hash: file.Hash, Ext: file.Ext, Visibility: file.Visibility, Content: content})
	}
	slices.SortFunc(sources, func(a, b FileSource) int {
		if c := compareStrings(a.Visibility, b.Visibility); c != 0 {
			return c
		}
		return compareStrings(a.Hash+"."+a.Ext, b.Hash+"."+b.Ext)
	})
	return sources
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
