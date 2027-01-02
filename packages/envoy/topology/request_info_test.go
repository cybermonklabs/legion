package topology_test

import (
	"testing"

	"github.com/sjawhar/envoy/topology"
)

// The longest Nats-Request-Info line a publish carries into a store through one service import, as
// nats-server v2.15.4 writes it for a client that shares nothing: the longest importing account's
// name and a round-trip time at an int64's 19 digits.
func TestTheRequestInfoHeaderVector(t *testing.T) {
	t.Parallel()
	line := `Nats-Request-Info: {"acc":"CATCHUP_STORE","rtt":9223372036854775807}` + "\r\n"
	if topology.RequestInfoHeaderMaxBytes != len(line) {
		t.Errorf("RequestInfoHeaderMaxBytes is %d, want the %d bytes of %q", topology.RequestInfoHeaderMaxBytes, len(line), line)
	}
}
