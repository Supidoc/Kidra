package cli

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// fitMargin is the space kept around the drawing, in SVG user units (mm for kicad-cli).
const fitMargin = 0.25

// FitSVG grows the viewBox (and width/height) of a kicad-cli SVG so that everything
// drawn fits. kicad-cli sizes a symbol's SVG from a bounding box that leaves out part of
// the field texts, so references and values on the right were cut off. The box only grows,
// so nothing KiCad showed is lost. An SVG it can't read is returned unchanged.
func FitSVG(svg []byte) []byte {
	root := svgRootTag.FindIndex(svg)
	if root == nil {
		return svg
	}
	tag := svg[root[0]:root[1]]
	viewBox, ok := parseViewBox(tag)
	if !ok {
		return svg
	}
	bounds, err := drawingBounds(svg)
	if err != nil || bounds.empty() {
		return svg
	}

	fitted := box{
		minX: math.Min(viewBox.minX, bounds.minX-fitMargin),
		minY: math.Min(viewBox.minY, bounds.minY-fitMargin),
		maxX: math.Max(viewBox.maxX, bounds.maxX+fitMargin),
		maxY: math.Max(viewBox.maxY, bounds.maxY+fitMargin),
	}
	if fitted == viewBox {
		return svg
	}
	width, height := fitted.maxX-fitted.minX, fitted.maxY-fitted.minY
	newTag := viewBoxAttr.ReplaceAll(tag, []byte(fmt.Sprintf(`viewBox="%.4f %.4f %.4f %.4f"`, fitted.minX, fitted.minY, width, height)))
	newTag = widthAttr.ReplaceAll(newTag, []byte(fmt.Sprintf(`${1}width="%.4fmm"`, width)))
	newTag = heightAttr.ReplaceAll(newTag, []byte(fmt.Sprintf(`${1}height="%.4fmm"`, height)))

	out := make([]byte, 0, len(svg)+32)
	out = append(out, svg[:root[0]]...)
	out = append(out, newTag...)
	return append(out, svg[root[1]:]...)
}

var (
	svgRootTag  = regexp.MustCompile(`<svg\b[^>]*>`)
	viewBoxAttr = regexp.MustCompile(`viewBox="[^"]*"`)
	// The leading whitespace keeps stroke-width and similar names from matching.
	widthAttr  = regexp.MustCompile(`(\s)width="[^"]*"`)
	heightAttr = regexp.MustCompile(`(\s)height="[^"]*"`)
	numberRe   = regexp.MustCompile(`[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]?\d+)?`)
)

type box struct{ minX, minY, maxX, maxY float64 }

func emptyBox() box { return box{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)} }

func (b box) empty() bool { return b.minX > b.maxX }

func (b *box) add(x, y, pad float64) {
	b.minX = math.Min(b.minX, x-pad)
	b.minY = math.Min(b.minY, y-pad)
	b.maxX = math.Max(b.maxX, x+pad)
	b.maxY = math.Max(b.maxY, y+pad)
}

func parseViewBox(tag []byte) (box, bool) {
	match := viewBoxAttr.Find(tag)
	if match == nil {
		return box{}, false
	}
	values := parseNumbers(string(match))
	if len(values) != 4 {
		return box{}, false
	}
	return box{values[0], values[1], values[0] + values[2], values[1] + values[3]}, true
}

func parseNumbers(s string) []float64 {
	var values []float64
	for _, text := range numberRe.FindAllString(s, -1) {
		if value, err := strconv.ParseFloat(text, 64); err == nil {
			values = append(values, value)
		}
	}
	return values
}

// matrix is an affine transform (a b c d e f) as in SVG.
type matrix [6]float64

var identity = matrix{1, 0, 0, 1, 0, 0}

func (m matrix) mul(n matrix) matrix {
	return matrix{
		m[0]*n[0] + m[2]*n[1], m[1]*n[0] + m[3]*n[1],
		m[0]*n[2] + m[2]*n[3], m[1]*n[2] + m[3]*n[3],
		m[0]*n[4] + m[2]*n[5] + m[4], m[1]*n[4] + m[3]*n[5] + m[5],
	}
}

func (m matrix) apply(x, y float64) (float64, float64) {
	return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
}

// scale is the largest stretch of m, used to scale stroke widths.
func (m matrix) scale() float64 {
	return math.Max(math.Hypot(m[0], m[1]), math.Hypot(m[2], m[3]))
}

var transformRe = regexp.MustCompile(`(matrix|translate|scale|rotate)\s*\(([^)]*)\)`)

