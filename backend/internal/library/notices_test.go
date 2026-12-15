package library

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

func storedElement(name, canonicalHash, sourceHash string, available bool) *core.Record {
	record := core.NewRecord(core.NewBaseCollection("symbols"))
	record.Set("name", name)
	record.Set("canonicalHash", canonicalHash)
	record.Set("sourceHash", sourceHash)
	record.Set("available", available)
	return record
}

// UT-130: re-saving a file in KiCad changes the render hash but not the canonical hash,
// so the sync has nothing to report.
func TestDiffElementsIgnoresRenderOnlyChanges(t *testing.T) {
	records := []*core.Record{storedElement("R", "canon-1", "render-1", true)}
	changes := diffElements("Device", records, []element{{Name: "R", CanonicalHash: "canon-1"}})
	if !changes.empty() {
		t.Errorf("changes = %+v, want none", changes)
	}
	if _, ok := changeNotice(changes, changeList{}, time.Now()); ok {
		t.Error("a change notice was built for no changes")
	}
}

func TestDiffElements(t *testing.T) {
	records := []*core.Record{
		storedElement("Same", "h1", "", true),
		storedElement("Edited", "h2", "", true),
		storedElement("Gone", "h3", "", true),
		storedElement("Back", "h4", "", false),
		storedElement("Unhashed", "", "", true),
		storedElement("AlreadyGone", "h5", "", false),
	}
	parsed := []element{
		{"Same", "h1"}, {"Edited", "new"}, {"Back", "h4"}, {"Unhashed", "h6"}, {"New", "h7"},
	}
	got := diffElements("L", records, parsed)
	for name, pair := range map[string][2][]string{
		"added":   {got.Added, {"L:Back", "L:New"}},
		"changed": {got.Changed, {"L:Edited"}},
		"removed": {got.Removed, {"L:Gone"}},
	} {
		if !slices.Equal(slices.Sorted(slices.Values(pair[0])), pair[1]) {
			t.Errorf("%s = %v, want %v", name, pair[0], pair[1])
		}
	}
}

func TestChangeNoticeCapsLongLists(t *testing.T) {
	var added []string
	for i := range 500 {
		added = append(added, fmt.Sprintf("L:S%03d", i))
	}
	notice, ok := changeNotice(changeList{Added: added}, changeList{}, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if !ok {
		t.Fatal("no notice")
	}
	if !strings.Contains(notice.Body, "and 450 more") || strings.Contains(notice.Body, "S050") {
		t.Errorf("body not capped: %.200s", notice.Body)
	}
	if notice.Key != "sync:changes:2026-01-02T03:04:05Z" || notice.Severity != "info" {
		t.Errorf("notice = %+v", notice)
	}
}
