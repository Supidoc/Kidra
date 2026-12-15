// Package app bootstraps Kidra on PocketBase. It is the only place that wires hooks,
// routes, migrations and background jobs.
package app

import (
	"path/filepath"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/config"
	"kidra/internal/gitrepo"
	"kidra/internal/kicad/cli"
	"kidra/internal/kicadapi"
	"kidra/internal/library"
	"kidra/internal/library/modelsource"
	"kidra/internal/notify"
	"kidra/internal/parts"
	"kidra/internal/web"
)

const (
	defaultLibraryRepo = "https://github.com/Supidoc/Kidra-Lib.git"
	defaultModelDir    = "3dmodels"
	defaultPullCron    = "*/5 * * * *"
)

// Wire registers migrations, hooks, routes and background jobs on app.
//
// Configuration (all optional):
//
//	KIDRA_ENV_FILE            dotenv file to load (default <dataDir>/kidra.env); never
//	                          overrides variables that are already set (loaded by main)
//	KIDRA_MIGRATIONS_DIR      JS migrations dir (default <exe dir>/pb_migrations, else ./pb_migrations)
//	KIDRA_PUBLIC_DIR          serve the web UI from this dir instead of the embedded one
//	KIDRA_APP_URL, KIDRA_TRUSTED_PROXY, KIDRA_ADMIN_EMAIL, KIDRA_ADMIN_PASSWORD
//	                          applied by the bootstrap migration (see pb_migrations)
//	KIDRA_LIBRARY_REPO        git URL of the KiCad library repository
//	KIDRA_LIBRARY_BRANCH      branch to mirror (default: the repository's default branch)
//	KIDRA_LIBRARY_PATH        where it is cloned (default <dataDir>/repositories/project)
//	KIDRA_LIBRARY_PULL_CRON   pull schedule (default every 5 minutes)
//	KIDRA_3DMODEL_DIR         repo-relative dir that ${KIDRA_3DMODEL_DIR}, ${KICAD*_3DMODEL_DIR} and ${KIPRJMOD} map to
//	KIDRA_KICAD_CLI           kicad-cli binary for SVG previews (default: PATH lookup)
//	KIDRA_GIT                 git binary for the library sync (default: PATH lookup)
//	KIDRA_KICAD_STOCK_3DMODEL_DIR
//	                          KiCad's stock 3D models for ${KICAD<n>_3DMODEL_DIR}
//	                          (default: first existing common install location)
//	KIDRA_DOWNLOAD_ALLOW_PRIVATE
//	                          "true" lets the download proxy fetch from private networks
//	KIDRA_ENVIRONMENT         environment name for /api/kidra/info and the UI badge (dev, test, prod)
func Wire(app *pocketbase.PocketBase) {
	registerMigrations(app)
	registerIdMapCleanup(app)

	repoURL := config.EnvOr("KIDRA_LIBRARY_REPO", defaultLibraryRepo)
	repoBranch := config.EnvOr("KIDRA_LIBRARY_BRANCH", "")
	modelDir := config.EnvOr("KIDRA_3DMODEL_DIR", defaultModelDir)
	stockModelDir := modelsource.FindStockModelDir(config.EnvOr("KIDRA_KICAD_STOCK_3DMODEL_DIR", ""), modelsource.StockModelDirCandidates)

	var librarySync *library.Sync
	var gitManager *gitrepo.Manager

	kicadapi.Register(app)
	web.RegisterDownloadProxy(app)
	parts.RegisterHooks(app)
	notify.Register(app)
	library.RegisterAttachmentHooks(app)
	library.RegisterModelRoutes(app, func() *gitrepo.Manager { return gitManager }, modelDir, stockModelDir)
	library.RegisterSyncRoute(app, func() *library.Sync { return librarySync })

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		// The data dir is only known once the CLI flags are parsed.
		repoPath := config.EnvOr("KIDRA_LIBRARY_PATH", filepath.Join(app.DataDir(), "repositories", "project"))
		manager, err := gitrepo.New(repoURL, repoPath, repoBranch)
		if err != nil {
			return err
		}
		gitManager = manager
		librarySync = library.NewSync(app, manager, cli.NewRenderer(app.Logger()))
		app.Logger().Info("library repository", "url", repoURL, "branch", repoBranch, "path", manager.RepoPath(), "3dModelDir", modelDir, "stock3dModelDir", stockModelDir)

		// Clone/pull and parse once in the background; start-up never waits for the network.
		go librarySync.Run(true)

		// Afterwards only re-parse when the pull brings changes (or the last parse failed).
		pullCron := config.EnvOr("KIDRA_LIBRARY_PULL_CRON", defaultPullCron)
		if err := app.Cron().Add("pull-project", pullCron, func() { librarySync.Run(false) }); err != nil {
			app.Logger().Error("invalid KIDRA_LIBRARY_PULL_CRON; using default", "value", pullCron, "error", err)
			app.Cron().MustAdd("pull-project", defaultPullCron, func() { librarySync.Run(false) })
		}

		return se.Next()
	})

	web.RegisterInfoRoute(app)
	web.RegisterStatic(app)
}
