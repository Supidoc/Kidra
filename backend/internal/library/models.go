package library

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"kidra/internal/gitrepo"
	"kidra/internal/library/modelsource"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"
)

// 3D models of footprints, resolved by modelsource inside the library repository, KiCad's
// stock models or, for ${KIDRA_PRIVATE_3DMODELS}/<hash>.<ext>, the instance's storage.
// See modelsource for the path rules and the variables.

// modelFormat returns a short format name and the content type for a model file.
func modelFormat(fileName string) (string, string) {
	switch strings.ToLower(filepath.Ext(fileName)) {
	case ".step", ".stp":
		return "step", "model/step"
	case ".wrl":
		return "wrl", "model/vrml"
	default:
		return "other", "application/octet-stream"
	}
}

type footprintModelInfo struct {
	Exists   bool   `json:"exists"`
	Model3d  string `json:"model3d"`
	Filename string `json:"filename,omitempty"`
	Format   string `json:"format,omitempty"`
	// Source is the normalised model source (modelsource), e.g. "library:3dmodels/a.step".
	Source string `json:"source,omitempty"`
}

// RegisterModelRoutes registers:
//
//	GET  /api/footprint-model/{id}       the model file (HEAD works too); 404 when absent
//	GET  /api/footprint-model/{id}/info  {"exists","model3d","filename","format","source"}
//
// Both need an authenticated user who may view the footprint (footprints viewRule).
// stockDir is KiCad's stock 3D model directory, or "" (see modelsource.Resolver).
func RegisterModelRoutes(app core.App, git func() *gitrepo.Manager, modelDir string, stockDir string) {
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		resolver := modelsource.Resolver{ModelDir: modelDir, StockDir: stockDir}
		findModel := func(e *core.RequestEvent) (*core.Record, string, string, error) {
			record, err := e.App.FindRecordById("footprints", e.Request.PathValue("id"))
			if err != nil {
				return nil, "", "", e.NotFoundError("Footprint not found.", nil)
			}
			info, err := e.RequestInfo()
			if err != nil {
				return nil, "", "", e.BadRequestError("", err)
			}
			allowed, err := e.App.CanAccessRecord(record, info, record.Collection().ViewRule)
			if err != nil || !allowed {
				return nil, "", "", e.NotFoundError("Footprint not found.", nil)
			}
			model3d := record.GetString("model3d")
			if model3d == "" {
				return record, "", "", nil
			}
			repoRoot := ""
			manager := git()
			if manager != nil {
				manager.RLock()
				defer manager.RUnlock()
				repoRoot = manager.RepoPath()
			}
			resolved, _ := resolver.Resolve(repoRoot, model3d)
			return record, resolved.Source.Source, resolved.File, nil
		}

		se.Router.GET("/api/footprint-model/{id}/info", func(e *core.RequestEvent) error {
			record, source, resolved, err := findModel(e)
			if err != nil {
				return err
			}
			result := footprintModelInfo{Model3d: record.GetString("model3d"), Source: source}
			if resolved != "" {
				result.Exists = true
				result.Filename = filepath.Base(resolved)
				result.Format, _ = modelFormat(resolved)
			}
			return e.JSON(http.StatusOK, result)
		}).Bind(apis.RequireAuth())

		se.Router.GET("/api/footprint-model/{id}", func(e *core.RequestEvent) error {
			_, _, resolved, err := findModel(e)
			if err != nil {
				return err
			}
			if resolved == "" {
				return e.NotFoundError("No 3D model available for this footprint.", nil)
			}
			file, err := os.Open(resolved)
			if err != nil {
				return e.NotFoundError("No 3D model available for this footprint.", nil)
			}
			defer file.Close()
			stat, err := file.Stat()
			if err != nil {
				return e.InternalServerError("", err)
			}

			name := filepath.Base(resolved)
			_, contentType := modelFormat(name)
			header := e.Response.Header()
			header.Set("Content-Type", contentType)
			header.Set("Content-Disposition", `inline; filename="`+strings.ReplaceAll(name, `"`, "")+`"`)
			header.Set("X-Model-Filename", name)
			header.Set("Access-Control-Expose-Headers", "Content-Disposition, X-Model-Filename, Content-Length")
			header.Set("Cache-Control", "private, no-cache")
			http.ServeContent(e.Response, e.Request, name, stat.ModTime(), file)
			return nil
		}).Bind(apis.RequireAuth())

		return se.Next()
	})
}
