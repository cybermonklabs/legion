//go:build hubruletest

package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

const saysUnderTheRule = "ROLE_SERVICE_TEST_SAYS_UNDER_THE_RULE"

func TestTheServiceAsksTheHubsRuleOverBothItsConnections(t *testing.T) {
	t.Parallel()
	if says := os.Getenv(saysUnderTheRule); says != "" {
		hub := startCallout(t, map[string]string{"role-service/-/*": "service", "role-storage/-/*": "service"})
		token := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(token, []byte("service"), 0o600))
		base, _ := startServerAs(t, hub.URL(), token)
		testwait.Until(t, "/readyz to say "+says, func() (string, bool) {
			code, body := health(t, base, "/readyz")
			return body.Error, code == http.StatusServiceUnavailable && strings.Contains(body.Error, says)
		})
		return
	}
	for rule, says := range map[string]string{
		`{"Minimum":"99.0.0"}`: natsversion.ErrHubNotFixed.Error(),
		`{"Minimum":"2.0.0"}`:  "open bucket " + bus.RoleLeasesBucket,
	} {
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], 30*time.Second, "^"+t.Name()+"$",
			"TEST_TOTAL_SHARDS=", saysUnderTheRule+"="+says, natsversion.TestHubRuleEnv+"="+rule)
		if err != nil {
			t.Errorf("under the rule %s: %v\n%s%s", rule, err, stdout, stderr)
		}
	}
}
