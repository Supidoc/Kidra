package partfile

import "strings"

// IsWindowsReservedName reports whether a file name is one Windows reserves for a device:
// CON, PRN, AUX, NUL, CONIN$, CONOUT$, COM1–COM9, LPT1–LPT9 and COM¹–COM³, LPT¹–LPT³
// (superscript digits), in any case, with or without an extension ("con.json" too) and
// with trailing spaces before the extension.
func IsWindowsReservedName(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	upper := strings.ToUpper(strings.TrimRight(stem, " "))
	switch upper {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	for _, prefix := range []string{"COM", "LPT"} {
		if digit, ok := strings.CutPrefix(upper, prefix); ok {
			switch digit {
			case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return true
			}
		}
	}
	return false
}
