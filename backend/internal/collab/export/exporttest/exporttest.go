// Package exporttest holds in-memory sources for export.Build and a helper that writes an
// export into a .kidra folder, for tests of the exporter, the generator and their callers.
package exporttest

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"kidra/internal/collab/export"
	"kidra/internal/collab/partfile"
)

// Library is a LibraryReader over in-memory files: Symbols by library name (the whole
// .kicad_sym), Footprints by "library:name".
type Library struct {
	Symbols    map[string][]byte
	Footprints map[string][]byte
}

// Symbol returns the library file holding the symbol.
func (l Library) Symbol(library, name string) ([]byte, error) {
	if content, ok := l.Symbols[library]; ok {
		return content, nil
	}
	return nil, fmt.Errorf("symbol %s:%s: %w", library, name, fs.ErrNotExist)
}

// Footprint returns the footprint file.
func (l Library) Footprint(library, name string) ([]byte, error) {
	if content, ok := l.Footprints[library+":"+name]; ok {
		return content, nil
	}
	return nil, fmt.Errorf("footprint %s:%s: %w", library, name, fs.ErrNotExist)
}

// Models are library repository files by repository path.
type Models map[string][]byte

// ModelFile returns the file.
func (m Models) ModelFile(path string) ([]byte, error) {
	if content, ok := m[path]; ok {
		return content, nil
	}
	return nil, fmt.Errorf("%s: %w", path, fs.ErrNotExist)
}

// Storage holds attachments and private models by sha256 hex.
type Storage map[string][]byte

// Attachment returns the stored attachment.
func (s Storage) Attachment(hash string) ([]byte, error) {
	if content, ok := s[hash]; ok {
		return content, nil
	}
	return nil, fs.ErrNotExist
}

// PrivateModel returns the stored model.
func (s Storage) PrivateModel(hash, ext string) ([]byte, error) { return s.Attachment(hash) }

// WriteFolder writes an export into the .kidra folder kidraDir: the part folder and every
// file under files/<visibility>/.
func WriteFolder(kidraDir string, e export.Export) (string, error) {
	partJSON, err := e.PartFile()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(kidraDir, "parts", e.Part.ID)
	files := map[string][]byte{
		filepath.Join(dir, partfile.FileName):       partJSON,
		filepath.Join(dir, partfile.SymbolFileName): e.Symbol,
	}
	if len(e.Footprint) > 0 {
		files[filepath.Join(dir, partfile.FootprintFileName)] = e.Footprint
	}
	for _, file := range e.Files {
		files[filepath.Join(kidraDir, "files", file.Visibility, file.Hash+"."+file.Ext)] = file.Content
	}
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(name, content, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}
