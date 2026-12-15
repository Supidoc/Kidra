package library

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestModelRelativePath(t *testing.T) {
	cases := []struct {
		model, dir, want string
		wantErr          bool
	}{
		{"${KICAD_USER_3DMODEL_DIR}/packages/SOT-23.wrl", "3dmodels", "3dmodels/packages/SOT-23.wrl", false},
		{"${KICAD9_3DMODEL_DIR}/Diode_SMD.3dshapes/D_SOD-123.step", "3dmodels", "3dmodels/Diode_SMD.3dshapes/D_SOD-123.step", false},
		{"${KICAD6_3DMODEL_DIR}/x.wrl", "/models/", "models/x.wrl", false},
		{"$(KICAD_3DMODEL_DIR)/x.wrl", "3dmodels", "3dmodels/x.wrl", false},
		{"${KIPRJMOD}/local/x.step", "3dmodels", "3dmodels/local/x.step", false},
		{"${KICAD_USER_BASE_DIR}/3dmodels/connector/1051620001.step", "3dmodels", "3dmodels/connector/1051620001.step", false},
		{`${KICAD_USER_3DMODEL_DIR}\passive\C.step`, "3dmodels", "3dmodels/passive/C.step", false},
		{"relative/x.step", "3dmodels", "3dmodels/relative/x.step", false},
		{"${KICAD_USER_3DMODEL_DIR}/../../etc/passwd", "3dmodels", "", true},
		{"${KIPRJMOD}/../..", "3dmodels", "", true},
		{"/etc/passwd", "3dmodels", "", true},
		{"C:/models/x.step", "3dmodels", "", true},
		{"${HOME}/x.step", "3dmodels", "", true},
		{"", "3dmodels", "", true},
	}
	for _, c := range cases {
		got, err := modelRelativePath(c.model, c.dir)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("modelRelativePath(%q, %q) = %q, %v; want %q, err=%v", c.model, c.dir, got, err, c.want, c.wantErr)
		}
	}
}

func TestResolveFootprintModel(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	write := func(rel string) {
		full := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("3dmodels/packages/SOT-23.step")
	write("3dmodels/packages/SOT-23.wrl")
	write("3dmodels/packages/QFN.wrl")
	write("3dmodels/passive/C.stp")
	if err := os.WriteFile(filepath.Join(root, "secret.step"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "secret.step"), filepath.Join(repo, "3dmodels", "escape.step")); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		model, want string
		wantErr     bool
	}{
		{"${KICAD_USER_3DMODEL_DIR}/packages/SOT-23.wrl", "3dmodels/packages/SOT-23.wrl", false},  // referenced file exists
		{"${KICAD_USER_3DMODEL_DIR}/packages/SOT-23.stp", "3dmodels/packages/SOT-23.step", false}, // fallback prefers .step
		{"${KICAD_USER_3DMODEL_DIR}/packages/QFN.step", "3dmodels/packages/QFN.wrl", false},       // fallback to .wrl
		{"${KICAD_USER_3DMODEL_DIR}/passive/C.wrl", "3dmodels/passive/C.stp", false},
		{"${KICAD_USER_3DMODEL_DIR}/missing.step", "", true},
		{"${KICAD_USER_3DMODEL_DIR}/escape.step", "", true}, // symlink pointing outside the repo
		{"${KICAD_USER_3DMODEL_DIR}/../../secret.step", "", true},
		{"${KICAD_USER_3DMODEL_DIR}/packages", "", true}, // directories are not models
	}
	for _, c := range cases {
		got, err := resolveFootprintModel(repo, "3dmodels", "", c.model)
		if c.wantErr {
			if err == nil {
				t.Errorf("%q: expected error, got %q", c.model, got)
			}
			continue
		}
		resolvedRepo, _ := filepath.EvalSymlinks(repo)
		if err != nil || got != filepath.Join(resolvedRepo, filepath.FromSlash(c.want)) {
			t.Errorf("%q: got %q, %v; want %q", c.model, got, err, c.want)
		}
	}
	if _, err := resolveFootprintModel(repo, "3dmodels", "", "${KICAD_USER_3DMODEL_DIR}/missing.step"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing model should be fs.ErrNotExist, got %v", err)
	}
}

