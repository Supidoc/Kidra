package partfile

import "strings"

// IsWindowsReservedName reports whether a file name is one Windows reserves for a device:
// CON, PRN, AUX, NUL, COM1–COM9 or LPT1–LPT9, in any case, with or without an extension
// ("con.json" too) and with trailing spaces before the extension.
func IsWindowsReservedName(name string) bool {
	stem, _, _ := strings.Cut(name, ".")
	upper := strings.ToUpper(strings.TrimRight(stem, " "))
	switch upper {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(upper) == 4 && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")) {
		return upper[3] >= '1' && upper[3] <= '9'
	}
	return false
}
