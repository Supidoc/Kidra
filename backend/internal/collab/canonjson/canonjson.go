// Package canonjson writes canonical JSON (the subset of RFC 8785 that Kidra's data form
// needs): object keys sorted by their UTF-16 code units, no whitespace, strings with the
// minimal JSON escaping, numbers in ECMAScript's shortest form. partfile uses its string
// and number writers too, so part.json and the hashes agree on how a value is spelt.
package canonjson

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// ErrUnsupported is returned for values Encode can't write (NaN, ±Inf, other Go types).
var ErrUnsupported = errors.New("canonjson: unsupported value")

// Encode writes v as canonical JSON. v is built from nil, bool, string, float64, int,
// []any and map[string]any.
func Encode(v any) ([]byte, error) {
	var out strings.Builder
	if err := encode(&out, v); err != nil {
		return nil, err
	}
	return []byte(out.String()), nil
}

func encode(out *strings.Builder, v any) error {
	switch value := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(value))
	case string:
		out.WriteString(String(value))
	case int:
		out.WriteString(strconv.Itoa(value))
	case float64:
		number, err := Number(value)
		if err != nil {
			return err
		}
		out.WriteString(number)
	case []any:
		out.WriteByte('[')
		for i, item := range value {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := encode(out, item); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, compareUTF16)
		out.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			out.WriteString(String(key))
			out.WriteByte(':')
			if err := encode(out, value[key]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	default:
		return fmt.Errorf("%w: %T", ErrUnsupported, v)
	}
	return nil
}

// compareUTF16 orders strings by their UTF-16 code units, as RFC 8785 sorts keys.
func compareUTF16(a, b string) int {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
}

// String returns s as a JSON string: `"` and `\` escaped, \b \f \n \r \t as short
// escapes, other control characters below U+0020 as \u00xx, everything else as is.
func String(s string) string {
	var out strings.Builder
	out.Grow(len(s) + 2)
	out.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			out.WriteString(`\"`)
		case '\\':
			out.WriteString(`\\`)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&out, `\u%04x`, r)
			} else {
				out.WriteRune(r)
			}
		}
	}
	out.WriteByte('"')
	return out.String()
}

// Number returns f as ECMAScript's Number.prototype.toString writes it (RFC 8785 §3.2.2.3):
// the shortest digits that round-trip, plain notation for exponents from -7 to 20,
// exponent notation (1e+21, 1.5e-7) outside, and 0 for -0.
func Number(f float64) (string, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "", fmt.Errorf("%w: %v", ErrUnsupported, f)
	}
	if f == 0 {
		return "0", nil
	}
	sign := ""
	if f < 0 {
		sign, f = "-", -f
	}
	// Shortest round-trip digits: "d.ddde±x".
	formatted := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exponentText, _ := strings.Cut(formatted, "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	exponent, err := strconv.Atoi(exponentText)
	if err != nil {
		return "", err
	}
	k := len(digits)
	n := exponent + 1 // position of the decimal point relative to the digits
	switch {
	case k <= n && n <= 21:
		return sign + digits + strings.Repeat("0", n-k), nil
	case 0 < n && n <= 21:
		return sign + digits[:n] + "." + digits[n:], nil
	case -6 < n && n <= 0:
		return sign + "0." + strings.Repeat("0", -n) + digits, nil
	}
	exponentSign := "+"
	if n-1 < 0 {
		exponentSign = "-"
	}
	result := digits[:1]
	if k > 1 {
		result += "." + digits[1:]
	}
	return sign + result + "e" + exponentSign + strconv.Itoa(abs(n-1)), nil
}

func abs(i int) int {
	if i < 0 {
		return -i
	}
	return i
}
