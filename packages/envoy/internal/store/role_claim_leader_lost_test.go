package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

	again := testwait.Context(t)
	if claim, err := registry.RoleClaimFromLeader(again, role); err != nil || claim.HolderSessionID != holder {
		t.Fatalf("the leader read of %s's claim again after the reconnect = %+v, %v; want %s's claim", role, claim, err, holder)
	}
}
