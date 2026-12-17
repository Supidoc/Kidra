package export

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"kidra/internal/collab/dataform"
	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/sexpr"
)

// content is an exported part before identity, visibilities and fields are set.
type content struct {
	kidra     partfile.Kidra
	valueText string
	files     []partfile.File // visibilities not set yet
	symbol    []byte
	footprint []byte
	contents  map[string][]byte // file content by sha256 hex
	heldBack  []string
}

// ErrModelOutsideLibrary: a footprint's 3D model is neither stock, in the library
// repository, nor a private model (var: and abs: sources).
var ErrModelOutsideLibrary = errors.New("3D model outside the library: move it into the library repository or upload it as a private model")

// ErrModelNotReadable: a library or private model is missing or a Git LFS pointer file.
var ErrModelNotReadable = errors.New("3D model not readable")

// ErrExtension: a file's extension is not on its role's allowlist (REQ-SEC-4).
var ErrExtension = errors.New("file extension not allowed")

// lfsPointer is the first line of a Git LFS pointer file.
const lfsPointer = "version https://git-lfs.github.com/spec/v1"

// buildOwn reads everything the own part contributes.
func buildOwn(own OwnPart, src Sources, symbolName string) (content, error) {
	result := content{kidra: own.Form.Kidra, valueText: own.ValueText, contents: map[string][]byte{}}
	result.kidra.Tags = nonNil(result.kidra.Tags)
	result.kidra.Ratings = nonNil(result.kidra.Ratings)
	result.kidra.Distributors = nonNil(result.kidra.Distributors)

	var err error
	if result.symbol, err = exportSymbol(src.Library, own.Symbol, symbolName); err != nil {
		return content{}, err
	}

	// Entries are de-duplicated by their whole data form entry (role, ref, ext,
	// redistributable, source URL), as dataform.Canonical does: the same content in two
	// roles, or with two flags, stays two entries.
	seen := map[dataform.FileRef]bool{}
	add := func(file partfile.File) {
		key := dataform.FileRefOf(file)
		if !seen[key] {
			seen[key] = true
			result.files = append(result.files, file)
		}
	}
	// Private models the own form lists come from there, with the flag ownform found; the
	// footprint adds only those it doesn't list.
	privateInForm := map[string]bool{}
	for _, file := range own.Form.Files {
		if source, ok := strings.CutPrefix(file.Ref, dataform.RefPath); ok && strings.HasPrefix(source, partfile.SourcePrivate) {
			privateInForm[source] = true
		}
	}

	if own.Footprint.Name != "" {
		footprint, models, err := exportFootprint(src.Library, own.Footprint, symbolName)
		if err != nil {
			return content{}, err
		}
		result.footprint = footprint
		for _, modelPath := range models {
			file, data, err := modelFile(src, modelPath, privateInForm)
			if err != nil {
				return content{}, err
			}
			if file.Role == "" { // listed by the own form
				continue
			}
			if data != nil {
				result.contents[file.Hash] = data
			}
			add(file)
		}
	}

	for _, ref := range own.Form.Files {
		file, data, err := attachmentFile(src, ref)
		if err != nil {
			return content{}, err
		}
		if file == nil {
			continue
		}
		if data != nil {
			result.contents[file.Hash] = data
		}
		add(*file)
	}
	return result, nil
}

// modelFile returns the files[] entry of a footprint model path and, for a library or
// private model, its content. A private model in privateInForm returns an empty entry.
func modelFile(src Sources, modelPath string, privateInForm map[string]bool) (partfile.File, []byte, error) {
	source, err := dataform.ModelSource(src.Resolver, modelPath)
	if err != nil {
		return partfile.File{}, nil, fmt.Errorf("3D model %q: %w", modelPath, err)
	}
	if !dataform.Shareable(source) {
		return partfile.File{}, nil, fmt.Errorf("%w: %s", ErrModelOutsideLibrary, modelPath)
	}
	ext := dataform.SourceExt(source)
	switch {
	case strings.HasPrefix(source, partfile.SourceKicadStock):
		return partfile.File{Role: partfile.Role3DModel, Source: source}, nil, nil
	case strings.HasPrefix(source, partfile.SourceLibrary):
		if !partfile.AllowedExtension(partfile.Role3DModel, ext) {
			return partfile.File{}, nil, fmt.Errorf("%w: 3D model %s (.%s)", ErrExtension, modelPath, ext)
		}
		if src.Models == nil {
			return partfile.File{}, nil, fmt.Errorf("%w: %s: no library file access", ErrModelNotReadable, modelPath)
		}
		data, err := src.Models.ModelFile(strings.TrimPrefix(source, partfile.SourceLibrary))
		if err != nil || isLFSPointer(data) {
			return partfile.File{}, nil, fmt.Errorf("%w: %s", ErrModelNotReadable, modelPath)
		}
		yes := true
		return partfile.File{Role: partfile.Role3DModel, Source: source, Hash: sha(data), Ext: ext, Redistributable: &yes}, data, nil
	default: // private
		if privateInForm[source] {
			return partfile.File{}, nil, nil
		}
		return privateModel(src, source, false, modelPath)
	}
}

