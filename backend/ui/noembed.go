//go:build !embedui

// Package ui holds the web UI that is compiled into the binary with -tags embedui.
// It sits next to ui/dist because //go:embed can't reach parent directories.
package ui

import "io/fs"

// FS returns nil: this binary was built without -tags embedui.
func FS() fs.FS { return nil }
