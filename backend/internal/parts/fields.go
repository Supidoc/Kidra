package parts

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// Names of the fixed fields, in the order the builder emits them.
const (
	FieldValue              = "Value"
	FieldFootprint          = "Footprint"
	FieldDatasheet          = "Datasheet"
	FieldDescription        = "Description"
	FieldKeywords           = "ki_keywords"
	FieldManufacturer       = "Manufacturer"
	FieldManufacturerNumber = "Manufacturer Number"
	FieldStatus             = "Status"
	FieldDatasheetURL       = "Datasheet URL"
)

// reservedFieldNames are names KiCad or Kidra use that a rating or distributor field must
// not take, besides the fixed fields above.
var reservedFieldNames = []string{
	"Reference", FieldValue, FieldFootprint, FieldDatasheet, FieldDescription, FieldKeywords,
	"ki_description", "ki_fp_filters", "Kidra ID", FieldManufacturer, FieldManufacturerNumber,
	FieldStatus, FieldDatasheetURL,
}

// KeyValue is one rating.
type KeyValue struct {
	Key   string
	Value string
}

// DistributorNumber is one distributor part.
type DistributorNumber struct {
	Name   string
	Number string
}

// FieldInput is the part data the field builder needs; it has no PocketBase types.
// Value is the formatted value text. The caller decides Footprint and Datasheet, which
// differ between the HTTP API and a project.
type FieldInput struct {
	Value              string
	Footprint          string
	Datasheet          string
	DatasheetURL       string
	Description        string
	Tags               []string
	Manufacturer       string
	ManufacturerNumber string
	Status             string
	Ratings            []KeyValue
	Distributors       []DistributorNumber
}

// Field is one KiCad symbol field.
type Field struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	Visible bool   `json:"visible"`
}

// Fields is an ordered field list. It encodes as a JSON array, so the order survives
// (Go sorts the keys of a map).
type Fields []Field

// MarshalJSON writes the fields as an array, in order.
func (fields Fields) MarshalJSON() ([]byte, error) {
	return json.Marshal([]Field(fields))
}

// Get returns the field with the given name (exact match).
func (fields Fields) Get(name string) (Field, bool) {
	for _, field := range fields {
		if field.Name == name {
			return field, true
		}
	}
	return Field{}, false
}

// Keywords returns the tags sorted, without empty entries or duplicates, joined by a
// single space (KiCad's ki_keywords format).
func Keywords(tags []string) string {
	cleaned := make([]string, 0, len(tags))
	for _, tag := range tags {
		if tag = strings.TrimSpace(tag); tag != "" {
			cleaned = append(cleaned, tag)
		}
	}
	slices.Sort(cleaned)
	return strings.Join(slices.Compact(cleaned), " ")
}

// BuildFields derives the ordered KiCad fields of a part. Order: Value, Footprint,
// Datasheet, Description, ki_keywords, Manufacturer, Manufacturer Number, Status, ratings
// by key, "<distributor> Number" by distributor name, Datasheet URL. Only Value is
// visible. Footprint, Datasheet, Description, ki_keywords, Manufacturer and Datasheet URL
// are left out when empty. A rating or distributor field whose name equals a reserved or
// already generated name (case-insensitive, as KiCad compares) gets the suffix
// " (rating)" or " (distributor)"; if that is taken too, the field is dropped.
func BuildFields(in FieldInput) Fields {
	taken := make(map[string]bool)
	for _, name := range reservedFieldNames {
		taken[strings.ToLower(name)] = true
	}
	fields := Fields{{Name: FieldValue, Value: in.Value, Visible: true}}
	add := func(name, value string, optional bool) {
		if optional && value == "" {
			return
		}
		fields = append(fields, Field{Name: name, Value: value})
	}
	add(FieldFootprint, in.Footprint, true)
	add(FieldDatasheet, in.Datasheet, true)
	add(FieldDescription, in.Description, true)
	keywords := Keywords(in.Tags)
	add(FieldKeywords, keywords, true)
	add(FieldManufacturer, in.Manufacturer, true)
	add(FieldManufacturerNumber, in.ManufacturerNumber, false)
	add(FieldStatus, in.Status, false)

	addUnique := func(name, suffix, value string) {
		if name == "" {
			return
		}
		if taken[strings.ToLower(name)] {
			name += suffix
			if taken[strings.ToLower(name)] {
				return
			}
		}
		taken[strings.ToLower(name)] = true
		fields = append(fields, Field{Name: name, Value: value})
	}
	ratings := slices.Clone(in.Ratings)
	slices.SortStableFunc(ratings, func(a, b KeyValue) int {
		if c := strings.Compare(a.Key, b.Key); c != 0 {
			return c
		}
		return strings.Compare(a.Value, b.Value)
	})
	for _, rating := range ratings {
		addUnique(rating.Key, " (rating)", rating.Value)
	}
	distributors := slices.Clone(in.Distributors)
	slices.SortStableFunc(distributors, func(a, b DistributorNumber) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Number, b.Number)
	})
	for _, distributor := range distributors {
		if distributor.Name == "" {
			continue
		}
		addUnique(distributor.Name+" Number", " (distributor)", distributor.Number)
	}
	add(FieldDatasheetURL, in.DatasheetURL, true)
	return fields
}

// PartFieldExpand are the relations FieldInputFromRecord reads; expand them first.
var PartFieldExpand = []string{"tags", "ratings", "manufacturer", "distributorParts", "distributorParts.distributor", "datasheet"}

// FieldInputFromRecord reads the field input from a part record whose PartFieldExpand
// relations are expanded; missing relations are skipped. footprint and datasheet are the
// caller's Footprint and Datasheet values.
func FieldInputFromRecord(partRecord *core.Record, app core.App, footprint, datasheet string) FieldInput {
	in := FieldInput{
		Value:              RecordValue(partRecord, app),
		Footprint:          footprint,
		Datasheet:          datasheet,
		Description:        partRecord.GetString("description"),
		ManufacturerNumber: partRecord.GetString("manufacturerNumber"),
		Status:             partRecord.GetString("status"),
	}
	if manufacturer := partRecord.ExpandedOne("manufacturer"); manufacturer != nil {
		in.Manufacturer = manufacturer.GetString("name")
	}
	if attachment := partRecord.ExpandedOne("datasheet"); attachment != nil {
		in.DatasheetURL = attachment.GetString("url")
	}
	for _, tag := range partRecord.ExpandedAll("tags") {
		in.Tags = append(in.Tags, tag.GetString("name"))
	}
	for _, rating := range partRecord.ExpandedAll("ratings") {
		in.Ratings = append(in.Ratings, KeyValue{Key: rating.GetString("key"), Value: rating.GetString("value")})
	}
	for _, distributorPart := range partRecord.ExpandedAll("distributorParts") {
		if distributor := distributorPart.ExpandedOne("distributor"); distributor != nil {
			in.Distributors = append(in.Distributors, DistributorNumber{
				Name:   distributor.GetString("name"),
				Number: distributorPart.GetString("distributorNumber"),
			})
		}
	}
	return in
}
