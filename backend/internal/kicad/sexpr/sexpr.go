// Package sexpr parses KiCad s-expressions (symbol libraries, footprints, schematics) and
// holds small helpers to read them.
//
// The grammar is KiCad's: lists in parentheses, quoted strings with backslash escapes and
// bare atoms (any run of characters other than whitespace, parentheses and quotes, so
// "1a2b-3c" and "-1e-3" are single atoms). Every node keeps its byte offsets in the
// source, so callers can edit a file in place without reformatting it.
package sexpr

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// Node is an atom or a list.
type Node struct {
	// IsList tells a list from an atom.
	IsList bool
	// Atom is the decoded text of an atom (escapes resolved, quotes removed).
	Atom string
	// Quoted is set for atoms written as "…" in the source.
	Quoted bool
	// List holds the elements of a list.
	List []*Node
	// Start and End are byte offsets of the node in the source: [Start, End).
	Start, End int
}

// SyntaxError is returned for malformed input.
type SyntaxError struct {
	Offset int
	Msg    string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("s-expression syntax error at byte %d: %s", e.Offset, e.Msg)
}

// Parse returns the top-level nodes of src.
func Parse(src []byte) ([]*Node, error) {
	p := parser{src: src}
	var nodes []*Node
	for {
		p.skipSpace()
		if p.pos >= len(src) {
			return nodes, nil
		}
		node, err := p.node()
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
}

// ParseOne parses src that holds exactly one top-level list, like every KiCad file.
func ParseOne(src []byte) (*Node, error) {
	nodes, err := Parse(src)
	if err != nil {
		return nil, err
	}
	if len(nodes) != 1 || !nodes[0].IsList {
		return nil, &SyntaxError{Offset: 0, Msg: fmt.Sprintf("expected one top-level list, found %d nodes", len(nodes))}
	}
	return nodes[0], nil
}

type parser struct {
	src []byte
	pos int
}

func (p *parser) skipSpace() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			p.pos++
		default:
			return
		}
	}
}

func (p *parser) node() (*Node, error) {
	switch p.src[p.pos] {
	case '(':
		return p.list()
	case ')':
		return nil, &SyntaxError{Offset: p.pos, Msg: "unexpected )"}
	case '"':
		return p.quoted()
	default:
		return p.bare(), nil
	}
}

func (p *parser) list() (*Node, error) {
	node := &Node{IsList: true, Start: p.pos}
	p.pos++ // (
	for {
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, &SyntaxError{Offset: node.Start, Msg: "unclosed ("}
		}
		if p.src[p.pos] == ')' {
			p.pos++
			node.End = p.pos
			return node, nil
		}
		child, err := p.node()
		if err != nil {
			return nil, err
		}
		node.List = append(node.List, child)
	}
}

func (p *parser) quoted() (*Node, error) {
	start := p.pos
	p.pos++ // "
	var text strings.Builder
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch c {
		case '"':
			p.pos++
			return &Node{Atom: text.String(), Quoted: true, Start: start, End: p.pos}, nil
		case '\\':
			if p.pos+1 >= len(p.src) {
				return nil, &SyntaxError{Offset: p.pos, Msg: "escape at end of input"}
			}
			next := p.src[p.pos+1]
			switch next {
			case '"', '\\':
				text.WriteByte(next)
			case 'n':
				text.WriteByte('\n')
			case 't':
				text.WriteByte('\t')
			case 'r':
				text.WriteByte('\r')
			default:
				// KiCad keeps unknown escapes as written.
				text.WriteByte('\\')
				text.WriteByte(next)
			}
			p.pos += 2
		default:
			text.WriteByte(c)
			p.pos++
		}
	}
	return nil, &SyntaxError{Offset: start, Msg: "unclosed string"}
}

func (p *parser) bare() *Node {
	start := p.pos
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r', '\f', '\v', '(', ')', '"':
			return &Node{Atom: string(p.src[start:p.pos]), Start: start, End: p.pos}
		}
		p.pos++
	}
	return &Node{Atom: string(p.src[start:p.pos]), Start: start, End: p.pos}
}

// Head returns the first atom of a list, e.g. "symbol" for (symbol "R" ...), or "".
func Head(node *Node) string {
	if node == nil || !node.IsList || len(node.List) == 0 || node.List[0].IsList {
		return ""
	}
	return node.List[0].Atom
}

// Arg returns the text of the i-th element of a list (0 = head) when it is an atom, or "".
func Arg(node *Node, index int) string {
	if node == nil || !node.IsList || len(node.List) <= index || node.List[index].IsList {
		return ""
	}
	return node.List[index].Atom
}

// Children returns the direct sub-lists with the given head.
func Children(node *Node, head string) []*Node {
	if node == nil || !node.IsList {
		return nil
	}
	var result []*Node
	for _, child := range node.List {
		if child.IsList && Head(child) == head {
			result = append(result, child)
		}
	}
	return result
}

// Text writes a node in a compact form: (head arg …) with single spaces, every atom
// quoted with Go string escaping. Equal trees give equal text, whatever the source layout.
func Text(node *Node, builder *strings.Builder) {
	if node.IsList {
		builder.WriteByte('(')
		for i, child := range node.List {
			if i > 0 {
				builder.WriteByte(' ')
			}
			Text(child, builder)
		}
		builder.WriteByte(')')
		return
	}
	builder.WriteString(fmt.Sprintf("%q", node.Atom))
}

// Hash returns the hex sha256 of the compact text of a node, optionally mixed with extra
// strings (e.g. the hash of a parent symbol). It changes with any change of content,
// including property text, and is used to decide when a preview must be re-rendered. For
// change detection that ignores KiCad re-saves, use package canon.
func Hash(node *Node, extra ...string) string {
	var builder strings.Builder
	Text(node, &builder)
	for _, value := range extra {
		builder.WriteString("\x00")
		builder.WriteString(value)
	}
	sum := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(sum[:])
}
