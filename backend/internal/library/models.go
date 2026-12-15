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

// setModelHeaders sets the headers of a served model before its content is written.
func setModelHeaders(e *core.RequestEvent, name string) {
	_, contentType := modelFormat(name)
	header := e.Response.Header()
	header.Set("Content-Type", contentType)
	header.Set("Content-Disposition", `inline; filename="`+strings.ReplaceAll(name, `"`, "")+`"`)
	header.Set("X-Model-Filename", name)
	header.Set("Access-Control-Expose-Headers", "Content-Disposition, X-Model-Filename, Content-Length")
	header.Set("Cache-Control", "private, no-cache")
}

// RegisterModelRoutes registers:
//
//	GET  /api/footprint-model/{id}       the model file (HEAD works too); 404 when absent
//	GET  /api/footprint-model/{id}/info  {"exists","model3d","filename","format","source"}
//
// A ${KIDRA_PRIVATE_3DMODELS}/<hash>.<ext> path is served from the attachments storage.
// Both need an authenticated user who may view the footprint (footprints viewRule).
// stockDir is KiCad's stock 3D model directory, or "" (see modelsource.Resolver).
func RegisterModelRoutes(app core.App, git func() *gitrepo.Manager, modelDir string, stockDir string) {
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		resolver := modelsource.Resolver{ModelDir: modelDir, StockDir: stockDir}
		// found is a model the requester may see: a file on disk or a private attachment.
		type found struct {
			record  *core.Record
			source  string
			file    string
			private *core.Record
		}
		findModel := func(e *core.RequestEvent) (found, error) {
			record, err := e.App.FindRecordById("footprints", e.Request.PathValue("id"))
			if err != nil {
				return found{}, e.NotFoundError("Footprint not found.", nil)
			}
			info, err := e.RequestInfo()
			if err != nil {
				return found{}, e.BadRequestError("", err)
			}
			allowed, err := e.App.CanAccessRecord(record, info, record.Collection().ViewRule)
			if err != nil || !allowed {
				return found{}, e.NotFoundError("Footprint not found.", nil)
			}
			result := found{record: record}
			model3d := record.GetString("model3d")
			if model3d == "" {
				return result, nil
			}
			repoRoot := ""
			manager := git()
			if manager != nil {
				manager.RLock()
				defer manager.RUnlock()
				repoRoot = manager.RepoPath()
			}
			resolved, _ := resolver.Resolve(repoRoot, model3d)
			result.source, result.file = resolved.Source.Source, resolved.File
			if resolved.Kind == modelsource.KindPrivate {
				if result.private, err = findPrivateModel(e.App, resolved.Hash, resolved.Ext); err != nil {
					return found{}, e.InternalServerError("", err)
				}
			}
			return result, nil
		}

		se.Router.GET("/api/footprint-model/{id}/info", func(e *core.RequestEvent) error {
			model, err := findModel(e)
			if err != nil {
				return err
			}
			result := footprintModelInfo{Model3d: model.record.GetString("model3d"), Source: model.source}
			switch {
			case model.file != "":
				result.Exists = true
				result.Filename = filepath.Base(model.file)
			case model.private != nil:
				result.Exists = true
				result.Filename = strings.TrimPrefix(model.source, "private:")
			}
			if result.Exists {
				result.Format, _ = modelFormat(result.Filename)
			}
			return e.JSON(http.StatusOK, result)
		}).Bind(apis.RequireAuth())

		se.Router.GET("/api/footprint-model/{id}", func(e *core.RequestEvent) error {
			model, err := findModel(e)
			if err != nil {
				return err
			}
			notFound := e.NotFoundError("No 3D model available for this footprint.", nil)

			name := filepath.Base(model.file)
			var open func() error
			switch {
			case model.private != nil:
				name = strings.TrimPrefix(model.source, "private:")
				open = func() error {
					filesystem, err := e.App.NewFilesystem()
					if err != nil {
						return err
					}
					defer filesystem.Close()
					setModelHeaders(e, name)
					key := model.private.BaseFilesPath() + "/" + model.private.GetString("file")
					return filesystem.Serve(e.Response, e.Request, key, name)
				}
			case model.file != "":
				open = func() error {
					file, err := os.Open(model.file)
					if err != nil {
						return err
					}
					defer file.Close()
					stat, err := file.Stat()
					if err != nil {
						return err
					}
					setModelHeaders(e, name)
					http.ServeContent(e.Response, e.Request, name, stat.ModTime(), file)
					return nil
				}
			default:
				return notFound
			}
			if err := open(); err != nil {
				if e.Written() {
					return nil
				}
				return notFound
			}
			return nil
		}).Bind(apis.RequireAuth())

		return se.Next()
	})
}
