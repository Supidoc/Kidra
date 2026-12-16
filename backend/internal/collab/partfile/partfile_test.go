package partfile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	fixtureID  = "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90"
	fixtureDir = "testdata/" + fixtureID
)

// fixtureCopy copies the fixture part folder to a temp folder named folderName and
// returns its path.
func fixtureCopy(t *testing.T, folderName string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), folderName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{FileName, SymbolFileName} {
		content, err := os.ReadFile(filepath.Join(fixtureDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func readFixture(t *testing.T) Part {
	t.Helper()
	part, err := Read(fixtureDir)
	if err != nil {
		t.Fatalf("Read(fixture): %v", err)
	}
	return part
}

func writePart(t *testing.T, dir string, part Part) {
	t.Helper()
	data, err := Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// UT-01: reading and writing the fixture gives the same bytes.
func TestUT01RoundTripIsByteIdentical(t *testing.T) {
	want, err := os.ReadFile(filepath.Join(fixtureDir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Marshal(readFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Marshal(Read(fixture)) differs from the fixture:\n%s", got)
	}
}

// UT-02: lists are written sorted; changing one rating changes one line.
func TestUT02SortedListsAndOneLineDiff(t *testing.T) {
	part := readFixture(t)
	part.Kidra.Tags = []string{"smd", "thick-film", "resistor"}
	part.Kidra.Ratings = []Rating{{"Tolerance", "1%"}, {"Power", "0.1W"}, {"Power", "0.063W"}, {"Voltage", "75V"}}
	part.Kidra.Distributors = []Distributor{{"Mouser", "b"}, {"DigiKey", "x"}, {"Mouser", "a"}}
	part.Aliases = []string{"ffffffff-0000-4000-8000-000000000001", "1b2c3d4e-0000-4000-8000-000000000001"}
	part.Files = []File{part.Files[1], part.Files[0]}

	before, err := Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	inOrder := func(items ...string) {
		t.Helper()
		last := -1
		for _, item := range items {
			i := bytes.Index(before, []byte(item))
			if i < 0 || i < last {
				t.Errorf("%q not after the previous item", item)
			}
			last = i
		}
	}
	inOrder(`"resistor"`, `"smd"`, `"thick-film"`)
	inOrder(`"0.063W"`, `"0.1W"`, `"1%"`, `"75V"`)
	inOrder(`"number": "x"`, `"number": "a"`, `"number": "b"`)
	inOrder(`"1b2c3d4e-`, `"ffffffff-`)
	inOrder(`"role": "3d-model"`, `"role": "datasheet"`)

	// The input wasn't changed.
	if part.Kidra.Tags[0] != "smd" {
		t.Error("Marshal sorted the caller's slice")
	}

	for i := range part.Kidra.Ratings {
		if part.Kidra.Ratings[i].Key == "Voltage" {
			part.Kidra.Ratings[i].Value = "50V"
		}
	}
	after, err := Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	beforeLines, afterLines := strings.Split(string(before), "\n"), strings.Split(string(after), "\n")
	if len(beforeLines) != len(afterLines) {
		t.Fatalf("line count changed: %d → %d", len(beforeLines), len(afterLines))
	}
	var changed []string
	for i := range beforeLines {
		if beforeLines[i] != afterLines[i] {
			changed = append(changed, afterLines[i])
		}
	}
	if len(changed) != 1 || strings.TrimSpace(changed[0]) != `"value": "50V"` {
		t.Errorf("changed lines = %q; want the one rating value", changed)
	}
}

// Writing normalises text to NFC and writes LF line endings and a trailing newline.
func TestMarshalNFCAndLineEndings(t *testing.T) {
	part := readFixture(t)
	part.Kidra.Manufacturer = "Würth" // decomposed ü
	data, err := Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"manufacturer": "W`+"ü"+`rth"`)) {
		t.Error("manufacturer not written in NFC")
	}
	if bytes.Contains(data, []byte("\r")) || !bytes.HasSuffix(data, []byte("}\n")) {
		t.Error("want LF line endings and a trailing newline")
	}
}

// UT-03: each broken part is rejected with its own problem code.
func TestUT03ValidationProblemCodes(t *testing.T) {
	cases := []struct {
		name   string
		folder string
		mutate func(t *testing.T, dir string, part *Part)
		raw    func(data []byte) []byte
		code   string
	}{
		{name: "unknown key", raw: func(data []byte) []byte {
			return bytes.Replace(data, []byte(`"mpn":`), []byte(`"colour": "red",`+"\n    "+`"mpn":`), 1)
		}, code: CodeUnknownKey},
		{name: "bad id", mutate: func(_ *testing.T, _ string, p *Part) { p.ID = "8F3C1E2A-5B7D-4C90-9E21-7D4E5F6A8B90" }, code: CodeBadID},
		{name: "symbolName not matching id", mutate: func(_ *testing.T, _ string, p *Part) { p.SymbolName = "8f3c1e2a5b7e" }, code: CodeSymbolNameMismatch},
		{name: "folder name not matching id", folder: "0d6f2f4c-1111-4222-8333-444455556666", code: CodeFolderNameMismatch},
		{name: "malformed hash", mutate: func(_ *testing.T, _ string, p *Part) { p.Files[1].Hash = "4BE1" }, code: CodeBadHash},
		{name: "file source URL", mutate: func(_ *testing.T, _ string, p *Part) { p.Files[1].SourceURL = "file:///etc/passwd" }, code: CodeBadSourceURL},
		{name: "extension off the allowlist", mutate: func(_ *testing.T, _ string, p *Part) { p.Files[1].Ext = "exe" }, code: CodeBadExtension},
		{name: "oversized symbol", mutate: func(t *testing.T, dir string, _ *Part) {
			big := bytes.Repeat([]byte(" "), MaxSymbolSize+1)
			if err := os.WriteFile(filepath.Join(dir, SymbolFileName), big, 0o644); err != nil {
				t.Fatal(err)
			}
		}, code: CodeTooLarge},
		{name: "control character", mutate: func(_ *testing.T, _ string, p *Part) { p.Kidra.Description = "bell\x07" }, code: CodeControlCharacter},
		{name: "symlinked symbol", mutate: func(t *testing.T, dir string, _ *Part) {
			symlink(t, "/etc/passwd", filepath.Join(dir, SymbolFileName))
		}, code: CodeNotRegularFile},
		{name: "second datasheet", mutate: func(_ *testing.T, _ string, p *Part) {
			second := p.Files[1]
			second.Hash = strings.Repeat("cd", 32)
			p.Files = append(p.Files, second)
		}, code: CodeDuplicateDatasheet},
	}
	seen := map[string]string{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			folder := tc.folder
			if folder == "" {
				folder = fixtureID
			}
			dir := fixtureCopy(t, folder)
			if tc.mutate != nil {
				part := readFixture(t)
				tc.mutate(t, dir, &part)
				writePart(t, dir, part)
			}
			if tc.raw != nil {
				data, _ := os.ReadFile(filepath.Join(dir, FileName))
				if err := os.WriteFile(filepath.Join(dir, FileName), tc.raw(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := Read(dir)
			var problemsErr *ProblemsError
			if !errors.As(err, &problemsErr) {
				t.Fatalf("Read = %v; want a *ProblemsError", err)
			}
			if !HasCode(problemsErr.Problems, tc.code) {
				t.Errorf("problems %v; want code %s", problemsErr.Problems, tc.code)
			}
		})
		if other, ok := seen[tc.code]; ok {
			t.Errorf("%s and %s share the code %s", tc.name, other, tc.code)
		}
		seen[tc.code] = tc.name
	}
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("symlinks not supported: %v", err)
	}
}

// Newline and tab are allowed in text; other control characters, CR in a hand-written
// file, and the bidi override characters are not (same code).
func TestUT03TextCharacters(t *testing.T) {
	base := readFixture(t)
	for _, text := range []string{"line 1\nline 2", "a\tb"} {
		part := base
		part.Kidra.Description = text
		if problems := Validate(part, ""); len(problems) > 0 {
			t.Errorf("%q: %v", text, problems)
		}
	}
	for _, text := range []string{"a\rb", "a\x00b", "a\x7fb", "a\u0085b", "a\u202Ab", "a\u202Eb", "a\u2066b", "a\u2069b"} {
		part := base
		part.Kidra.Ratings = []Rating{{Key: "K", Value: text}}
		if problems := Validate(part, ""); !HasCode(problems, CodeControlCharacter) {
			t.Errorf("%q: problems %v; want %s", text, problems, CodeControlCharacter)
		}
	}
	for _, text := range []string{"a\u2028b", "a\u200Fb"} { // not in the rejected set
		part := base
		part.Kidra.Description = text
		if problems := Validate(part, ""); len(problems) > 0 {
			t.Errorf("%q: %v", text, problems)
		}
	}
}

// Writing turns CRLF and lone CR into LF, so the written file validates.
func TestMarshalLineBreaksInText(t *testing.T) {
	part := readFixture(t)
	part.Kidra.Description = "a\r\nb\rc\nd"
	data, err := Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if back.Kidra.Description != "a\nb\nc\nd" {
		t.Errorf("description = %q", back.Kidra.Description)
	}
	if problems := Validate(back, ""); len(problems) > 0 {
		t.Errorf("problems: %v", problems)
	}
}

// A symlinked part.json is not followed.
func TestReadRejectsSymlinkedPartJSON(t *testing.T) {
	dir := fixtureCopy(t, fixtureID)
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	data, _ := os.ReadFile(filepath.Join(dir, FileName))
	if err := os.WriteFile(target, data, 0o644); err != nil {
		t.Fatal(err)
	}
	symlink(t, target, filepath.Join(dir, FileName))
	_, err := Read(dir)
	var problemsErr *ProblemsError
	if !errors.As(err, &problemsErr) || !HasCode(problemsErr.Problems, CodeNotRegularFile) {
		t.Errorf("Read = %v; want %s", err, CodeNotRegularFile)
	}
	if _, err := ReadRegular(filepath.Join(dir, FileName), MaxPartSize); !errors.Is(err, ErrNotRegular) {
		t.Errorf("ReadRegular = %v; want ErrNotRegular", err)
	}
}

// More file entry rules.
func TestValidateFileEntries(t *testing.T) {
	yes, no := true, false
	hash := strings.Repeat("ab", 32)
	cases := []struct {
		name string
		file File
		code string // "" = valid
	}{
		{"stock model", File{Role: Role3DModel, Source: "kicad-stock:A.3dshapes/b.step"}, ""},
		{"stock model with hash", File{Role: Role3DModel, Source: "kicad-stock:A.3dshapes/b.step", Hash: hash}, CodeBadFileEntry},
		{"library model", File{Role: Role3DModel, Source: "library:3dmodels/a.step", Hash: hash, Ext: "step", Visibility: VisibilityShared, Redistributable: &yes}, ""},
		{"library model climbing out", File{Role: Role3DModel, Source: "library:../a.step", Hash: hash, Ext: "step", Visibility: VisibilityShared, Redistributable: &yes}, CodeBadSource},
		{"private model", File{Role: Role3DModel, Source: "private:" + hash + ".step", Hash: hash, Ext: "step", Visibility: VisibilityLocal, Redistributable: &no}, ""},
		{"private model, other hash", File{Role: Role3DModel, Source: "private:" + strings.Repeat("cd", 32) + ".step", Hash: hash, Ext: "step", Visibility: VisibilityLocal, Redistributable: &no}, CodeBadSource},
		{"var model", File{Role: Role3DModel, Source: "var:MYLIB/a.step", Hash: hash, Ext: "step", Visibility: VisibilityLocal, Redistributable: &no}, CodeBadSource},
		{"abs model", File{Role: Role3DModel, Source: "abs:/opt/a.step", Hash: hash, Ext: "step", Visibility: VisibilityLocal, Redistributable: &no}, CodeBadSource},
		{"not redistributable but shared", File{Role: RoleDatasheet, Hash: hash, Ext: "pdf", Visibility: VisibilityShared, Redistributable: &no}, CodeSharedNotRedistributable},
		{"URL-only", File{Role: RoleDatasheet, SourceURL: "https://example.com/a.pdf"}, ""},
		{"URL-only with visibility", File{Role: RoleDatasheet, SourceURL: "https://example.com/a.pdf", Visibility: VisibilityLocal}, CodeBadFileEntry},
		{"neither hash nor URL", File{Role: RoleOther}, CodeBadFileEntry},
		{"unknown role", File{Role: "firmware", Hash: hash}, CodeBadRole},
		{"unknown visibility", File{Role: RoleImage, Hash: hash, Ext: "png", Visibility: "public", Redistributable: &yes}, CodeBadVisibility},
		{"svg image", File{Role: RoleImage, Hash: hash, Ext: "svg", Visibility: VisibilityLocal, Redistributable: &yes}, CodeBadExtension},
		{"URL-only 3D model", File{Role: Role3DModel, SourceURL: "https://example.com/a.step"}, CodeBadFileEntry},
		{"attachment with source", File{Role: RoleDatasheet, Source: "library:a.pdf", Hash: hash, Ext: "pdf", Visibility: VisibilityLocal, Redistributable: &yes}, CodeBadFileEntry},
	}
	base := readFixture(t)
	for _, tc := range cases {
		part := base
		part.Files = []File{tc.file}
		problems := Validate(part, "")
		if tc.code == "" && len(problems) > 0 {
			t.Errorf("%s: unexpected problems %v", tc.name, problems)
		}
		if tc.code != "" && !HasCode(problems, tc.code) {
			t.Errorf("%s: problems %v; want %s", tc.name, problems, tc.code)
		}
	}
}

// UT-04: an unknown format stops reading before anything else is parsed.
func TestUT04UnknownFormat(t *testing.T) {
	dir := fixtureCopy(t, fixtureID)
	data, _ := os.ReadFile(filepath.Join(dir, FileName))
	data = bytes.Replace(data, []byte(`"format": 1`), []byte(`"format": 2`), 1)
	// Content that format 1 would reject must not matter.
	data = bytes.Replace(data, []byte(`"mpn":`), []byte(`"newKey": {"x": 1},`+"\n    "+`"mpn":`), 1)
	if err := os.WriteFile(filepath.Join(dir, FileName), data, 0o644); err != nil {
		t.Fatal(err)
	}
	part, err := Read(dir)
	if !errors.Is(err, ErrUnknownFormat) {
		t.Fatalf("Read = %v; want ErrUnknownFormat", err)
	}
	if part.ID != "" {
		t.Errorf("part parsed past the format: %+v", part)
	}
	if _, err := Decode([]byte(`{"id": "x"}`)); !errors.Is(err, ErrUnknownFormat) {
		t.Errorf("missing format: %v; want ErrUnknownFormat", err)
	}
}

func TestDecodeRejectsBadValueAndJSON(t *testing.T) {
	data, _ := os.ReadFile(filepath.Join(fixtureDir, FileName))
	mixed := bytes.Replace(data, []byte(`"unit": "Ohm"`), []byte(`"unit": "Ohm", "raw": "10k"`), 1)
	var problemsErr *ProblemsError
	if _, err := Decode(mixed); !errors.As(err, &problemsErr) || !HasCode(problemsErr.Problems, CodeBadValue) {
		t.Errorf("si and raw: %v; want %s", err, CodeBadValue)
	}
	if _, err := Decode(data[:len(data)-5]); !errors.As(err, &problemsErr) || !HasCode(problemsErr.Problems, CodeInvalidJSON) {
		t.Errorf("truncated: %v; want %s", err, CodeInvalidJSON)
	}
	big := append(bytes.Repeat([]byte(" "), MaxPartSize), data...)
	if _, err := Decode(big); !errors.As(err, &problemsErr) || !HasCode(problemsErr.Problems, CodeTooLarge) {
		t.Errorf("oversized part.json: %v; want %s", err, CodeTooLarge)
	}
}

func TestRawValueRoundTrip(t *testing.T) {
	part := readFixture(t)
	part.Kidra.Value = RawValue("LM358")
	data, err := Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("\"value\": {\n      \"raw\": \"LM358\"\n    }")) {
		t.Errorf("raw value written as:\n%s", data)
	}
	back, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if back.Kidra.Value != RawValue("LM358") {
		t.Errorf("value = %+v", back.Kidra.Value)
	}
}
