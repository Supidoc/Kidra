package sexpr

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// kicadWritten lists files written by kicad-cli 10.0.8: the canonical form's upgraded
// fixtures and testdata/printer/long_lists.kicad_mod (a footprint with a long point list,
// a long layer list and a group with many members, upgraded with kicad-cli fp upgrade),
// and testdata/printer/escapes.kicad_sym (tab, newline, quote, backslash and non-ASCII
// text, upgraded with kicad-cli sym upgrade).
func kicadWritten(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, pattern := range []string{
		"../canon/testdata/kicad*/upgraded/*.kicad_sym",
		"../canon/testdata/kicad*/upgraded/fp.pretty/*.kicad_mod",
		"../canon/testdata/kicad9/upgraded-twice/fp.pretty/*.kicad_mod",
		"testdata/printer/*.kicad_mod",
		"testdata/printer/*.kicad_sym",
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	if len(files) < 10 {
		t.Fatalf("only %d fixture files found", len(files))
	}
	return files
}

// Format writes a KiCad 10 file back byte for byte.
func TestFormatMatchesKiCad(t *testing.T) {
	for _, name := range kicadWritten(t) {
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		root, err := ParseOne(src)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := Format(root)
		if !bytes.Equal(got, src) {
			i := 0
			for i < len(got) && i < len(src) && got[i] == src[i] {
				i++
			}
			from := max(0, i-80)
			t.Errorf("%s differs at byte %d:\n got: %q\nwant: %q", name, i, got[from:min(len(got), i+80)], src[from:min(len(src), i+80)])
		}
	}
}

// Format is independent of the source layout: a compact one-line source prints the same.
func TestFormatIgnoresSourceLayout(t *testing.T) {
	a, _ := ParseOne([]byte("(a (b 1   2)\n\t(c \"x y\" (d)) )"))
	b, _ := ParseOne([]byte("(a(b 1 2)(c \"x y\"(d)))"))
	if !bytes.Equal(Format(a), Format(b)) {
		t.Errorf("%q != %q", Format(a), Format(b))
	}
	want := "(a\n\t(b 1 2)\n\t(c \"x y\"\n\t\t(d)\n\t)\n)\n"
	if got := string(Format(a)); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestFormatQuotesAtoms(t *testing.T) {
	node := &Node{IsList: true, List: []*Node{
		{Atom: "property"}, {Atom: "Name", Quoted: true}, {Atom: "line1\nline2 \"q\" \\"}, {Atom: ""}, {Atom: "-1.270"},
	}}
	want := "(property \"Name\" \"line1\\nline2 \\\"q\\\" \\\\\" \"\" -1.270)\n"
	if got := string(Format(node)); got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
	// What Format writes parses back to the same atoms.
	back, err := ParseOne(Format(node))
	if err != nil {
		t.Fatal(err)
	}
	for i, child := range node.List {
		if back.List[i].Atom != child.Atom {
			t.Errorf("atom %d: %q != %q", i, back.List[i].Atom, child.Atom)
		}
	}
}