func parseTransform(s string) matrix {
	result := identity
	for _, match := range transformRe.FindAllStringSubmatch(s, -1) {
		v := parseNumbers(match[2])
		m := identity
		switch {
		case match[1] == "matrix" && len(v) == 6:
			m = matrix{v[0], v[1], v[2], v[3], v[4], v[5]}
		case match[1] == "translate" && len(v) >= 1:
			m[4] = v[0]
			if len(v) > 1 {
				m[5] = v[1]
			}
		case match[1] == "scale" && len(v) >= 1:
			m[0], m[3] = v[0], v[0]
			if len(v) > 1 {
				m[3] = v[1]
			}
		case match[1] == "rotate" && len(v) >= 1:
			sin, cos := math.Sincos(v[0] * math.Pi / 180)
			m = matrix{cos, sin, -sin, cos, 0, 0}
			if len(v) == 3 { // rotate around (cx, cy)
				m = matrix{1, 0, 0, 1, v[1], v[2]}.mul(m).mul(matrix{1, 0, 0, 1, -v[1], -v[2]})
			}
		}
		result = result.mul(m)
	}
	return result
}

var strokeWidthStyle = regexp.MustCompile(`stroke-width\s*:\s*([-+.\deE]+)`)

// state is what an element inherits from its parents.
type state struct {
	transform   matrix
	strokeWidth float64
	hidden      bool
}

// drawingBounds returns the bounds of everything visible in the SVG, strokes included.
// Invisible elements (opacity 0, such as the searchable <text> copies kicad-cli adds next
// to the stroked text) are skipped.
func drawingBounds(svg []byte) (box, error) {
	bounds := emptyBox()
	stack := []state{{transform: identity}}
	decoder := xml.NewDecoder(bytes.NewReader(svg))
	decoder.Strict = false
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return bounds, nil
		}
		if err != nil {
			return bounds, err
		}
		switch element := token.(type) {
		case xml.StartElement:
			current := stack[len(stack)-1]
			attrs := map[string]string{}
			for _, attr := range element.Attr {
				attrs[attr.Name.Local] = attr.Value
			}
			if transform, ok := attrs["transform"]; ok {
				current.transform = current.transform.mul(parseTransform(transform))
			}
			if match := strokeWidthStyle.FindStringSubmatch(attrs["style"]); match != nil {
				current.strokeWidth, _ = strconv.ParseFloat(match[1], 64)
			}
			if width, ok := attrs["stroke-width"]; ok {
				current.strokeWidth, _ = strconv.ParseFloat(width, 64)
			}
			if attrs["opacity"] == "0" || attrs["visibility"] == "hidden" || attrs["display"] == "none" {
				current.hidden = true
			}
			stack = append(stack, current)
			if !current.hidden {
				addShape(&bounds, element.Name.Local, attrs, current)
			}
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		}
	}
}

func addShape(bounds *box, name string, attrs map[string]string, s state) {
	pad := s.strokeWidth * s.transform.scale() / 2
	point := func(x, y float64) {
		tx, ty := s.transform.apply(x, y)
		bounds.add(tx, ty, pad)
	}
	number := func(key string) float64 {
		value, _ := strconv.ParseFloat(strings.TrimSpace(attrs[key]), 64)
		return value
	}
	switch name {
	case "path":
		pathPoints(attrs["d"], point)
	case "rect":
		x, y, w, h := number("x"), number("y"), number("width"), number("height")
		point(x, y)
		point(x+w, y)
		point(x, y+h)
		point(x+w, y+h)
	case "circle", "ellipse":
		cx, cy := number("cx"), number("cy")
		rx, ry := number("r"), number("r")
		if name == "ellipse" {
			rx, ry = number("rx"), number("ry")
		}
		for i := 0; i < 32; i++ {
			sin, cos := math.Sincos(float64(i) * math.Pi / 16)
			point(cx+rx*cos, cy+ry*sin)
		}
	case "line":
		point(number("x1"), number("y1"))
		point(number("x2"), number("y2"))
	case "polyline", "polygon":
		values := parseNumbers(attrs["points"])
		for i := 0; i+1 < len(values); i += 2 {
			point(values[i], values[i+1])
		}
	}
}

var pathTokenRe = regexp.MustCompile(`[MmLlHhVvCcSsQqTtAaZz]|[-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]?\d+)?`)

