package topology_test

import (
	"testing"

	"github.com/sjawhar/envoy/topology"
)

// The longest Nats-Request-Info line a publish carries into a store through one service import, as
// nats-server v2.15.4 writes it for a client that shares nothing: the longest account name of the
// layout, NOTIFICATIONS, and a round-trip time at an int64's 19 digits.
func TestTheRequestInfoHeaderVector(t *testing.T) {
	t.Parallel()
	for _, name := range []string{topology.MailboxesAccount, topology.NotificationsAccount, topology.PresenceAccount, topology.StoreAccount,
		topology.FanoutAccount, topology.RoleAccount, topology.ServingAccount, topology.SessionAccount} {
		if len(name) > len("NOTIFICATIONS") {
			t.Fatalf("the account %s is longer than NOTIFICATIONS, which the vector takes as the longest", name)
		}
	}
	line := `Nats-Request-Info: {"acc":"NOTIFICATIONS","rtt":9223372036854775807}` + "\r\n"
	if len(line) != 70 {
		t.Fatalf("the vector's line %q holds %d bytes, want 70", line, len(line))
	}
	if topology.RequestInfoHeaderMaxBytes != len(line) {
		t.Fatalf("RequestInfoHeaderMaxBytes is %d, want the %d bytes of %q", topology.RequestInfoHeaderMaxBytes, len(line), line)
	}
}
