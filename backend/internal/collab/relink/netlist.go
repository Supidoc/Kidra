package relink

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"kidra/internal/kicad/cli"
)

// NetlistRunner exports a schematic's netlist in KiCad's XML format.
type NetlistRunner interface {
	Netlist(ctx context.Context, schematic string) ([]byte, error)
}

// KiCadCLI runs `kicad-cli sch export netlist --format kicadxml`.
type KiCadCLI struct {
	Path string
}

// NewKiCadCLI finds kicad-cli (KIDRA_KICAD_CLI or PATH).
func NewKiCadCLI() (*KiCadCLI, error) {
	path, _, err := cli.Lookup()
	if err != nil {
		return nil, fmt.Errorf("kicad-cli not found (set KIDRA_KICAD_CLI or add it to PATH): %w", err)
	}
	return &KiCadCLI{Path: path}, nil
}

const netlistTimeout = 2 * time.Minute

// Netlist exports the netlist of the schematic; a schematic KiCad can't load is an error.
func (k *KiCadCLI) Netlist(ctx context.Context, schematic string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, netlistTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "kidra-netlist-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "netlist.xml")
	cmd := exec.CommandContext(ctx, k.Path, "sch", "export", "netlist", "--format", "kicadxml", "--output", out, schematic)
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("kicad-cli could not load %s: %v: %s", filepath.Base(schematic), err, strings.TrimSpace(output.String()))
	}
	return os.ReadFile(out)
}

// xmlNode is a generic XML element.
type xmlNode struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []xmlNode  `xml:",any"`
	Text    string     `xml:",chardata"`
}

func (n xmlNode) attr(name string) string {
	for _, attr := range n.Attrs {
		if attr.Name.Local == name {
			return attr.Value
		}
	}
	return ""
}

func (n xmlNode) child(name string) *xmlNode {
	for i := range n.Nodes {
		if n.Nodes[i].XMLName.Local == name {
			return &n.Nodes[i]
		}
	}
	return nil
}

// canonical writes an element with sorted attributes and trimmed text, leaving out the
// elements drop rejects.
func canonical(n xmlNode, drop func(xmlNode) bool, builder *strings.Builder) {
	builder.WriteString("<" + n.XMLName.Local)
	attrs := append([]xml.Attr(nil), n.Attrs...)
	sort.Slice(attrs, func(i, j int) bool { return attrs[i].Name.Local < attrs[j].Name.Local })
	for _, attr := range attrs {
		fmt.Fprintf(builder, " %s=%q", attr.Name.Local, attr.Value)
	}
	builder.WriteString(">")
	builder.WriteString(strings.TrimSpace(n.Text))
	for _, child := range n.Nodes {
		if !drop(child) {
			canonical(child, drop, builder)
		}
	}
	builder.WriteString("</" + n.XMLName.Local + ">")
}

// netlistView is what must stay equal across a relink: each component without its
// libsource and footprint, and each net with its sorted nodes.
type netlistView struct {
	components map[string]string // ref -> canonical text
	nets       map[string]string // net name -> canonical text
}

func viewNetlist(data []byte) (netlistView, error) {
	var root xmlNode
	if err := xml.Unmarshal(data, &root); err != nil {
		return netlistView{}, fmt.Errorf("reading netlist: %w", err)
	}
	view := netlistView{components: map[string]string{}, nets: map[string]string{}}
	dropComp := func(n xmlNode) bool {
		switch n.XMLName.Local {
		case "libsource", "footprint":
			return true
		case "field":
			return n.attr("name") == "Footprint"
		}
		return false
	}
	if components := root.child("components"); components != nil {
		for _, comp := range components.Nodes {
			ref := comp.attr("ref")
			var builder strings.Builder
			canonical(comp, dropComp, &builder)
			if _, dup := view.components[ref]; dup {
				return netlistView{}, fmt.Errorf("netlist lists component %s twice", ref)
			}
			view.components[ref] = builder.String()
		}
	}
	if nets := root.child("nets"); nets != nil {
		for _, net := range nets.Nodes {
			var nodes []string
			for _, node := range net.Nodes {
				var builder strings.Builder
				canonical(node, func(xmlNode) bool { return false }, &builder)
				nodes = append(nodes, builder.String())
			}
			sort.Strings(nodes)
			name := net.attr("name")
			view.nets[name] += strings.Join(nodes, "") // the code attribute is a number KiCad assigns
		}
	}
	return view, nil
}

// CompareNetlists checks that two kicadxml netlists describe the same circuit: the same
// components (reference, value, fields, units, …) and the same nets. Each component's
// libsource and footprint (including the Footprint field) may differ; design data,
// libparts and libraries are not compared.
func CompareNetlists(before, after []byte) error {
	old, err := viewNetlist(before)
	if err != nil {
		return err
	}
	updated, err := viewNetlist(after)
	if err != nil {
		return err
	}
	var problems []string
	diff := func(what string, a, b map[string]string) {
		for _, key := range sortedKeys(a) {
			other, ok := b[key]
			switch {
			case !ok:
				problems = append(problems, fmt.Sprintf("%s %s is missing after the relink", what, key))
			case other != a[key]:
				problems = append(problems, fmt.Sprintf("%s %s changed", what, key))
			}
		}
		for _, key := range sortedKeys(b) {
			if _, ok := a[key]; !ok {
				problems = append(problems, fmt.Sprintf("%s %s is new after the relink", what, key))
			}
		}
	}
	diff("component", old.components, updated.components)
	diff("net", old.nets, updated.nets)
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrCircuitChanged, strings.Join(problems, "; "))
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
