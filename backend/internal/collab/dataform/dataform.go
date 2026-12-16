// Package dataform builds the data form and the display form of a part and their hashes
// (detailed design, module 1, "Data form and versions"). The data hash ("kd1:…") is the
// own version and the data part of the project version; the display hash ("kp1:…") covers
// only what the own part doesn't carry: field and file visibility.
package dataform

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"

	"kidra/internal/collab/canonjson"
	"kidra/internal/collab/partfile"
)

// Version is the data form and display form version; it is the digit in the hash
// prefixes.
const Version = 1

// Hash string prefixes.
const (
	DataPrefix    = "kd1:"
	DisplayPrefix = "kp1:"
)

// Prefixes of FileRef.Ref.
const (
	RefSHA256 = "sha256:"
	RefURL    = "url:"
	RefPath   = "path:"
)

// DataForm is the data form, version 1. Kidra.FootprintName is not part of it and is
// ignored when hashing.
type DataForm struct {
	V         int
	Kidra     partfile.Kidra
	Files     []FileRef
	Symbol    string // canonical symbol hash (sha256 hex)
	Footprint string // canonical footprint hash, or "" without a footprint
}

// FileRef is one file of the data form. Ref is "sha256:<content hash>" for a stored
// attachment, "url:<source URL>" for a URL-only attachment and "path:<normalised source>"
// for a 3D model, so whether a model file can be read never matters.
type FileRef struct {
	Role            string
	Ref             string
	Ext             string
	Redistributable bool
	SourceURL       string
}

// FileRefOf returns the data form entry of a part.json files[] entry. A model's ext is
// taken from its source path, as the own side does, which never sees the model file.
func FileRefOf(file partfile.File) FileRef {
	ref := FileRef{Role: file.Role, Ref: Ref(file), Ext: file.Ext, SourceURL: file.SourceURL}
	if file.Redistributable != nil {
		ref.Redistributable = *file.Redistributable
	}
	if file.Role == partfile.Role3DModel {
		ref.Ext = SourceExt(file.Source)
	}
	return ref
}

// Ref returns the reference of a files[] entry: path: for models (by source), sha256:
// for stored attachments, url: for URL-only ones.
func Ref(file partfile.File) string {
	switch {
	case file.Source != "":
		return RefPath + file.Source
	case file.Hash != "":
		return RefSHA256 + file.Hash
	default:
		return RefURL + file.SourceURL
	}
}

// SourceExt returns the lower-case extension, without the dot, of a model source string.
func SourceExt(source string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(source), "."))
}

// text normalises a string of the forms: NFC, surrounding whitespace removed.
func text(s string) string {
	return strings.TrimSpace(norm.NFC.String(strings.TrimSpace(s)))
}

