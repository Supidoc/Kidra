package partfile

import (
	"path"
	"strings"
)

// ModelFileExt returns the lower-case extension of a model source's file name when it is
// on the 3D model allowlist (step, stp, wrl), else "". A library model named, say,
// ".gitattributes" is not a model and is never copied.
func ModelFileExt(source string) string {
	base := path.Base(source)
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(base), "."))
	if ext == "" || strings.TrimSuffix(base, path.Ext(base)) == "" || !AllowedExtension(Role3DModel, ext) {
		return ""
	}
	return ext
}
