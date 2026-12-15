package modelsource

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var hash = strings.Repeat("ab", 32)

func TestParse(t *testing.T) {
	resolver := Resolver{ModelDir: "3dmodels"}
	cases := []struct {
		model, want string
		err         error
	}{
		{"${KICAD_USER_3DMODEL_DIR}/packages/SOT-23.wrl", "library:3dmodels/packages/SOT-23.wrl", nil},
		{"${KIDRA_3DMODEL_DIR}/packages/SOT-23.wrl", "library:3dmodels/packages/SOT-23.wrl", nil},
		{"$(KICAD_3DMODEL_DIR)/x.wrl", "library:3dmodels/x.wrl", nil},
		{"${KIPRJMOD}/local/./x.step", "library:3dmodels/local/x.step", nil},
		{"${KICAD_USER_BASE_DIR}/3dmodels/connector/1051620001.step", "library:3dmodels/connector/1051620001.step", nil},
		{`${KICAD_USER_3DMODEL_DIR}\passive\C.step`, "library:3dmodels/passive/C.step", nil},
		{"relative/a/../x.step", "library:3dmodels/relative/x.step", nil},
		{"${KICAD9_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603_1608Metric.step", "kicad-stock:Resistor_SMD.3dshapes/R_0603_1608Metric.step", nil},
		{`$(KICAD6_3DMODEL_DIR)\a\\b.wrl`, "kicad-stock:a/b.wrl", nil},
		{"${KIDRA_PRIVATE_3DMODELS}/" + strings.ToUpper(hash) + ".STEP", "private:" + hash + ".step", nil},
		{"${KIDRA_PRIVATE_3DMODELS}/" + hash + ".wrl", "private:" + hash + ".wrl", nil},
		{"${MYLIB}/a/../b.step", "var:MYLIB/b.step", nil},
		{"/opt/models/../m/x.step", "abs:/opt/m/x.step", nil},
		{`C:\models\x.step`, "abs:C:/models/x.step", nil},
		{"${KICAD_USER_3DMODEL_DIR}/../../etc/passwd", "", ErrOutsideRoot},
		{"${KIPRJMOD}/../..", "", ErrOutsideRoot},
		{"${KICAD9_3DMODEL_DIR}/../../etc/passwd", "", ErrOutsideRoot},
		{"${KICAD9_3DMODEL_DIR}", "", ErrOutsideRoot},
		{"${MYLIB}/../x.step", "", ErrOutsideRoot},
		{"../../x.step", "", ErrOutsideRoot},
		{"../x.step", "library:x.step", nil}, // above the model dir, still in the repository
		{"${KICAD9_3DMODEL_DIR}/${HOME}/x.step", "", ErrInvalidPath},
		{"a/${HOME}/x.step", "", ErrInvalidPath},
		{"${KIDRA_PRIVATE_3DMODELS}/notahash.step", "", ErrInvalidPath},
		{"${KIDRA_PRIVATE_3DMODELS}/" + hash + ".stl", "", ErrInvalidPath},
		{"${KIDRA_PRIVATE_3DMODELS}/../" + hash + ".step", "", ErrInvalidPath},
		{"", "", ErrInvalidPath},
	}
	for _, c := range cases {
		got, err := resolver.Parse(c.model)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("Parse(%q) = %q, %v; want error %v", c.model, got.Source, err, c.err)
			}
			continue
		}
		if err != nil || got.Source != c.want {
			t.Errorf("Parse(%q) = %q, %v; want %q", c.model, got.Source, err, c.want)
		}
	}

	// Custom and empty model dirs.
	if got, _ := (Resolver{ModelDir: "/models/"}).Parse("x.wrl"); got.Source != "library:models/x.wrl" {
		t.Errorf("model dir with slashes: %q", got.Source)
	}
	if got, _ := (Resolver{}).Parse("${KIPRJMOD}/x.wrl"); got.Source != "library:x.wrl" {
		t.Errorf("empty model dir: %q", got.Source)
	}
}

