package api_test

import (
	"strings"
	"testing"
)

// An external test file's entries, which the external test package's pass judges and the own
// package's passes, which do not read the file, do not: one admits this read, the other nothing.
func TestAnExternalRead(t *testing.T) {
	var logs strings.Builder
	_ = strings.Contains(logs.String(), `msg="dispatch: request"`)
}
