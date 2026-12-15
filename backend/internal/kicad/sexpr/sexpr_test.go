package sexpr

import (
	"errors"
	"strings"
	"testing"
)

func TestParseAtoms(t *testing.T) {
	src := `(a "x \"q\" y" "back\\slash" "new\nline" "~" bare 1a2b-3c -1e-3 1.270 "")`
	root, err := ParseOne([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		atom   string
		quoted bool
	}{
		{"a", false}, {`x "q" y`, true}, {`back\slash`, true}, {"new\nline", true}, {"~", true},
		{"bare", false}, {"1a2b-3c", false}, {"-1e-3", false}, {"1.270", false}, {"", true},
	}
	if len(root.List) != len(want) {
		t.Fatalf("got %d atoms, want %d", len(root.List), len(want))
	}
	for i, w := range want {
		got := root.List[i]
		if got.IsList || got.Atom != w.atom || got.Quoted != w.quoted {
			t.Errorf("atom %d = %+v, want %q quoted=%v", i, got, w.atom, w.quoted)
		}
	}
}

func TestParseOffsets(t *testing.T) {
	src := "(lib\n  (symbol \"R\" (pin 1))\n)"
	root, err := ParseOne([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	symbol := Children(root, "symbol")[0]
	if got := src[symbol.Start:symbol.End]; got != `(symbol "R" (pin 1))` {
		t.Errorf("symbol span = %q", got)
	}
	name := symbol.List[1]
	if got := src[name.Start:name.End]; got != `"R"` {
		t.Errorf("name span = %q", got)
	}
	if root.Start != 0 || root.End != len(src) {
		t.Errorf("root span = %d..%d", root.Start, root.End)
	}
}

func TestParseErrors(t *testing.T) {
	for _, src := range []string{`(a`, `(a "open)`, `)`, `(a "x\`, `(a) (b)`, `atom`} {
		_, err := ParseOne([]byte(src))
		var syntaxErr *SyntaxError
		if !errors.As(err, &syntaxErr) {
			t.Errorf("%q: error %v, want *SyntaxError", src, err)
		}
	}
}

func TestHelpers(t *testing.T) {
	root, err := ParseOne([]byte(`(footprint "R_0603" (pad "1" smd) (pad "2" smd) (model "a.step"))`))
	if err != nil {
		t.Fatal(err)
	}
	if Head(root) != "footprint" || Arg(root, 1) != "R_0603" || Arg(root, 9) != "" {
		t.Error("head/arg")
	}
	if len(Children(root, "pad")) != 2 || Arg(Children(root, "model")[0], 1) != "a.step" {
		t.Error("children")
	}
}

func TestHashIgnoresLayoutOnly(t *testing.T) {
	a, _ := ParseOne([]byte(`(symbol "R" (pin 1 (at 0 1)))`))
	b, _ := ParseOne([]byte("(symbol R\n\t(pin \"1\"\n\t\t(at 0 1)))"))
	c, _ := ParseOne([]byte(`(symbol "R" (pin 1 (at 0 2)))`))
	if Hash(a) != Hash(b) {
		t.Error("layout and quoting changed the hash")
	}
	if Hash(a) == Hash(c) {
		t.Error("content change kept the hash")
	}
	var text strings.Builder
	Text(a, &text)
	if text.String() != `("symbol" "R" ("pin" "1" ("at" "0" "1")))` {
		t.Errorf("text = %s", text.String())
	}
}
