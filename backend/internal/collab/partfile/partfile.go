// Package partfile reads, writes and validates part.json, the description of one project
// part in .kidra/parts/<id>/ (detailed design, module 1, "part.json schema"). It has no
// PocketBase dependency, so the generator, the validator and the agent can use it alone.
//
// What needs other packages is checked elsewhere: the data and display hashes and the
// generated KiCad fields are compared by dataform.Validate, which runs Validate first.
package partfile

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
)

// Format is the part.json format this package reads and writes. Another value makes the
// project read-only (REQ-CMP-3).
const Format = 1

// File and folder names inside a part folder.
const (
	FileName          = "part.json"
	SymbolFileName    = "symbol.kicad_sym"
	FootprintFileName = "footprint.kicad_mod"
)

// Size limits (REQ-SEC-2).
const (
	MaxPartSize      = 64 << 10
	MaxSymbolSize    = 1 << 20
	MaxFootprintSize = 2 << 20
)

// File roles.
const (
	RoleDatasheet = "datasheet"
	Role3DModel   = "3d-model"
	RoleImage     = "image"
	RoleOther     = "other"
)

// File visibilities.
const (
	VisibilityShared = "shared"
	VisibilityLocal  = "local"
)

// Prefixes of files[].source (see internal/library/modelsource).
const (
	SourceKicadStock = "kicad-stock:"
	SourceLibrary    = "library:"
	SourcePrivate    = "private:"
	SourceVar        = "var:"
	SourceAbs        = "abs:"
)

// allowedExtensions is the extension allowlist per role (REQ-SEC-4), lower case without
// the dot. SVG is left out on purpose: it can carry scripts.
var allowedExtensions = map[string][]string{
	RoleDatasheet: {"pdf"},
	RoleImage:     {"jpeg", "jpg", "png", "webp"},
	Role3DModel:   {"step", "stp", "wrl"},
	RoleOther:     {"csv", "pdf", "txt"},
}

// AllowedExtension reports whether ext (without dot, compared in lower case) may be used
// for a file of the role.
func AllowedExtension(role, ext string) bool {
	return slices.Contains(allowedExtensions[role], strings.ToLower(ext))
}

// AllowedExtensions returns the allowlist of a role, sorted.
func AllowedExtensions(role string) []string {
	return slices.Clone(allowedExtensions[role])
}

// Part is the content of part.json.
type Part struct {
	Format     int      `json:"format"`
	ID         string   `json:"id"`
	SymbolName string   `json:"symbolName"`
	Origin     string   `json:"origin"`
	Aliases    []string `json:"aliases"`
	Kidra      Kidra    `json:"kidra"`
	Files      []File   `json:"files"`
	KiCad      KiCad    `json:"kicad"`
	Hash       Hashes   `json:"hash"`
}

// Kidra is the part's data, master data by name (REQ-PRT-13).
type Kidra struct {
	Category         string        `json:"category"`
	Designator       string        `json:"designator"`
	Description      string        `json:"description"`
	Tags             []string      `json:"tags"`
	Value            Value         `json:"value"`
	Manufacturer     string        `json:"manufacturer"`
	MPN              string        `json:"mpn"`
	Status           string        `json:"status"`
	ExcludeFromBom   bool          `json:"excludeFromBom"`
	ExcludeFromBoard bool          `json:"excludeFromBoard"`
	Ratings          []Rating      `json:"ratings"`
	Distributors     []Distributor `json:"distributors"`
	// FootprintName only suggests a name when the footprint is imported into another
	// library; it is in no hash.
	FootprintName string `json:"footprintName"`
}

// Value is { "si": number, "unit": name } for numeric parts, else { "raw": text }.
type Value struct {
	Numeric bool
	SI      float64
	Unit    string
	Raw     string
}

// NumericValue returns a numeric value.
func NumericValue(si float64, unit string) Value { return Value{Numeric: true, SI: si, Unit: unit} }

// RawValue returns a text value.
func RawValue(raw string) Value { return Value{Raw: raw} }

// MarshalJSON writes {"si","unit"} or {"raw"}.
func (v Value) MarshalJSON() ([]byte, error) {
	if v.Numeric {
		return json.Marshal(struct {
			SI   float64 `json:"si"`
			Unit string  `json:"unit"`
		}{v.SI, v.Unit})
	}
	return json.Marshal(struct {
		Raw string `json:"raw"`
	}{v.Raw})
}

