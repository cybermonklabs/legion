package api

import (
	"strings"
	"testing"
)

// The census names this file's first read and not its second.
func TestAReadTheCensusAdmits(t *testing.T) {
	var logs strings.Builder
	_ = strings.Contains(logs.String(), `level=WARN msg="dispatch: open database; retrying" attempt=1`)
	_ = strings.Contains(logs.String(), `msg="dispatch: listening"`) // want `internal/dispatch/api/admitted_test.go reads the server's text form raw`
}
