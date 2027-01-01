//go:build smoke

package smoke

import (
	"strings"
	"testing"
)

func TestFanoutInImage(t *testing.T) {
	printed := runPackaged(t, "envoy-fanout", "--help")
	for _, want := range []string{"usage: envoy-fanout", "ENVOY_FANOUT_NATS_TOKEN_FILE"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("envoy-fanout --help printed %q, which lacks %q", printed, want)
		}
	}
}