func TestStockRelativePath(t *testing.T) {
	cases := []struct {
		model, want string
		err         error
	}{
		{"${KICAD9_3DMODEL_DIR}/Diode_SMD.3dshapes/D_SOD-123.step", "Diode_SMD.3dshapes/D_SOD-123.step", nil},
		{"${KICAD10_3DMODEL_DIR}/a/b.wrl", "a/b.wrl", nil},
		{"$(KICAD6_3DMODEL_DIR)\\a\\b.wrl", "a/b.wrl", nil},
		{"${KICAD_USER_3DMODEL_DIR}/a.step", "", fs.ErrNotExist}, // not a stock variable
		{"${KICAD_3DMODEL_DIR}/a.step", "", fs.ErrNotExist},
		{"a/${KICAD9_3DMODEL_DIR}/b.step", "", fs.ErrNotExist}, // variable must lead
		{"${KICAD9_3DMODEL_DIR}/../../etc/passwd", "", errModelPathOutsideRepo},
		{"${KICAD9_3DMODEL_DIR}/..", "", errModelPathOutsideRepo},
		{"${KICAD9_3DMODEL_DIR}", "", errModelPathOutsideRepo},
		{"${KICAD9_3DMODEL_DIR}/${HOME}/x.step", "", errModelPathOutsideRepo},
	}
	for _, c := range cases {
		got, err := stockRelativePath(c.model)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%q: got %q, %v; want error %v", c.model, got, err, c.err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q: got %q, %v; want %q", c.model, got, err, c.want)
		}
	}
}

func TestResolveFootprintModelStockDir(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	stock := filepath.Join(root, "stock")
	write := func(rel string) {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("stock/Diode_SMD.3dshapes/D_SOD-123.step")
	write("stock/Pkg.3dshapes/QFN.wrl")
	write("repo/3dmodels/Diode_SMD.3dshapes/D_SOD-123.step") // shadowed by the stock model
	write("repo/3dmodels/Custom.3dshapes/Only_In_Repo.step") // fallback to the repo
	write("repo/3dmodels/user/R.step")
	write("secret.step")
	if err := os.Symlink(filepath.Join(root, "secret.step"), filepath.Join(stock, "escape.step")); err != nil {
		t.Fatal(err)
	}
	evalRoot, _ := filepath.EvalSymlinks(root)

	cases := []struct {
		model, stockDir, want string
	}{
		{"${KICAD9_3DMODEL_DIR}/Diode_SMD.3dshapes/D_SOD-123.step", stock, "stock/Diode_SMD.3dshapes/D_SOD-123.step"},
		{"${KICAD8_3DMODEL_DIR}/Pkg.3dshapes/QFN.step", stock, "stock/Pkg.3dshapes/QFN.wrl"}, // extension fallback
		{"${KICAD9_3DMODEL_DIR}/Custom.3dshapes/Only_In_Repo.step", stock, "repo/3dmodels/Custom.3dshapes/Only_In_Repo.step"},
		{"${KICAD9_3DMODEL_DIR}/Diode_SMD.3dshapes/D_SOD-123.step", "", "repo/3dmodels/Diode_SMD.3dshapes/D_SOD-123.step"},
		{"${KICAD_USER_3DMODEL_DIR}/user/R.step", stock, "repo/3dmodels/user/R.step"}, // user models never use stock
		{"${KICAD9_3DMODEL_DIR}/escape.step", stock, ""},                              // symlink escaping the stock dir
		{"${KICAD9_3DMODEL_DIR}/../secret.step", stock, ""},
		{"${KICAD9_3DMODEL_DIR}/missing.step", stock, ""},
	}
	for _, c := range cases {
		got, err := resolveFootprintModel(repo, "3dmodels", c.stockDir, c.model)
		if c.want == "" {
			if err == nil {
				t.Errorf("%q: expected error, got %q", c.model, got)
			}
			continue
		}
		if err != nil || got != filepath.Join(evalRoot, filepath.FromSlash(c.want)) {
			t.Errorf("%q (stock %q): got %q, %v; want %q", c.model, c.stockDir, got, err, c.want)
		}
	}

	// Without a repository (not cloned yet), stock models still resolve.
	if got, err := resolveFootprintModel("", "3dmodels", stock, "${KICAD9_3DMODEL_DIR}/Diode_SMD.3dshapes/D_SOD-123.step"); err != nil || got == "" {
		t.Errorf("stock model without repo: got %q, %v", got, err)
	}
	if _, err := resolveFootprintModel("", "3dmodels", stock, "${KICAD_USER_3DMODEL_DIR}/user/R.step"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("user model without repo: got %v, want fs.ErrNotExist", err)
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
