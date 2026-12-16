package library

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/library/modelsource"
	"kidra/internal/notify"
)

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newFootprint(t *testing.T, app core.App, name, model3d string, available bool) *core.Record {
	t.Helper()
	collection, err := app.FindCollectionByNameOrId("footprints")
	if err != nil {
		t.Fatal(err)
	}
	record := core.NewRecord(collection)
	record.Set("name", name)
	record.Set("model3d", model3d)
	record.Set("available", available)
	if err := app.SaveNoValidate(record); err != nil {
		t.Fatal(err)
	}
	return record
}

// activeNotice returns the unresolved notice with this key, or nil.
func activeNotice(t *testing.T, app core.App, key string) *core.Record {
	t.Helper()
	records, err := app.FindRecordsByFilter(notify.CollectionName, "resolved = '' && key = {:key}", "", 0, 0, map[string]any{"key": key})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) == 0 {
		return nil
	}
	return records[0]
}

func sha(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func TestReportModels(t *testing.T) {
	app := migratedApp(t)
	RegisterAttachmentHooks(app)
	repo, stock := t.TempDir(), t.TempDir()
	writeFile(t, repo, "3dmodels/ok.step", "solid")
	writeFile(t, repo, "3dmodels/lfs.step", "version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 12345\n")
	writeFile(t, stock, "Resistor_SMD.3dshapes/R_0603.step", "solid")
	uploaded := "private model"
	newAttachment(t, app, uploaded, "")

	cases := []struct {
		model3d, wantTitle string // "" = no notice
	}{
		{"${KIDRA_3DMODEL_DIR}/ok.step", ""},
		{"${KIDRA_3DMODEL_DIR}/ok.wrl", ""}, // falls back to the .step of the same name
		{"${KIDRA_3DMODEL_DIR}/gone.step", "3D model file missing"},
		{"${KIDRA_3DMODEL_DIR}/lfs.step", "3D model is an unfetched Git LFS file"},
		{"${KICAD10_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603.wrl", ""},
		{"${KICAD10_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_9999.wrl", "3D model file missing"},
		{"${KICAD9_3DMODEL_DIR}/ok.step", "3D model is not a KiCad stock model"}, // only in the repository's model dir
		{"${MYLIB}/x.step", "3D model path uses an unknown variable"},
		{"/home/someone/x.step", "3D model path is absolute"},
		{"${KIDRA_3DMODEL_DIR}/../../x.step", "3D model path is invalid"},
		{"${KIDRA_PRIVATE_3DMODELS}/" + sha(uploaded) + ".step", ""},
		{"${KIDRA_PRIVATE_3DMODELS}/" + sha("other") + ".step", "Private 3D model missing"},
	}
	footprints := make([]*core.Record, len(cases))
	for i, c := range cases {
		footprints[i] = newFootprint(t, app, "FP"+string(rune('A'+i)), c.model3d, true)
	}
	// Removed footprints are not checked.
	removed := newFootprint(t, app, "Removed", "${KIDRA_3DMODEL_DIR}/gone.step", false)

	reportModels(app, modelsource.Resolver{ModelDir: "3dmodels", StockDir: stock}, repo)

	for i, c := range cases {
		notice := activeNotice(t, app, keyModel+footprints[i].Id)
		switch {
		case c.wantTitle == "" && notice != nil:
			t.Errorf("%s: unexpected notice %q", c.model3d, notice.GetString("title"))
		case c.wantTitle != "" && notice == nil:
			t.Errorf("%s: no notice, want %q", c.model3d, c.wantTitle)
		case c.wantTitle != "" && notice.GetString("title") != c.wantTitle+": "+footprints[i].GetString("name"):
			t.Errorf("%s: title %q, want %q", c.model3d, notice.GetString("title"), c.wantTitle)
		}
	}
	if activeNotice(t, app, keyModel+removed.Id) != nil {
		t.Error("removed footprint got a notice")
	}
	if activeNotice(t, app, keyStockModels) != nil {
		t.Error("stock notice raised although the stock models are there")
	}

	// Fixing the file resolves its notice on the next check.
	writeFile(t, repo, "3dmodels/gone.step", "solid")
	reportModels(app, modelsource.Resolver{ModelDir: "3dmodels", StockDir: stock}, repo)
	if activeNotice(t, app, keyModel+footprints[2].Id) != nil {
		t.Error("notice of a fixed model still active")
	}
	if activeNotice(t, app, keyModel+footprints[3].Id) == nil {
		t.Error("notice of an unfixed model resolved")
	}
}

// Without stock models on this machine, stock paths can't be checked: one summary notice
// instead of one per footprint; it resolves once the stock models are configured.
func TestReportModelsWithoutStockModels(t *testing.T) {
	app := migratedApp(t)
	repo, stock := t.TempDir(), t.TempDir()
	writeFile(t, stock, "Resistor_SMD.3dshapes/R_0603.step", "solid")
	writeFile(t, repo, "3dmodels/Mine.3dshapes/X.step", "solid")
	a := newFootprint(t, app, "R_0603", "${KICAD10_3DMODEL_DIR}/Resistor_SMD.3dshapes/R_0603.wrl", true)
	b := newFootprint(t, app, "X", "${KICAD10_3DMODEL_DIR}/Mine.3dshapes/X.step", true) // in the repo, but unknown whether stock

	reportModels(app, modelsource.Resolver{ModelDir: "3dmodels"}, repo)
	notice := activeNotice(t, app, keyStockModels)
	if notice == nil {
		t.Fatal("no stock models notice")
	}
	if body := notice.GetString("body"); !strings.HasPrefix(body, "2 footprints use") || !strings.HasSuffix(body, "Footprints: R_0603, X") {
		t.Errorf("body = %q", body)
	}
	for _, footprint := range []*core.Record{a, b} {
		if activeNotice(t, app, keyModel+footprint.Id) != nil {
			t.Errorf("%s got a per-footprint notice", footprint.GetString("name"))
		}
	}

	reportModels(app, modelsource.Resolver{ModelDir: "3dmodels", StockDir: stock}, repo)
	if activeNotice(t, app, keyStockModels) != nil {
		t.Error("stock models notice not resolved")
	}
	// With the stock models known, X turns out to be only in the library repository.
	if activeNotice(t, app, keyModel+a.Id) != nil {
		t.Error("real stock model got a notice")
	}
	notice = activeNotice(t, app, keyModel+b.Id)
	if notice == nil || notice.GetString("title") != "3D model is not a KiCad stock model: X" {
		t.Fatalf("X: notice = %v", notice)
	}
	if body := notice.GetString("body"); !strings.Contains(body, "${KIDRA_3DMODEL_DIR}/Mine.3dshapes/X.step") {
		t.Errorf("body = %q", body)
	}
}

// Uploading the missing private model resolves its notice without a library sync.
func TestPrivateModelUploadResolvesNotice(t *testing.T) {
	app := migratedApp(t)
	RegisterAttachmentHooks(app)
	content := "late upload"
	footprint := newFootprint(t, app, "FP", "${KIDRA_PRIVATE_3DMODELS}/"+sha(content)+".step", true)
	s := NewSync(app, nil, noRenderer{}, modelsource.Resolver{ModelDir: "3dmodels"})
	s.BindPrivateModelChecks()

	s.CheckModels()
	if activeNotice(t, app, keyModel+footprint.Id) == nil {
		t.Fatal("no notice for the missing private model")
	}

	newAttachment(t, app, content, "")
	deadline := time.Now().Add(5 * time.Second)
	for activeNotice(t, app, keyModel+footprint.Id) != nil {
		if time.Now().After(deadline) {
			t.Fatal("notice not resolved after the upload")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
