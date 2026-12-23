package api // want `internal/dispatch/api/converted_test.go's entry "msg=\\"dispatch: listening\\"" of textreaders.TextReaders admits no raw read`

import (
	"strings"
	"testing"
)

// One of the file's two entries admits a read; the other read was converted.
func TestAConvertedRead(t *testing.T) {
	var logs strings.Builder
	_ = strings.Contains(logs.String(), `msg="dispatch: open database; retrying"`)
	_ = strings.Contains(logs.String(), "dispatch: listening")
}