func writeFile(t *testing.T, root, rel string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolve(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	stock := filepath.Join(root, "stock")
	writeFile(t, root, "stock/Diode_SMD.3dshapes/D_SOD-123.step")
	writeFile(t, root, "stock/Pkg.3dshapes/QFN.wrl")
	writeFile(t, root, "repo/3dmodels/Diode_SMD.3dshapes/D_SOD-123.step") // shadowed by the stock model
	writeFile(t, root, "repo/3dmodels/Custom.3dshapes/Only_In_Repo.step") // stock falls back to the repo
	writeFile(t, root, "repo/3dmodels/packages/SOT-23.step")
	writeFile(t, root, "repo/3dmodels/packages/SOT-23.wrl")
	writeFile(t, root, "repo/3dmodels/packages/QFN.wrl")
	writeFile(t, root, "repo/3dmodels/passive/C.stp")
	writeFile(t, root, "secret.step")
	for _, link := range []string{"stock/escape.step", "repo/3dmodels/escape.step"} {
		if err := os.Symlink(filepath.Join(root, "secret.step"), filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	evalRoot, _ := filepath.EvalSymlinks(root)
	resolver := Resolver{ModelDir: "3dmodels", StockDir: stock}

	cases := []struct {
		model, want string // want is relative to root, "" when it must not resolve
	}{
		{"${KICAD_USER_3DMODEL_DIR}/packages/SOT-23.wrl", "repo/3dmodels/packages/SOT-23.wrl"},
		{"${KIDRA_3DMODEL_DIR}/packages/SOT-23.stp", "repo/3dmodels/packages/SOT-23.step"}, // fallback prefers .step
		{"${KICAD_USER_3DMODEL_DIR}/packages/QFN.step", "repo/3dmodels/packages/QFN.wrl"},
		{"${KICAD_USER_3DMODEL_DIR}/passive/C.wrl", "repo/3dmodels/passive/C.stp"},
		{"${KICAD9_3DMODEL_DIR}/Diode_SMD.3dshapes/D_SOD-123.step", "stock/Diode_SMD.3dshapes/D_SOD-123.step"},
		{"${KICAD8_3DMODEL_DIR}/Pkg.3dshapes/QFN.step", "stock/Pkg.3dshapes/QFN.wrl"},
		{"${KICAD9_3DMODEL_DIR}/Custom.3dshapes/Only_In_Repo.step", "repo/3dmodels/Custom.3dshapes/Only_In_Repo.step"},
		{"${KICAD_USER_3DMODEL_DIR}/Pkg.3dshapes/QFN.wrl", ""}, // user models never use stock
		{"${KICAD_USER_3DMODEL_DIR}/missing.step", ""},
		{"${KICAD_USER_3DMODEL_DIR}/escape.step", ""}, // symlink pointing outside the repo
		{"${KICAD9_3DMODEL_DIR}/escape.step", ""},     // ... or outside the stock dir
		{"${KICAD_USER_3DMODEL_DIR}/../../secret.step", ""},
		{"${KICAD9_3DMODEL_DIR}/../secret.step", ""},
		{"${KICAD_USER_3DMODEL_DIR}/packages", ""}, // directories are not models
		{"/etc/passwd", ""},
		{"${HOME}/x.step", ""},
	}
	for _, c := range cases {
		got, err := resolver.Resolve(repo, c.model)
		if c.want == "" {
			if err == nil || got.File != "" {
				t.Errorf("%q: expected no file, got %q, %v", c.model, got.File, err)
			}
			continue
		}
		if err != nil || got.File != filepath.Join(evalRoot, filepath.FromSlash(c.want)) {
			t.Errorf("%q: got %q, %v; want %q", c.model, got.File, err, c.want)
		}
	}

	// Without a repository (not cloned yet), stock models still resolve.
	if got, err := resolver.Resolve("", "${KICAD9_3DMODEL_DIR}/Diode_SMD.3dshapes/D_SOD-123.step"); err != nil || got.File == "" {
		t.Errorf("stock model without repo: %q, %v", got.File, err)
	}
	if _, err := resolver.Resolve("", "${KICAD_USER_3DMODEL_DIR}/user/R.step"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("user model without repo: got %v, want fs.ErrNotExist", err)
	}
	// Without a stock dir the repository serves versioned variables.
	if got, err := (Resolver{ModelDir: "3dmodels"}).Resolve(repo, "${KICAD9_3DMODEL_DIR}/Diode_SMD.3dshapes/D_SOD-123.step"); err != nil || !strings.Contains(got.File, "repo") {
		t.Errorf("repo fallback: %q, %v", got.File, err)
	}
	// Private sources carry no file; the caller reads the instance's storage.
	got, err := resolver.Resolve(repo, "${KIDRA_PRIVATE_3DMODELS}/"+hash+".step")
	if err != nil || got.Kind != KindPrivate || got.File != "" || got.Hash != hash {
		t.Errorf("private: %+v, %v", got, err)
	}
}

func TestFindStockModelDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := FindStockModelDir("/configured", []string{dir}); got != "/configured" {
		t.Errorf("configured value must win, got %q", got)
	}
	if got := FindStockModelDir("", []string{filepath.Join(dir, "missing"), file, dir}); got != dir {
		t.Errorf("want first existing directory %q, got %q", dir, got)
	}
	if got := FindStockModelDir("", []string{filepath.Join(dir, "missing")}); got != "" {
		t.Errorf("want empty, got %q", got)
	}
}