// UnmarshalJSON reads {"si","unit"} or {"raw"}. Unknown keys are reported by Decode's
// key check; a mix of both forms is an error here.
func (v *Value) UnmarshalJSON(data []byte) error {
	var raw struct {
		SI   *float64 `json:"si"`
		Unit *string  `json:"unit"`
		Raw  *string  `json:"raw"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch {
	case raw.Raw != nil && raw.SI == nil && raw.Unit == nil:
		*v = RawValue(*raw.Raw)
	case raw.Raw == nil && raw.SI != nil:
		if math.IsNaN(*raw.SI) || math.IsInf(*raw.SI, 0) {
			return &valueError{"si is not a finite number"}
		}
		unit := ""
		if raw.Unit != nil {
			unit = *raw.Unit
		}
		*v = NumericValue(*raw.SI, unit)
	default:
		return &valueError{`value must be {"si","unit"} or {"raw"}`}
	}
	return nil
}

type valueError struct{ message string }

func (e *valueError) Error() string { return "kidra.value: " + e.message }

// Rating is one rating.
type Rating struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Distributor is one distributor part number.
type Distributor struct {
	Name   string `json:"name"`
	Number string `json:"number"`
}

// File is one files[] entry. Which keys are set depends on the kind:
//   - stock model: Role and Source only;
//   - library or private model: Source, Hash, Ext, Visibility, Redistributable;
//   - datasheet, image, other attachment: Hash, Ext, Visibility, Redistributable and
//     optionally SourceURL;
//   - URL-only attachment: Role and SourceURL.
type File struct {
	Role            string `json:"role"`
	Source          string `json:"source,omitempty"`
	Hash            string `json:"hash,omitempty"`
	Ext             string `json:"ext,omitempty"`
	Visibility      string `json:"visibility,omitempty"`
	Redistributable *bool  `json:"redistributable,omitempty"`
	SourceURL       string `json:"sourceUrl,omitempty"`
}

// IsStockModel reports whether the entry is a KiCad stock model, which is never copied
// and has no visibility.
func (f File) IsStockModel() bool {
	return f.Role == Role3DModel && strings.HasPrefix(f.Source, SourceKicadStock)
}

// KiCad holds the fields exactly as the generator writes them into the symbol.
type KiCad struct {
	Fields []Field `json:"fields"`
}

// Field is one KiCad symbol field.
type Field struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Visible bool   `json:"visible"`
}

// Hashes caches the data hash ("kd1:…") and the display hash ("kp1:…").
type Hashes struct {
	Data    string `json:"data"`
	Display string `json:"display"`
}

// SymbolNameFor returns the symbol name of a part id: its first 12 hex characters.
func SymbolNameFor(id string) string {
	hex := strings.ReplaceAll(id, "-", "")
	if len(hex) < 12 {
		return hex
	}
	return hex[:12]
}

// SortLists sorts the lists the writing rules keep sorted: aliases, tags, ratings (key,
// then value), distributors (name, then number) and files (role, then hash, then source
// and source URL). kicad.fields keep the generator's order. It sorts in place.
func SortLists(p *Part) {
	slices.Sort(p.Aliases)
	slices.Sort(p.Kidra.Tags)
	slices.SortStableFunc(p.Kidra.Ratings, func(a, b Rating) int {
		return compareStrings(a.Key, b.Key, a.Value, b.Value)
	})
	slices.SortStableFunc(p.Kidra.Distributors, func(a, b Distributor) int {
		return compareStrings(a.Name, b.Name, a.Number, b.Number)
	})
	slices.SortStableFunc(p.Files, CompareFiles)
}

// CompareFiles orders files[] entries: role, hash, source, source URL, ext, visibility.
func CompareFiles(a, b File) int {
	return compareStrings(a.Role, b.Role, a.Hash, b.Hash, a.Source, b.Source,
		a.SourceURL, b.SourceURL, a.Ext, b.Ext, a.Visibility, b.Visibility)
}

// compareStrings compares pairs (a1, b1, a2, b2, …) in order.
func compareStrings(pairs ...string) int {
	for i := 0; i+1 < len(pairs); i += 2 {
		if c := strings.Compare(pairs[i], pairs[i+1]); c != 0 {
			return c
		}
	}
	return 0
}

// Problem is one validation finding. Code is stable and machine-readable; Path names the
// key (e.g. "files[2].hash"); Message is for people.
type Problem struct {
	Code    string
	Path    string
	Message string
}

func (p Problem) String() string {
	if p.Path == "" {
		return p.Code + ": " + p.Message
	}
	return fmt.Sprintf("%s: %s: %s", p.Code, p.Path, p.Message)
}

// Problem codes.
const (
	CodeUnknownFormat            = "unknown-format"
	CodeInvalidJSON              = "invalid-json"
	CodeUnknownKey               = "unknown-key"
	CodeTooLarge                 = "too-large"
	CodeControlCharacter         = "control-character"
	CodeBadID                    = "bad-id"
	CodeSymbolNameMismatch       = "symbol-name-mismatch"
	CodeFolderNameMismatch       = "folder-name-mismatch"
	CodeBadOrigin                = "bad-origin"
	CodeBadAlias                 = "bad-alias"
	CodeBadValue                 = "bad-value"
	CodeBadRole                  = "bad-role"
	CodeBadFileEntry             = "bad-file-entry"
	CodeBadSource                = "bad-source"
	CodeBadHash                  = "bad-hash"
	CodeBadExtension             = "bad-extension"
	CodeBadVisibility            = "bad-visibility"
	CodeSharedNotRedistributable = "shared-not-redistributable"
	CodeBadSourceURL             = "bad-source-url"
	CodeBadField                 = "bad-field"
	CodeBadHashString            = "bad-hash-string"
	CodeMissingFile              = "missing-file"
	CodeNotRegularFile           = "not-regular-file"
	CodeDuplicateDatasheet       = "duplicate-datasheet"
	// Checked by dataform.Validate:
	CodeBadSymbol           = "bad-symbol"
	CodeBadFootprint        = "bad-footprint"
	CodeDataHashMismatch    = "data-hash-mismatch"
	CodeDisplayHashMismatch = "display-hash-mismatch"
	CodeFieldsMismatch      = "fields-mismatch"
)

// ProblemsError is returned by Read and Decode when part.json is not valid.
type ProblemsError struct {
	Problems []Problem
}

func (e *ProblemsError) Error() string {
	lines := make([]string, len(e.Problems))
	for i, problem := range e.Problems {
		lines[i] = problem.String()
	}
	return "invalid part.json: " + strings.Join(lines, "; ")
}

// HasCode reports whether one of the problems has the code.
func HasCode(problems []Problem, code string) bool {
	return slices.ContainsFunc(problems, func(p Problem) bool { return p.Code == code })
}
