package partfile

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var (
	uuidV4Pattern      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	originPattern      = regexp.MustCompile(`^i-[0-9a-f]{12}$`)
	sha256Pattern      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	dataHashPattern    = regexp.MustCompile(`^kd1:[0-9a-f]{64}$`)
	displayHashPattern = regexp.MustCompile(`^kp1:[0-9a-f]{64}$`)
	privateSource      = regexp.MustCompile(`^private:([0-9a-f]{64})\.(step|stp|wrl)$`)
)

// IsUUIDv4 reports whether s is a lower-case UUID v4.
func IsUUIDv4(s string) bool { return uuidV4Pattern.MatchString(s) }

// Validate checks a parsed part against the format 1 rules that need no other package:
// ids, names, files[] entries (at most one datasheet), value, field names, hash string
// syntax, and control and bidi override characters (newline and tab are allowed). With
// a non-empty dir it also checks the folder without reading it: its name equals the id,
// symbol.kicad_sym exists, symbol and footprint are regular files (Lstat, a symlink is
// never followed) and within their size limits. Unknown keys are found by Decode.
// The hash values and the generated fields are checked by dataform.Validate.
func Validate(p Part, dir string) []Problem {
	var problems []Problem
	add := func(code, path, format string, args ...any) {
		problems = append(problems, Problem{Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
	}

	if p.Format != Format {
		add(CodeUnknownFormat, "format", "format %d is not supported", p.Format)
	}
	if !IsUUIDv4(p.ID) {
		add(CodeBadID, "id", "%q is not a lower-case UUID v4", p.ID)
	}
	if p.SymbolName != SymbolNameFor(p.ID) || len(p.SymbolName) != 12 {
		add(CodeSymbolNameMismatch, "symbolName", "%q is not the first 12 hex characters of the id", p.SymbolName)
	}
	if !originPattern.MatchString(p.Origin) {
		add(CodeBadOrigin, "origin", `%q is not "i-" and 12 hex characters`, p.Origin)
	}
	for i, alias := range p.Aliases {
		if !IsUUIDv4(alias) || alias == p.ID {
			add(CodeBadAlias, fmt.Sprintf("aliases[%d]", i), "%q is not another part's UUID v4", alias)
		}
	}
	datasheets := 0
	for i, file := range p.Files {
		validateFile(file, fmt.Sprintf("files[%d]", i), add)
		if file.Role == RoleDatasheet {
			if datasheets++; datasheets == 2 {
				add(CodeDuplicateDatasheet, fmt.Sprintf("files[%d]", i), "a part has at most one datasheet")
			}
		}
	}
	for i, field := range p.KiCad.Fields {
		if strings.TrimSpace(field.Name) == "" {
			add(CodeBadField, fmt.Sprintf("kicad.fields[%d].name", i), "empty field name")
		}
	}
	if !dataHashPattern.MatchString(p.Hash.Data) {
		add(CodeBadHashString, "hash.data", `%q is not "kd1:" and 64 hex characters`, p.Hash.Data)
	}
	if !displayHashPattern.MatchString(p.Hash.Display) {
		add(CodeBadHashString, "hash.display", `%q is not "kp1:" and 64 hex characters`, p.Hash.Display)
	}

	eachString(p, func(path, value string) {
		if i := strings.IndexFunc(value, forbiddenRune); i >= 0 {
			add(CodeControlCharacter, path, "control or bidi override character U+%04X", []rune(value[i:])[0])
		}
	})

	if dir != "" {
		validateFolder(p, filepath.Base(filepath.Clean(dir)), func(name string) (fs.FileInfo, error) {
			return os.Lstat(filepath.Join(dir, name))
		}, add)
	}
	return problems
}

// ValidateFS is Validate for a part folder in a file system: dir is the folder's slash
// path in fsys (for example .kidra/parts/<id>). The folder is checked with fs.Lstat, which
// doesn't follow a symlink when fsys implements fs.ReadLinkFS (os.DirFS does).
func ValidateFS(p Part, fsys fs.FS, dir string) []Problem {
	problems := Validate(p, "")
	add := func(code, path, format string, args ...any) {
		problems = append(problems, Problem{Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
	}
	validateFolder(p, path.Base(dir), func(name string) (fs.FileInfo, error) {
		return fs.Lstat(fsys, path.Join(dir, name))
	}, add)
	return problems
}

// validateFolder checks a part folder without reading it: its name equals the id,
// symbol.kicad_sym exists, symbol and footprint are regular files within their limits.
func validateFolder(p Part, folder string, lstat func(name string) (fs.FileInfo, error), add func(code, path, format string, args ...any)) {
	if folder != p.ID {
		add(CodeFolderNameMismatch, "id", "folder %q does not match id %q", folder, p.ID)
	}
	checkSize := func(name string, limit int64, required bool) {
		info, err := lstat(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if required {
				add(CodeMissingFile, name, "missing")
			}
		case err != nil:
			add(CodeMissingFile, name, "%v", err)
		case !info.Mode().IsRegular():
			add(CodeNotRegularFile, name, "not a regular file (%s)", info.Mode().Type())
		case info.Size() > limit:
			add(CodeTooLarge, name, "%d bytes, more than %d", info.Size(), limit)
		}
	}
	checkSize(SymbolFileName, MaxSymbolSize, true)
	checkSize(FootprintFileName, MaxFootprintSize, false)
}

// forbiddenRune reports the characters text may not hold: control characters except
// newline and tab (CR is turned into LF when writing), and the bidi embedding, override
// and isolate characters U+202A–U+202E and U+2066–U+2069.
func forbiddenRune(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return false
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return unicode.IsControl(r)
	}
}

func validateFile(file File, at string, add func(code, path, format string, args ...any)) {
	switch file.Role {
	case RoleDatasheet, RoleImage, RoleOther, Role3DModel:
	default:
		add(CodeBadRole, at+".role", "unknown role %q", file.Role)
		return
	}
	if file.Hash != "" && !sha256Pattern.MatchString(file.Hash) {
		add(CodeBadHash, at+".hash", "%q is not a lower-case sha256 hex string", file.Hash)
	}
	if file.SourceURL != "" && !isHTTPURL(file.SourceURL) {
		add(CodeBadSourceURL, at+".sourceUrl", "%q is not an http or https URL", file.SourceURL)
	}

	switch {
	case file.IsStockModel():
		// { role, source } and nothing else.
		if file.Hash != "" || file.Ext != "" || file.Visibility != "" || file.Redistributable != nil || file.SourceURL != "" {
			add(CodeBadFileEntry, at, "a stock model has only role and source")
		}
		validateSource(file, at, add)
		return
	case file.Role == Role3DModel:
		if file.Source == "" {
			add(CodeBadFileEntry, at+".source", "a 3D model needs a source")
		} else {
			validateSource(file, at, add)
		}
		if file.SourceURL != "" {
			add(CodeBadFileEntry, at+".sourceUrl", "a 3D model has no source URL")
		}
	case file.Source != "":
		add(CodeBadFileEntry, at+".source", "only 3D models have a source")
	case file.Hash == "":
		// URL-only attachment: { role, sourceUrl }.
		if file.SourceURL == "" {
			add(CodeBadFileEntry, at, "an attachment needs a hash or a source URL")
		}
		if file.Ext != "" || file.Visibility != "" || file.Redistributable != nil {
			add(CodeBadFileEntry, at, "a URL-only attachment has only role and sourceUrl")
		}
		return
	}

	// A stored file: hash, ext, visibility and redistributable.
	if file.Hash == "" {
		add(CodeBadFileEntry, at+".hash", "missing")
	}
	if file.Ext == "" {
		add(CodeBadFileEntry, at+".ext", "missing")
	} else if !AllowedExtension(file.Role, file.Ext) || file.Ext != strings.ToLower(file.Ext) {
		add(CodeBadExtension, at+".ext", "%q is not allowed for role %s (allowed: %s)", file.Ext, file.Role,
			strings.Join(AllowedExtensions(file.Role), ", "))
	}
	switch file.Visibility {
	case VisibilityShared, VisibilityLocal:
	case "":
		add(CodeBadFileEntry, at+".visibility", "missing")
	default:
		add(CodeBadVisibility, at+".visibility", "%q is neither shared nor local", file.Visibility)
	}
	if file.Redistributable == nil {
		add(CodeBadFileEntry, at+".redistributable", "missing")
	} else if !*file.Redistributable && file.Visibility == VisibilityShared {
		add(CodeSharedNotRedistributable, at+".visibility", "a file that is not redistributable is always local")
	}
}

// validateSource checks a 3D model's normalised source string.
func validateSource(file File, at string, add func(code, path, format string, args ...any)) {
	source := file.Source
	relative := func(rest string) bool {
		return rest != "" && !strings.HasPrefix(rest, "/") && !strings.Contains(rest, `\`) &&
			path.Clean(rest) == rest && rest != ".." && !strings.HasPrefix(rest, "../")
	}
	switch {
	case strings.HasPrefix(source, SourceKicadStock):
		if !relative(strings.TrimPrefix(source, SourceKicadStock)) {
			add(CodeBadSource, at+".source", "%q is not a normalised stock model path", source)
		}
	case strings.HasPrefix(source, SourceLibrary):
		if !relative(strings.TrimPrefix(source, SourceLibrary)) {
			add(CodeBadSource, at+".source", "%q is not a normalised repository path", source)
		} else if ModelFileExt(source) == "" {
			add(CodeBadSource, at+".source", "%q is not a 3D model file (step, stp, wrl)", source)
		}
	case strings.HasPrefix(source, SourcePrivate):
		match := privateSource.FindStringSubmatch(source)
		if match == nil {
			add(CodeBadSource, at+".source", "%q is not private:<sha256>.<step|stp|wrl>", source)
		} else if match[1] != file.Hash || match[2] != file.Ext {
			add(CodeBadSource, at+".source", "%q does not match the file's hash and ext", source)
		}
	case strings.HasPrefix(source, SourceVar), strings.HasPrefix(source, SourceAbs):
		add(CodeBadSource, at+".source", "%q: models from unknown variables or absolute paths can't be shared", source)
	default:
		add(CodeBadSource, at+".source", "%q has no known source prefix", source)
	}
}

func isHTTPURL(s string) bool {
	parsed, err := url.Parse(s)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

// eachString calls fn with every string of the part and its path.
func eachString(p Part, fn func(path, value string)) {
	fn("id", p.ID)
	fn("symbolName", p.SymbolName)
	fn("origin", p.Origin)
	for i, alias := range p.Aliases {
		fn(fmt.Sprintf("aliases[%d]", i), alias)
	}
	k := p.Kidra
	fn("kidra.category", k.Category)
	fn("kidra.designator", k.Designator)
	fn("kidra.description", k.Description)
	for i, tag := range k.Tags {
		fn(fmt.Sprintf("kidra.tags[%d]", i), tag)
	}
	fn("kidra.value.unit", k.Value.Unit)
	fn("kidra.value.raw", k.Value.Raw)
	fn("kidra.manufacturer", k.Manufacturer)
	fn("kidra.mpn", k.MPN)
	fn("kidra.status", k.Status)
	for i, rating := range k.Ratings {
		fn(fmt.Sprintf("kidra.ratings[%d].key", i), rating.Key)
		fn(fmt.Sprintf("kidra.ratings[%d].value", i), rating.Value)
	}
	for i, distributor := range k.Distributors {
		fn(fmt.Sprintf("kidra.distributors[%d].name", i), distributor.Name)
		fn(fmt.Sprintf("kidra.distributors[%d].number", i), distributor.Number)
	}
	fn("kidra.footprintName", k.FootprintName)
	for i, file := range p.Files {
		at := fmt.Sprintf("files[%d].", i)
		fn(at+"role", file.Role)
		fn(at+"source", file.Source)
		fn(at+"hash", file.Hash)
		fn(at+"ext", file.Ext)
		fn(at+"visibility", file.Visibility)
		fn(at+"sourceUrl", file.SourceURL)
	}
	for i, field := range p.KiCad.Fields {
		fn(fmt.Sprintf("kicad.fields[%d].name", i), field.Name)
		fn(fmt.Sprintf("kicad.fields[%d].value", i), field.Value)
	}
	fn("hash.data", p.Hash.Data)
	fn("hash.display", p.Hash.Display)
}
