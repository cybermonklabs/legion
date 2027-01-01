package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

const lostReconnectWait = 20 * time.Millisecond

func relayedRegistry(t *testing.T, subject string) (*testnats.UnansweredRelay, *natsgo.Conn, *Registry) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), subject)
	client := bustest.HeldClient(t, relay.URL(), bus.WithReconnectWait(lostReconnectWait), bus.WithRequestWait(untilGiveUp(t)))
	conn := bustest.Fixture(client.Connection())
	return relay, conn, openRegistry(t, conn, WithRequestWait(client.RequestWait()))
}

func TestAnInterestDeregistrationLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_interest_deregistration_lost"
		role   = "reviewer"
	)
	relay, conn, registry := relayedRegistry(t, "$KV."+bus.InterestBucket+"."+holder)
	registerBeforeClaim(t, registry, holder, "test-machine")
	if _, _, err := registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("%s claims %s: %v", holder, role, err)
	}
	deregister := func(ctx context.Context) error {
		_, err := registry.Remove(ctx, holder, nil, RoleReleaseAuthority{Force: true}, nil)
		return err
	}

	relay.RequireLost(t, conn, "the write of "+holder+"'s row with no topics", bus.ErrRequestLostWithConnection, deregister)

	again := testwait.Context(t)
	if claim, err := registry.RoleClaim(again, role); err != nil || claim.Revision != 0 {
		t.Fatalf("%s's claim after the deregistration whose write was lost = %+v, %v; want it released, so the request lost was the row's write", role, claim, err)
	}
	if err := deregister(again); err != nil {
		t.Fatalf("the deregistration of %s again after the reconnect: %v", holder, err)
	}
	if record, _, err := registry.RefreshAt(again, holder); err != nil || record.SessionID != holder || len(record.Topics) != 0 {
		t.Fatalf("%s's interest record after the deregistration made again = %+v, %v; want its row with no topics", holder, record, err)
	}
}

// A bucket read whose direct get answers a value that is no row of the session, and whose read of
// the key again from the stream's leader is lost with its connection, answers
// ErrInterestRefusedUnread beside that loss, and never ErrMalformedInterest: the leader may hold a
// row this build decodes, and a removal of every topic deletes a record it reads as malformed
// (removeInterestTopics). The relay drops the leader read (bus.KeyValue.ReadStored); the direct get
// goes on another subject. Read again once the link is back, the same key answers
// ErrMalformedInterest from the leader, so the value the lost read met was one rowOf refuses.
func TestARefusedValueWhoseLeaderReadIsLostIsNoMalformedRow(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_interest_refused_unread"
	relay, conn, registry := relayedRegistry(t, "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	if _, err := kv.Put(sessionID, []byte("{no interest row")); err != nil {
		t.Fatalf("store an undecodable value under %s: %v", sessionID, err)
	}
	var lost error
	relay.RequireLost(t, conn, "the read of "+sessionID+"'s row whose leader read the relay drops", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, _, lost = registry.RefreshAt(ctx, sessionID)
		return lost
	})
	if !errors.Is(lost, ErrInterestRefusedUnread) {
		t.Errorf("the read whose leader read was lost answered %v, want %v", lost, ErrInterestRefusedUnread)
	}
	if errors.Is(lost, ErrMalformedInterest) {
		t.Errorf("the read whose leader read was lost answered %v, which a removal reads as a record to delete", lost)
	}
	if _, _, err := registry.RefreshAt(testwait.Context(t), sessionID); !errors.Is(err, ErrMalformedInterest) {
		t.Fatalf("the read of %s again once the link is back answered %v, want %v", sessionID, err, ErrMalformedInterest)
	}
}

func TestALaneHoldersReadLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const holder = "ses_lane_holders_leader_lost"
	role := contracts.ControllerRoleToken("lost")
	lane, ok := bus.ControllerNoticeLane(role)
	if !ok {
		t.Fatalf("%s names no controller notice lane", role)
	}
	relay, conn, registry := relayedRegistry(t, "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket)
	if _, _, err := registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("%s claims %s: %v", holder, role, err)
	}

	relay.RequireLost(t, conn, "the read of "+lane+"'s holder", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := registry.ReadLaneHolders(ctx, []string{lane})
		return err
	})

	again := testwait.Context(t)
	if holders, err := registry.ReadLaneHolders(again, []string{lane}); err != nil || holders[role] != holder {
		t.Fatalf("the read of %s's holder again after the reconnect = %v, %v; want %s holding %s", lane, holders, err, holder, role)
	}
}

