//go:build testhooks

package documents_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func normalizeAt(t *testing.T, what string, at **time.Time, want *time.Time) {
	t.Helper()
	if !apitest.SameInstant(*at, want) {
		t.Fatalf("%s = %v, want %v", what, *at, want)
	}
	*at = want
}
