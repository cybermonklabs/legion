//go:build smoke

package smoke

import (
	"strings"
	"testing"
)

func TestEnvoyLoginInImage(t *testing.T) {
	printed := runPackaged(t, "envoy-login", "--help")
	for _, want := range []string{"usage: envoy-login", "envoy-login migrate"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("envoy-login --help printed %q, which lacks %q", printed, want)
		}
	}
}
