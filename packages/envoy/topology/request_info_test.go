package topology_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The longest Nats-Request-Info line a publish carries into a store through one service import, as
// nats-server v2.15.4 writes it for a client that shares nothing: the longest account name of the
// layout, an owner's account under a token at its 64-byte bound, and a round-trip time at an int64's
// 19 digits.
func TestTheRequestInfoHeaderVector(t *testing.T) {
	t.Parallel()
	owner := topology.OwnerAccountPrefix + strings.Repeat("O", native.MarkOwnerMaxBytes)
	for _, name := range []string{topology.MailboxesAccount, topology.NotificationsAccount, topology.PresenceAccount, topology.StoreAccount,
		topology.FanoutAccount, topology.RoleAccount, topology.ServingAccount, topology.SessionAccount,
		topology.ClientsAccount, topology.EndToolAccount} {
		if len(name) > len(owner) {
			t.Fatalf("the account %s is longer than an owner's at its token's bound, which the vector takes as the longest", name)
		}
	}
	line := `Nats-Request-Info: {"acc":"OWNER_` + strings.Repeat("O", 64) + `","rtt":9223372036854775807}` + "\r\n"
	if len(line) != 127 {
		t.Fatalf("the vector's line %q holds %d bytes, want 127", line, len(line))
	}
	if topology.RequestInfoHeaderMaxBytes != len(line) {
		t.Fatalf("RequestInfoHeaderMaxBytes is %d, want the %d bytes of %q", topology.RequestInfoHeaderMaxBytes, len(line), line)
	}
}
