package text

import (
	"strconv"
	"strings"
)

// IsDigitByte reports whether c is an ASCII decimal digit, 0 to 9.
func IsDigitByte(c byte) bool {
	return c >= '0' && c <= '9'
}

// Digits reads value as Dispatch reads each whole number a setting holds: decimal ASCII digits
// alone, so a sign, a point, an exponent, a base prefix, a space or another script's digits is
// refused, and leading zeros are read. It answers false for any other value and for a number no
// int64 holds. The caller trims the value, decides what empty means and holds the number to its
// own bounds.
func Digits(value string) (int64, bool) {
	if value == "" || strings.TrimLeft(value, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(value, 10, 64)
	return n, err == nil
}
