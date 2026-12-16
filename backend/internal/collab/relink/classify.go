package relink

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"kidra/internal/kicad/schematic"
)

// Kind is what a placed symbol's lib_id points at.
type Kind int

const (
	// KindOther is a stock or private library: left alone by the relinker.
	KindOther Kind = iota
	// KindProject is a project part (nickname kidra-prj): left alone.
	KindProject
	// KindOwn is a part of a Kidra library of this instance: adoptable.
	KindOwn
)

func (k Kind) String() string {
	switch k {
	case KindProject:
		return "project part"
	case KindOwn:
		return "own part"
	}
	return "other"
}

// partID matches Kidra's part ids (UUID v4, lower case), the item KiCad writes after the
// nickname of an HTTP library part.
var partID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// IsPartID reports whether s is a Kidra part id.
func IsPartID(s string) bool { return partID.MatchString(s) }

// Classify tells what a lib_id points at; kidra holds the nicknames of this instance's
// Kidra HTTP libraries (schematic.KidraNicknames).
func Classify(libID string, kidra map[string]bool) Kind {
	nick := nickname(libID)
	switch {
	case nick == ProjectNickname:
		return KindProject
	case kidra[nick] && IsPartID(item(libID)):
		return KindOwn
	}
	return KindOther
}

// OwnPartID returns the own part id of a lib_id that Classify calls KindOwn.
func OwnPartID(libID string, kidra map[string]bool) (string, bool) {
	if Classify(libID, kidra) != KindOwn {
		return "", false
	}
	return item(libID), true
}

// Warning is a placed symbol that validate reports.
type Warning struct {
	// File is the schematic file's path as loaded.
	File       string
	LibID      string
	References []string
	Message    string
}

// LibraryWarnings returns a warning for every placed symbol whose lib_id is neither a
// project part nor an own part and whose nickname is not in allowed (the stock library
// list together with project.json's allowed libraries). Validate (module 7) reports them.
func LibraryWarnings(files []*schematic.File, kidra map[string]bool, allowed map[string]bool) []Warning {
	var warnings []Warning
	for _, file := range files {
		for _, placed := range file.Symbols {
			if Classify(placed.LibID, kidra) != KindOther || allowed[nickname(placed.LibID)] {
				continue
			}
			refs := uniqueSorted(placed.References)
			who := "a symbol"
			if len(refs) > 0 {
				who = "symbol " + strings.Join(refs, ", ")
			}
			lib := nickname(placed.LibID)
			if lib == "" {
				lib = "(none)"
			}
			warnings = append(warnings, Warning{
				File:       file.Path,
				LibID:      placed.LibID,
				References: refs,
				Message:    fmt.Sprintf("%s (%s) comes from library %q, which is neither a stock library nor allowed for this project", who, placed.LibID, lib),
			})
		}
	}
	return warnings
}

func uniqueSorted(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}
