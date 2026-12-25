package store

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

func TestARoleClaimWhoseInterestHeadAnswersUnknownClaimsNothing(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, kv := coldRegistry(t, conn)
	const (
		role     = "legion-unknown-head"
		claimant = "ses_unknown_head_claimant"
	)
	late := &lateKeyWrite{KeyValue: kv, key: claimant, late: func() {
		createdAndDeleted(t, kv, claimant, []byte(`{"session_id":"`+claimant+`","topics":["notifications.team.other"]}`))
	}}
	handle, err := bus.WrapKeyValue(conn, late)
	if err != nil {
		t.Fatalf("wrap the bucket the claim's interest write goes through: %v", err)
	}
	reg.watcher = kvwatch.New("interest registry", withTwin(late, handle), interestCache{reg})

	item, claim, err := reg.SetRoleWithPrevious(context.Background(), RoleClaimRequest{
		SessionID:        claimant,
		MachineID:        "example-host",
		ClientInstanceID: roleClaimInstance,
		Role:             role,
	})
	if late.writes == 0 {
		t.Fatal("the claim's interest write never reached the bucket, so nothing overtook it")
	}
	if !errors.Is(err, bus.ErrWriteUnknown) || item.SessionID != "" || claim.HolderSessionID != "" {
		t.Fatalf("the claim whose interest head answered unknown returned row %+v and claim %+v (%v), want %v and neither a row nor a claim", item, claim, err, bus.ErrWriteUnknown)
	}
	if stood := storedRoleClaim(t, reg, role); stood.HolderSessionID != "" {
		t.Fatalf("role %s is held by %q at revision %d after a claim whose interest head answered unknown (%v)", role, stood.HolderSessionID, stood.Revision, err)
	}
	if entry, getErr := kv.Get(claimant); !errors.Is(getErr, natsgo.ErrKeyNotFound) {
		t.Fatalf("the bucket holds %s's record at revision %d (%s) after a claim whose interest head answered unknown", claimant, entry.Revision(), entry.Value())
	}
	if cached, ok := reg.Cached(claimant); ok {
		t.Fatalf("the registry holds %s's row %+v after its interest head answered unknown", claimant, cached)
	}
}
