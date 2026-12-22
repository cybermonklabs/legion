package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of a role's claim from the role bucket stream's leader (Registry.RoleClaimFromLeader, the
// read the session relay judges a role message by and the kept lane's handover resolves the role's
// holder with) whose request reached the socket and died with it fails with
// bus.ErrRequestLostWithConnection at the drop, rather than waiting out its bound for an
// answer nothing will send: nats.go fails no request its connection drops. The read is a stream
// message get, `$JS.API.STREAM.MSG.GET.KV_<role bucket>`, on the registry's handle, which is
// opened on the connection of the client that dialled through the relay; the relay drops that
// request, and the cut comes once the request is out. The read waits until the test's give-up, so
// only the connection's loss ends it, at the drop (testnats' RequireLost); the read made again on
// the connection that came back answers the claim. It is internal/bus's
// TestALeaderReadLostWithItsConnectionFailsAtTheDropNotAtItsBound for the registry's read.
// Control: without bus.BoundedOn, the read waits for an answer nothing sends and the row fails.
func TestARoleClaimFromTheLeaderLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_role_claim_leader_lost"
		role   = "reviewer"
	)
	relay, conn, registry := relayedRegistry(t, "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket)
	if _, _, err := registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("%s claims %s: %v", holder, role, err)
	}
	relay.RequireLost(t, conn, "the leader read of "+role+"'s claim", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := registry.RoleClaimFromLeader(ctx, role)
		return err
	})

	// The read made again on the connection that came back is answered.
	again := testwait.Context(t)
	if claim, err := registry.RoleClaimFromLeader(again, role); err != nil || claim.HolderSessionID != holder {
		t.Fatalf("the leader read of %s's claim again after the reconnect = %+v, %v; want %s's claim", role, claim, err, holder)
	}
}
