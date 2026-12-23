package api

import (
	"strings"
	"testing"
)

// The census names this file's first read, once, and not its second; a third read of the text it
// names is beyond its count.
func TestAReadTheCensusAdmits(t *testing.T) {
	var logs strings.Builder
	_ = strings.Contains(logs.String(), `level=WARN msg="dispatch: open database; retrying" attempt=1`)
	_ = strings.Contains(logs.String(), `msg="dispatch: listening"`)                                    // want `internal/dispatch/api/admitted_test.go reads the server's text form raw`
	_ = strings.Contains(logs.String(), `level=WARN msg="dispatch: open database; retrying" attempt=2`) // want `a read beyond the 1 its entry "msg=\\"dispatch: open database; retrying\\"" of textreaders.TextReaders counts`
}
