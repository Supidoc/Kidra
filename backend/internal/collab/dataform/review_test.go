package dataform

import (
	"bytes"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"kidra/internal/collab/partfile"
)

// Property test from the review: writing, reading and writing again gives the same bytes,
// and the read part has the same data and display hash as the written one, for text with
// combining characters, NBSP, BOM, U+2028, astral characters, quotes, backslashes and
// line breaks, and for random numbers.
func TestMarshalDecodeStableAndSameHashes(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	pool := []string{"a", "Z", " ", " ", "\U0001F600", "é", "é", "\\", "\"", "/", "\u00a0", "\uFB01", "\uFEFF", "\n", "\t", "\r\n", "\r"}
	text := func() string {
		s := ""
		for range random.Intn(5) {
			s += pool[random.Intn(len(pool))]
		}
		return s
	}
	base := testPart()
	for range 3000 {
		p := base
		p.Kidra.Description = text()
		p.Kidra.Tags = []string{text(), text(), text()}
		p.Kidra.Ratings = []partfile.Rating{{Key: text(), Value: text()}, {Key: text(), Value: text()}}
		p.KiCad.Fields = []partfile.Field{{Name: "Value", Value: text(), Visible: true}, {Name: text(), Value: text()}}
		if random.Intn(2) == 0 {
			p.Kidra.Value = partfile.NumericValue(random.NormFloat64()*1e10, text())
		} else {
			p.Kidra.Value = partfile.RawValue(text())
		}
		first, err := partfile.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		q, err := partfile.Decode(first)
		if err != nil {
			t.Fatalf("%v\n%s", err, first)
		}
		second, err := partfile.Marshal(q)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, second) {
			t.Fatalf("not stable:\n%s\n%s", first, second)
		}
		if mustDataHash(t, DataForm{Kidra: p.Kidra}) != mustDataHash(t, DataForm{Kidra: q.Kidra}) {
			t.Fatalf("data hash differs: %+v / %+v", p.Kidra, q.Kidra)
		}
		if DisplayHash(p) != DisplayHash(q) {
			t.Fatalf("display hash differs: %+v / %+v", p.KiCad, q.KiCad)
		}
	}
}

// CRLF, CR and LF in text give the same data hash.
func TestLineBreaksHashAlike(t *testing.T) {
	hash := func(description string) string {
		p := testPart()
		p.Kidra.Description = description
		return mustDataHash(t, DataForm{Kidra: p.Kidra})
	}
	if lf := hash("a\nb"); hash("a\r\nb") != lf || hash("a\rb") != lf {
		t.Error("line break styles hash differently")
	}
}

// From the review: a symbol.kicad_sym symlinked to /etc/passwd is reported as not a
// regular file and never read.
func TestSymlinkedSymbolIsNotRead(t *testing.T) {
	dir := writeFolder(t, testPart(), nil)
	symbol := filepath.Join(dir, partfile.SymbolFileName)
	if err := os.Remove(symbol); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", symbol); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
	_, err := Read(dir)
	var problemsErr *partfile.ProblemsError
	if !errors.As(err, &problemsErr) || !partfile.HasCode(problemsErr.Problems, partfile.CodeNotRegularFile) {
		t.Fatalf("Read = %v; want %s", err, partfile.CodeNotRegularFile)
	}

	part, err := partfile.Decode(mustRead(t, filepath.Join(dir, partfile.FileName)))
	if err != nil {
		t.Fatal(err)
	}
	problems := Validate(part, dir)
	if !partfile.HasCode(problems, partfile.CodeNotRegularFile) || partfile.HasCode(problems, partfile.CodeBadSymbol) {
		t.Errorf("Validate = %v; want only %s for the symbol", problems, partfile.CodeNotRegularFile)
	}
	if _, err := FromPart(part, dir); !errors.Is(err, partfile.ErrNotRegular) {
		t.Errorf("FromPart = %v; want ErrNotRegular", err)
	}
}

// A part.json with a second datasheet is rejected; the Datasheet field comes from the one
// datasheet.
func TestSecondDatasheetRejected(t *testing.T) {
	p := testPart()
	second := p.Files[0]
	second.Hash = datasheetHashOther
	p.Files = append(p.Files, second)
	dir := writeFolder(t, p, nil)
	_, err := Read(dir)
	var problemsErr *partfile.ProblemsError
	if !errors.As(err, &problemsErr) || !partfile.HasCode(problemsErr.Problems, partfile.CodeDuplicateDatasheet) {
		t.Errorf("Read = %v; want %s", err, partfile.CodeDuplicateDatasheet)
	}
}

const datasheetHashOther = "0000000000000000000000000000000000000000000000000000000000000001"

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
