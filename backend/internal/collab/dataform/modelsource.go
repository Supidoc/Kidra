package dataform

import (
	"os"
	"path"
	"path/filepath"
	"strings"

	"kidra/internal/collab/partfile"
	"kidra/internal/library/modelsource"
)

// ModelSource normalises a footprint's 3D model path to its source string, as
// files[].source and the "path:" ref hold it (see internal/library/modelsource):
//
//	kicad-stock:<path>       ${KICAD6_3DMODEL_DIR} … ${KICAD10_3DMODEL_DIR} (any versioned
//	                         KICAD<n>_3DMODEL_DIR), unless the file is in the repository
//	library:<repo path>      relative paths, ${KICAD_3DMODEL_DIR}, ${KICAD_USER_3DMODEL_DIR},
//	                         ${KIDRA_3DMODEL_DIR}, ${KIPRJMOD} (the model folder),
//	                         ${KICAD_USER_BASE_DIR} (the repository root), and a stock
//	                         path whose file exists below libraryRoot's model folder
//	private:<sha256>.<ext>   ${KIDRA_PRIVATE_3DMODELS}/<sha256>.<ext>
//	var:<NAME>/<path>        any other variable; Shareable reports false
//	abs:<path>               an absolute path; Shareable reports false
//
// Backslashes become "/", "." and ".." segments are resolved, case is kept. libraryRoot
// is the library repository's working tree; "" skips the stock-in-repository check. The
// check only looks for the file's directory entry, it never reads the model. An empty or
// malformed path, or one that climbs out of its root, is an error.
func ModelSource(resolver modelsource.Resolver, modelPath, libraryRoot string) (string, error) {
	source, err := resolver.Parse(modelPath)
	if err != nil {
		return "", err
	}
	if source.Kind == modelsource.KindKicadStock && libraryRoot != "" {
		repoPath := path.Clean(modelDir(resolver) + "/" + source.Path)
		if !strings.HasPrefix(repoPath, "../") && repoPath != ".." {
			info, err := os.Lstat(filepath.Join(libraryRoot, filepath.FromSlash(repoPath)))
			if err == nil && info.Mode().IsRegular() {
				return partfile.SourceLibrary + repoPath, nil
			}
		}
	}
	return source.Source, nil
}

// Shareable reports whether a model source can go into a project: var: and abs: sources
// stop the exporter.
func Shareable(source string) bool {
	return !strings.HasPrefix(source, partfile.SourceVar) && !strings.HasPrefix(source, partfile.SourceAbs)
}

// modelDir is the repository-relative model folder, as modelsource.Resolver uses it.
func modelDir(resolver modelsource.Resolver) string {
	dir := strings.Trim(strings.ReplaceAll(resolver.ModelDir, `\`, "/"), "/")
	if dir == "" {
		return "."
	}
	return dir
}
