package relink

import (
	"fmt"
	"regexp"
	"strings"

	"kidra/internal/kicad/schematic"
	"kidra/internal/kicad/sexpr"
)

// unitSuffix is the _<unit>_<body style> ending of a cached unit sub-symbol name.
var unitSuffix = regexp.MustCompile(`^_[0-9]+_[0-9]+$`)

// item returns the part of a lib_id after the nickname.
func item(libID string) string {
	if i := strings.Index(libID, ":"); i >= 0 {
		return libID[i+1:]
	}
	return libID
}

// nickname returns the part of a lib_id before the colon, or "" without one.
func nickname(libID string) string {
	if i := strings.Index(libID, ":"); i >= 0 {
		return libID[:i]
	}
	return ""
}

// footprintFor is the Footprint value a placed symbol gets for a change.
func footprintFor(change Change) string {
	if change.Footprint != "" {
		return change.Footprint
	}
	return ProjectFootprintNickname + ":" + item(change.To)
}

// checkChanges validates a change list: every To is a project part, every From is
// changed once, and no change starts where another ends (no chains).
func checkChanges(changes []Change) error {
	if len(changes) == 0 {
		return fmt.Errorf("relink: no changes")
	}
	from := map[string]bool{}
	for _, change := range changes {
		if nickname(change.To) != ProjectNickname || item(change.To) == "" {
			return fmt.Errorf("relink: target %q is not a %s symbol", change.To, ProjectNickname)
		}
		if change.From == "" || nickname(change.From) == "" || item(change.From) == "" {
			return fmt.Errorf("relink: source %q is not a lib_id", change.From)
		}
		if change.From == change.To {
			return fmt.Errorf("relink: %q is relinked to itself", change.From)
		}
		if from[change.From] {
			return fmt.Errorf("relink: %q appears in two changes", change.From)
		}
		from[change.From] = true
	}
	for _, change := range changes {
		if from[change.To] {
			return fmt.Errorf("relink: %q is both a source and a target", change.To)
		}
	}
	return nil
}

// Rewrite returns the file's content with the changes applied, and the number of placed
// symbols changed per From lib_id. Only these bytes change:
//
//   - each placed symbol with lib_id From: the lib_id string, and the Footprint
//     property's value when the property exists (no property is added);
//   - the lib_symbols entry named From: renamed to To with its unit sub-symbols
//     <From item>_<u>_<s> renamed to <To item>_<u>_<s>; or, when an entry named To
//     already exists (or another change renamed one to To), removed with its lines.
//
// A placed symbol with a lib_name keeps it: its cache entry is named after lib_name, not
// the lib_id, and is left alone.
func Rewrite(file *schematic.File, changes []Change) ([]byte, map[string]int, error) {
	if err := checkChanges(changes); err != nil {
		return nil, nil, err
	}
	var edits []sexpr.Edit
	counts := map[string]int{}
	byFrom := map[string]Change{}
	for _, change := range changes {
		byFrom[change.From] = change
	}
	for _, placed := range file.Symbols {
		change, ok := byFrom[placed.LibID]
		if !ok {
			continue
		}
		counts[change.From]++
		edits = append(edits, sexpr.Edit{Start: placed.LibIDSpan.Start, End: placed.LibIDSpan.End, Text: sexpr.Quote(change.To)})
		if placed.HasFootprint {
			edits = append(edits, sexpr.Edit{Start: placed.FootprintSpan.Start, End: placed.FootprintSpan.End, Text: sexpr.Quote(footprintFor(change))})
		}
	}
	present := map[string]bool{}
	for _, entry := range file.Cache {
		present[entry.Name] = true
	}
	for _, change := range changes {
		for _, entry := range file.Cache {
			if entry.Name != change.From {
				continue
			}
			if present[change.To] {
				start, end := lineSpan(file.Src, entry.Span.Start, entry.Span.End)
				edits = append(edits, sexpr.Edit{Start: start, End: end})
				continue
			}
			present[change.To] = true
			edits = append(edits, sexpr.Edit{Start: entry.NameSpan.Start, End: entry.NameSpan.End, Text: sexpr.Quote(change.To)})
			oldItem, newItem := item(change.From), item(change.To)
			for _, unit := range entry.Units {
				suffix, ok := strings.CutPrefix(unit.Name, oldItem)
				if !ok || !unitSuffix.MatchString(suffix) {
					continue
				}
				edits = append(edits, sexpr.Edit{Start: unit.NameSpan.Start, End: unit.NameSpan.End, Text: sexpr.Quote(newItem + suffix)})
			}
		}
	}
	if len(edits) == 0 {
		return file.Src, counts, nil
	}
	out, err := sexpr.ApplyEdits(file.Src, edits)
	if err != nil {
		return nil, nil, err
	}
	return out, counts, nil
}

// lineSpan widens [start, end) to whole lines when the range is alone on its lines: the
// indentation before it and the line break after it go too, so removing a cache entry
// leaves no blank line.
func lineSpan(src []byte, start, end int) (int, int) {
	lineStart := start
	for lineStart > 0 && (src[lineStart-1] == ' ' || src[lineStart-1] == '\t') {
		lineStart--
	}
	if lineStart > 0 && src[lineStart-1] != '\n' {
		return start, end
	}
	lineEnd := end
	for lineEnd < len(src) && (src[lineEnd] == ' ' || src[lineEnd] == '\t' || src[lineEnd] == '\r') {
		lineEnd++
	}
	if lineEnd < len(src) && src[lineEnd] == '\n' {
		return lineStart, lineEnd + 1
	}
	if lineEnd == len(src) {
		return lineStart, lineEnd
	}
	return start, end
}
