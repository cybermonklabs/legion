package startup

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestTheStartsLastLineNamesTheCredentialOnlyAfterARefusal(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	start := New(Config{LookupEnv: testnats.SeedOnly(seed)})
	failed := errors.New("ensure stream ENVOY_NOTIFICATIONS: ENVOY_NATS_REPLICAS=3: replicas > 1 not supported in non-clustered mode")
	line := start.failureLine(failed)
	if want := "connect to NATS and reconcile the " + bus.Stream + " stream: " + failed.Error(); !strings.HasPrefix(line, want) {
		t.Fatalf("the start's last line is %q, want it to begin %q", line, want)
	}
	if strings.Contains(line, public) || strings.Contains(line, "credential") {
		t.Fatalf("the start's last line %q names the credential, though nothing refused it", line)
	}

	start.refused(errors.New("nats: Authorization Violation"))
	line = start.failureLine(errors.New("bus: the NATS server still refused the credential when the start's 3m0s wait ran out: nats: Authorization Violation"))
	if !strings.Contains(line, "the NATS credential: nkey user "+public) {
		t.Fatalf("the start's last line %q does not name the credential the server refused, nkey user %s", line, public)
	}
}
