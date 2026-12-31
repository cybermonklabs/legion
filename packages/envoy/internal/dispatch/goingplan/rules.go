package goingplan

import (
	"strconv"
	"strings"
)

func hasText(text string) bool {
	return strings.TrimSpace(text) != ""
}

func issueRef(text string) (int, bool) {
	digits, prefixed := strings.CutPrefix(text, "$")
	if !prefixed || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	index, err := strconv.Atoi(digits)
	if err != nil {
		return -1, true
	}
	return index, true
}
