//go:build smoke

package smoke

import (
	"strings"
	"testing"
)

func TestMergeBotFaultProxyInImage(t *testing.T) {
	printed := runPackaged(t, "envoy-merge-bot-fault-proxy", "--help")
	for _, want := range []string{"usage: envoy-merge-bot-fault-proxy", "-ca-dir", "-upstream-proxy", "-upstream-ca", "-repos"} {
		if !strings.Contains(printed, want) {
			t.Fatalf("envoy-merge-bot-fault-proxy --help printed %q, which lacks %q", printed, want)
		}
	}
}
