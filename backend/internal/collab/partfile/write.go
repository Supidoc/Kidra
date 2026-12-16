package partfile

import (
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"

	"kidra/internal/collab/canonjson"
)

// Marshal writes part.json by the writing rules: UTF-8 in NFC, LF line endings (also inside strings: CRLF
// and CR become LF), 2-space
// indentation, keys in the schema's order, one key per line except inside files[] and
// kicad.fields[] entries (one line each), lists of strings one item per line, sorted
// lists (SortLists), a trailing newline. Strings use canonical JSON escaping and the
// number uses ECMAScript's shortest form, so reading and writing a written file gives
// the same bytes. Marshal doesn't change p.
func Marshal(p Part) ([]byte, error) {
	p = normalisedCopy(p)
	SortLists(&p)

	w := &writer{}
	w.open("{")
	w.key("format", strconv.Itoa(p.Format))
	w.key("id", str(p.ID))
	w.key("symbolName", str(p.SymbolName))
	w.key("origin", str(p.Origin))
	w.stringList("aliases", p.Aliases)

	k := p.Kidra
	w.openKey("kidra", "{")
	w.key("category", str(k.Category))
	w.key("designator", str(k.Designator))
	w.key("description", str(k.Description))
	w.stringList("tags", k.Tags)
	w.openKey("value", "{")
	if k.Value.Numeric {
		number, err := canonjson.Number(k.Value.SI)
		if err != nil {
			return nil, err
		}
		w.key("si", number)
		w.key("unit", str(k.Value.Unit))
	} else {
		w.key("raw", str(k.Value.Raw))
	}
	w.close("}")
	w.key("manufacturer", str(k.Manufacturer))
	w.key("mpn", str(k.MPN))
	w.key("status", str(k.Status))
	w.key("excludeFromBom", strconv.FormatBool(k.ExcludeFromBom))
	w.key("excludeFromBoard", strconv.FormatBool(k.ExcludeFromBoard))
	w.list("ratings", len(k.Ratings), func(i int) {
		w.open("{")
		w.key("key", str(k.Ratings[i].Key))
		w.key("value", str(k.Ratings[i].Value))
		w.close("}")
	})
	w.list("distributors", len(k.Distributors), func(i int) {
		w.open("{")
		w.key("name", str(k.Distributors[i].Name))
		w.key("number", str(k.Distributors[i].Number))
		w.close("}")
	})
	w.key("footprintName", str(k.FootprintName))
	w.close("}")

	w.list("files", len(p.Files), func(i int) { w.item(fileLine(p.Files[i])) })

	w.openKey("kicad", "{")
	w.list("fields", len(p.KiCad.Fields), func(i int) {
		field := p.KiCad.Fields[i]
		w.item(inline([]string{"name", str(field.Name), "value", str(field.Value), "visible", strconv.FormatBool(field.Visible)}))
	})
	w.close("}")

	w.openKey("hash", "{")
	w.key("data", str(p.Hash.Data))
	w.key("display", str(p.Hash.Display))
	w.close("}")
	w.close("}")
	return []byte(w.String()), nil
}

func fileLine(file File) string {
	pairs := []string{"role", str(file.Role)}
	add := func(key, value string) {
		if value != "" {
			pairs = append(pairs, key, str(value))
		}
	}
	add("source", file.Source)
	add("hash", file.Hash)
	add("ext", file.Ext)
	add("visibility", file.Visibility)
	if file.Redistributable != nil {
		pairs = append(pairs, "redistributable", strconv.FormatBool(*file.Redistributable))
	}
	add("sourceUrl", file.SourceURL)
	return inline(pairs)
}

// inline writes { "k": v, "k": v } from key, encoded value pairs.
func inline(pairs []string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, str(pairs[i])+": "+pairs[i+1])
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func str(s string) string { return canonjson.String(s) }

// writer builds the indented document. Each element is written on its own line; commas
// are added when the next sibling starts.
type writer struct {
	strings.Builder
	depth int
	// first is true right after an opening bracket, per depth.
	first []bool
}

