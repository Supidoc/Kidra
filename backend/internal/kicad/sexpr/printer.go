package sexpr

import (
	"strings"
)

// Format prints a tree the way KiCad 10 writes its files: every list on its own line,
// indented by one tab per level; a list's closing parenthesis on its own line when the
// list holds sub-lists; runs of (xy …) points kept on one line up to column 99; a run of
// atoms wrapped onto a continuation line once the line reaches column 72; LF line endings
// and a trailing newline. It ports KiCad's KICAD_FORMAT::Prettify (default mode).
//
// Atoms are written as their text: bare atoms (numbers, keywords) unchanged, so numbers
// are never re-formatted, and quoted atoms with KiCad's escaping (Quote). A bare atom
// that can't be written bare (empty, or holding whitespace, parentheses or quotes) is
// quoted.
func Format(node *Node) []byte {
	var compact strings.Builder
	writeCompact(node, &compact)
	return prettify(compact.String())
}

// FormatAtom returns the text of an atom as Format writes it.
func FormatAtom(node *Node) string {
	if node.Quoted || needsQuotes(node.Atom) {
		return QuoteFile(node.Atom)
	}
	return node.Atom
}

// QuoteFile quotes s as KiCad writes strings into its files: like Quote, but a tab stays
// a raw tab (kicad-cli 10 writes tabs unescaped; newlines and carriage returns escaped).
func QuoteFile(s string) string {
	var builder strings.Builder
	for i, part := range strings.Split(s, "\t") {
		quoted := Quote(part)
		if i > 0 {
			builder.WriteByte('\t')
		}
		builder.WriteString(quoted[1 : len(quoted)-1])
	}
	return `"` + builder.String() + `"`
}

func needsQuotes(s string) bool {
	return s == "" || strings.ContainsAny(s, " \t\n\r\f\v()\"\\")
}

func writeCompact(node *Node, out *strings.Builder) {
	if !node.IsList {
		out.WriteString(FormatAtom(node))
		return
	}
	out.WriteByte('(')
	for i, child := range node.List {
		if i > 0 {
			out.WriteByte(' ')
		}
		writeCompact(child, out)
	}
	out.WriteByte(')')
}

// Limits of KiCad's formatter.
const (
	xyColumnLimit           = 99
	consecutiveTokenWrapCol = 72
)

// prettify formats compact single-spaced s-expression text (as writeCompact writes it).
func prettify(src string) []byte {
	var out strings.Builder
	out.Grow(len(src) * 2)
	depth := 0
	column := 0
	inQuote := false
	inXY := false
	multiLine := false // the current list wrapped onto a continuation line
	escaped := false
	var previous byte // last non-space byte written outside a quote, or inside
	indent := func(n int) {
		out.WriteByte('\n')
		for range n {
			out.WriteByte('\t')
		}
		column = n
	}
	nextNonSpace := func(i int) byte {
		for ; i < len(src); i++ {
			if c := src[i]; c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				return c
			}
		}
		return 0
	}
	isXY := func(i int) bool { return strings.HasPrefix(src[i:], "(xy ") }

	for i := 0; i < len(src); i++ {
		c := src[i]
		if inQuote {
			out.WriteByte(c)
			column++
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inQuote = false
			}
			previous = c
			continue
		}
		switch c {
		case ' ', '\t', '\n', '\r':
			next := nextNonSpace(i + 1)
			if depth == 0 || previous == '(' || next == ')' || next == '(' {
				continue
			}
			// collapse runs of whitespace
			for i+1 < len(src) && (src[i+1] == ' ' || src[i+1] == '\t' || src[i+1] == '\n' || src[i+1] == '\r') {
				i++
			}
			if inXY || column < consecutiveTokenWrapCol {
				out.WriteByte(' ')
				column++
			} else {
				indent(depth)
				multiLine = true
			}
		case '(':
			currentIsXY := isXY(i)
			switch {
			case out.Len() == 0:
				out.WriteByte('(')
				column++
			case inXY && currentIsXY && column < xyColumnLimit:
				out.WriteString(" (")
				column += 2
			default:
				indent(depth)
				out.WriteByte('(')
				column++
			}
			inXY = currentIsXY
			depth++
			previous = c
		case ')':
			if depth > 0 {
				depth--
			}
			if previous == ')' || multiLine {
				indent(depth)
				out.WriteByte(')')
				column++
				inXY = false
				multiLine = false
			} else {
				out.WriteByte(')')
				column++
			}
			previous = c
		case '"':
			inQuote = true
			out.WriteByte(c)
			column++
			previous = c
		default:
			out.WriteByte(c)
			column++
			previous = c
		}
	}
	out.WriteByte('\n')
	return []byte(out.String())
}
