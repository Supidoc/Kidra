package fplib

import (
	"strings"
	"testing"
)

const sampleFootprint = `(footprint "SOT-23-5"
	(version 20240108)
	(layer "F.Cu")
	(pad "1" smd roundrect (at -1.1375 -0.95) (size 1.325 0.6) (layers "F.Cu" "F.Paste" "F.Mask"))
	(pad "2" smd roundrect (at -1.1375 0) (size 1.325 0.6) (layers "F.Cu" "F.Paste" "F.Mask"))
	(pad "3" smd roundrect (at -1.1375 0.95) (size 1.325 0.6) (layers "F.Cu" "F.Paste" "F.Mask"))
	(pad "4" smd roundrect (at 1.1375 0.95) (size 1.325 0.6) (layers "F.Cu" "F.Paste" "F.Mask"))
	(pad "5" smd roundrect (at 1.1375 -0.95) (size 1.325 0.6) (layers "F.Cu" "F.Paste" "F.Mask"))
	(pad "5" smd roundrect (at 1.5 -0.95) (size 0.5 0.5) (layers "F.Cu"))
	(pad "" np_thru_hole circle (at 0 0) (size 1 1) (drill 1) (layers "*.Cu" "*.Mask"))
	(model "${KICAD_USER_3DMODEL_DIR}/packages/SOT-23-5.step"
		(offset (xyz 0 0 0)) (scale (xyz 1 1 1)) (rotate (xyz 0 0 0)))
	(model "${KICAD9_3DMODEL_DIR}/Package_TO_SOT_SMD.3dshapes/SOT-23-5.wrl")
)
`

func TestParseFootprint(t *testing.T) {
	footprint, err := ParseFootprint("SOT-23-5.kicad_mod", []byte(sampleFootprint))
	if err != nil {
		t.Fatal(err)
	}
	if footprint.Name != "SOT-23-5" || footprint.FileStem != "SOT-23-5" {
		t.Errorf("name = %q, stem = %q", footprint.Name, footprint.FileStem)
	}
	if footprint.PadCount != 5 {
		t.Errorf("padCount = %d, want 5", footprint.PadCount)
	}
	if footprint.Model3D != "${KICAD_USER_3DMODEL_DIR}/packages/SOT-23-5.step" {
		t.Errorf("model3d = %q", footprint.Model3D)
	}
	again, _ := ParseFootprint("SOT-23-5.kicad_mod", []byte(strings.ReplaceAll(sampleFootprint, "\t", "  ")))
	if again.Hash != footprint.Hash {
		t.Error("hash changed on reformat")
	}
	changed, _ := ParseFootprint("SOT-23-5.kicad_mod", []byte(strings.ReplaceAll(sampleFootprint, "(at 0 0)", "(at 0 0.1)")))
	if changed.Hash == footprint.Hash {
		t.Error("hash did not change on content change")
	}
	if len(footprint.CanonicalHash) != 64 || changed.CanonicalHash == footprint.CanonicalHash {
		t.Errorf("canonical hash %q missing or unchanged on content change", footprint.CanonicalHash)
	}

	if _, err := ParseFootprint("x.kicad_mod", []byte(`(kicad_pcb (version 1))`)); err == nil {
		t.Error("expected an error for a non-footprint file")
	}
	noModel, err := ParseFootprint("x.kicad_mod", []byte(`(footprint "X" (pad 1 thru_hole circle (at 0 0)))`))
	if err != nil || noModel.Model3D != "" || noModel.PadCount != 1 {
		t.Errorf("unquoted pad / no model: %+v %v", noModel, err)
	}
}

func TestLegacyFormat(t *testing.T) {
	cases := map[string]bool{
		`(module "A" (layer F.Cu))`:                         true,
		`(footprint "A" (layer "F.Cu"))`:                    true, // no version
		`(footprint "A" (version 20210424) (layer "F.Cu"))`: true,
		`(footprint "A" (version 20211014) (layer "F.Cu"))`: false,
		`(footprint "A" (version 20260206) (layer "F.Cu"))`: false,
	}
	for content, want := range cases {
		footprint, err := ParseFootprint("A.kicad_mod", []byte(content))
		if err != nil {
			t.Fatal(content, err)
		}
		if footprint.Legacy != want {
			t.Errorf("%s: Legacy = %v, want %v", content, footprint.Legacy, want)
		}
	}
}