// Canonical returns the canonical JSON of the data form after normalisation: every key
// present, text in NFC and trimmed, lists sorted and de-duplicated, value as {si, unit}
// or {raw}. V is always written as Version.
func (d DataForm) Canonical() ([]byte, error) {
	k := d.Kidra
	tags := []any{}
	tagTexts := make([]string, 0, len(k.Tags))
	for _, tag := range k.Tags {
		if tag = text(tag); tag != "" {
			tagTexts = append(tagTexts, tag)
		}
	}
	slices.Sort(tagTexts)
	for _, tag := range slices.Compact(tagTexts) {
		tags = append(tags, tag)
	}

	ratings := make([]partfile.Rating, len(k.Ratings))
	for i, rating := range k.Ratings {
		ratings[i] = partfile.Rating{Key: text(rating.Key), Value: text(rating.Value)}
	}
	slices.SortFunc(ratings, func(a, b partfile.Rating) int {
		return compare(a.Key, b.Key, a.Value, b.Value)
	})
	ratingList := []any{}
	for _, rating := range slices.Compact(ratings) {
		ratingList = append(ratingList, map[string]any{"key": rating.Key, "value": rating.Value})
	}

	distributors := make([]partfile.Distributor, len(k.Distributors))
	for i, distributor := range k.Distributors {
		distributors[i] = partfile.Distributor{Name: text(distributor.Name), Number: text(distributor.Number)}
	}
	slices.SortFunc(distributors, func(a, b partfile.Distributor) int {
		return compare(a.Name, b.Name, a.Number, b.Number)
	})
	distributorList := []any{}
	for _, distributor := range slices.Compact(distributors) {
		distributorList = append(distributorList, map[string]any{"name": distributor.Name, "number": distributor.Number})
	}

	value := map[string]any{"raw": text(k.Value.Raw)}
	if k.Value.Numeric {
		value = map[string]any{"si": k.Value.SI, "unit": text(k.Value.Unit)}
	}

	files := make([]FileRef, len(d.Files))
	for i, file := range d.Files {
		files[i] = FileRef{Role: text(file.Role), Ref: text(file.Ref), Ext: strings.ToLower(text(file.Ext)),
			Redistributable: file.Redistributable, SourceURL: text(file.SourceURL)}
	}
	slices.SortFunc(files, compareFileRefs)
	fileList := []any{}
	for _, file := range slices.Compact(files) {
		fileList = append(fileList, map[string]any{"role": file.Role, "ref": file.Ref, "ext": file.Ext,
			"redistributable": file.Redistributable, "sourceUrl": file.SourceURL})
	}

	return canonjson.Encode(map[string]any{
		"v": Version,
		"kidra": map[string]any{
			"category":         text(k.Category),
			"designator":       text(k.Designator),
			"description":      text(k.Description),
			"tags":             tags,
			"value":            value,
			"manufacturer":     text(k.Manufacturer),
			"mpn":              text(k.MPN),
			"status":           text(k.Status),
			"excludeFromBom":   k.ExcludeFromBom,
			"excludeFromBoard": k.ExcludeFromBoard,
			"ratings":          ratingList,
			"distributors":     distributorList,
		},
		"files":     fileList,
		"symbol":    text(d.Symbol),
		"footprint": text(d.Footprint),
	})
}

// DataHash returns "kd1:" and the sha256 hex of the data form's canonical JSON. The only
// error is a value that isn't a finite number.
func DataHash(d DataForm) (string, error) {
	canonical, err := d.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return DataPrefix + hex.EncodeToString(sum[:]), nil
}

// DisplayCanonical returns the canonical JSON of the display form:
// {"v":1,"fields":[{"name","visible"}],"files":[{"ref","visibility"}]}, fields sorted by
// name, files by ref. Files without a visibility (stock models, URL-only attachments)
// are left out.
func DisplayCanonical(p partfile.Part) []byte {
	type field struct {
		name    string
		visible bool
	}
	fields := make([]field, len(p.KiCad.Fields))
	for i, f := range p.KiCad.Fields {
		fields[i] = field{text(f.Name), f.Visible}
	}
	slices.SortFunc(fields, func(a, b field) int {
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		return compareBool(a.visible, b.visible)
	})
	fieldList := []any{}
	for _, f := range slices.Compact(fields) {
		fieldList = append(fieldList, map[string]any{"name": f.name, "visible": f.visible})
	}

	type file struct{ ref, visibility string }
	var files []file
	for _, f := range p.Files {
		if f.Visibility == "" || f.IsStockModel() {
			continue
		}
		files = append(files, file{text(Ref(f)), text(f.Visibility)})
	}
	slices.SortFunc(files, func(a, b file) int { return compare(a.ref, b.ref, a.visibility, b.visibility) })
	fileList := []any{}
	for _, f := range slices.Compact(files) {
		fileList = append(fileList, map[string]any{"ref": f.ref, "visibility": f.visibility})
	}

	canonical, err := canonjson.Encode(map[string]any{"v": Version, "fields": fieldList, "files": fileList})
	if err != nil {
		panic(err) // only strings, booleans and ints
	}
	return canonical
}

// DisplayHash returns "kp1:" and the sha256 hex of the display form's canonical JSON.
func DisplayHash(p partfile.Part) string {
	sum := sha256.Sum256(DisplayCanonical(p))
	return DisplayPrefix + hex.EncodeToString(sum[:])
}

func compareFileRefs(a, b FileRef) int {
	if c := compare(a.Role, b.Role, a.Ref, b.Ref, a.Ext, b.Ext, a.SourceURL, b.SourceURL); c != 0 {
		return c
	}
	return compareBool(a.Redistributable, b.Redistributable)
}

func compare(pairs ...string) int {
	for i := 0; i+1 < len(pairs); i += 2 {
		if c := strings.Compare(pairs[i], pairs[i+1]); c != 0 {
			return c
		}
	}
	return 0
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}
