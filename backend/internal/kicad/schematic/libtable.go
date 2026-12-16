package schematic

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"kidra/internal/kicad/sexpr"
)

// LibEntry is one (lib ...) row of a sym-lib-table or fp-lib-table.
type LibEntry struct {
	Name, Type, URI, Options, Descr string
}

// ParseLibTable parses the text of a library table.
func ParseLibTable(src []byte) ([]LibEntry, error) {
	root, err := sexpr.ParseOne(src)
	if err != nil {
		return nil, err
	}
	if head := sexpr.Head(root); head != "sym_lib_table" && head != "fp_lib_table" {
		return nil, fmt.Errorf("not a library table (starts with %q)", head)
	}
	var entries []LibEntry
	for _, lib := range sexpr.Children(root, "lib") {
		entry := LibEntry{}
		for _, field := range lib.List[1:] {
			value := sexpr.Arg(field, 1)
			switch sexpr.Head(field) {
			case "name":
				entry.Name = value
			case "type":
				entry.Type = value
			case "uri":
				entry.URI = value
			case "options":
				entry.Options = value
			case "descr":
				entry.Descr = value
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// GlobalSymLibTablePath returns where KiCad of the given version ("10.0") keeps the
// global sym-lib-table: KICAD_CONFIG_HOME when set, else the platform's config folder.
func GlobalSymLibTablePath(version string) (string, error) {
	if home := os.Getenv("KICAD_CONFIG_HOME"); home != "" {
		return filepath.Join(home, version, "sym-lib-table"), nil
	}
	var base string
	switch runtime.GOOS {
	case "darwin":
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(userHome, "Library", "Preferences", "kicad")
	default: // Linux: $XDG_CONFIG_HOME/kicad; Windows: %APPDATA%\kicad
		config, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(config, "kicad")
	}
	return filepath.Join(base, version, "sym-lib-table"), nil
}

// HTTPLib is the part of a .kicad_httplib file the relinker needs.
type HTTPLib struct {
	Name    string
	RootURL string
}

// ReadHTTPLib reads a .kicad_httplib file (JSON). The token, if any, is not kept.
func ReadHTTPLib(path string) (HTTPLib, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return HTTPLib{}, err
	}
	var file struct {
		Name   string `json:"name"`
		Source struct {
			RootURL string `json:"root_url"`
		} `json:"source"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return HTTPLib{}, fmt.Errorf("%s: %w", path, err)
	}
	return HTTPLib{Name: file.Name, RootURL: file.Source.RootURL}, nil
}

// IsOwnInstance reports whether an HTTP library's root_url points at the KiCad API of the
// Kidra instance at instanceURL (e.g. "https://kidra.example.com"; Kidra serves the API
// under /kicad-api). Host and port must match (case and default ports ignored) and the
// path must be the instance's /kicad-api path; the scheme is ignored, since an http URL
// that the server redirects to https reaches the same instance.
func IsOwnInstance(rootURL, instanceURL string) bool {
	root, err := url.Parse(strings.TrimSpace(rootURL))
	if err != nil || root.Host == "" {
		return false
	}
	instance, err := url.Parse(strings.TrimSpace(instanceURL))
	if err != nil || instance.Host == "" {
		return false
	}
	if hostPort(root) != hostPort(instance) {
		return false
	}
	want := strings.TrimRight(instance.Path, "/")
	if !strings.HasSuffix(want, "/kicad-api") {
		want += "/kicad-api"
	}
	return strings.TrimRight(root.Path, "/") == want
}

func hostPort(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" || port == "80" || port == "443" {
		return host
	}
	return host + ":" + port
}

var uriVariable = regexp.MustCompile(`\$\{([^}]+)\}`)

// ExpandURI replaces ${VAR} in a library URI: KIPRJMOD is the project folder, other
// variables come from lookup (os.Getenv when nil). Unknown variables stay as written.
func ExpandURI(uri, projectDir string, lookup func(string) (string, bool)) string {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return uriVariable.ReplaceAllStringFunc(uri, func(match string) string {
		name := match[2 : len(match)-1]
		if name == "KIPRJMOD" && projectDir != "" {
			return projectDir
		}
		if value, ok := lookup(name); ok {
			return value
		}
		return match
	})
}

// KidraNicknames returns the symbol library nicknames that are Kidra HTTP libraries of the
// instance at instanceURL. It reads the global table and the project's sym-lib-table (a
// path may be empty, and a missing file counts as an empty table); a project entry
// replaces a global one of the same name, as in KiCad. Every entry whose URI is a
// .kicad_httplib file is read, and kept when its root_url is the own instance.
func KidraNicknames(globalTable, projectDir, instanceURL string, lookup func(string) (string, bool)) (map[string]bool, error) {
	entries := map[string]LibEntry{}
	var order []string
	for _, table := range []string{globalTable, projectTableFor(projectDir)} {
		if table == "" {
			continue
		}
		src, err := os.ReadFile(table)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		list, err := ParseLibTable(src)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", table, err)
		}
		for _, entry := range list {
			if _, seen := entries[entry.Name]; !seen {
				order = append(order, entry.Name)
			}
			entries[entry.Name] = entry
		}
	}
	nicknames := map[string]bool{}
	for _, name := range order {
		entry := entries[name]
		path := ExpandURI(entry.URI, projectDir, lookup)
		if !strings.HasSuffix(strings.ToLower(path), ".kicad_httplib") {
			continue
		}
		if !filepath.IsAbs(path) && projectDir != "" {
			path = filepath.Join(projectDir, path)
		}
		lib, err := ReadHTTPLib(path)
		if err != nil {
			continue // a library KiCad can't open either; it can't be Kidra's
		}
		if IsOwnInstance(lib.RootURL, instanceURL) {
			nicknames[name] = true
		}
	}
	return nicknames, nil
}

func projectTableFor(projectDir string) string {
	if projectDir == "" {
		return ""
	}
	return filepath.Join(projectDir, "sym-lib-table")
}
