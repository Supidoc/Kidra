package libtable

import (
	"errors"
	"strings"
	"testing"
)

var kidra = Entry{Name: "kidra-prj", Type: "KiCad", URI: "${KIPRJMOD}/.kidra/kicad/kidra-prj.kicad_symdir"}

// UT-57: a table with comments and odd spacing gets only the new entry; every other byte
// stays as it was.
func TestUT57EnsureKeepsOtherBytes(t *testing.T) {
	src := "# project symbols\n(sym_lib_table   (version 7)\n" +
		"  (lib (name \"Mine\")(type \"KiCad\")(uri \"${KIPRJMOD}/mine.kicad_sym\")(options \"\")(descr \"my (own) \\\"lib\\\"\"))\n" +
		"   # a comment with ( and \" inside\n" +
		"  (lib   (name \"Other\") (type \"KiCad\") (uri \"/abs/other.kicad_sym\") (options \"\") (descr \"\") (disabled))\n" +
		"\n)   \n"
	out, changed, err := Ensure([]byte(src), Symbol, kidra)
	if err != nil || !changed {
		t.Fatalf("Ensure: %v changed=%v", err, changed)
	}
	added := "\n  " + kidra.Text()
	at := strings.Index(src, "(disabled))") + len("(disabled))")
	if want := src[:at] + added + src[at:]; string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	table, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(table.Entries) != 3 || table.Entries[1].Name != "Other" || !table.Entries[1].Disabled || table.Entries[0].Descr != `my (own) "lib"` {
		t.Errorf("entries %+v", table.Entries)
	}
	if entry, ok := table.Find("kidra-prj"); !ok || entry != kidra {
		t.Errorf("new entry %+v", entry)
	}

	// Ensuring again changes nothing.
	again, changed, err := Ensure(out, Symbol, kidra)
	if err != nil || changed || string(again) != string(out) {
		t.Errorf("second Ensure changed the table: %v", err)
	}
}

func TestEnsureNewTable(t *testing.T) {
	out, changed, err := Ensure(nil, Footprint, Entry{Name: "kidra-prj-fp", Type: "KiCad", URI: "${KIPRJMOD}/.kidra/kicad/kidra-prj.pretty"})
	if err != nil || !changed {
		t.Fatal(err)
	}
	want := "(fp_lib_table\n\t(version 7)\n\t(lib (name \"kidra-prj-fp\") (type \"KiCad\") (uri \"${KIPRJMOD}/.kidra/kicad/kidra-prj.pretty\") (options \"\") (descr \"\"))\n)\n"
	if string(out) != want {
		t.Errorf("got %q", out)
	}
	// An empty table, as KiCad writes one without libraries.
	out, _, err = Ensure([]byte("(fp_lib_table\n\t(version 7)\n)\n"), Footprint, Entry{Name: "x", Type: "KiCad", URI: "y"})
	if err != nil || !strings.HasPrefix(string(out), "(fp_lib_table\n\t(version 7)\n\t(lib (name \"x\")") {
		t.Errorf("got %q %v", out, err)
	}
}

func TestEnsureConflictReported(t *testing.T) {
	src := "(sym_lib_table\n\t(version 7)\n\t(lib (name \"kidra-prj\") (type \"KiCad\") (uri \"/elsewhere\") (options \"\") (descr \"\"))\n)\n"
	_, _, err := Ensure([]byte(src), Symbol, kidra)
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.URI != "/elsewhere" {
		t.Errorf("err = %v", err)
	}
	if _, _, err := Ensure([]byte(src), Footprint, kidra); err == nil {
		t.Error("a sym-lib-table accepted as fp-lib-table")
	}
}

// A table with CRLF line endings (a Windows checkout) keeps them.
func TestEnsureKeepsCRLF(t *testing.T) {
	src := "(sym_lib_table\r\n\t(version 7)\r\n\t(lib (name \"a\") (type \"KiCad\") (uri \"b\") (options \"\") (descr \"\"))\r\n)\r\n"
	out, _, err := Ensure([]byte(src), Symbol, kidra)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(out), "\n") != strings.Count(string(out), "\r\n") || strings.Count(string(out), "\r\n") != 5 {
		t.Errorf("line endings: %q", out)
	}
}