// pathPoints calls point for the end points of every segment of a path and for the
// extremes of curves (arcs sampled along their sweep; Bézier curves by control points).
func pathPoints(d string, point func(x, y float64)) {
	tokens := pathTokenRe.FindAllString(d, -1)
	var x, y, startX, startY float64
	command := byte('M')
	i := 0
	next := func() (float64, bool) {
		if i >= len(tokens) {
			return 0, false
		}
		value, err := strconv.ParseFloat(tokens[i], 64)
		if err != nil {
			return 0, false
		}
		i++
		return value, true
	}
	args := func(n int) ([]float64, bool) {
		values := make([]float64, n)
		for k := range values {
			value, ok := next()
			if !ok {
				return nil, false
			}
			values[k] = value
		}
		return values, true
	}
	for i < len(tokens) {
		if c := tokens[i][0]; strings.ContainsRune("MmLlHhVvCcSsQqTtAaZz", rune(c)) {
			command = c
			i++
			if command == 'Z' || command == 'z' {
				x, y = startX, startY
				continue
			}
		}
		relative := command >= 'a'
		offset := func(dx, dy float64) (float64, float64) {
			if relative {
				return x + dx, y + dy
			}
			return dx, dy
		}
		switch command | 0x20 { // lower case
		case 'm', 'l', 't':
			v, ok := args(2)
			if !ok {
				return
			}
			x, y = offset(v[0], v[1])
			if command|0x20 == 'm' {
				startX, startY = x, y
				if relative {
					command = 'l'
				} else {
					command = 'L'
				}
			}
		case 'h':
			v, ok := args(1)
			if !ok {
				return
			}
			if relative {
				x += v[0]
			} else {
				x = v[0]
			}
		case 'v':
			v, ok := args(1)
			if !ok {
				return
			}
			if relative {
				y += v[0]
			} else {
				y = v[0]
			}
		case 'c', 's', 'q':
			n := map[byte]int{'c': 6, 's': 4, 'q': 4}[command|0x20]
			v, ok := args(n)
			if !ok {
				return
			}
			for k := 0; k+2 < n; k += 2 { // control points bound the curve
				point(offset(v[k], v[k+1]))
			}
			x, y = offset(v[n-2], v[n-1])
		case 'a':
			v, ok := args(7)
			if !ok {
				return
			}
			endX, endY := offset(v[5], v[6])
			arcPoints(x, y, v[0], v[1], v[2], v[3] != 0, v[4] != 0, endX, endY, point)
			x, y = endX, endY
		default:
			return
		}
		point(x, y)
	}
}

// arcPoints samples an SVG elliptical arc from (x1, y1) to (x2, y2), using the
// endpoint-to-center conversion of the SVG spec (F.6.5).
func arcPoints(x1, y1, rx, ry, angle float64, largeArc, sweep bool, x2, y2 float64, point func(x, y float64)) {
	rx, ry = math.Abs(rx), math.Abs(ry)
	if rx == 0 || ry == 0 {
		return // a straight line; the end point is added by the caller
	}
	sinPhi, cosPhi := math.Sincos(angle * math.Pi / 180)
	dx, dy := (x1-x2)/2, (y1-y2)/2
	x1p := cosPhi*dx + sinPhi*dy
	y1p := -sinPhi*dx + cosPhi*dy
	if lambda := x1p*x1p/(rx*rx) + y1p*y1p/(ry*ry); lambda > 1 {
		rx, ry = rx*math.Sqrt(lambda), ry*math.Sqrt(lambda)
	}
	num := rx*rx*ry*ry - rx*rx*y1p*y1p - ry*ry*x1p*x1p
	den := rx*rx*y1p*y1p + ry*ry*x1p*x1p
	factor := 0.0
	if den != 0 && num > 0 {
		factor = math.Sqrt(num / den)
	}
	if largeArc == sweep {
		factor = -factor
	}
	cxp, cyp := factor*rx*y1p/ry, -factor*ry*x1p/rx
	cx := cosPhi*cxp - sinPhi*cyp + (x1+x2)/2
	cy := sinPhi*cxp + cosPhi*cyp + (y1+y2)/2

	theta1 := math.Atan2((y1p-cyp)/ry, (x1p-cxp)/rx)
	theta2 := math.Atan2((-y1p-cyp)/ry, (-x1p-cxp)/rx)
	delta := theta2 - theta1
	if sweep && delta < 0 {
		delta += 2 * math.Pi
	} else if !sweep && delta > 0 {
		delta -= 2 * math.Pi
	}
	const steps = 64
	for k := 0; k <= steps; k++ {
		sin, cos := math.Sincos(theta1 + delta*float64(k)/steps)
		point(cx+rx*cos*cosPhi-ry*sin*sinPhi, cy+rx*cos*sinPhi+ry*sin*cosPhi)
	}
}
