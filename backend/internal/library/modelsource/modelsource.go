// Package modelsource maps a footprint's 3D model path (the `(model "...")` value) to its
// source and, where it lives on this machine, its file. The 3D preview and the exporter
// share it so both agree on what a model path means.
//
// # Source strings
//
// Every path normalises to one deterministic source string (Source.Source); the exporter
// hashes it as `files[].source`:
//
//	kicad-stock:<path>      below KiCad's stock model dir, from ${KICAD<n>_3DMODEL_DIR}
//	                        e.g. kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.step
//	library:<path>          repo-relative path in the library repository, from
//	                        ${KIDRA_3DMODEL_DIR}, ${KICAD_USER_3DMODEL_DIR} (any unversioned
//	                        ${KICAD*_3DMODEL_DIR}), ${KIPRJMOD}, ${KICAD_USER_BASE_DIR} or a
//	                        relative path (relative to the model dir)
//	                        e.g. library:3dmodels/packages/SOT-23.step
//	private:<sha256>.<ext>  an instance-stored model, from ${KIDRA_PRIVATE_3DMODELS}/<sha256>.<ext>
//	                        (lower-case hash; ext is step, stp or wrl)
//	var:<NAME>/<path>       a leading variable Kidra does not know, e.g. var:MYLIB/a/b.step
//	abs:<path>              an absolute path, e.g. abs:/opt/models/x.step or abs:C:/m/x.step
//
// Normalisation: backslashes become "/", "." and ".." segments and empty segments are
// resolved, variables are written `${NAME}` or `$(NAME)` and only count at the start. A
// path that climbs out of its root with ".." is an error (ErrOutsideRoot), never a path
// below another root. A variable anywhere but the start is ErrInvalidPath.
package modelsource

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Kind is the source category of a model path.
type Kind string

const (
	KindLibrary    Kind = "library"
	KindKicadStock Kind = "kicad-stock"
	KindPrivate    Kind = "private"
	KindVar        Kind = "var"
	KindAbs        Kind = "abs"
)

// PrivateVariable is the KiCad path variable of the folder `kidra models sync` fills.
const PrivateVariable = "KIDRA_PRIVATE_3DMODELS"

var (
	// ErrOutsideRoot: the path climbs out of its root (or a resolved file lies outside it).
	ErrOutsideRoot = errors.New("model path resolves outside its root")
	// ErrInvalidPath: the path is empty or malformed (variable not at the start, bad private name).
	ErrInvalidPath = errors.New("invalid model path")
)

var (
	leadingVariable   = regexp.MustCompile(`^\$[{(]([^})]*)[})]`)
	anyVariable       = regexp.MustCompile(`\$[{(][^})]*[})]`)
	stockVariable     = regexp.MustCompile(`^KICAD[0-9]+_3DMODEL_DIR$`)
	modelDirVariable  = regexp.MustCompile(`^(KICAD[A-Z0-9_]*_3DMODEL_DIR|KIPRJMOD|KIDRA_3DMODEL_DIR)$`)
	baseDirVariable   = regexp.MustCompile(`^KICAD[0-9]*_USER_BASE_DIR$`)
	windowsDrive      = regexp.MustCompile(`^[A-Za-z]:(/|$)`)
	privateName       = regexp.MustCompile(`^([0-9a-fA-F]{64})\.((?i:step|stp|wrl))$`)
	alternativeSuffix = []string{".step", ".STEP", ".stp", ".STP", ".wrl", ".WRL"}
)

// Source is a parsed model path.
type Source struct {
	Kind Kind
	// Source is the normalised source string, e.g. "library:3dmodels/a.step".
	Source string
	// Path is the part after the kind: repo-relative (library), stock-relative
	// (kicad-stock), "<NAME>/<rest>" (var), absolute (abs); empty for private.
	Path string
	// Hash and Ext are set for private sources (lower-case hash, lower-case extension).
	Hash, Ext string
}

// Resolver resolves model paths against the library's model directory and KiCad's stock models.
type Resolver struct {
	// ModelDir is the repo-relative directory ${KIDRA_3DMODEL_DIR} maps to (default "3dmodels").
	ModelDir string
	// StockDir is KiCad's stock 3D model directory, or "".
	StockDir string
}

