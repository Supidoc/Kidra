package canonjson

import (
	"math"
	"testing"
)

func TestNumber(t *testing.T) {
	cases := map[float64]string{
		0:                       "0",
		math.Copysign(0, -1):    "0",
		1:                       "1",
		-1:                      "-1",
		10000:                   "10000",
		0.1:                     "0.1",
		1.5e-7:                  "1.5e-7",
		1e-7:                    "1e-7",
		0.000001:                "0.000001",
		1e20:                    "100000000000000000000",
		1e21:                    "1e+21",
		1.5e300:                 "1.5e+300",
		123.456:                 "123.456",
		4700:                    "4700",
		0.30000000000000004:     "0.30000000000000004",
		5e-324:                  "5e-324",
		1.7976931348623157e308:  "1.7976931348623157e+308",
		-1.25e-10:               "-1.25e-10",
		333333333.3333333:       "333333333.3333333",
		9007199254740992:        "9007199254740992",
		295147905179352830000.0: "295147905179352830000",
	}
	// Cases from the review, checked against ECMAScript's Number.prototype.toString.
	for in, want := range map[float64]string{
		123456789012345680000:  "123456789012345680000",
		1e23:                   "1e+23",
		2e-7:                   "2e-7",
		-1e-7:                  "-1e-7",
		0.00001:                "0.00001",
		0.000001234:            "0.000001234",
		1.23e-18:               "1.23e-18",
		1e-323:                 "1e-323",
		1.2345678901234568e+22: "1.2345678901234568e+22",
	} {
		cases[in] = want
	}
	for in, want := range cases {
		got, err := Number(in)
		if err != nil || got != want {
			t.Errorf("Number(%v) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := Number(bad); err == nil {
			t.Errorf("Number(%v): want an error", bad)
		}
	}
}

func TestString(t *testing.T) {
	cases := map[string]string{
		"plain":      `"plain"`,
		`a"b\c`:      `"a\"b\\c"`,
		"\n\t\r\b\f": `"\n\t\r\b\f"`,
		"\x01\x1f":   `"\u0001\u001f"`,
		"<&> €  ":    "\"<&> €  \"",
	}
	// From the review: DEL and C1 controls are not escaped (RFC 8785), invalid UTF-8
	// becomes U+FFFD, astral characters stay as they are.
	cases["\x7f\u0080"] = "\"\x7f\u0080\""
	cases["a\xffb"] = "\"a\uFFFDb\""
	cases["\U0001F600"] = "\"\U0001F600\""
	for in, want := range cases {
		if got := String(in); got != want {
			t.Errorf("String(%q) = %s; want %s", in, got, want)
		}
	}
}

func TestEncodeSortsKeysByUTF16(t *testing.T) {
	// U+FF61 sorts after U+1F600 in code points, before it in UTF-16 code units
	// (the emoji's high surrogate is 0xD83D).
	got, err := Encode(map[string]any{
		"\U0001F600": 1, "｡": 2, "b": []any{true, nil, "x"}, "a": map[string]any{"z": 0.5, "y": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":{"y":"","z":0.5},"b":[true,null,"x"],"` + "\U0001F600" + `":1,"` + "｡" + `":2}`
	if string(got) != want {
		t.Errorf("Encode = %s\nwant      %s", got, want)
	}
	if _, err := Encode(map[string]any{"x": struct{}{}}); err == nil {
		t.Error("unsupported type: want an error")
	}
}
