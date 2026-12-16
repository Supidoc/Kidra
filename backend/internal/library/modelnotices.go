package library

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"kidra/internal/library/modelsource"
	"kidra/internal/notify"

	"github.com/pocketbase/pocketbase/core"
)

// Notices about footprint 3D models that can't be found. A project export stops on such a
// footprint, so the librarian hears about it as soon as the library has it.
const (
	keyModel       = "sync:model:"         // + footprint id
	keyStockModels = "system:stock-models" // stock models referenced, but none on this machine
)

// lfsPointerPrefix starts a Git LFS pointer file, the stand-in for content that was never fetched.
var lfsPointerPrefix = []byte("version https://git-lfs.github.com/spec/v1")

// modelProblem is why a footprint's 3D model is unusable, or "" when it is fine.
type modelProblem struct {
	title, body string
}

// checkModel classifies one footprint's model path. stockUnchecked is true for a KiCad stock
// model that could not be checked because this machine has no stock models.
func checkModel(app core.App, resolver modelsource.Resolver, repoRoot string, model3d string) (problem modelProblem, stockUnchecked bool) {
	resolved, err := resolver.Resolve(repoRoot, model3d)
	switch {
	case errors.Is(err, modelsource.ErrInvalidPath), errors.Is(err, modelsource.ErrOutsideRoot):
		return modelProblem{"3D model path is invalid", fmt.Sprintf("%q: %v.", model3d, err)}, false
	case resolved.Kind == modelsource.KindVar:
		name, _, _ := strings.Cut(resolved.Path, "/")
		return modelProblem{"3D model path uses an unknown variable",
			fmt.Sprintf("%q uses ${%s}, which Kidra cannot resolve. Use ${KIDRA_3DMODEL_DIR} for models in the library repository, ${KICAD10_3DMODEL_DIR} for KiCad's stock models or ${%s} for a private model.", model3d, name, modelsource.PrivateVariable)}, false
	case resolved.Kind == modelsource.KindAbs:
		return modelProblem{"3D model path is absolute",
			fmt.Sprintf("%q only exists on one computer. Put the model into the library repository and use ${KIDRA_3DMODEL_DIR}/..., or upload it as a private model.", model3d)}, false
	case resolved.Kind == modelsource.KindPrivate:
		record, err := findPrivateModel(app, resolved.Hash, resolved.Ext)
		if err != nil {
			app.Logger().Warn("checking a private 3D model failed", "model3d", model3d, "error", err)
			return modelProblem{}, false
		}
		if record == nil {
			return modelProblem{"Private 3D model missing",
				fmt.Sprintf("%q refers to a private model that was never uploaded or was deleted. Upload the model file again.", model3d)}, false
		}
		return modelProblem{}, false
	case resolved.Kind == modelsource.KindKicadStock && resolver.StockDir == "":
		// Without stock models it is unknown whether the file is one of them.
		return modelProblem{}, true
	case err != nil:
		where := "in the library repository"
		if resolved.Kind == modelsource.KindKicadStock {
			where = "in KiCad's stock models (" + resolver.StockDir + ") or the library repository"
		}
		return modelProblem{"3D model file missing", fmt.Sprintf("%q: no file %s.", model3d, where)}, false
	case resolved.Kind == modelsource.KindKicadStock && !insideDir(resolver.StockDir, resolved.File):
		// A project treats every ${KICAD<n>_3DMODEL_DIR} path as a stock model and doesn't
		// copy it, so a model that only the library repository has would be missing there.
		return modelProblem{"3D model is not a KiCad stock model",
			fmt.Sprintf("%q uses KiCad's stock model variable, but the file is only in the library repository. Projects treat it as a stock model and don't share it, so other members won't get it. Use ${KIDRA_3DMODEL_DIR}/%s instead.", model3d, resolved.Path)}, false
	case isLFSPointer(resolved.File):
		return modelProblem{"3D model is an unfetched Git LFS file",
			fmt.Sprintf("%q is a Git LFS pointer, not the model. Install git-lfs where Kidra runs, or check that the LFS object was pushed.", model3d)}, false
	}
	return modelProblem{}, false
}