// Parse normalises a model path to its Source without touching the file system.
func (r Resolver) Parse(model3d string) (Source, error) {
	value := strings.TrimSpace(strings.ReplaceAll(model3d, `\`, "/"))
	if value == "" {
		return Source{}, ErrInvalidPath
	}

	if match := leadingVariable.FindStringSubmatch(value); match != nil {
		name, rest := match[1], value[len(match[0]):]
		if anyVariable.MatchString(rest) {
			return Source{}, ErrInvalidPath
		}
		switch {
		case stockVariable.MatchString(name):
			cleaned, err := cleanBelow(rest)
			if err != nil || cleaned == "" {
				return Source{}, ErrOutsideRoot
			}
			return Source{Kind: KindKicadStock, Source: "kicad-stock:" + cleaned, Path: cleaned}, nil
		case name == PrivateVariable:
			match := privateName.FindStringSubmatch(strings.TrimPrefix(rest, "/"))
			if match == nil {
				return Source{}, ErrInvalidPath
			}
			hash, ext := strings.ToLower(match[1]), strings.ToLower(match[2])
			return Source{Kind: KindPrivate, Source: "private:" + hash + "." + ext, Hash: hash, Ext: ext}, nil
		case modelDirVariable.MatchString(name):
			return r.library(r.modelDir() + "/" + rest)
		case baseDirVariable.MatchString(name):
			return r.library("./" + rest)
		default:
			cleaned, err := cleanBelow(rest)
			if err != nil {
				return Source{}, err
			}
			if cleaned == "" {
				return Source{}, ErrInvalidPath
			}
			p := name + "/" + cleaned
			return Source{Kind: KindVar, Source: "var:" + p, Path: p}, nil
		}
	}
	if anyVariable.MatchString(value) {
		return Source{}, ErrInvalidPath
	}

	if strings.HasPrefix(value, "/") || windowsDrive.MatchString(value) {
		cleaned := path.Clean(value)
		if windowsDrive.MatchString(cleaned) && len(cleaned) == 2 {
			cleaned += "/"
		}
		return Source{Kind: KindAbs, Source: "abs:" + cleaned, Path: cleaned}, nil
	}
	return r.library(r.modelDir() + "/" + value)
}

func (r Resolver) modelDir() string {
	dir := strings.Trim(strings.ReplaceAll(r.ModelDir, `\`, "/"), "/")
	if dir == "" {
		return "."
	}
	return dir
}

func (r Resolver) library(value string) (Source, error) {
	cleaned, err := cleanBelow(value)
	if err != nil || cleaned == "" {
		return Source{}, ErrOutsideRoot
	}
	return Source{Kind: KindLibrary, Source: "library:" + cleaned, Path: cleaned}, nil
}

// cleanBelow cleans a slash path relative to a root; it errors when the path climbs out of
// the root. The root itself comes back as "".
func cleanBelow(value string) (string, error) {
	cleaned := path.Clean("./" + value)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", ErrOutsideRoot
	}
	if cleaned == "." {
		return "", nil
	}
	return cleaned, nil
}

// Resolved is a Source and, when it exists on this machine, its file.
type Resolved struct {
	Source
	// File is the absolute path of the model file, "" for private, var and abs sources
	// (private models live in the instance's storage; var and abs paths never resolve).
	File string
}

// Resolve parses model3d and finds its file. kicad-stock paths are looked up in StockDir
// first and fall back to the library repository (repoRoot, "" when not cloned yet);
// library paths only in the repository. The file is always inside its root, also after
// symlinks. The error is fs.ErrNotExist when nothing was found. For a private source the
// result has no File and a nil error; the caller reads the model from storage by hash.
func (r Resolver) Resolve(repoRoot string, model3d string) (Resolved, error) {
	source, err := r.Parse(model3d)
	if err != nil {
		return Resolved{}, err
	}
	result := Resolved{Source: source}
	switch source.Kind {
	case KindPrivate:
		return result, nil
	case KindKicadStock:
		if r.StockDir != "" {
			if file, err := resolveInside(r.StockDir, source.Path); err == nil {
				result.File = file
				return result, nil
			}
		}
		// Fall back to the same path below the model dir of the repository.
		if repoRoot == "" {
			return result, fs.ErrNotExist
		}
		file, err := resolveInside(repoRoot, r.modelDir()+"/"+source.Path)
		if err != nil {
			return result, err
		}
		result.File = file
		return result, nil
	case KindLibrary:
		if repoRoot == "" {
			return result, fs.ErrNotExist
		}
		file, err := resolveInside(repoRoot, source.Path)
		if err != nil {
			return result, err
		}
		result.File = file
		return result, nil
	default:
		return result, fs.ErrNotExist
	}
}

// candidates lists the files to try for a model, in order: the referenced file, then the
// same stem as .step/.stp, then as .wrl.
func candidates(relativePath string) []string {
	stem := strings.TrimSuffix(relativePath, path.Ext(relativePath))
	list := []string{relativePath}
	for _, alternative := range alternativeSuffix {
		if candidate := stem + alternative; candidate != relativePath {
			list = append(list, candidate)
		}
	}
	return list
}

// resolveInside finds the first existing candidate of relativePath below root. The result
// is guaranteed (after resolving symlinks) to be inside root; otherwise fs.ErrNotExist or
// ErrOutsideRoot.
func resolveInside(root string, relativePath string) (string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	for _, candidate := range candidates(relativePath) {
		resolved, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(candidate)))
		if err != nil {
			continue
		}
		if !isInside(root, resolved) {
			return "", ErrOutsideRoot
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		return resolved, nil
	}
	return "", fs.ErrNotExist
}

func isInside(root string, target string) bool {
	relative, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

// StockModelDirCandidates are common install locations of KiCad's stock 3D models.
var StockModelDirCandidates = []string{
	"/usr/share/kicad/3dmodels",
	"/usr/local/share/kicad/3dmodels",
	"/var/lib/flatpak/app/org.kicad.KiCad/current/active/files/share/kicad/3dmodels",
	"/Applications/KiCad/KiCad.app/Contents/SharedSupport/3dmodels",
	`C:\Program Files\KiCad\10.0\share\kicad\3dmodels`,
}

// FindStockModelDir returns configured (KIDRA_KICAD_STOCK_3DMODEL_DIR) when set, else the
// first existing directory of candidates, else "".
func FindStockModelDir(configured string, candidates []string) string {
	if configured != "" {
		return configured
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}
