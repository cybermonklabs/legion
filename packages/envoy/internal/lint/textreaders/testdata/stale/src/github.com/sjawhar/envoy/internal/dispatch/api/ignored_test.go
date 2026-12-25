//go:build odatrace

package api

import (
	"strings"
	"testing"
)

// A file no linux tag set compiles (odatrace, which only a build against a patched dependency sets)
// is read here by its syntax: its read the census admits is not reported, the read it does not is,
// in either mode, and its entry that admits nothing is reported in the stale mode.
func TestAnIgnoredFile(t *testing.T) {
	var logs strings.Builder
	_ = strings.Contains(logs.String(), `msg="dispatch: listening"`)
	_ = strings.Contains(logs.String(), `msg="dispatch: starting"`)
}
