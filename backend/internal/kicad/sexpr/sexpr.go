// Package sexpr holds pure helpers that read KiCad s-expressions (symbols and footprints).
package sexpr

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/xiam/s-expr/ast"
)

// Head returns the first token of an expression, e.g. "symbol" for (symbol "R" ...).
func Head(node *ast.Node) string {
	if node == nil || !node.IsVector() || len(node.List()) == 0 {
		return ""
	}
	first := node.List()[0]
	if first.IsVector() || first.Token() == nil {
		return ""
	}
	return first.Token().Text()
}

// Arg returns the text of the i-th element of an expression (0 = head), or "".
func Arg(node *ast.Node, index int) string {
	if node == nil || !node.IsVector() || len(node.List()) <= index {
		return ""
	}
	item := node.List()[index]
	if item.IsVector() || item.Token() == nil {
		return ""
	}
	return item.Token().Text()
}

// Children returns the direct sub-expressions with the given head.
func Children(node *ast.Node, head string) []*ast.Node {
	if node == nil || !node.IsVector() {
		return nil
	}
	var result []*ast.Node
	for _, child := range node.List() {
		if child.IsVector() && Head(child) == head {
			result = append(result, child)
		}
	}
	return result
}

// Canonical writes a canonical text form of a node. It is stable across
// formatting changes (whitespace, line breaks) but changes with any content change.
func Canonical(node *ast.Node, builder *strings.Builder) {
	if node.IsVector() {
		builder.WriteByte('(')
		for i, child := range node.List() {
			if i > 0 {
				builder.WriteByte(' ')
			}
			Canonical(child, builder)
		}
		builder.WriteByte(')')
		return
	}
	builder.WriteString(node.Encode())
}

// Hash returns the hex sha256 of the canonical form of a node, optionally
// mixed with extra strings (e.g. the hash of a parent symbol).
func Hash(node *ast.Node, extra ...string) string {
	var builder strings.Builder
	Canonical(node, &builder)
	for _, value := range extra {
		builder.WriteString("\x00")
		builder.WriteString(value)
	}
	sum := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(sum[:])
}
