//go:build embedui

// Package ui holds the web UI that is compiled into the binary with -tags embedui.
// It sits next to ui/dist because //go:embed can't reach parent directories.
package ui

import (
	"embed"
	"io/fs"
)

// Build the frontend first (`pnpm -C ../frontend build` writes backend/ui/dist).
//
//go:embed all:dist
var embeddedUI embed.FS

// FS returns the SPA compiled into the binary (build tag embedui).
func FS() fs.FS {
	sub, err := fs.Sub(embeddedUI, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