func privateModel(src Sources, source string, redistributable bool, name string) (partfile.File, []byte, error) {
	hash, ext, _ := strings.Cut(strings.TrimPrefix(source, partfile.SourcePrivate), ".")
	if !partfile.AllowedExtension(partfile.Role3DModel, ext) {
		return partfile.File{}, nil, fmt.Errorf("%w: 3D model %s (.%s)", ErrExtension, name, ext)
	}
	var data []byte
	var err error
	if src.Storage != nil {
		data, err = src.Storage.PrivateModel(hash, ext)
	}
	if src.Storage == nil || err != nil || isLFSPointer(data) || sha(data) != hash {
		return partfile.File{}, nil, fmt.Errorf("%w: %s", ErrModelNotReadable, name)
	}
	return partfile.File{Role: partfile.Role3DModel, Source: source, Hash: hash, Ext: ext, Redistributable: &redistributable}, data, nil
}

// attachmentFile returns the files[] entry of an own data form attachment and its
// content, or nil for a footprint model (listed from the footprint itself).
func attachmentFile(src Sources, ref dataform.FileRef) (*partfile.File, []byte, error) {
	redistributable := ref.Redistributable
	switch {
	case strings.HasPrefix(ref.Ref, dataform.RefPath):
		source := strings.TrimPrefix(ref.Ref, dataform.RefPath)
		if !strings.HasPrefix(source, partfile.SourcePrivate) {
			return nil, nil, nil
		}
		file, data, err := privateModel(src, source, redistributable, source)
		return &file, data, err
	case strings.HasPrefix(ref.Ref, dataform.RefURL):
		return &partfile.File{Role: ref.Role, SourceURL: ref.SourceURL}, nil, nil
	case strings.HasPrefix(ref.Ref, dataform.RefSHA256):
		hash := strings.TrimPrefix(ref.Ref, dataform.RefSHA256)
		if !partfile.AllowedExtension(ref.Role, ref.Ext) {
			return nil, nil, fmt.Errorf("%w: %s file %s.%s (allowed: %s)", ErrExtension, ref.Role, hash, ref.Ext,
				strings.Join(partfile.AllowedExtensions(ref.Role), ", "))
		}
		if src.Storage == nil {
			return nil, nil, fmt.Errorf("attachment %s: no storage", hash)
		}
		data, err := src.Storage.Attachment(hash)
		if err != nil {
			return nil, nil, fmt.Errorf("attachment %s: %w", hash, err)
		}
		if sha(data) != hash {
			return nil, nil, fmt.Errorf("attachment %s: stored content has another hash", hash)
		}
		return &partfile.File{Role: ref.Role, Hash: hash, Ext: strings.ToLower(ref.Ext), Redistributable: &redistributable,
			SourceURL: ref.SourceURL}, data, nil
	}
	return nil, nil, fmt.Errorf("unknown file ref %q", ref.Ref)
}

// exportSymbol reads the symbol, flattens it, converts legacy syntax and renames it.
func exportSymbol(lib interface {
	Symbol(library, name string) ([]byte, error)
}, element Element, symbolName string) ([]byte, error) {
	text, err := lib.Symbol(element.Library, element.Name)
	if err != nil {
		return nil, err
	}
	symbol, err := ConvertSymbol(text, element.Name, symbolName)
	if err != nil {
		return nil, fmt.Errorf("symbol %s:%s: %w", element.Library, element.Name, err)
	}
	return symbol, nil
}

// exportFootprint reads the footprint, converts legacy syntax and renames it; models are
// its 3D model paths in order.
func exportFootprint(lib interface {
	Footprint(library, name string) ([]byte, error)
}, element Element, symbolName string) ([]byte, []string, error) {
	text, err := lib.Footprint(element.Library, element.Name)
	if err != nil {
		return nil, nil, err
	}
	footprint, models, err := ConvertFootprint(text, symbolName)
	if err != nil {
		return nil, nil, fmt.Errorf("footprint %s:%s: %w", element.Library, element.Name, err)
	}
	return footprint, models, nil
}

func isLFSPointer(data []byte) bool {
	line, _, _ := bytes.Cut(data, []byte("\n"))
	return string(bytes.TrimRight(line, "\r")) == lfsPointer
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func nonNil[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// modelPaths returns the (model "…") paths of a footprint, in order.
func modelPaths(footprint *sexpr.Node) []string {
	var paths []string
	for _, model := range sexpr.Children(footprint, "model") {
		if len(model.List) > 1 && !model.List[1].IsList {
			paths = append(paths, model.List[1].Atom)
		}
	}
	return paths
}