func TestALaneHoldersReadBoundsControllerRoleDiagnostics(t *testing.T) {
	t.Parallel()
	role := contracts.ControllerRoleToken(strings.Repeat("project", 100))
	lane, ok := bus.ControllerNoticeLane(role)
	if !ok {
		t.Fatalf("%s names no controller notice lane", role)
	}
	for _, row := range []struct {
		name  string
		cause error
		read  func(*testing.T, *Registry, string) error
	}{
		{
			name:  "unanswered",
			cause: context.Canceled,
			read: func(t *testing.T, reg *Registry, lane string) error {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				entered := make(chan struct{})
				counted := countRoleReads(t, reg)
				counted.leader = func(ctx context.Context, _ string) (natsgo.KeyValueEntry, error) {
					close(entered)
					<-ctx.Done()
					return nil, ctx.Err()
				}
				done := make(chan error, 1)
				go func() {
					_, err := reg.ReadLaneHolders(ctx, []string{lane})
					done <- err
				}()
				testwait.Receive(t, "the controller claim's pending leader read", entered)
				cancel()
				return testwait.Receive(t, "the unanswered controller claim read", done)
			},
		},
		{
			name:  "failed",
			cause: errClaimReadFailed,
			read: func(t *testing.T, reg *Registry, lane string) error {
				countRoleReads(t, reg).failGets.Store(true)
				_, err := reg.ReadLaneHolders(t.Context(), []string{lane})
				return err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const holder, held = "ses_controller_diagnostic", "PUB.lead"
			reg := releasableRoleClaim(t, held, holder, roleClaimInstance)
			err := row.read(t, reg, lane)
			if !errors.Is(err, row.cause) {
				t.Fatalf("the controller diagnostic lost its read's cause: %v", err)
			}
			if text := err.Error(); len(text) > 256 || !strings.Contains(text, "legion-project") {
				t.Errorf("the controller diagnostic has %d bytes and text %q, want bounded role context", len(text), text)
			}
			reg.RecordRenewalFailures(holder, err, reg.CopiedRoles(holder), nil)
			failure := requireRenewalFailure(t, reg, held, holder, reg.now(), row.cause)
			if text := failure.Err.Error(); len(text) > 512 {
				t.Errorf("the retained renewal diagnostic has %d bytes, want bounded shared context", len(text))
			}
		})
	}
}

func TestAPlanAfterAConflictLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_plan_leader_read_lost"
		stored    = "notifications.team.stored"
		requested = "notifications.team.requested"
	)
	relay, conn, registry := relayedRegistry(t, "$JS.API.STREAM.MSG.GET.KV_"+bus.InterestBucket)
	if _, err := registry.Upsert(Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{stored}); err != nil {
		t.Fatalf("register %s's interests: %v", sessionID, err)
	}
	_, revision, err := registry.RefreshAt(t.Context(), sessionID)
	if err != nil {
		t.Fatalf("read %s's interest record: %v", sessionID, err)
	}

	relay.RequireLost(t, conn, "the plan of "+sessionID+"'s registration after a conflict", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := registry.PlanInterestAfterConflict(ctx, sessionID, []string{requested})
		return err
	})

	again := testwait.Context(t)
	if plan, err := registry.PlanInterestAfterConflict(again, sessionID, []string{requested}); err != nil || plan.Revision != revision || !slices.Contains(plan.Topics, stored) {
		t.Fatalf("the plan of %s's registration again after the reconnect = %+v, %v; want one over the stored record at revision %d, holding %s", sessionID, plan, err, revision, stored)
	}
}

func TestAnInterestRefreshLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_interest_refresh_lost"
		topic     = "notifications.team.stored"
	)
	relay, conn, registry := relayedRegistry(t, "$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+".$KV."+bus.InterestBucket+"."+sessionID)
	if _, err := registry.Upsert(Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
		t.Fatalf("register %s's interests: %v", sessionID, err)
	}

	relay.RequireLost(t, conn, "the read of "+sessionID+"'s interest record", bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, _, err := registry.RefreshAt(ctx, sessionID)
		return err
	})

	again := testwait.Context(t)
	if record, revision, err := registry.RefreshAt(again, sessionID); err != nil || revision == 0 || !slices.Contains(record.Topics, topic) {
		t.Fatalf("the read of %s's interest record again after the reconnect = %+v at revision %d, %v; want the stored record holding %s", sessionID, record, revision, err, topic)
	}
}
