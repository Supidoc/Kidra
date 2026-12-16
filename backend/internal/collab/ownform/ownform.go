// Package ownform builds the own data form of a part: from its record with relations
// (master data by name) and the library repository (canonical symbol and footprint, and
// the footprint's 3D model paths), never through the KiCad HTTP export, which renders
// values and adds URLs. Its data hash is the part's own version (detailed design,
// module 1, "Building the own version").
package ownform

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/canon"
	"kidra/internal/kicad/sexpr"
	"kidra/internal/library"
	"kidra/internal/library/modelsource"
)

// ErrNoSymbol: the part has no symbol, so it has no own version.
var ErrNoSymbol = errors.New("part has no symbol")

// Options are the library sources of the own form.
type Options struct {
	// Library reads symbols and footprints: the server mirror, or in standalone mode the
	// last commit of the library branch (library.NewCommittedReader).
	Library library.LibraryReader
	// Resolver normalises 3D model paths (its ModelDir is KIDRA_3DMODEL_DIR).
	Resolver modelsource.Resolver
}

// ExpandKeys are the relations DataForm expands on the part record.
var ExpandKeys = []string{
	"category", "designator", "unit", "manufacturer", "tags", "ratings",
	"distributorParts", "distributorParts.distributor", "datasheet", "attachments",
	"symbol", "symbol.library", "footprint", "footprint.library",
}

// Version returns the part's own version: the data hash ("kd1:…") of DataForm.
func Version(app core.App, part *core.Record, options Options) (string, error) {
	form, err := DataForm(app, part, options)
	if err != nil {
		return "", err
	}
	return dataform.DataHash(form)
}

// DataForm builds the own data form of a part record. It expands ExpandKeys on the record.
//
//   - kidra: master data by name; numeric values as the SI value (the stored value times
//     its unit's factor) with the name of the unit set's base unit (numericValue), so
//     the unit picked for display doesn't count; tags, ratings and distributors from their
//     relations; Kidra.FootprintName is the footprint's name (it is in no hash).
//   - symbol: canonical hash of the symbol read through Options.Library, flattened.
//   - footprint: canonical hash of the footprint, or "" without one; each (model …) of
//     the footprint becomes a 3d-model file with ref "path:<source>", the model file is
//     never read.
//   - attachments (the datasheet relation and the attachments list), roles as in
//     attachmentsOf; ref "sha256:" + the content hash, or "url:" + the URL for an
//     attachment without a file.
func DataForm(app core.App, part *core.Record, options Options) (dataform.DataForm, error) {
	if failed := app.ExpandRecord(part, ExpandKeys, nil); len(failed) > 0 {
		var errs []error
		for key, err := range failed {
			errs = append(errs, fmt.Errorf("expand %s: %w", key, err))
		}
		return dataform.DataForm{}, errors.Join(errs...)
	}

	form := dataform.DataForm{V: dataform.Version}
	kidra, err := kidraOf(app, part)
	if err != nil {
		return dataform.DataForm{}, err
	}
	form.Kidra = kidra

	symbol := part.ExpandedOne("symbol")
	if symbol == nil {
		return dataform.DataForm{}, ErrNoSymbol
	}
	libraryName, symbolName := libraryOf(symbol), symbol.GetString("name")
	content, err := options.Library.Symbol(libraryName, symbolName)
	if err != nil {
		return dataform.DataForm{}, err
	}
	symbolForm, err := canon.Symbol(content, symbolName)
	if err != nil {
		return dataform.DataForm{}, fmt.Errorf("symbol %s:%s: %w", libraryName, symbolName, err)
	}
	form.Symbol = symbolForm.Hash

	if footprint := part.ExpandedOne("footprint"); footprint != nil {
		form.Kidra.FootprintName = footprint.GetString("name")
		hash, models, err := footprintOf(app, footprint, options)
		if err != nil {
			return dataform.DataForm{}, err
		}
		form.Footprint = hash
		form.Files = append(form.Files, models...)
	}

	attachments, err := attachmentsOf(app, part)
	if err != nil {
		return dataform.DataForm{}, err
	}
	form.Files = append(form.Files, attachments...)
	return form, nil
}

