package generate

import (
	"fmt"
	"strings"

	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/sexpr"
	"kidra/internal/library/modelsource"
)

// defaultResolver normalises model paths as an instance with the default model folder
// (KIDRA_3DMODEL_DIR = 3dmodels) does.
var defaultResolver = modelsource.Resolver{ModelDir: "3dmodels"}

// rewriteModels points every 3D model of the footprint (in place) at its project file:
// ${KIPRJMOD}/.kidra/files/<visibility>/<hash>.<ext> for the files[] entry with the same
// normalised source; a stock model keeps its path. A model path is normalised with the
// default model folder; when that finds no entry (the pushing instance had another
// KIDRA_3DMODEL_DIR), the one library entry whose path ends with the model path below the
// model folder is used. A model without an entry is an error.
func rewriteModels(footprint *sexpr.Node, files []partfile.File) error {
	bySource := map[string]partfile.File{}
	for _, file := range files {
		if file.Role == partfile.Role3DModel && file.Source != "" {
			bySource[file.Source] = file
		}
	}
	for _, model := range sexpr.Children(footprint, "model") {
		if len(model.List) < 2 || model.List[1].IsList {
			continue
		}
		modelPath := model.List[1].Atom
		file, ok, err := modelFile(modelPath, bySource)
		if err != nil {
			return fmt.Errorf("3D model %q: %w", modelPath, err)
		}
		if !ok {
			return fmt.Errorf("3D model %q has no files[] entry", modelPath)
		}
		if file.IsStockModel() {
			continue
		}
		if file.Hash == "" || file.Visibility == "" || file.Ext == "" {
			return fmt.Errorf("3D model %q: files[] entry without hash, ext or visibility", modelPath)
		}
		model.List[1] = quoted(ModelPath(file))
	}
	return nil
}

func modelFile(modelPath string, bySource map[string]partfile.File) (partfile.File, bool, error) {
	source, err := defaultResolver.Parse(modelPath)
	if err != nil {
		return partfile.File{}, false, err
	}
	if file, ok := bySource[source.Source]; ok {
		return file, true, nil
	}
	if source.Kind != modelsource.KindLibrary {
		return partfile.File{}, false, nil
	}
	below, err := modelsource.Resolver{}.Parse(modelPath) // relative to the model folder
	if err != nil || below.Kind != modelsource.KindLibrary {
		return partfile.File{}, false, nil
	}
	var found []partfile.File
	for src, file := range bySource {
		if rest, ok := strings.CutPrefix(src, partfile.SourceLibrary); ok && strings.HasSuffix("/"+rest, "/"+below.Path) {
			found = append(found, file)
		}
	}
	if len(found) != 1 {
		return partfile.File{}, false, nil
	}
	return found[0], true, nil
}
