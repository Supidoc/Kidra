package export

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/collab/ownform"
	"kidra/internal/gitrepo"
	"kidra/internal/parts"
)

// FromRecord builds the OwnPart of a part record with ownform.DataForm (which expands the
// record's relations), so kidra.* and the attachments are exactly what the own version
// hashes. The Value text is rendered as the KiCad HTTP API renders it.
func FromRecord(app core.App, part *core.Record, options ownform.Options) (OwnPart, error) {
	form, err := ownform.DataForm(app, part, options)
	if err != nil {
		return OwnPart{}, err
	}
	own := OwnPart{Form: form, ValueText: parts.RecordValue(part, app)}
	if symbol := part.ExpandedOne("symbol"); symbol != nil {
		own.Symbol = Element{Library: libraryName(symbol), Name: symbol.GetString("name")}
	}
	if footprint := part.ExpandedOne("footprint"); footprint != nil {
		own.Footprint = Element{Library: libraryName(footprint), Name: footprint.GetString("name")}
	}
	return own, nil
}

func libraryName(record *core.Record) string {
	if library := record.ExpandedOne("library"); library != nil {
		return library.GetString("name")
	}
	return ""
}

// RecordStorage reads attachments and private models from the instance's file storage.
// Part is the part record FromRecord expanded: its datasheet and attachments are searched
// first (also those uploaded before the server set contentHash); then every attachment
// with the content hash.
type RecordStorage struct {
	App  core.App
	Part *core.Record
}

// Attachment returns the stored attachment with the content hash.
func (s RecordStorage) Attachment(hash string) ([]byte, error) {
	return s.find(hash, "", "")
}

// PrivateModel returns the 3D model attachment with the content hash and extension.
func (s RecordStorage) PrivateModel(hash, ext string) ([]byte, error) {
	return s.find(hash, ext, "3d-model")
}

func (s RecordStorage) find(hash, ext, kind string) ([]byte, error) {
	var candidates []*core.Record
	if s.Part != nil {
		if datasheet := s.Part.ExpandedOne("datasheet"); datasheet != nil {
			candidates = append(candidates, datasheet)
		}
		candidates = append(candidates, s.Part.ExpandedAll("attachments")...)
	}
	others, err := s.App.FindRecordsByFilter("attachments", `contentHash = {:hash} && file != ""`, "created", 0, 0,
		dbx.Params{"hash": hash})
	if err != nil {
		return nil, err
	}
	candidates = append(candidates, others...)
	for _, record := range candidates {
		fileName := record.GetString("file")
		if fileName == "" || (kind != "" && record.GetString("kind") != kind) {
			continue
		}
		if ext != "" && strings.ToLower(strings.TrimPrefix(path.Ext(fileName), ".")) != ext {
			continue
		}
		if known := record.GetString("contentHash"); known != "" && known != hash {
			continue
		}
		data, err := s.read(record, fileName)
		if err != nil {
			return nil, err
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) == hash {
			return data, nil
		}
	}
	return nil, fmt.Errorf("stored file %s: %w", hash, fs.ErrNotExist)
}

func (s RecordStorage) read(record *core.Record, fileName string) ([]byte, error) {
	filesystem, err := s.App.NewFilesystem()
	if err != nil {
		return nil, err
	}
	defer filesystem.Close()
	reader, err := filesystem.GetReader(record.BaseFilesPath() + "/" + fileName)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}

// LibraryModels reads model files of the library repository: the working tree (server
// mirror) or, with Committed, the last commit of the library branch, as the matching
// LibraryReader does.
type LibraryModels struct {
	Manager   *gitrepo.Manager
	Committed bool
}

// ModelFile returns the file at a repository-relative path.
func (m LibraryModels) ModelFile(name string) ([]byte, error) {
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return nil, fmt.Errorf("model path %q: %w", name, fs.ErrNotExist)
	}
	if m.Committed {
		commit, err := m.Manager.LibraryCommit()
		if err != nil {
			return nil, err
		}
		return m.Manager.CommittedFile(commit, clean)
	}
	m.Manager.RLock()
	defer m.Manager.RUnlock()
	root := m.Manager.RepoPath()
	target := filepath.Join(root, filepath.FromSlash(clean))
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return nil, err
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	if rel, err := filepath.Rel(rootResolved, resolved); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("model file outside the library repository")
	}
	return os.ReadFile(resolved)
}
