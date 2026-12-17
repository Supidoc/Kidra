package export

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/canon"
	"kidra/internal/parts"
)

// Keys a partial push can send (Options.Fields): the kidra.* keys of the data form, and
//   - "files": the attachments (every files[] entry but 3D models);
//   - "symbol": symbol.kicad_sym;
//   - "footprint": footprint.kicad_mod, its 3D models and kidra.footprintName.
//
// "value" covers the Value field text too.
var Keys = []string{
	"category", "designator", "description", "tags", "value", "manufacturer", "mpn", "status",
	"excludeFromBom", "excludeFromBoard", "ratings", "distributors", "files", "symbol", "footprint",
}

// DefaultVisibility is the visibility of a new file of the role when project.json sets
// none: datasheet and other local, image and 3D model shared (REQ-FIL-7).
func DefaultVisibility(role string) string {
	switch role {
	case partfile.RoleImage, partfile.Role3DModel:
		return partfile.VisibilityShared
	default:
		return partfile.VisibilityLocal
	}
}

// setVisibilities sets the visibility of every stored file: local when not
// redistributable or a private model; else the existing part's visibility of the same
// file (by data form ref); else the push dialog's choice; else the project default.
func setVisibilities(part *partfile.Part, opt Options) {
	existing := map[string]string{}
	if opt.Existing != nil {
		for _, file := range opt.Existing.Files {
			if file.Visibility != "" {
				existing[dataform.Ref(file)] = file.Visibility
			}
		}
	}
	for i := range part.Files {
		file := &part.Files[i]
		if file.Hash == "" { // stock model, URL-only attachment
			file.Visibility = ""
			continue
		}
		ref := dataform.Ref(*file)
		visibility := ""
		switch {
		case file.Redistributable == nil || !*file.Redistributable || strings.HasPrefix(file.Source, partfile.SourcePrivate):
			visibility = partfile.VisibilityLocal
		case existing[ref] != "":
			visibility = existing[ref]
		case validVisibility(opt.Visibility[ref]):
			visibility = opt.Visibility[ref]
		case validVisibility(opt.Defaults[file.Role]):
			visibility = opt.Defaults[file.Role]
		default:
			visibility = DefaultVisibility(file.Role)
		}
		file.Visibility = visibility
	}
}

func validVisibility(v string) bool {
	return v == partfile.VisibilityShared || v == partfile.VisibilityLocal
}

// partial starts from the existing part and takes only the keys in opt.Fields from the
// own part; keys not sent where the two differ are held back.
func partial(own content, opt Options) (content, error) {
	existing := *opt.Existing
	send := map[string]bool{}
	for _, key := range opt.Fields {
		if !slices.Contains(Keys, key) {
			return content{}, fmt.Errorf("unknown push key %q", key)
		}
		send[key] = true
	}
	result := content{kidra: existing.Kidra, files: slices.Clone(existing.Files), symbol: opt.ExistingSymbol,
		footprint: opt.ExistingFootprint, contents: own.contents}
	for _, field := range existing.KiCad.Fields {
		if field.Name == parts.FieldValue {
			result.valueText = field.Value
		}
	}
	ownKidra := own.kidra
	result.kidra.Tags = nonNil(result.kidra.Tags)
	result.kidra.Ratings, result.kidra.Distributors = nonNil(result.kidra.Ratings), nonNil(result.kidra.Distributors)

	for _, key := range Keys {
		differs, err := keyDiffers(key, own, existing, opt)
		if err != nil {
			return content{}, err
		}
		if !send[key] {
			if differs {
				result.heldBack = append(result.heldBack, key)
			}
			continue
		}
		switch key {
		case "files":
			result.files = append(filesWhere(result.files, isModel), filesWhere(own.files, not(isModel))...)
		case "footprint":
			result.footprint = own.footprint
			result.kidra.FootprintName = ownKidra.FootprintName
			result.files = append(filesWhere(result.files, not(isModel)), filesWhere(own.files, isModel)...)
		case "symbol":
			result.symbol = own.symbol
		case "value":
			result.kidra.Value, result.valueText = ownKidra.Value, own.valueText
		default:
			setKidraKey(&result.kidra, ownKidra, key)
		}
	}
	if result.symbol == nil {
		return content{}, fmt.Errorf("partial push without %q needs the existing symbol text", "symbol")
	}
	slices.Sort(result.heldBack)
	return result, nil
}

