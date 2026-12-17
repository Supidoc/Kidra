package library

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/notify"
)

// Key prefixes of the notices the library sync raises (see internal/notify).
const (
	keyParse       = "sync:parse:"
	keyDuplicate   = "sync:duplicate:"
	keyRender      = "sync:render:"
	keyChanges     = "sync:changes:"
	keyPull        = "sync:pull"
	keyKicadCli    = "system:kicad-cli"
	keyLegacy      = "sync:legacy:"
	keyUnavailable = "parts:unavailable:"
)

// pullFailuresBeforeNotice is how many pulls in a row must fail before the user is told.
const pullFailuresBeforeNotice = 3

// maxListedNames caps each list of the "Library changed" notice, so the first sync of an
// empty database doesn't produce thousands of names.
const maxListedNames = 50

// parseFailure is a library file or directory that couldn't be read or parsed.
type parseFailure struct {
	path string // repo-relative, e.g. symbols/Foo.kicad_sym
	name string // library name it would have had
	err  error
}

// readIssues are the libraries one read skipped.
type readIssues struct {
	duplicates []string // file/dir names in symbols/
	failures   []parseFailure
}

func (i readIssues) failedNames() []string {
	names := make([]string, len(i.failures))
	for n, failure := range i.failures {
		names[n] = failure.name
	}
	return names
}

// parseReport collects what one parse run found, for the notices.
type parseReport struct {
	failures   []parseFailure
	duplicates []string // repo-relative paths
	symbols    changeList
	footprints changeList
	// legacy lists, per footprint library (repo-relative path), the footprints saved by
	// KiCad 5 or older.
	legacy map[string][]string
}

func (r *parseReport) addIssues(issues readIssues) {
	r.failures = append(r.failures, issues.failures...)
	for _, duplicate := range issues.duplicates {
		r.duplicates = append(r.duplicates, path.Join("symbols", duplicate))
	}
}

// element is a parsed symbol or footprint, reduced to what the change summary needs.
type element struct {
	Name          string
	CanonicalHash string
}

// changeList holds "Library:Name" labels of added, removed and changed elements.
type changeList struct {
	Added, Removed, Changed []string
}

func (c changeList) empty() bool {
	return len(c.Added)+len(c.Removed)+len(c.Changed) == 0
}

func (c *changeList) merge(other changeList) {
	c.Added = append(c.Added, other.Added...)
	c.Removed = append(c.Removed, other.Removed...)
	c.Changed = append(c.Changed, other.Changed...)
}

// diffElements compares the stored records of one library with its parsed elements. An
// element is changed when its canonical hash differs from the stored one, so re-saving a
// file in KiCad (same drawing, different render hash) is no change. A stored record
// without a hash (written before hashes existed) is only backfilled, not reported.
func diffElements(library string, records []*core.Record, parsed []element) changeList {
	var changes changeList
	label := func(name string) string { return library + ":" + name }
	stored := map[string]*core.Record{}
	for _, record := range records {
		stored[record.GetString("name")] = record
	}
	seen := map[string]bool{}
	for _, element := range parsed {
		seen[element.Name] = true
		record := stored[element.Name]
		switch {
		case record == nil || !record.GetBool("available"):
			changes.Added = append(changes.Added, label(element.Name))
		case record.GetString("canonicalHash") != "" && record.GetString("canonicalHash") != element.CanonicalHash:
			changes.Changed = append(changes.Changed, label(element.Name))
		}
	}
	for _, record := range records {
		if name := record.GetString("name"); !seen[name] && record.GetBool("available") {
			changes.Removed = append(changes.Removed, label(name))
		}
	}
	return changes
}

// changeNotice builds the "Library changed" notice of one sync, or false when nothing
// changed. Its key is unique per sync, so it is never updated or resolved; cleanup deletes
// it after 30 days.
func changeNotice(symbols, footprints changeList, at time.Time) (notify.Notice, bool) {
	if symbols.empty() && footprints.empty() {
		return notify.Notice{}, false
	}
	var lines []string
	add := func(title string, names []string) {
		if len(names) == 0 {
			return
		}
		sorted := slices.Sorted(slices.Values(names))
		shown := sorted
		more := ""
		if len(shown) > maxListedNames {
			more = fmt.Sprintf(" and %d more", len(shown)-maxListedNames)
			shown = shown[:maxListedNames]
		}
		lines = append(lines, fmt.Sprintf("%s (%d): %s%s", title, len(names), strings.Join(shown, ", "), more))
	}
	add("Symbols added", symbols.Added)
	add("Symbols removed", symbols.Removed)
	add("Symbols changed", symbols.Changed)
	add("Footprints added", footprints.Added)
	add("Footprints removed", footprints.Removed)
	add("Footprints changed", footprints.Changed)
	return notify.Notice{
		Key:      keyChanges + at.UTC().Format(time.RFC3339),
		Severity: notify.SeverityInfo,
		Source:   notify.SourceLibrary,
		Title:    "Library changed",
		Body:     strings.Join(lines, "\n"),
	}, true
}

// raise raises a notice and logs a failure instead of returning it: notices must never make
// the sync fail.
func raise(app core.App, notice notify.Notice) {
	if err := notify.Raise(app, notice); err != nil {
		app.Logger().Warn("raising notice failed", "key", notice.Key, "error", err)
	}
}

