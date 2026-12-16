package sexpr

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// UT-59: every schematic fixture tokenizes and prints back byte-identical.
func TestTokenizeSchematicFixturesRoundTrip(t *testing.T) {
	var files []string
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(path, ".kicad_sch") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no schematic fixtures found")
	}
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tokens, err := Tokenize(src)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if got := Join(tokens); !bytes.Equal(got, src) {
			t.Errorf("%s: printed tokens differ from the source", path)
		}
		// Offsets are contiguous and the atoms agree with the parser.
		pos, atoms := 0, 0
		for _, token := range tokens {
			if token.Start != pos || string(src[token.Start:token.End]) != token.Raw {
				t.Fatalf("%s: token at %d has wrong offsets", path, token.Start)
			}
			pos = token.End
			if token.Kind == TokenAtom || token.Kind == TokenString {
				atoms++
			}
		}
		root, err := ParseOne(src)
		if err != nil {
			t.Fatal(err)
		}
		if want := countAtoms(root); atoms != want {
			t.Errorf("%s: %d atom tokens, parser found %d", path, atoms, want)
		}
	}
}

func countAtoms(node *Node) int {
	if !node.IsList {
		return 1
	}
	n := 0
	for _, child := range node.List {
		n += countAtoms(child)
	}
	return n
}

func TestTokenizeKinds(t *testing.T) {
	tokens, err := Tokenize([]byte("(a \"b \\\" c\")\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []TokenKind{TokenOpen, TokenAtom, TokenSpace, TokenString, TokenClose, TokenSpace}
	if len(tokens) != len(want) {
		t.Fatalf("got %d tokens, want %d", len(tokens), len(want))
	}
	for i, kind := range want {
		if tokens[i].Kind != kind {
			t.Errorf("token %d kind %d, want %d", i, tokens[i].Kind, kind)
		}
	}
	if tokens[3].Raw != `"b \" c"` {
		t.Errorf("string token %q", tokens[3].Raw)
	}
	if _, err := Tokenize([]byte(`(a "open`)); err == nil {
		t.Error("unclosed string accepted")
	}
}

func TestApplyEdits(t *testing.T) {
	src := []byte(`(lib_id "A:x") (fp "f")`)
	out, err := ApplyEdits(src, []Edit{{Start: 19, End: 22, Text: `"g"`}, {Start: 8, End: 13, Text: Quote("kidra-prj:y")}})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != `(lib_id "kidra-prj:y") (fp "g")` {
		t.Errorf("got %s", out)
	}
	if _, err := ApplyEdits(src, []Edit{{Start: 2, End: 6}, {Start: 4, End: 8}}); err == nil {
		t.Error("overlapping edits accepted")
	}
}

func TestQuoteParsesBack(t *testing.T) {
	for _, s := range []string{"plain", `q"uote`, `back\slash`, "multi\nline\ttab", ""} {
		node, err := ParseOne([]byte("(x " + Quote(s) + ")"))
		if err != nil {
			t.Fatal(err)
		}
		if got := Arg(node, 1); got != s {
			t.Errorf("Quote(%q) parsed back as %q", s, got)
		}
	}
}
