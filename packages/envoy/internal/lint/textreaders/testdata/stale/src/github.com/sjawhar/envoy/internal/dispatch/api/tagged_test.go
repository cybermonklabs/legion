//go:build multiprocess

package api

import (
	"strings"
	"testing"
)

// A file a linux tag set compiles (multiprocess) but this pass's build leaves out is judged in that
// set, with the type checker, and not here: neither its read nor its entry is reported here.
func TestATaggedFile(t *testing.T) {
	var logs strings.Builder
	_ = strings.Contains(logs.String(), `msg="dispatch: starting"`)
}