func resolve(app core.App, key string) {
	if err := notify.Resolve(app, key); err != nil {
		app.Logger().Warn("resolving notice failed", "key", key, "error", err)
	}
}

func resolveMissing(app core.App, prefix string, raised []string) {
	if err := notify.ResolveMissing(app, prefix, raised); err != nil {
		app.Logger().Warn("resolving notices failed", "prefix", prefix, "error", err)
	}
}

// reportParse raises the notices of one complete parse run (symbols and footprints both
// read) and resolves the ones whose problem is gone.
func reportParse(app core.App, report *parseReport, at time.Time) {
	var parseKeys, duplicateKeys []string
	for _, failure := range report.failures {
		key := keyParse + failure.path
		parseKeys = append(parseKeys, key)
		raise(app, notify.Notice{
			Key:      key,
			Severity: notify.SeverityError,
			Source:   notify.SourceLibrary,
			Title:    "Library file does not parse: " + failure.path,
			Body:     failure.err.Error(),
		})
	}
	for _, duplicate := range report.duplicates {
		key := keyDuplicate + duplicate
		duplicateKeys = append(duplicateKeys, key)
		raise(app, notify.Notice{
			Key:      key,
			Severity: notify.SeverityWarning,
			Source:   notify.SourceLibrary,
			Title:    "Symbol library skipped: " + duplicate,
			Body:     "Another symbol library has the same name, so this one is ignored.",
		})
	}
	resolveMissing(app, keyParse, parseKeys)
	resolveMissing(app, keyDuplicate, duplicateKeys)
	reportLegacy(app, report.legacy)

	if notice, ok := changeNotice(report.symbols, report.footprints, at); ok {
		raise(app, notice)
	}
	resolveStaleRenderNotices(app)
	reportUnavailableParts(app)
}

// resolveStaleRenderNotices resolves the failed-preview notices of elements that are gone
// from the library; they are never rendered again, so no success resolves them.
func resolveStaleRenderNotices(app core.App) {
	notices, err := app.FindRecordsByFilter(notify.CollectionName, "resolved = '' && key ~ {:prefix}", "", 0, 0,
		dbx.Params{"prefix": keyRender + "%"})
	if err != nil {
		app.Logger().Warn("notify: find render notices failed", "error", err)
		return
	}
	for _, notice := range notices {
		key := notice.GetString("key")
		kind, id, found := strings.Cut(strings.TrimPrefix(key, keyRender), ":")
		if !found || (kind != "symbol" && kind != "footprint") {
			continue
		}
		record, err := app.FindRecordById(kind+"s", id)
		if err == nil && record.GetBool("available") {
			continue
		}
		resolve(app, key)
	}
}

// reportUnavailableParts warns about every part whose symbol or footprint is unavailable and
// resolves the warnings of parts that are fine again.
func reportUnavailableParts(app core.App) {
	records, err := app.FindRecordsByFilter("parts", "symbol.available = false || footprint.available = false", "", 0, 0)
	if err != nil {
		app.Logger().Warn("finding parts with unavailable library elements failed", "error", err)
		return
	}
	var keys []string
	for _, part := range records {
		key := keyUnavailable + part.Id
		keys = append(keys, key)
		var what []string
		if symbol := part.GetString("symbol"); symbol != "" {
			if record, err := app.FindRecordById("symbols", symbol); err == nil && !record.GetBool("available") {
				what = append(what, "symbol "+record.GetString("name"))
			}
		}
		if footprint := part.GetString("footprint"); footprint != "" {
			if record, err := app.FindRecordById("footprints", footprint); err == nil && !record.GetBool("available") {
				what = append(what, "footprint "+record.GetString("name"))
			}
		}
		raise(app, notify.Notice{
			Key:      key,
			Severity: notify.SeverityWarning,
			Source:   notify.SourceParts,
			Title:    "Part " + partLabel(part) + " lost a library element",
			Body:     "No longer available in the library: " + strings.Join(what, ", ") + ".",
			Link:     "/app/application/parts?part=" + part.Id,
		})
	}
	resolveMissing(app, keyUnavailable, keys)
}

func partLabel(part *core.Record) string {
	for _, field := range []string{"manufacturerNumber", "valueRaw", "description"} {
		if value := part.GetString(field); value != "" {
			return value
		}
	}
	return part.Id
}

// reportLegacy raises one notice per footprint library holding footprints saved by KiCad 5
// or older, and resolves the others.
func reportLegacy(app core.App, legacy map[string][]string) {
	var keys []string
	for library, names := range legacy {
		key := keyLegacy + library
		keys = append(keys, key)
		slices.Sort(names)
		listed := names
		if len(listed) > maxListedNames {
			listed = listed[:maxListedNames]
		}
		body := fmt.Sprintf("In the old KiCad 5 file format: %s", strings.Join(listed, ", "))
		if len(listed) < len(names) {
			body += fmt.Sprintf(" and %d more", len(names)-len(listed))
		}
		body += ".\n\nProjects can't share these footprints until they are opened and saved in KiCad 6 or later (Footprint Editor, or kicad-cli fp upgrade)."
		raise(app, notify.Notice{
			Key:      key,
			Severity: notify.SeverityWarning,
			Source:   notify.SourceLibrary,
			Title:    fmt.Sprintf("Old footprint format in %s", library),
			Body:     body,
		})
	}
	resolveMissing(app, keyLegacy, keys)
}
