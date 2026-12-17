package partfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

// ProjectFileName is the project settings file in .kidra/.
const ProjectFileName = "project.json"

// DefaultSharedFileLimit is the shared file limit when project.json sets none: 25 MB
// (MiB) per file (REQ-FIL-11); GitHub warns at 50 MB and refuses 100 MB.
const DefaultSharedFileLimit int64 = 25 << 20

// MaxProjectSize is the size limit of project.json.
const MaxProjectSize = 64 << 10

// Project holds the settings in .kidra/project.json that every instance and CI must
// agree on (module 1, Project settings). Keys this package doesn't know are left to the
// packages that own them and ignored here.
type Project struct {
	// FileVisibilityDefaults is the visibility of a new file per role (shared or local);
	// a missing role uses the built-in default.
	FileVisibilityDefaults map[string]string `json:"fileVisibilityDefaults,omitempty"`
	// SharedFileLimit is the largest shared file in bytes; 0 means DefaultSharedFileLimit.
	SharedFileLimit int64 `json:"sharedFileLimit,omitempty"`
	// AllowedLibraries are symbol library nicknames, beyond KiCad's stock libraries, that
	// placed symbols may come from without a warning.
	AllowedLibraries []string `json:"allowedLibraries,omitempty"`
}

// Limit returns the shared file limit in bytes.
func (p Project) Limit() int64 {
	if p.SharedFileLimit > 0 {
		return p.SharedFileLimit
	}
	return DefaultSharedFileLimit
}

// DecodeProject parses project.json. Problems use the codes of part.json (invalid-json,
// too-large, bad-role, bad-visibility, bad-value); the settings that could be read are
// returned with them.
func DecodeProject(data []byte) (Project, []Problem) {
	if len(data) > MaxProjectSize {
		return Project{}, []Problem{{Code: CodeTooLarge, Path: ProjectFileName, Message: fmt.Sprintf("larger than %d bytes", MaxProjectSize)}}
	}
	var raw struct {
		FileVisibilityDefaults map[string]string `json:"fileVisibilityDefaults"`
		SharedFileLimit        json.Number       `json:"sharedFileLimit"`
		AllowedLibraries       []string          `json:"allowedLibraries"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&raw); err != nil {
		return Project{}, []Problem{{Code: CodeInvalidJSON, Message: err.Error()}}
	}
	var problems []Problem
	add := func(code, path, format string, args ...any) {
		problems = append(problems, Problem{Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
	}
	project := Project{AllowedLibraries: raw.AllowedLibraries}
	if raw.SharedFileLimit != "" {
		limit, err := raw.SharedFileLimit.Int64()
		if err != nil || limit <= 0 {
			add(CodeBadValue, "sharedFileLimit", "%s is not a positive number of bytes", raw.SharedFileLimit)
		} else {
			project.SharedFileLimit = limit
		}
	}
	for role, visibility := range raw.FileVisibilityDefaults {
		switch {
		case !slices.Contains([]string{RoleDatasheet, Role3DModel, RoleImage, RoleOther}, role):
			add(CodeBadRole, "fileVisibilityDefaults."+role, "unknown role %q", role)
		case visibility != VisibilityShared && visibility != VisibilityLocal:
			add(CodeBadVisibility, "fileVisibilityDefaults."+role, "%q is neither shared nor local", visibility)
		default:
			if project.FileVisibilityDefaults == nil {
				project.FileVisibilityDefaults = map[string]string{}
			}
			project.FileVisibilityDefaults[role] = visibility
		}
	}
	for i, library := range raw.AllowedLibraries {
		if library == "" || slices.ContainsFunc([]rune(library), forbiddenRune) {
			add(CodeBadValue, fmt.Sprintf("allowedLibraries[%d]", i), "%q is not a library nickname", library)
		}
	}
	slices.SortFunc(problems, func(a, b Problem) int { return compareStrings(a.Path, b.Path, a.Code, b.Code) })
	return project, problems
}
