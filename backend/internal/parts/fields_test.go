package parts

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func names(fields Fields) []string {
	out := make([]string, len(fields))
	for i, field := range fields {
		out[i] = field.Name
	}
	return out
}

func fullInput() FieldInput {
	return FieldInput{
		Value:              "10k",
		Footprint:          "lib:R_0603",
		Datasheet:          "https://kidra/api/files/a/b/ds.pdf",
		DatasheetURL:       "https://vendor/ds.pdf",
		Description:        "Resistor",
		Tags:               []string{"smd", "automotive", "smd"},
		Manufacturer:       "Yageo",
		ManufacturerNumber: "RC0603",
		Status:             "Active",
		Ratings:            []KeyValue{{"Tolerance", "1%"}, {"Power", "0.1W"}},
		Distributors:       []DistributorNumber{{"Mouser", "603-RC"}, {"Digikey", "311-RC"}},
	}
}

// UT: fixed field order, sorted ratings and distributors.
func TestBuildFieldsOrder(t *testing.T) {
	got := names(BuildFields(fullInput()))
	want := []string{"Value", "Footprint", "Datasheet", "Description", "ki_keywords", "Manufacturer",
		"Manufacturer Number", "Status", "Power", "Tolerance", "Digikey Number", "Mouser Number", "Datasheet URL"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestBuildFieldsVisibilityAndKeywords(t *testing.T) {
	fields := BuildFields(fullInput())
	for _, field := range fields {
		if field.Visible != (field.Name == "Value") {
			t.Errorf("%s visible = %v", field.Name, field.Visible)
		}
	}
	keywords, _ := fields.Get("ki_keywords")
	if keywords.Value != "automotive smd" {
		t.Errorf("keywords = %q", keywords.Value)
	}
}

func TestKeywordsNoTrailingSpace(t *testing.T) {
	if got := Keywords([]string{"b", " ", "a "}); got != "a b" {
		t.Errorf("keywords = %q", got)
	}
	if got := Keywords(nil); got != "" {
		t.Errorf("empty keywords = %q", got)
	}
}

func TestBuildFieldsOmitsEmptyOptional(t *testing.T) {
	got := names(BuildFields(FieldInput{Value: "x"}))
	want := []string{"Value", "Manufacturer Number", "Status"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
}

func TestBuildFieldsCollisions(t *testing.T) {
	in := FieldInput{
		Value:        "x",
		Ratings:      []KeyValue{{"status", "hot"}, {"Reference", "r"}, {"Mouser Number", "q"}, {"Plain", "1"}},
		Distributors: []DistributorNumber{{"Mouser", "603"}, {"Datasheet", "9"}, {"", "1"}},
	}
	got := names(BuildFields(in))
	want := []string{"Value", "Manufacturer Number", "Status", "Mouser Number", "Plain", "Reference (rating)", "status (rating)",
		"Datasheet Number", "Mouser Number (distributor)"}
	// ratings sort by key: Mouser Number, Plain, Reference, status
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
}

func TestBuildFieldsDropsRepeatedCollision(t *testing.T) {
	in := FieldInput{Ratings: []KeyValue{{"Status", "a"}, {"Status (rating)", "b"}, {"Status", "c"}}}
	got := names(BuildFields(in))
	want := []string{"Value", "Manufacturer Number", "Status", "Status (rating)", "Status (rating) (rating)"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("fields = %v, want %v", got, want)
	}
}

func TestBuildFieldsStableAndInputUntouched(t *testing.T) {
	in := fullInput()
	first, _ := json.Marshal(BuildFields(in))
	in.Ratings[0], in.Ratings[1] = in.Ratings[1], in.Ratings[0]
	in.Distributors[0], in.Distributors[1] = in.Distributors[1], in.Distributors[0]
	second, _ := json.Marshal(BuildFields(in))
	if string(first) != string(second) {
		t.Errorf("output depends on input order:\n%s\n%s", first, second)
	}
	if in.Ratings[0].Key != "Power" {
		t.Error("input ratings were sorted in place")
	}
}

func TestFieldsJSONKeepsOrder(t *testing.T) {
	data, err := json.Marshal(BuildFields(fullInput()))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	if !strings.HasPrefix(text, `[{"name":"Value","value":"10k","visible":true},{"name":"Footprint"`) {
		t.Errorf("json = %s", text)
	}
	last := -1
	for _, name := range []string{"Value", "Footprint", "Datasheet", "Description", "Status", "Power", "Tolerance", "Mouser Number", "Datasheet URL"} {
		index := strings.Index(text, `"name":"`+name+`"`)
		if index <= last {
			t.Errorf("%s out of order in %s", name, text)
		}
		last = index
	}
}
