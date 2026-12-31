//go:build smoke

package smoke

import (
	"strings"
	"testing"
)

func TestCatchupInImage(t *testing.T) {
	printed := runPackaged(t, "envoy-catchup", "--help")
	for _, want := range []string{"usage: envoy-catchup", "ENVOY_CATCHUP_NATS_URLS"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("envoy-catchup --help printed %q, which lacks %q", printed, want)
		}
	}
}