// keyDiffers compares one key between the own part and the existing project part.
func keyDiffers(key string, own content, existing partfile.Part, opt Options) (bool, error) {
	switch key {
	case "files":
		return !sameRefs(filesWhere(own.files, not(isModel)), filesWhere(existing.Files, not(isModel))), nil
	case "symbol":
		if opt.ExistingSymbol == nil {
			return true, nil
		}
		a, errA := canon.Symbol(own.symbol, existing.SymbolName)
		b, errB := canon.Symbol(opt.ExistingSymbol, existing.SymbolName)
		if errA != nil || errB != nil {
			return true, nil
		}
		return a.Hash != b.Hash, nil
	case "footprint":
		if !sameRefs(filesWhere(own.files, isModel), filesWhere(existing.Files, isModel)) {
			return true, nil
		}
		return footprintHash(own.footprint) != footprintHash(opt.ExistingFootprint), nil
	case "value":
		return !reflect.DeepEqual(own.kidra.Value, existing.Kidra.Value), nil
	}
	var a, b partfile.Kidra
	setKidraKey(&a, own.kidra, key)
	setKidraKey(&b, existing.Kidra, key)
	a.Tags, a.Ratings, a.Distributors = sorted(a.Tags), sortedRatings(a.Ratings), sortedDistributors(a.Distributors)
	b.Tags, b.Ratings, b.Distributors = sorted(b.Tags), sortedRatings(b.Ratings), sortedDistributors(b.Distributors)
	return !reflect.DeepEqual(a, b), nil
}

func setKidraKey(dst *partfile.Kidra, src partfile.Kidra, key string) {
	switch key {
	case "category":
		dst.Category = src.Category
	case "designator":
		dst.Designator = src.Designator
	case "description":
		dst.Description = src.Description
	case "tags":
		dst.Tags = slices.Clone(nonNil(src.Tags))
	case "manufacturer":
		dst.Manufacturer = src.Manufacturer
	case "mpn":
		dst.MPN = src.MPN
	case "status":
		dst.Status = src.Status
	case "excludeFromBom":
		dst.ExcludeFromBom = src.ExcludeFromBom
	case "excludeFromBoard":
		dst.ExcludeFromBoard = src.ExcludeFromBoard
	case "ratings":
		dst.Ratings = slices.Clone(nonNil(src.Ratings))
	case "distributors":
		dst.Distributors = slices.Clone(nonNil(src.Distributors))
	}
}

func footprintHash(text []byte) string {
	if len(strings.TrimSpace(string(text))) == 0 {
		return ""
	}
	form, err := canon.Footprint(text)
	if err != nil {
		return "invalid"
	}
	return form.Hash
}

// sameRefs compares files as the data form does (visibility doesn't count).
func sameRefs(a, b []partfile.File) bool {
	refs := func(files []partfile.File) []dataform.FileRef {
		list := make([]dataform.FileRef, len(files))
		for i, file := range files {
			list[i] = dataform.FileRefOf(file)
		}
		slices.SortFunc(list, func(x, y dataform.FileRef) int { return strings.Compare(x.Role+x.Ref, y.Role+y.Ref) })
		return slices.Compact(list)
	}
	return slices.Equal(refs(a), refs(b))
}

func isModel(file partfile.File) bool { return file.Role == partfile.Role3DModel }

func not(f func(partfile.File) bool) func(partfile.File) bool {
	return func(file partfile.File) bool { return !f(file) }
}

func filesWhere(files []partfile.File, keep func(partfile.File) bool) []partfile.File {
	var result []partfile.File
	for _, file := range files {
		if keep(file) {
			result = append(result, file)
		}
	}
	return result
}

func sorted(list []string) []string {
	list = slices.Clone(nonNil(list))
	slices.Sort(list)
	return list
}

func sortedRatings(list []partfile.Rating) []partfile.Rating {
	list = slices.Clone(nonNil(list))
	slices.SortFunc(list, func(a, b partfile.Rating) int { return strings.Compare(a.Key+"\x00"+a.Value, b.Key+"\x00"+b.Value) })
	return list
}

func sortedDistributors(list []partfile.Distributor) []partfile.Distributor {
	list = slices.Clone(nonNil(list))
	slices.SortFunc(list, func(a, b partfile.Distributor) int {
		return strings.Compare(a.Name+"\x00"+a.Number, b.Name+"\x00"+b.Number)
	})
	return list
}
