package partfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
)

// ErrUnknownFormat: part.json has a format this Kidra doesn't know; the project is
// read-only (REQ-CMP-3). Nothing past the format is parsed.
var ErrUnknownFormat = errors.New("unknown part.json format")

// Read reads and validates dir/part.json (Validate). A part.json with another format
// returns an error wrapping ErrUnknownFormat; an invalid one a *ProblemsError, together
// with what could be parsed.
func Read(dir string) (Part, error) {
	data, err := ReadRegular(filepath.Join(dir, FileName), MaxPartSize)
	switch {
	case errors.Is(err, ErrNotRegular):
		return Part{}, &ProblemsError{Problems: []Problem{{Code: CodeNotRegularFile, Path: FileName, Message: err.Error()}}}
	case errors.Is(err, ErrTooLarge):
		return Part{}, &ProblemsError{Problems: []Problem{{Code: CodeTooLarge, Path: FileName, Message: err.Error()}}}
	case err != nil:
		return Part{}, err
	}
	part, err := Decode(data)
	if err != nil {
		return part, err
	}
	if problems := Validate(part, dir); len(problems) > 0 {
		return part, &ProblemsError{Problems: problems}
	}
	return part, nil
}

// ErrNotRegular: a part folder file is a symlink, a FIFO, a directory or anything else
// but a regular file. ErrTooLarge: it is over its size limit.
var (
	ErrNotRegular = errors.New("not a regular file")
	ErrTooLarge   = errors.New("file too large")
)

// ReadRegular reads a file of a part folder: only after Lstat shows a regular file (a
// symlink is never followed, a FIFO never opened), and at most limit bytes.
func ReadRegular(name string, limit int64) ([]byte, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", filepath.Base(name), ErrNotRegular)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s: %w: %d bytes, more than %d", filepath.Base(name), ErrTooLarge, info.Size(), limit)
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: %w: more than %d bytes", filepath.Base(name), ErrTooLarge, limit)
	}
	return data, nil
}

// ReadRegularFS is ReadRegular in a file system: name is a slash path in fsys, checked
// with fs.Lstat (no symlink is followed when fsys implements fs.ReadLinkFS).
func ReadRegularFS(fsys fs.FS, name string, limit int64) ([]byte, error) {
	info, err := fs.Lstat(fsys, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path.Base(name), ErrNotRegular)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s: %w: %d bytes, more than %d", path.Base(name), ErrTooLarge, info.Size(), limit)
	}
	file, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s: %w: more than %d bytes", path.Base(name), ErrTooLarge, limit)
	}
	return data, nil
}

// Decode parses part.json content. It checks the format first and stops there when it
// is unknown (an error wrapping ErrUnknownFormat). Unknown keys, invalid JSON and wrong
// types are a *ProblemsError. Decode does not run Validate.
func Decode(data []byte) (Part, error) {
	if len(data) > MaxPartSize {
		return Part{}, &ProblemsError{Problems: []Problem{{Code: CodeTooLarge, Path: FileName,
			Message: fmt.Sprintf("larger than %d bytes", MaxPartSize)}}}
	}
	var probe struct {
		Format json.RawMessage `json:"format"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return Part{}, &ProblemsError{Problems: []Problem{{Code: CodeInvalidJSON, Message: err.Error()}}}
	}
	if format := string(bytes.TrimSpace(probe.Format)); format != strconv.Itoa(Format) {
		if format == "" {
			format = "missing"
		}
		return Part{}, fmt.Errorf("%w: %s", ErrUnknownFormat, format)
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return Part{}, &ProblemsError{Problems: []Problem{{Code: CodeInvalidJSON, Message: err.Error()}}}
	}
	if decoder.More() {
		return Part{}, &ProblemsError{Problems: []Problem{{Code: CodeInvalidJSON, Message: "data after the JSON object"}}}
	}
	var problems []Problem
	checkKeys(tree, partSchema, "", &problems)
	if len(problems) > 0 {
		return Part{}, &ProblemsError{Problems: problems}
	}

	var part Part
	if err := json.Unmarshal(data, &part); err != nil {
		code := CodeInvalidJSON
		var valueErr *valueError
		if errors.As(err, &valueErr) {
			code = CodeBadValue
		}
		return Part{}, &ProblemsError{Problems: []Problem{{Code: code, Message: err.Error()}}}
	}
	return part, nil
}

// schema lists the keys allowed in an object; a nested schema applies to the value of
// a key (to each element when the value is a list).
type schema map[string]schema

var (
	ratingSchema      = schema{"key": nil, "value": nil}
	distributorSchema = schema{"name": nil, "number": nil}
	fileSchema        = schema{"role": nil, "source": nil, "hash": nil, "ext": nil, "visibility": nil,
		"redistributable": nil, "sourceUrl": nil}
	fieldSchema = schema{"name": nil, "value": nil, "visible": nil}
	kidraSchema = schema{"category": nil, "designator": nil, "description": nil, "tags": nil,
		"value": {"si": nil, "unit": nil, "raw": nil}, "manufacturer": nil, "mpn": nil, "status": nil,
		"excludeFromBom": nil, "excludeFromBoard": nil, "ratings": ratingSchema,
		"distributors": distributorSchema, "footprintName": nil}
	partSchema = schema{"format": nil, "id": nil, "symbolName": nil, "origin": nil, "aliases": nil,
		"kidra": kidraSchema, "files": fileSchema, "kicad": {"fields": fieldSchema},
		"hash": {"data": nil, "display": nil}}
)

// checkKeys reports every key not in the schema: format 1 rejects unknown keys.
func checkKeys(node any, allowed schema, path string, problems *[]Problem) {
	switch value := node.(type) {
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			keyPath := joinPath(path, key)
			child, known := allowed[key]
			if !known {
				*problems = append(*problems, Problem{Code: CodeUnknownKey, Path: keyPath, Message: "unknown key"})
				continue
			}
			checkKeys(value[key], child, keyPath, problems)
		}
	case []any:
		for i, item := range value {
			checkKeys(item, allowed, fmt.Sprintf("%s[%d]", path, i), problems)
		}
	}
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}
