// Package libtable reads and edits KiCad library tables (sym-lib-table, fp-lib-table).
// An edit appends an entry before the table's closing parenthesis and leaves every other
// byte as it was, so comments, odd spacing and the member's own entries survive.
package libtable

import (
	"fmt"
	"strings"

	"kidra/internal/kicad/sexpr"
)

// Kind is the head of a library table file.
type Kind string

const (
	Symbol    Kind = "sym_lib_table"
	Footprint Kind = "fp_lib_table"
)

// FileName returns the project file name of a table kind.
func (k Kind) FileName() string {
	if k == Footprint {
		return "fp-lib-table"
	}
	return "sym-lib-table"
}

// TableVersion is the (version …) a new table gets, as KiCad 10 writes it.
const TableVersion = "7"

// Entry is one (lib …) row.
type Entry struct {
	Name, Type, URI, Options, Descr string
	// Disabled and Hidden are the (disabled) and (hidden) flags.
	Disabled, Hidden bool
}

// Table is a parsed library table.
type Table struct {
	Kind    Kind
	Version string
	Entries []Entry
}

// Parse parses the text of a library table. Lines starting with "#" are comments, as in
// KiCad's lexer.
func Parse(src []byte) (Table, error) {
	root, err := sexpr.ParseOne(maskComments(src))
	if err != nil {
		return Table{}, err
	}
	kind := Kind(sexpr.Head(root))
	if kind != Symbol && kind != Footprint {
		return Table{}, fmt.Errorf("not a library table (starts with %q)", kind)
	}
	table := Table{Kind: kind}
	for _, version := range sexpr.Children(root, "version") {
		table.Version = sexpr.Arg(version, 1)
	}
	for _, lib := range sexpr.Children(root, "lib") {
		table.Entries = append(table.Entries, entryOf(lib))
	}
	return table, nil
}

func entryOf(lib *sexpr.Node) Entry {
	var entry Entry
	for _, field := range lib.List[1:] {
		value := sexpr.Arg(field, 1)
		switch sexpr.Head(field) {
		case "name":
			entry.Name = value
		case "type":
			entry.Type = value
		case "uri":
			entry.URI = value
		case "options":
			entry.Options = value
		case "descr":
			entry.Descr = value
		case "disabled":
			entry.Disabled = true
		case "hidden":
			entry.Hidden = true
		}
	}
	return entry
}

// Find returns the entry with the nickname (KiCad compares nicknames exactly).
func (t Table) Find(name string) (Entry, bool) {
	for _, entry := range t.Entries {
		if entry.Name == name {
			return entry, true
		}
	}
	return Entry{}, false
}

// ConflictError: the table has an entry with the reserved nickname but another URI. It is
// reported, never overwritten.
type ConflictError struct {
	Kind     Kind
	Name     string
	URI      string // the URI in the table
	Expected string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%s: library %q points to %q, not %q", e.Kind.FileName(), e.Name, e.URI, e.Expected)
}

// Text returns the (lib …) row of an entry as KiCad 10 writes it.
func (e Entry) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "(lib (name %s) (type %s) (uri %s) (options %s) (descr %s)",
		sexpr.Quote(e.Name), sexpr.Quote(e.Type), sexpr.Quote(e.URI), sexpr.Quote(e.Options), sexpr.Quote(e.Descr))
	if e.Disabled {
		b.WriteString(" (disabled)")
	}
	if e.Hidden {
		b.WriteString(" (hidden)")
	}
	b.WriteByte(')')
	return b.String()
}

// Ensure returns src with entry added, and whether it changed. An empty src (no file
// yet) gives a new table of the kind. An entry with the same name and URI leaves src
// unchanged; the same name with another URI is a *ConflictError. The new row goes after
// the table's last element, indented like the last row, before the closing parenthesis;
// every other byte stays as it was. A table with CRLF line endings keeps them.
func Ensure(src []byte, kind Kind, entry Entry) ([]byte, bool, error) {
	if strings.TrimSpace(string(src)) == "" {
		text := "(" + string(kind) + "\n\t(version " + TableVersion + ")\n\t" + entry.Text() + "\n)\n"
		return []byte(text), true, nil
	}
	table, err := Parse(src)
	if err != nil {
		return nil, false, err
	}
	if table.Kind != kind {
		return nil, false, fmt.Errorf("%s holds a %s", kind.FileName(), table.Kind)
	}
	if existing, ok := table.Find(entry.Name); ok {
		if existing.URI == entry.URI {
			return src, false, nil
		}
		return nil, false, &ConflictError{Kind: kind, Name: entry.Name, URI: existing.URI, Expected: entry.URI}
	}

	root, err := sexpr.ParseOne(maskComments(src))
	if err != nil {
		return nil, false, err
	}
	last := root.List[len(root.List)-1]
	indent := "\t"
	if libs := sexpr.Children(root, "lib"); len(libs) > 0 {
		indent = lineIndent(src, libs[len(libs)-1].Start, indent)
	} else if len(root.List) > 1 {
		indent = lineIndent(src, root.List[1].Start, indent)
	}
	newline := "\n"
	if strings.Contains(string(src), "\r\n") {
		newline = "\r\n" // keep the table's line endings
	}
	edit := sexpr.Edit{Start: last.End, End: last.End, Text: newline + indent + entry.Text()}
	out, err := sexpr.ApplyEdits(src, []sexpr.Edit{edit})
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// lineIndent returns the whitespace before offset on its line, or fallback when
// something else precedes it there.
func lineIndent(src []byte, offset int, fallback string) string {
	start := offset
	for start > 0 && src[start-1] != '\n' {
		start--
	}
	prefix := string(src[start:offset])
	if strings.Trim(prefix, " \t") != "" {
		return fallback
	}
	return prefix
}

// maskComments returns a copy of src with every comment line (first non-blank character
// "#") blanked out, so byte offsets stay valid for edits on src.
func maskComments(src []byte) []byte {
	masked := []byte(string(src))
	lineStart := true
	inComment := false
	for i, c := range masked {
		switch {
		case c == '\n':
			lineStart, inComment = true, false
		case inComment:
			masked[i] = ' '
		case lineStart && c == '#':
			inComment = true
			masked[i] = ' '
		case c != ' ' && c != '\t' && c != '\r':
			lineStart = false
		}
	}
	return masked
}
