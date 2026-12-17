package libwriter

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/sexpr"
	"kidra/internal/library/modelsource"
)

func TestMain(m *testing.M) {
	// Never read the developer's git or KiCad configuration.
	home, err := os.MkdirTemp("", "libwriter-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	os.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Setenv("GIT_AUTHOR_NAME", "Test")
	os.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	os.Setenv("GIT_COMMITTER_NAME", "Test")
	os.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	os.Unsetenv("GIT_DIR")
	os.Unsetenv("GIT_INDEX_FILE")
	os.Unsetenv("GIT_WORK_TREE")
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

const partSymbolName = "8f3c1e2a5b7d"

func kicadCLI(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("kicad-cli")
	if err != nil {
		t.Skip("kicad-cli not installed")
	}
	return path
}

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, dir, p, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, dir, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// newRepo makes a library repository on main with the files committed.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	needGit(t)
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, "README", "library\n")
	for p, content := range files {
		writeFile(t, dir, p, content)
	}
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "init")
	return dir
}

// rawSymbol is a symbol as the generator writes it: every field, one unit with a body
// and pins. pinY moves pin 1, so different values give different geometry.
func rawSymbol(name, value, pinY string) string {
	return `  (symbol "` + name + `" (in_bom yes) (on_board yes)
    (property "Reference" "U" (at 0 5.08 0) (effects (font (size 1.27 1.27))))
    (property "Value" "` + value + `" (at 0 -5.08 0) (effects (font (size 1.27 1.27))))
    (property "Footprint" "kidra-prj-fp:` + name + `" (at 0 0 0) (effects (font (size 1.27 1.27)) (hide yes)))
    (property "Datasheet" "" (at 0 0 0) (effects (font (size 1.27 1.27)) (hide yes)))
    (property "Description" "Adjustable regulator" (at 0 0 0) (effects (font (size 1.27 1.27)) (hide yes)))
    (property "Manufacturer" "Texas Instruments" (at 0 0 0) (effects (font (size 1.27 1.27)) (hide yes)))
    (symbol "` + name + `_0_1"
      (rectangle (start -2.54 2.54) (end 2.54 -2.54) (stroke (width 0.254) (type default)) (fill (type background)))
    )
    (symbol "` + name + `_1_1"
      (pin input line (at -5.08 ` + pinY + ` 0) (length 2.54) (name "IN" (effects (font (size 1.27 1.27)))) (number "1" (effects (font (size 1.27 1.27)))))
      (pin output line (at 5.08 0 180) (length 2.54) (name "OUT" (effects (font (size 1.27 1.27)))) (number "2" (effects (font (size 1.27 1.27)))))
    )
  )
`
}

func rawSymbolLib(symbols ...string) string {
	return "(kicad_symbol_lib (version 20251024) (generator \"kidra\")\n" + strings.Join(symbols, "") + ")\n"
}

// kicadSymLib formats a library with kicad-cli, as KiCad saves it.
func kicadSymLib(t *testing.T, symbols ...string) string {
	t.Helper()
	cliPath := kicadCLI(t)
	file := filepath.Join(t.TempDir(), "lib.kicad_sym")
	if err := os.WriteFile(file, []byte(rawSymbolLib(symbols...)), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(cliPath, "sym", "upgrade", "--force", file).CombinedOutput(); err != nil {
		t.Fatalf("kicad-cli: %v\n%s", err, out)
	}
	return readFile(t, filepath.Dir(file), "lib.kicad_sym")
}

// rawFootprint is a footprint with two pads; padX moves pad 1.
func rawFootprint(name, padX string, models ...string) string {
	var b strings.Builder
	b.WriteString(`(footprint "` + name + `" (version 20260206) (generator "pcbnew") (layer "F.Cu")
  (property "Reference" "REF**" (at 0 -2 0) (layer "F.SilkS") (effects (font (size 1 1) (thickness 0.15))))
  (property "Value" "` + name + `" (at 0 2 0) (layer "F.Fab") (effects (font (size 1 1) (thickness 0.15))))
  (pad "1" smd rect (at ` + padX + ` 0) (size 1 1) (layers "F.Cu" "F.Paste" "F.Mask"))
  (pad "2" smd rect (at 1 0) (size 1 1) (layers "F.Cu" "F.Paste" "F.Mask"))
`)
	for _, model := range models {
		b.WriteString(`  (model "` + model + `" (offset (xyz 0 0 0)) (scale (xyz 1 1 1)) (rotate (xyz 0 0 0)))` + "\n")
	}
	b.WriteString(")\n")
	return b.String()
}

// kicadFootprint formats a footprint with kicad-cli.
func kicadFootprint(t *testing.T, raw string) string {
	t.Helper()
	cliPath := kicadCLI(t)
	root, err := sexpr.ParseOne([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "x.pretty")
	name := sexpr.Arg(root, 1)
	writeFile(t, dir, name+".kicad_mod", raw)
	if out, err := exec.Command(cliPath, "fp", "upgrade", "--force", dir).CombinedOutput(); err != nil {
		t.Fatalf("kicad-cli: %v\n%s", err, out)
	}
	return readFile(t, dir, name+".kicad_mod")
}

// item builds a project part item with the given MPN and footprint name, the standard
// geometry and a stock model.
func item(mapping, mpn, footprintName string) Item {
	part := partfile.Part{
		Format:     1,
		ID:         "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90",
		SymbolName: partSymbolName,
		Kidra:      partfile.Kidra{Category: "Regulators", Designator: "U", MPN: mpn, Manufacturer: "Texas Instruments", FootprintName: footprintName},
		Files:      []partfile.File{{Role: partfile.Role3DModel, Source: "kicad-stock:Package_TO_SOT_THT.3dshapes/TO-220-3_Vertical.step"}},
	}
	return Item{
		Mapping:     mapping,
		ProjectPart: part,
		Symbol:      []byte(rawSymbolLib(rawSymbol(partSymbolName, mpn, "0"))),
		Footprint:   []byte(rawFootprint(partSymbolName, "-1", "${KICAD10_3DMODEL_DIR}/Package_TO_SOT_THT.3dshapes/TO-220-3_Vertical.step")),
		Files:       []FileRef{{File: part.Files[0]}},
	}
}

func newService(t *testing.T, root string, mutate ...func(*Config)) *Service {
	t.Helper()
	config := Config{Root: root, Resolver: modelsource.Resolver{ModelDir: "3dmodels"}, KiCadCLI: kicadCLI(t)}
	for _, m := range mutate {
		m(&config)
	}
	s, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustPlan(t *testing.T, s *Service, items ...Item) Plan {
	t.Helper()
	plan, err := s.Plan(context.Background(), items)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func mustApply(t *testing.T, s *Service, plan Plan) Result {
	t.Helper()
	if !plan.OK() {
		t.Fatalf("plan problems: %v", plan.Problems)
	}
	result, err := s.Apply(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// changedFiles lists "<status>\t<path>" of the last commit.
func changedFiles(t *testing.T, dir string) []string {
	t.Helper()
	out := git(t, dir, "diff", "--name-status", "HEAD~1", "HEAD")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func sha(content string) string { return sha256Hex([]byte(content)) }

func boolPtr(b bool) *bool { return &b }
