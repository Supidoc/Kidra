package cli

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readSVG(t *testing.T, name string) []byte {
	t.Helper()
	svg, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return svg
}

func viewBoxOf(t *testing.T, svg []byte) box {
	t.Helper()
	viewBox, ok := parseViewBox(svgRootTag.Find(svg))
	if !ok {
		t.Fatalf("no viewBox in %.200s", svg)
	}
	return viewBox
}

func contains(outer, inner box) bool {
	const eps = 1e-6
	return outer.minX <= inner.minX+eps && outer.minY <= inner.minY+eps && outer.maxX+eps >= inner.maxX && outer.maxY+eps >= inner.maxY
}

// A kicad-cli export whose field texts stick out on the right is grown to fit them.
func TestFitSVGGrowsCutOffSymbol(t *testing.T) {
	svg := readSVG(t, "cut_off_symbol.svg")
	before := viewBoxOf(t, svg)
	drawing, err := drawingBounds(svg)
	if err != nil {
		t.Fatal(err)
	}
	if contains(before, drawing) {
		t.Fatal("fixture should be cut off")
	}

	fitted := FitSVG(svg)
	after := viewBoxOf(t, fitted)
	if !contains(after, drawing) || !contains(after, before) {
		t.Errorf("viewBox %+v doesn't contain drawing %+v and original %+v", after, drawing, before)
	}
	width := after.maxX - after.minX
	if !strings.Contains(string(svgRootTag.Find(fitted)), fmt.Sprintf(`width="%.4fmm"`, width)) {
		t.Errorf("width not updated: %s", svgRootTag.Find(fitted))
	}
	// Everything after the root tag is unchanged.
	if !strings.HasSuffix(string(fitted), string(svg[svgRootTag.FindIndex(svg)[1]:])) {
		t.Error("content after the root tag changed")
	}
}

// An export that already fits keeps its drawing area (it only grows by the margin where
// the drawing touches the edge).
func TestFitSVGKeepsFittingSymbol(t *testing.T) {
	svg := readSVG(t, "fitting_symbol.svg")
	before := viewBoxOf(t, svg)
	after := viewBoxOf(t, FitSVG(svg))
	if !contains(after, before) {
		t.Errorf("viewBox shrank: %+v → %+v", before, after)
	}
	if after.maxX-after.minX > before.maxX-before.minX+2*fitMargin+1e-6 {
		t.Errorf("viewBox grew more than the margin: %+v → %+v", before, after)
	}
}

func TestDrawingBounds(t *testing.T) {
	cases := []struct {
		name string
		body string
		want box
	}{
		{"line with stroke", `<path style="stroke-width:0.2" d="M 1 1 L 9 1"/>`, box{0.9, 0.9, 9.1, 1.1}},
		{"invisible text ignored", `<text x="50" y="50" opacity="0">R?</text><path d="M 1 1 L 2 2"/>`, box{1, 1, 2, 2}},
		{"relative path and H/V", `<path d="m 1 1 h 4 v 3 l -2 0 z"/>`, box{1, 1, 5, 4}},
		{"half circle arc", `<path d="M 0 0 A 5 5 0 0 1 10 0"/>`, box{0, -5, 10, 0}},
		{"rotated group", `<g transform="rotate(90 0 0)"><path d="M 0 0 L 4 0"/></g>`, box{0, 0, 0, 4}},
		{"translated rect", `<g transform="translate(10 20)"><rect x="1" y="2" width="3" height="4"/></g>`, box{11, 22, 14, 26}},
		{"circle", `<circle cx="5" cy="5" r="2"/>`, box{3, 3, 7, 7}},
		{"polyline", `<polyline points="1,2 3,4 -1,0"/>`, box{-1, 0, 3, 4}},
	}
	for _, c := range cases {
		got, err := drawingBounds([]byte(`<svg viewBox="0 0 1 1">` + c.body + `</svg>`))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if math.Abs(got.minX-c.want.minX) > 1e-3 || math.Abs(got.minY-c.want.minY) > 1e-3 ||
			math.Abs(got.maxX-c.want.maxX) > 1e-3 || math.Abs(got.maxY-c.want.maxY) > 1e-3 {
			t.Errorf("%s: bounds %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestFitSVGLeavesUnreadableInputAlone(t *testing.T) {
	for _, input := range []string{"", "not svg", `<svg width="1mm">no viewBox</svg>`, `<svg viewBox="0 0 10 10"></svg>`} {
		if got := string(FitSVG([]byte(input))); got != input {
			t.Errorf("%q changed to %q", input, got)
		}
	}
}