func (w *writer) line(text string) {
	if len(w.first) > 0 {
		if !w.first[len(w.first)-1] {
			w.WriteString(",")
		}
		w.first[len(w.first)-1] = false
		w.WriteString("\n")
	}
	w.WriteString(strings.Repeat("  ", w.depth))
	w.WriteString(text)
}

func (w *writer) open(bracket string) {
	w.line(bracket)
	w.depth++
	w.first = append(w.first, true)
}

func (w *writer) openKey(key, bracket string) { w.open(str(key) + ": " + bracket) }

func (w *writer) close(bracket string) {
	w.depth--
	w.first = w.first[:len(w.first)-1]
	w.WriteString("\n" + strings.Repeat("  ", w.depth) + bracket)
	if w.depth == 0 {
		w.WriteString("\n")
	}
}

func (w *writer) key(key, encoded string) { w.line(str(key) + ": " + encoded) }

func (w *writer) item(encoded string) { w.line(encoded) }

// list writes "key": [ … ] with one element per line, or "key": [] when empty.
func (w *writer) list(key string, n int, element func(i int)) {
	if n == 0 {
		w.key(key, "[]")
		return
	}
	w.openKey(key, "[")
	for i := range n {
		element(i)
	}
	w.close("]")
}

func (w *writer) stringList(key string, values []string) {
	w.list(key, len(values), func(i int) { w.item(str(values[i])) })
}

// NormaliseText returns s in NFC with CRLF and lone CR turned into LF. Marshal writes
// every string this way and the data form normalises with it too, so both agree.
func NormaliseText(s string) string {
	if strings.Contains(s, "\r") {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	}
	return norm.NFC.String(s)
}

// normalisedCopy returns a deep copy of p with every string normalised (NormaliseText).
func normalisedCopy(p Part) Part {
	nfc := NormaliseText
	nfcAll := func(values []string) []string {
		out := slices.Clone(values)
		for i := range out {
			out[i] = nfc(out[i])
		}
		return out
	}
	p.ID, p.SymbolName, p.Origin = nfc(p.ID), nfc(p.SymbolName), nfc(p.Origin)
	p.Aliases = nfcAll(p.Aliases)
	k := &p.Kidra
	k.Category, k.Designator, k.Description = nfc(k.Category), nfc(k.Designator), nfc(k.Description)
	k.Tags = nfcAll(k.Tags)
	k.Value.Unit, k.Value.Raw = nfc(k.Value.Unit), nfc(k.Value.Raw)
	k.Manufacturer, k.MPN, k.Status, k.FootprintName = nfc(k.Manufacturer), nfc(k.MPN), nfc(k.Status), nfc(k.FootprintName)
	k.Ratings = slices.Clone(k.Ratings)
	for i := range k.Ratings {
		k.Ratings[i] = Rating{Key: nfc(k.Ratings[i].Key), Value: nfc(k.Ratings[i].Value)}
	}
	k.Distributors = slices.Clone(k.Distributors)
	for i := range k.Distributors {
		k.Distributors[i] = Distributor{Name: nfc(k.Distributors[i].Name), Number: nfc(k.Distributors[i].Number)}
	}
	p.Files = slices.Clone(p.Files)
	for i, file := range p.Files {
		p.Files[i] = File{Role: nfc(file.Role), Source: nfc(file.Source), Hash: nfc(file.Hash), Ext: nfc(file.Ext),
			Visibility: nfc(file.Visibility), Redistributable: file.Redistributable, SourceURL: nfc(file.SourceURL)}
	}
	p.KiCad.Fields = slices.Clone(p.KiCad.Fields)
	for i, field := range p.KiCad.Fields {
		p.KiCad.Fields[i] = Field{Name: nfc(field.Name), Value: nfc(field.Value), Visible: field.Visible}
	}
	p.Hash = Hashes{Data: nfc(p.Hash.Data), Display: nfc(p.Hash.Display)}
	return p
}