// insideDir reports whether file (already resolved, symlinks included) lies below dir.
func insideDir(dir string, file string) bool {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(root, file)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

// isLFSPointer reports whether file is a Git LFS pointer (they are well below 1 KiB).
func isLFSPointer(file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, len(lfsPointerPrefix))
	if _, err := io.ReadFull(f, head); err != nil {
		return false
	}
	if !bytes.Equal(head, lfsPointerPrefix) {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Size() < 1024
}

// reportModels checks the 3D model of every available footprint, raises a notice per
// footprint whose model can't be found and resolves the others. repoRoot is "" when the
// repository isn't cloned yet.
func reportModels(app core.App, resolver modelsource.Resolver, repoRoot string) {
	footprints, err := app.FindRecordsByFilter("footprints", "available = true && model3d != ''", "name", 0, 0)
	if err != nil {
		app.Logger().Warn("finding footprints with 3D models failed", "error", err)
		return
	}
	var keys, unchecked []string
	for _, footprint := range footprints {
		problem, stockUnchecked := checkModel(app, resolver, repoRoot, footprint.GetString("model3d"))
		if stockUnchecked {
			unchecked = append(unchecked, footprint.GetString("name"))
			continue
		}
		if problem.title == "" {
			continue
		}
		key := keyModel + footprint.Id
		keys = append(keys, key)
		raise(app, notify.Notice{
			Key:      key,
			Severity: notify.SeverityWarning,
			Source:   notify.SourceLibrary,
			Title:    problem.title + ": " + footprint.GetString("name"),
			Body:     problem.body + " Projects using this footprint can't be exported until it is fixed.",
		})
	}
	resolveMissing(app, keyModel, keys)

	if len(unchecked) == 0 {
		resolve(app, keyStockModels)
		return
	}
	sort.Strings(unchecked)
	listed := unchecked
	if len(listed) > maxListedNames {
		listed = listed[:maxListedNames]
	}
	uses := fmt.Sprintf("%d footprints use", len(unchecked))
	if len(unchecked) == 1 {
		uses = "1 footprint uses"
	}
	body := fmt.Sprintf("%s KiCad's stock 3D models, but this machine has none, so their models are neither shown nor checked. Set KIDRA_KICAD_STOCK_3DMODEL_DIR (the full image mounts them at /kicad-3dmodels) and restart Kidra.\n\nFootprints: %s",
		uses, strings.Join(listed, ", "))
	if len(listed) < len(unchecked) {
		body += fmt.Sprintf(" and %d more", len(unchecked)-len(listed))
	}
	raise(app, notify.Notice{
		Key:      keyStockModels,
		Severity: notify.SeverityWarning,
		Source:   notify.SourceSystem,
		Title:    "KiCad stock 3D models not found",
		Body:     body,
	})
}

// CheckModels re-checks the footprints' 3D models now. Checks never overlap.
func (s *Sync) CheckModels() {
	s.modelMu.Lock()
	defer s.modelMu.Unlock()
	repoRoot := ""
	// Ready takes the read lock itself, so ask before holding it (a nested RLock deadlocks
	// when a pull is waiting for the write lock in between).
	if s.git != nil && s.git.Ready() {
		s.git.RLock()
		defer s.git.RUnlock()
		repoRoot = s.git.RepoPath()
	}
	reportModels(s.app, s.models, repoRoot)
}

// BindPrivateModelChecks re-checks the 3D models whenever a 3D model attachment is saved or
// deleted, so uploading a missing private model resolves its notice right away.
func (s *Sync) BindPrivateModelChecks() {
	check := func(e *core.RecordEvent) error {
		if e.Record.GetString("kind") == "3d-model" || e.Record.Original().GetString("kind") == "3d-model" {
			go s.CheckModels()
		}
		return e.Next()
	}
	s.app.OnRecordAfterCreateSuccess("attachments").BindFunc(check)
	s.app.OnRecordAfterUpdateSuccess("attachments").BindFunc(check)
	s.app.OnRecordAfterDeleteSuccess("attachments").BindFunc(check)
}
