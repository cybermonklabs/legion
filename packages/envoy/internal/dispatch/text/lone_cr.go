package text

import (
	"bytes"
	"strings"
)

func HoldsALoneCR(text string) bool {
	for from := 0; ; {
		index := strings.IndexByte(text[from:], '\r')
		if index < 0 {
			return false
		}
		if LoneCRAt(text, from+index) {
			return true
		}
		from += index + 1
	}
}

func LoneCRLineFeeds(text string) string {
	if !HoldsALoneCR(text) {
		return text
	}
	written := []byte(text)
	LoneCRsAsLineFeeds(written)
	return string(written)
}

func LoneCRsAsLineFeeds(source []byte) bool {
	wrote := false
	for from := 0; ; {
		index := bytes.IndexByte(source[from:], '\r')
		if index < 0 {
			return wrote
		}
		at := from + index
		if at+1 == len(source) || source[at+1] != '\n' {
			source[at] = '\n'
			wrote = true
		}
		from = at + 1
	}
}

func LoneCRAt(value string, index int) bool {
	return value[index] == '\r' && (index+1 == len(value) || value[index+1] != '\n')
}