func kidraOf(app core.App, part *core.Record) (partfile.Kidra, error) {
	kidra := partfile.Kidra{
		Description:      part.GetString("description"),
		MPN:              part.GetString("manufacturerNumber"),
		Status:           part.GetString("status"),
		ExcludeFromBom:   part.GetBool("excludeFromBom"),
		ExcludeFromBoard: part.GetBool("excludeFromBoard"),
		Tags:             []string{},
		Ratings:          []partfile.Rating{},
		Distributors:     []partfile.Distributor{},
	}
	if category := part.ExpandedOne("category"); category != nil {
		kidra.Category = category.GetString("name")
	}
	if designator := part.ExpandedOne("designator"); designator != nil {
		kidra.Designator = designator.GetString("designatorString")
	}
	if manufacturer := part.ExpandedOne("manufacturer"); manufacturer != nil {
		kidra.Manufacturer = manufacturer.GetString("name")
	}
	for _, tag := range part.ExpandedAll("tags") {
		kidra.Tags = append(kidra.Tags, tag.GetString("name"))
	}
	for _, rating := range part.ExpandedAll("ratings") {
		kidra.Ratings = append(kidra.Ratings, partfile.Rating{Key: rating.GetString("key"), Value: rating.GetString("value")})
	}
	for _, distributorPart := range part.ExpandedAll("distributorParts") {
		name := ""
		if distributor := distributorPart.ExpandedOne("distributor"); distributor != nil {
			name = distributor.GetString("name")
		}
		kidra.Distributors = append(kidra.Distributors, partfile.Distributor{Name: name, Number: distributorPart.GetString("distributorNumber")})
	}

	if !part.GetBool("isNumeric") {
		kidra.Value = partfile.RawValue(part.GetString("valueRaw"))
		return kidra, nil
	}
	value, err := numericValue(app, part)
	if err != nil {
		return partfile.Kidra{}, err
	}
	kidra.Value = value
	return kidra, nil
}

// numericValue returns {si, unit}: si is the stored value times its unit's factor; unit
// is the name of the unit set's base unit (factor 1), else the unit set's name, else the
// unit's own name. Without a unit: the stored value and "".
func numericValue(app core.App, part *core.Record) (partfile.Value, error) {
	stored := part.GetFloat("valueSi")
	unit := part.ExpandedOne("unit")
	if unit == nil {
		return partfile.NumericValue(stored, ""), nil
	}
	si := roundSignificant(stored * unit.GetFloat("factor"))
	name := unit.GetString("name")
	if unitSetID := unit.GetString("unitSet"); unitSetID != "" {
		bases, err := app.FindRecordsByFilter("units", "unitSet = {:unitSet} && factor = 1", "name", 0, 0,
			dbx.Params{"unitSet": unitSetID})
		if err != nil {
			return partfile.Value{}, fmt.Errorf("base unit: %w", err)
		}
		if len(bases) > 0 {
			name = bases[0].GetString("name")
		} else if unitSet, err := app.FindRecordById("unitSets", unitSetID); err == nil && unitSet.GetString("name") != "" {
			name = unitSet.GetString("name")
		}
	}
	return partfile.NumericValue(si, name), nil
}

// roundSignificant rounds to 15 significant digits, so a scaled value like 4.7 × 1000
// doesn't carry binary noise into the hash.
func roundSignificant(f float64) float64 {
	rounded, err := strconv.ParseFloat(strconv.FormatFloat(f, 'g', 15, 64), 64)
	if err != nil {
		return f
	}
	return rounded
}

func libraryOf(record *core.Record) string {
	if library := record.ExpandedOne("library"); library != nil {
		return library.GetString("name")
	}
	return ""
}

// footprintOf returns the canonical footprint hash and one 3d-model file per model path.
func footprintOf(app core.App, footprint *core.Record, options Options) (string, []dataform.FileRef, error) {
	libraryName, name := libraryOf(footprint), footprint.GetString("name")
	content, err := options.Library.Footprint(libraryName, name)
	if err != nil {
		return "", nil, err
	}
	root, err := sexpr.ParseOne(content)
	if err != nil {
		return "", nil, fmt.Errorf("footprint %s:%s: %w", libraryName, name, err)
	}
	form, err := canon.FootprintNode(root)
	if err != nil {
		return "", nil, fmt.Errorf("footprint %s:%s: %w", libraryName, name, err)
	}
	var models []dataform.FileRef
	for _, model := range sexpr.Children(root, "model") {
		modelPath := sexpr.Arg(model, 1)
		source, err := dataform.ModelSource(options.Resolver, modelPath)
		if err != nil {
			return "", nil, fmt.Errorf("footprint %s:%s: model %q: %w", libraryName, name, modelPath, err)
		}
		redistributable, err := modelRedistributable(app, source)
		if err != nil {
			return "", nil, err
		}
		models = append(models, dataform.FileRef{Role: partfile.Role3DModel, Ref: dataform.RefPath + source,
			Ext: dataform.SourceExt(source), Redistributable: redistributable})
	}
	return form.Hash, models, nil
}

