// Package lonecr keeps the scalar display policy shared by Dispatch and the listener independent
// of either product's state and protocols.
package lonecr

import "strings"

const (
	LoneCRWords     = "a value that holds a lone carriage return"
	LoneCRPathWords = "a path that holds a lone carriage return"
)

func At(value string, index int) bool {
	if index < 0 || index >= len(value) {
		return false
	}
	return value[index] == '\r' && (index+1 == len(value) || value[index+1] != '\n')
}

func HoldsALoneCR(value string) bool {
	return firstLoneCR(value) >= 0
}

func Diagnostic(value string) string {
	if HoldsALoneCR(value) {
		return LoneCRWords
	}
	return value
}

func LoneCRLineFeeds(value string) string {
	first := firstLoneCR(value)
	if first < 0 {
		return value
	}
	var written strings.Builder
	written.Grow(len(value))
	from := 0
	for at := first; ; {
		written.WriteString(value[from:at])
		written.WriteByte('\n')
		from = at + 1
		next := firstLoneCR(value[from:])
		if next < 0 {
			written.WriteString(value[from:])
			return written.String()
		}
		at = from + next
	}
}

func firstLoneCR(value string) int {
	for from := 0; ; {
		index := strings.IndexByte(value[from:], '\r')
		if index < 0 {
			return -1
		}
		at := from + index
		if At(value, at) {
			return at
		}
		from = at + 1
	}
}
