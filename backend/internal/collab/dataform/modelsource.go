package dataform

import (
	"strings"

	"kidra/internal/collab/partfile"
	"kidra/internal/library/modelsource"
)

// ModelSource normalises a footprint's 3D model path to its source string, as
// files[].source and the "path:" ref hold it. It wraps modelsource.Resolver.Parse and
// depends only on the path text, never on which files exist:
//
//	kicad-stock:<path>       ${KICAD6_3DMODEL_DIR} … ${KICAD10_3DMODEL_DIR} (any versioned
//	                         KICAD<n>_3DMODEL_DIR), also when the file is in the library
//	                         repository
//	library:<repo path>      relative paths, ${KICAD_3DMODEL_DIR}, ${KICAD_USER_3DMODEL_DIR},
//	                         ${KIDRA_3DMODEL_DIR}, ${KIPRJMOD} (the model folder),
//	                         ${KICAD_USER_BASE_DIR} (the repository root)
//	private:<sha256>.<ext>   ${KIDRA_PRIVATE_3DMODELS}/<sha256>.<ext>
//	var:<NAME>/<path>        any other variable; Shareable reports false
//	abs:<path>               an absolute path; Shareable reports false
//
// Backslashes become "/", "." and ".." segments are resolved, case is kept. An empty or
// malformed path, or one that climbs out of its root, is an error.
func ModelSource(resolver modelsource.Resolver, modelPath string) (string, error) {
	source, err := resolver.Parse(modelPath)
	if err != nil {
		return "", err
	}
	return source.Source, nil
}

// Shareable reports whether a model source can go into a project: var: and abs: sources
// stop the exporter.
func Shareable(source string) bool {
	return !strings.HasPrefix(source, partfile.SourceVar) && !strings.HasPrefix(source, partfile.SourceAbs)
}
