// Package library mirrors the KiCad library repository into the database: sync,
// parsing, preview rendering and the 3D model route.
package library

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"kidra/internal/gitrepo"
	"kidra/internal/kicad/cli"
	"kidra/internal/library/modelsource"
	"kidra/internal/notify"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/filesystem"
)

type renderKind string

const (
	renderKindSymbol    renderKind = "symbols"
	renderKindFootprint renderKind = "footprints"
)

// renderJob is one symbol/footprint whose SVG preview must be (re)rendered.
type renderJob struct {
	kind     renderKind // also the collection name
	recordId string
	input    string // repo-relative path: symbols/<lib>.kicad_sym or footprints/<lib>.pretty
	name     string // symbol name / footprint name inside the library
	hash     string // source hash the render corresponds to
}

// applySourceHash updates sourceHash during parsing. With a renderer, sourceHash is
// only written after a successful render (see Sync.render), so it means
// "the preview matches this source". Without a renderer, the hash is stored right
// away and a now-stale preview is dropped; previews stay empty, so installing
// kicad-cli later renders every entry with an empty preview.
// It returns true when the record was modified.
func applySourceHash(record *core.Record, hash string, renderAvailable bool) bool {
	if renderAvailable || record.GetString("sourceHash") == hash {
		return false
	}
	record.Set("sourceHash", hash)
	if record.GetString("preview") != "" {
		record.Set("preview", nil)
	}
	return true
}

// needsRender reports whether the record's preview is missing or out of date.
func needsRender(record *core.Record, hash string) bool {
	return record.GetString("preview") == "" || record.GetString("sourceHash") != hash
}

// Sync pulls the library repository, parses it into the database and
// renders previews in the background. Runs never overlap.
type Sync struct {
	app      core.App
	git      *gitrepo.Manager
	renderer cli.Renderer
	models   modelsource.Resolver

	syncing      atomic.Bool
	pullFailures int         // consecutive failed pulls; only touched by Run, which never overlaps
	parsed       atomic.Bool // the last parse succeeded

	renderMu  sync.Mutex
	rendering bool
	pending   []renderJob

	modelMu sync.Mutex // serializes CheckModels
}

// NewSync creates the sync. models resolves footprint 3D model paths for the missing-model
// notices (see CheckModels).
func NewSync(app core.App, git *gitrepo.Manager, renderer cli.Renderer, models modelsource.Resolver) *Sync {
	return &Sync{app: app, git: git, renderer: renderer, models: models}
}

// Run pulls the repository and re-parses it when it changed, when force is set, or
// when the previous parse failed. Errors are logged; it never panics or exits.
// It returns false without doing anything when another run is in progress.
func (s *Sync) Run(force bool) bool {
	if !s.syncing.CompareAndSwap(false, true) {
		return false
	}
	defer s.syncing.Store(false)

	logger := s.app.Logger()
	// In standalone mode Pull only checks the local repository and its working tree.
	changed, err := s.git.Pull()
	if err != nil {
		logger.Warn("library repository pull failed", "mode", s.git.Mode(), "error", err)
		s.pullFailures++
		if s.pullFailures >= pullFailuresBeforeNotice {
			title, body := "Library repository cannot be pulled", fmt.Sprintf("The last %d pulls failed: %v", s.pullFailures, err)
			if s.git.Mode() == gitrepo.ModeStandalone {
				title, body = "Library repository cannot be read", fmt.Sprintf("The last %d checks of the local library repository failed: %v", s.pullFailures, err)
			}
			raise(s.app, notify.Notice{
				Key:      keyPull,
				Severity: notify.SeverityError,
				Source:   notify.SourceLibrary,
				Title:    title,
				Body:     body,
			})
		}
	} else {
		s.pullFailures = 0
		resolve(s.app, keyPull)
	}
	if !s.git.Ready() {
		return true // not cloned yet (offline?); the cron retries
	}
	if changed {
		logger.Info("library repository updated", "mode", s.git.Mode())
	}
	if !changed && !force && s.parsed.Load() {
		return true
	}

	renderAvailable := s.renderer.Available()
	if renderAvailable {
		resolve(s.app, keyKicadCli)
	} else {
		raise(s.app, notify.Notice{
			Key:      keyKicadCli,
			Severity: notify.SeverityWarning,
			Source:   notify.SourceSystem,
			Title:    "kicad-cli not found: no previews",
			Body:     "Symbol and footprint previews are not rendered. Set KIDRA_KICAD_CLI or add kicad-cli to the PATH and restart Kidra.",
		})
	}

	ok, readable := true, true
	report := &parseReport{}
	symbolJobs, err := parseSymbolLibraries(s.git, s.app, renderAvailable, report)
	if err != nil {
		ok, readable = false, false
		logger.Error("parsing symbol libraries failed", "error", err)
	}
	footprintJobs, err := parseFootprintLibraries(s.git, s.app, renderAvailable, report)
	if err != nil {
		ok, readable = false, false
		logger.Error("parsing footprint libraries failed", "error", err)
	}
	// A library that doesn't parse is skipped, but the next run tries again.
	if len(report.failures) > 0 {
		ok = false
	}
	// Resolving by prefix needs a complete view of both kinds; a failed run lacks one.
	if readable {
		reportParse(s.app, report, time.Now())
		s.CheckModels()
	}
	s.parsed.Store(ok)
	logger.Info("library repository parsed", "symbolsToRender", len(symbolJobs), "footprintsToRender", len(footprintJobs))

	if renderAvailable {
		s.scheduleRender(append(symbolJobs, footprintJobs...))
	}
	return true
}