// modelRedistributable: library models are (they are in a git repository already);
// private models carry the flag of their attachment; stock, var and abs models are not.
func modelRedistributable(app core.App, source string) (bool, error) {
	switch {
	case strings.HasPrefix(source, partfile.SourceLibrary):
		return true, nil
	case strings.HasPrefix(source, partfile.SourcePrivate):
		name := strings.TrimPrefix(source, partfile.SourcePrivate)
		hash, ext, _ := strings.Cut(name, ".")
		records, err := app.FindRecordsByFilter("attachments", `kind = "3d-model" && contentHash = {:hash} && file != ""`,
			"created", 0, 0, dbx.Params{"hash": hash})
		if err != nil {
			return false, err
		}
		for _, record := range records {
			if fileExt(record.GetString("file")) == ext {
				return record.GetBool("redistributable"), nil
			}
		}
		return false, nil
	default:
		return false, nil
	}
}

// roleOfKind maps an attachment kind of the attachments list to its files[] role. A
// part has at most one datasheet (role datasheet): its datasheet relation, which fills
// the Datasheet and Datasheet URL fields. Other attachments of kind datasheet are
// role other, like reference-manual, app-note and other.
func roleOfKind(kind string) string {
	switch kind {
	case "image":
		return partfile.RoleImage
	case "3d-model":
		return partfile.Role3DModel
	default: // datasheet, reference-manual, app-note, other
		return partfile.RoleOther
	}
}

// attachmentsOf returns the files of the datasheet relation (the one role datasheet
// entry) and of the attachments list (roleOfKind); an attachment in both counts once,
// as the datasheet.
func attachmentsOf(app core.App, part *core.Record) ([]dataform.FileRef, error) {
	var files []dataform.FileRef
	seen := map[string]bool{}
	add := func(record *core.Record, role string) error {
		if record == nil || seen[record.Id] {
			return nil
		}
		seen[record.Id] = true
		file, ok, err := attachmentFile(app, record, role)
		if err != nil {
			return err
		}
		if ok {
			files = append(files, file)
		}
		return nil
	}
	if err := add(part.ExpandedOne("datasheet"), partfile.RoleDatasheet); err != nil {
		return nil, err
	}
	for _, record := range part.ExpandedAll("attachments") {
		if err := add(record, roleOfKind(record.GetString("kind"))); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// attachmentFile returns the data form entry of one attachment; ok is false for an
// attachment with neither file nor URL, and for a 3D model without a file (a 3D model is
// always a file; the exporter skips URL-only models too).
func attachmentFile(app core.App, record *core.Record, role string) (dataform.FileRef, bool, error) {
	sourceURL := strings.TrimSpace(record.GetString("url"))
	fileName := record.GetString("file")
	if fileName == "" {
		if sourceURL == "" || role == partfile.Role3DModel {
			return dataform.FileRef{}, false, nil
		}
		return dataform.FileRef{Role: role, Ref: dataform.RefURL + sourceURL, SourceURL: sourceURL}, true, nil
	}
	hash := record.GetString("contentHash")
	if hash == "" {
		var err error
		if hash, err = storedFileHash(app, record, fileName); err != nil {
			return dataform.FileRef{}, false, fmt.Errorf("attachment %s: %w", record.Id, err)
		}
	}
	ext := fileExt(fileName)
	file := dataform.FileRef{Role: role, Ref: dataform.RefSHA256 + hash, Ext: ext,
		Redistributable: record.GetBool("redistributable"), SourceURL: sourceURL}
	if role == partfile.Role3DModel {
		source := partfile.SourcePrivate + hash + "." + ext
		file = dataform.FileRef{Role: role, Ref: dataform.RefPath + source, Ext: dataform.SourceExt(source),
			Redistributable: record.GetBool("redistributable")}
	}
	return file, true, nil
}

// storedFileHash hashes an attachment's stored file, for records uploaded before the
// server set contentHash.
func storedFileHash(app core.App, record *core.Record, fileName string) (string, error) {
	filesystem, err := app.NewFilesystem()
	if err != nil {
		return "", err
	}
	defer filesystem.Close()
	reader, err := filesystem.GetReader(record.BaseFilesPath() + "/" + fileName)
	if err != nil {
		return "", err
	}
	defer reader.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, reader); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func fileExt(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}
