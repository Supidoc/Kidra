package libwriter

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kidra/internal/collab/partfile"
	"kidra/internal/kicad/fplib"
	"kidra/internal/kicad/sexpr"
	"kidra/internal/kicad/symlib"
)

// localModel writes a model file of a checkout's .kidra/files and returns its entry.
func localModel(t *testing.T, source, content string, redistributable bool) FileRef {
	t.Helper()
	hash := sha(content)
	path := filepath.Join(t.TempDir(), hash+".step")
	writeFile(t, filepath.Dir(path), filepath.Base(path), content)
	return FileRef{File: partfile.File{Role: partfile.Role3DModel, Source: source, Hash: hash, Ext: "step",
		Visibility: partfile.VisibilityLocal, Redistributable: boolPtr(redistributable)}, Path: path}
}

// withModels replaces an item's footprint models by these paths and file entries.
func withModels(it Item, paths []string, files []FileRef) Item {
	it.Footprint = []byte(rawFootprint(partSymbolName, "-1", paths...))
	it.Files = files
	it.ProjectPart.Files = nil
	for _, f := range files {
		it.ProjectPart.Files = append(it.ProjectPart.Files, f.File)
	}
	return it
}

func footprintModels(t *testing.T, content string) []string {
	t.Helper()
	root, err := sexpr.ParseOne([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	return modelPaths(root)
}

// UT-74: models: stock, redistributable new, same content present, different content
// same name, not redistributable, missing local file.
func TestUT74Models(t *testing.T) {
	root := newRepo(t, map[string]string{
		"3dmodels/Same.step": "same",
		"3dmodels/Diff.step": "other",
	})
	stock := FileRef{File: partfile.File{Role: partfile.Role3DModel, Source: "kicad-stock:Package.3dshapes/A.step"}}
	newModel := localModel(t, "library:3dmodels/Pulled/New.step", "new", true)
	same := localModel(t, "library:3dmodels/Pulled/Same.step", "same", true)
	diff := localModel(t, "library:3dmodels/Pulled/Diff.step", "diff", true)
	secret := localModel(t, "library:3dmodels/Pulled/Secret.step", "secret", false)
	missing := localModel(t, "library:3dmodels/Pulled/Missing.step", "missing", true)
	missing.Path = ""
	it := withModels(item("m1", "LM317", "TO-220"), []string{
		"${KICAD10_3DMODEL_DIR}/Package.3dshapes/A.step",
		"${KIDRA_3DMODEL_DIR}/Pulled/New.step",
		"${KIDRA_3DMODEL_DIR}/Pulled/Same.step",
		"${KIDRA_3DMODEL_DIR}/Pulled/Diff.step",
		"${KIDRA_3DMODEL_DIR}/Pulled/Secret.step",
		"${KIDRA_3DMODEL_DIR}/Pulled/Missing.step",
	}, []FileRef{stock, newModel, same, diff, secret, missing})

	s := newService(t, root)
	plan := mustPlan(t, s, it)
	diffName := "Diff_" + diff.Hash[:8] + ".step"
	wantPaths := []string{
		"${KICAD10_3DMODEL_DIR}/Package.3dshapes/A.step",
		"${KIDRA_3DMODEL_DIR}/New.step",
		"${KIDRA_3DMODEL_DIR}/Same.step",
		"${KIDRA_3DMODEL_DIR}/" + diffName,
		"${KIDRA_PRIVATE_3DMODELS}/" + secret.Hash + ".step",
		"${KIDRA_PRIVATE_3DMODELS}/" + missing.Hash + ".step",
	}
	wantActions := []string{ModelStock, ModelCopy, ModelReuse, ModelCopy, ModelPrivate, ModelPrivate}
	models := plan.Models["m1"]
	if len(models) != 6 {
		t.Fatalf("models = %+v", models)
	}
	for i, m := range models {
		if m.Path != wantPaths[i] || m.Action != wantActions[i] {
			t.Errorf("model %d = %+v, want %s %s", i, m, wantActions[i], wantPaths[i])
		}
	}
	if !models[5].Missing || models[4].Missing {
		t.Errorf("missing flags wrong: %+v", models)
	}

	result := mustApply(t, s, plan)
	changed := changedFiles(t, root)
	slices.Sort(changed)
	want := []string{
		"A\t3dmodels/" + diffName,
		"A\t3dmodels/New.step",
		"A\tfootprints/kidra-imports.pretty/TO-220.kicad_mod",
		"A\tsymbols/kidra-imports.kicad_symdir/LM317.kicad_sym",
	}
	if !slices.Equal(changed, want) {
		t.Fatalf("changed = %v\nwant %v", changed, want)
	}
	if readFile(t, root, "3dmodels/New.step") != "new" || readFile(t, root, "3dmodels/"+diffName) != "diff" || readFile(t, root, "3dmodels/Diff.step") != "other" {
		t.Fatal("model contents wrong")
	}
	if got := footprintModels(t, readFile(t, root, "footprints/kidra-imports.pretty/TO-220.kicad_mod")); !slices.Equal(got, wantPaths) {
		t.Fatalf("footprint models = %v", got)
	}
	wantPrivate := []PrivateModel{{Hash: secret.Hash, Ext: "step", Path: secret.Path}, {Hash: missing.Hash, Ext: "step"}}
	if !slices.Equal(result.PrivateModels, wantPrivate) {
		t.Fatalf("private = %+v", result.PrivateModels)
	}
	// The written footprint is found again with its models (after-merge matching).
	links, absent, err := s.Match(context.Background(), result.Entries)
	if err != nil || len(absent) != 0 || links["m1"].Footprint != "kidra-imports:TO-220" {
		t.Fatalf("match = %v, %v, %v", links, absent, err)
	}
}

// A model file whose content doesn't match its hash is a problem.
func TestModelHashMismatch(t *testing.T) {
	root := newRepo(t, nil)
	bad := localModel(t, "library:3dmodels/X.step", "x", true)
	bad.Hash = sha("y")
	it := withModels(item("m1", "LM317", "TO-220"), []string{"${KIDRA_3DMODEL_DIR}/X.step"}, []FileRef{bad})
	plan := mustPlan(t, newService(t, root), it)
	if plan.OK() {
		t.Fatal("plan accepted a model with a wrong hash")
	}
}

// UT-75: structural check with an unexpected change injected: discarded, reported.
func TestUT75StructuralCheck(t *testing.T) {
	root := newRepo(t, map[string]string{
		"symbols/Regulators.kicad_sym": kicadSymLib(t, rawSymbol("A", "A", "1.27"), rawSymbol("C", "C", "2.54")),
	})
	for name, inject := range map[string]func(string, []byte) []byte{
		"existing symbol changed": func(p string, data []byte) []byte {
			if p != "symbols/Regulators.kicad_sym" {
				return data
			}
			return []byte(strings.Replace(string(data), "(at -5.08 1.27 0)", "(at -5.08 1.5 0)", 1))
		},
		"footprint changed": func(p string, data []byte) []byte {
			if !strings.HasSuffix(p, ".kicad_mod") {
				return data
			}
			return []byte(strings.Replace(string(data), "(at -1 0)", "(at -1.5 0)", 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newService(t, root)
			s.afterFormat = inject
			it := item("m1", "B", "TO-220")
			it.DefaultSymbolLibrary = "Regulators"
			head := git(t, root, "rev-parse", "HEAD")
			_, err := s.Apply(context.Background(), mustPlan(t, s, it))
			var structural *StructuralError
			if !errors.As(err, &structural) {
				t.Fatalf("err = %v, want a structural error", err)
			}
			if git(t, root, "rev-parse", "HEAD") != head || git(t, root, "status", "--porcelain") != "" {
				t.Fatal("something was written")
			}
		})
	}
}

// UT-76: replace in place: all three conditions, and each one failing.
func TestUT76ReplaceInPlace(t *testing.T) {
	oldSymbol := kicadSymLib(t, rawSymbol("LM317", "LM317", "1.27"))
	oldFootprint := kicadFootprint(t, rawFootprint("TO-220", "-3"))
	files := map[string]string{
		"symbols/kidra-imports.kicad_symdir/LM317.kicad_sym": oldSymbol,
		"footprints/kidra-imports.pretty/TO-220.kicad_mod":   oldFootprint,
		"symbols/Mine.kicad_symdir/LM317.kicad_sym":          oldSymbol,
	}
	parsed, err := symlib.Parse("LM317.kicad_sym", []byte(oldSymbol))
	if err != nil {
		t.Fatal(err)
	}
	symbolHash := parsed.Symbols[0].CanonicalHash
	fp, err := fplib.ParseFootprint("TO-220.kicad_mod", []byte(oldFootprint))
	if err != nil {
		t.Fatal(err)
	}
	existing := Existing{Symbol: "kidra-imports:LM317", Footprint: "kidra-imports:TO-220", SymbolHash: symbolHash, FootprintHash: fp.CanonicalHash}

	t.Run("all three hold", func(t *testing.T) {
		root := newRepo(t, files)
		s := newService(t, root)
		it := item("m1", "LM317", "TO-220")
		e := existing
		it.Existing = &e
		plan := mustPlan(t, s, it)
		if d := plan.Decisions["m1"]; !d.ReplaceSymbol || !d.ReplaceFootprint || d.SymbolName != "LM317" || d.FootprintName != "TO-220" {
			t.Fatalf("decision = %+v, problems %v", d, plan.Problems)
		}
		result := mustApply(t, s, plan)
		changed := strings.Join(changedFiles(t, root), "\n")
		if changed != "M\tfootprints/kidra-imports.pretty/TO-220.kicad_mod\nM\tsymbols/kidra-imports.kicad_symdir/LM317.kicad_sym" {
			t.Fatalf("changed:\n%s", changed)
		}
		if result.Entries["m1"].Symbol != "kidra-imports:LM317" {
			t.Fatalf("entries = %+v", result.Entries)
		}
	})

	for name, mutate := range map[string]func(*Existing){
		"not in the import library": func(e *Existing) { e.Symbol = "Mine:LM317" },
		"used by another own part":  func(e *Existing) { e.SymbolShared = true },
		"changed since written":     func(e *Existing) { e.SymbolHash = strings.Repeat("0", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			root := newRepo(t, files)
			s := newService(t, root)
			it := item("m1", "LM317", "TO-220")
			e := existing
			mutate(&e)
			it.Existing = &e
			plan := mustPlan(t, s, it)
			d := plan.Decisions["m1"]
			if d.ReplaceSymbol || d.SymbolTarget != ImportLibrary || d.SymbolName != "LM317_2" {
				t.Fatalf("decision = %+v", d)
			}
			// An explicit replace is refused too.
			forced := plan
			forced.Decisions = map[string]Decision{"m1": {SymbolTarget: ImportLibrary, SymbolName: "LM317", ReplaceSymbol: true,
				FootprintTarget: d.FootprintTarget, FootprintName: d.FootprintName, ReplaceFootprint: d.ReplaceFootprint}}
			if _, err := s.Apply(context.Background(), forced); err == nil {
				t.Fatal("forced replace succeeded")
			}
			mustApply(t, s, plan)
			if !strings.Contains(strings.Join(changedFiles(t, root), "\n"), "A\tsymbols/kidra-imports.kicad_symdir/LM317_2.kicad_sym") {
				t.Fatalf("changed = %v", changedFiles(t, root))
			}
		})
	}
}

// UT-108: a pulled footprint with the same geometry as a library footprint but another
// 3D model is not linked; it is added with its model. The same model content under
// another path is linked.
func TestUT108FootprintModelsDiffer(t *testing.T) {
	root := newRepo(t, map[string]string{
		"footprints/TO.pretty/Stock.kicad_mod": kicadFootprint(t, rawFootprint("Stock", "-1", "${KICAD10_3DMODEL_DIR}/Other.3dshapes/B.step")),
		"footprints/TO.pretty/Lib.kicad_mod":   kicadFootprint(t, rawFootprint("Lib", "-1", "${KIDRA_3DMODEL_DIR}/lib/a.step")),
		"3dmodels/lib/a.step":                  "library a",
	})
	s := newService(t, root)

	it := item("m1", "LM317", "TO-220") // stock model A.step, the library has B.step
	plan := mustPlan(t, s, it)
	if plan.Identical["m1"].Footprint != "" || plan.Decisions["m1"].FootprintTarget != ImportLibrary {
		t.Fatalf("stock model differs, but: identical %+v, decision %+v", plan.Identical["m1"], plan.Decisions["m1"])
	}
	other := localModel(t, "library:3dmodels/x/a.step", "pulled a", true)
	itDiff := withModels(item("m2", "LM317", "TO-220"), []string{"${KIDRA_3DMODEL_DIR}/x/a.step"}, []FileRef{other})
	plan = mustPlan(t, s, itDiff)
	if plan.Identical["m2"].Footprint != "" || plan.Decisions["m2"].FootprintTarget != ImportLibrary {
		t.Fatalf("model content differs, but: identical %+v", plan.Identical["m2"])
	}
	result := mustApply(t, s, plan)
	fp := readFile(t, root, "footprints/kidra-imports.pretty/TO-220.kicad_mod")
	if got := footprintModels(t, fp); !slices.Equal(got, []string{"${KIDRA_3DMODEL_DIR}/a.step"}) || readFile(t, root, "3dmodels/a.step") != "pulled a" {
		t.Fatalf("models = %v", got)
	}
	if !result.Entries["m2"].FootprintWritten {
		t.Fatal("footprint not written")
	}

	sameContent := localModel(t, "library:3dmodels/elsewhere/z.step", "library a", true)
	itSame := withModels(item("m3", "LM317", "TO-220"), []string{"${KIDRA_3DMODEL_DIR}/elsewhere/z.step"}, []FileRef{sameContent})
	plan = mustPlan(t, s, itSame)
	if plan.Identical["m3"].Footprint != "TO:Lib" {
		t.Fatalf("same model content, but identical = %+v", plan.Identical["m3"])
	}
}

// UT-109: a target library whose footprints mostly use ${KICAD10_3DMODEL_DIR}, a few
// ${KIDRA_3DMODEL_DIR}/Conn: the model is copied under ${KIDRA_3DMODEL_DIR}/Conn.
func TestUT109ModelFolder(t *testing.T) {
	files := map[string]string{}
	for i, x := range []string{"-2", "-3", "-4"} {
		name := "Stock" + string(rune('A'+i))
		files["footprints/Conn.pretty/"+name+".kicad_mod"] = kicadFootprint(t, rawFootprint(name, x, "${KICAD10_3DMODEL_DIR}/Connector.3dshapes/"+name+".step"))
	}
	for i, x := range []string{"-5", "-6"} {
		name := "Own" + string(rune('A'+i))
		files["footprints/Conn.pretty/"+name+".kicad_mod"] = kicadFootprint(t, rawFootprint(name, x, "${KIDRA_3DMODEL_DIR}/Conn/"+name+".step"))
		files["3dmodels/Conn/"+name+".step"] = name
	}
	root := newRepo(t, files)
	s := newService(t, root)
	model := localModel(t, "library:3dmodels/Pulled/X.step", "x", true)
	it := withModels(item("m1", "LM317", "TO-220"), []string{"${KIDRA_3DMODEL_DIR}/Pulled/X.step"}, []FileRef{model})
	it.DefaultFootprintLibrary = "Conn"
	plan := mustPlan(t, s, it)
	if d := plan.Decisions["m1"]; d.FootprintTarget != "Conn" {
		t.Fatalf("decision = %+v", d)
	}
	mustApply(t, s, plan)
	if readFile(t, root, "3dmodels/Conn/X.step") != "x" {
		t.Fatal("model not copied under Conn")
	}
	if got := footprintModels(t, readFile(t, root, "footprints/Conn.pretty/TO-220.kicad_mod")); !slices.Equal(got, []string{"${KIDRA_3DMODEL_DIR}/Conn/X.step"}) {
		t.Fatalf("models = %v", got)
	}
}

// Model file names that differ only in case collide (Windows, macOS): a different file
// gets the _<hash8> name, the same content is reused under the existing name; two items
// of one pull are compared the same way.
func TestModelNameCase(t *testing.T) {
	root := newRepo(t, map[string]string{"3dmodels/r.step": "existing", "3dmodels/s.step": "same"})
	other := localModel(t, "library:3dmodels/Pulled/R.step", "different", true)
	same := localModel(t, "library:3dmodels/Pulled/S.step", "same", true)
	it := withModels(item("m1", "LM317", "TO-220"), []string{"${KIDRA_3DMODEL_DIR}/Pulled/R.step", "${KIDRA_3DMODEL_DIR}/Pulled/S.step"}, []FileRef{other, same})
	s := newService(t, root)
	plan := mustPlan(t, s, it)
	models := plan.Models["m1"]
	if models[0].Action != ModelCopy || models[0].Path != "${KIDRA_3DMODEL_DIR}/R_"+other.Hash[:8]+".step" {
		t.Fatalf("different content: %+v", models[0])
	}
	if models[1].Action != ModelReuse || models[1].Path != "${KIDRA_3DMODEL_DIR}/s.step" || models[1].RepoPath != "3dmodels/s.step" {
		t.Fatalf("same content: %+v", models[1])
	}
	mustApply(t, s, plan)
	if got := git(t, root, "ls-files", "3dmodels"); got != "3dmodels/R_"+other.Hash[:8]+".step\n3dmodels/r.step\n3dmodels/s.step" {
		t.Fatalf("files:\n%s", got)
	}

	root = newRepo(t, nil)
	a := localModel(t, "library:3dmodels/a/R.step", "aaa", true)
	b := localModel(t, "library:3dmodels/b/r.step", "bbb", true)
	i1 := withModels(item("m1", "P1", "FP1"), []string{"${KIDRA_3DMODEL_DIR}/a/R.step"}, []FileRef{a})
	i2 := withModels(item("m2", "P2", "FP2"), []string{"${KIDRA_3DMODEL_DIR}/b/r.step"}, []FileRef{b})
	i2.Footprint = []byte(rawFootprint(partSymbolName, "-2", "${KIDRA_3DMODEL_DIR}/b/r.step"))
	i2.Symbol = []byte(rawSymbolLib(rawSymbol(partSymbolName, "P2", "2.54")))
	s = newService(t, root)
	mustApply(t, s, mustPlan(t, s, i1, i2))
	if got := git(t, root, "ls-files", "3dmodels"); got != "3dmodels/R.step\n3dmodels/r_"+b.Hash[:8]+".step" {
		t.Fatalf("files:\n%s", got)
	}
}

// A model copy is named <cleaned stem>.<ext> with ext from the allowlist; a source
// whose file name isn't a model is refused (and fails part.json validation).
func TestModelCopyName(t *testing.T) {
	root := newRepo(t, nil)
	upper := localModel(t, "library:3dmodels/Pulled/con.STEP", "upper", true)
	it := withModels(item("m1", "LM317", "TO-220"), []string{"${KIDRA_3DMODEL_DIR}/Pulled/con.STEP"}, []FileRef{upper})
	s := newService(t, root)
	plan := mustPlan(t, s, it)
	if m := plan.Models["m1"][0]; m.Path != "${KIDRA_3DMODEL_DIR}/con_.step" {
		t.Fatalf("model = %+v", m)
	}

	bad := localModel(t, "library:3dmodels/Pulled/.gitattributes", "* text=auto eol=crlf\n", true)
	it = withModels(item("m1", "LM317", "TO-220"), []string{"${KIDRA_3DMODEL_DIR}/Pulled/.gitattributes"}, []FileRef{bad})
	if problems := partfile.Validate(it.ProjectPart, t.TempDir()); !partfile.HasCode(problems, partfile.CodeBadSource) {
		t.Fatalf("validate: %v", problems)
	}
	plan = mustPlan(t, s, it)
	if plan.OK() || !strings.Contains(strings.Join(plan.Problems["m1"], ";"), "not a 3D model file") {
		t.Fatalf("problems = %v", plan.Problems)
	}
	if _, err := s.Apply(context.Background(), plan); err == nil {
		t.Fatal("apply succeeded")
	}
}
