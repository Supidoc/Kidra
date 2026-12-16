package sexpr

import (
	"fmt"
	"sort"
	"strings"
)

// TokenKind tells what a token is.
type TokenKind int

const (
	// TokenSpace is a run of whitespace between other tokens.
	TokenSpace TokenKind = iota
	// TokenOpen is "(".
	TokenOpen
	// TokenClose is ")".
	TokenClose
	// TokenString is a quoted string, quotes included.
	TokenString
	// TokenAtom is a bare atom.
	TokenAtom
)

// Token is one lexical piece of the source. Tokens cover every byte of the source in
// order, whitespace included, so joining their Raw text gives the source back unchanged.
type Token struct {
	Kind TokenKind
	// Start and End are byte offsets in the source: [Start, End).
	Start, End int
	// Raw is the source text of the token.
	Raw string
}

// Tokenize splits src into tokens with their byte offsets. It checks only the lexical
// level (closed strings); balanced parentheses are the parser's job.
func Tokenize(src []byte) ([]Token, error) {
	var tokens []Token
	pos := 0
	for pos < len(src) {
		start := pos
		kind := TokenAtom
		switch c := src[pos]; {
		case isSpace(c):
			kind = TokenSpace
			for pos < len(src) && isSpace(src[pos]) {
				pos++
			}
		case c == '(':
			kind = TokenOpen
			pos++
		case c == ')':
			kind = TokenClose
			pos++
		case c == '"':
			kind = TokenString
			pos++
			closed := false
			for pos < len(src) && !closed {
				switch src[pos] {
				case '\\':
					if pos+1 >= len(src) {
						return nil, &SyntaxError{Offset: pos, Msg: "escape at end of input"}
					}
					pos += 2
				case '"':
					pos++
					closed = true
				default:
					pos++
				}
			}
			if !closed {
				return nil, &SyntaxError{Offset: start, Msg: "unclosed string"}
			}
		default:
			for pos < len(src) && !isSpace(src[pos]) && src[pos] != '(' && src[pos] != ')' && src[pos] != '"' {
				pos++
			}
		}
		tokens = append(tokens, Token{Kind: kind, Start: start, End: pos, Raw: string(src[start:pos])})
	}
	return tokens, nil
}

// Join prints tokens back: the concatenation of their Raw text.
func Join(tokens []Token) []byte {
	var builder strings.Builder
	for _, token := range tokens {
		builder.WriteString(token.Raw)
	}
	return []byte(builder.String())
}

func isSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f', '\v':
		return true
	}
	return false
}

// Edit replaces the source bytes [Start, End) with Text. Start == End inserts.
type Edit struct {
	Start, End int
	Text       string
}

// ApplyEdits returns a copy of src with the edits applied. Edits may come in any order but
// must not overlap; every byte outside them stays as it is.
func ApplyEdits(src []byte, edits []Edit) ([]byte, error) {
	sorted := append([]Edit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Start < sorted[j].Start })
	out := make([]byte, 0, len(src))
	pos := 0
	for _, edit := range sorted {
		if edit.Start < pos || edit.End < edit.Start || edit.End > len(src) {
			return nil, fmt.Errorf("sexpr: edit [%d,%d) overlaps another edit or lies outside the source", edit.Start, edit.End)
		}
		out = append(out, src[pos:edit.Start]...)
		out = append(out, edit.Text...)
		pos = edit.End
	}
	return append(out, src[pos:]...), nil
}

// Quote writes s as a KiCad quoted string, the way KiCad escapes it.
func Quote(s string) string {
	var builder strings.Builder
	builder.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\\':
			builder.WriteByte('\\')
			builder.WriteByte(c)
		case '\n':
			builder.WriteString(`\n`)
		case '\r':
			builder.WriteString(`\r`)
		case '\t':
			builder.WriteString(`\t`)
		default:
			builder.WriteByte(c)
		}
	}
	builder.WriteByte('"')
	return builder.String()
}
