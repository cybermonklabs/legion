package api_test

import (
	"strings"
	"testing"
)

// An external test file's entry, which the own package's passes do not hold and do not report.
func TestAnExternalRead(t *testing.T) {
	var logs strings.Builder
	_ = strings.Contains(logs.String(), `msg="dispatch: request"`)
}