// Watch polls the standalone working tree every interval until stop is closed and runs
// the sync when it changed. A change is acted on once the fingerprint has stayed the same
// for one interval, so an editor saving many files triggers one parse. Run re-checks the
// fingerprint itself; a run that is skipped because another one is in progress is retried
// on the next poll.
func (s *Sync) Watch(interval time.Duration, stop <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	previous := ""
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		fingerprint, err := s.git.Fingerprint()
		if err != nil {
			previous = ""
			continue // missing or unreadable repository; the cron's Run reports it
		}
		if fingerprint != previous {
			previous = fingerprint // still changing, or the first poll
			continue
		}
		if s.git.Ready() && !s.git.Seen(fingerprint) {
			s.Run(false)
		}
	}
}

// scheduleRender hands jobs to the background renderer. If a render run is in
// progress, the new set replaces any queued one and runs right after it.
func (s *Sync) scheduleRender(jobs []renderJob) {
	if len(jobs) == 0 {
		return
	}
	s.renderMu.Lock()
	s.pending = jobs
	if s.rendering {
		s.renderMu.Unlock()
		return
	}
	s.rendering = true
	s.renderMu.Unlock()

	go s.renderLoop()
}

func (s *Sync) renderLoop() {
	for {
		s.renderMu.Lock()
		jobs := s.pending
		s.pending = nil
		if len(jobs) == 0 {
			s.rendering = false
			s.renderMu.Unlock()
			return
		}
		s.renderMu.Unlock()

		rendered, failed := 0, 0
		for _, job := range jobs {
			key := renderKey(job)
			if err := s.render(job); err != nil {
				failed++
				s.app.Logger().Warn("rendering preview failed", "collection", string(job.kind), "name", job.name, "error", err)
				raise(s.app, notify.Notice{
					Key:      key,
					Severity: notify.SeverityWarning,
					Source:   notify.SourceLibrary,
					Title:    "Preview not rendered: " + job.name,
					Body:     fmt.Sprintf("kicad-cli could not render %s in %s: %v", job.name, job.input, err),
				})
			} else {
				rendered++
				resolve(s.app, key)
			}
		}
		s.app.Logger().Info("preview rendering finished", "rendered", rendered, "failed", failed)
	}
}

// renderKey is the notice key of one element's failed preview.
func renderKey(job renderJob) string {
	kind := "symbol"
	if job.kind == renderKindFootprint {
		kind = "footprint"
	}
	return keyRender + kind + ":" + job.recordId
}

var unsafeFileChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (s *Sync) render(job renderJob) error {
	var svg []byte
	var err error
	// Hold the read lock only for the kicad-cli call, so a pull can run between jobs.
	s.git.RLock()
	input := filepath.Join(s.git.RepoPath(), filepath.FromSlash(job.input))
	switch job.kind {
	case renderKindSymbol:
		svg, err = s.renderer.RenderSymbol(context.Background(), input, job.name)
	default:
		svg, err = s.renderer.RenderFootprint(context.Background(), input, job.name)
	}
	s.git.RUnlock()
	if err != nil {
		return err
	}

	record, err := s.app.FindRecordById(string(job.kind), job.recordId)
	if err != nil {
		return nil // deleted meanwhile
	}
	file, err := filesystem.NewFileFromBytes(svg, unsafeFileChars.ReplaceAllString(job.name, "_")+".svg")
	if err != nil {
		return err
	}
	record.Set("preview", file)
	record.Set("sourceHash", job.hash)
	return s.app.Save(record)
}
