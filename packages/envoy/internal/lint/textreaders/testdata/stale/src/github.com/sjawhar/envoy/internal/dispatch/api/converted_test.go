package api

import (
	"strings"
	"testing"
)

// One of the file's entries admits its read; another's read was converted; a third counts two
// reads of a text the file reads once.
func TestAConvertedRead(t *testing.T) {
	var logs strings.Builder
	_ = strings.Contains(logs.String(), `msg="dispatch: open database; retrying"`)
	_ = strings.Contains(logs.String(), "dispatch: listening")
	_ = strings.Contains(logs.String(), `msg="dispatch: starting"`)
}
