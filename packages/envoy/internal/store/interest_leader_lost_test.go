package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lostReconnectWait is nats.go's wait between reconnect rounds, so the relayed client redials soon
// after the relay cuts its links. No verdict reads its duration or counts reconnect attempts.
const lostReconnectWait = 20 * time.Millisecond

// relayedRegistry dials a client through a relay that drops the sends of subject once armed and
// opens the registry on that client's connection. It returns the relay, the client's connection
// and the registry. The client and registry requests wait until the test's give-up, so only the
// connection loss can end a dropped request before then, and the client's own bounds run on a
// clock held to that give-up (bustest.HeldClient).
func relayedRegistry(t *testing.T, subject string) (*testnats.UnansweredRelay, *natsgo.Conn, *Registry) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), subject)
	client := bustest.HeldClient(t, relay.URL(), bus.WithReconnectWait(lostReconnectWait), bus.WithRequestWait(untilGiveUp(t)))
	conn := bustest.Fixture(client.Connection())
	return relay, conn, openRegistry(t, conn, WithRequestWait(client.RequestWait()))
}

// A deregistration's write of a session's row with no topics (Registry.Remove with no topics, whose
// write is removeInterestTopics's conditional put, putInterestAt) whose request reached the socket
// and died with it fails with bus.ErrRequestLostWithConnection at the drop, rather than waiting out
// its bound for an answer nothing will send: nats.go fails no request its connection drops. The
// request is the publish of the row to the key's subject, `$KV.<interest bucket>.<session id>`, on
// the registry's handle, which is opened on the connection of the client that dialled through the
// relay; the relay drops that request, and the cut comes once it is out. Remove reads the record by
// a direct get and releases the session's role claim before that write, so the claim found free
// after the cut says the request lost was the write's, and not the record's read. The
// deregistration waits until the test's give-up, so only the connection's loss ends it, at the
// drop (testnats' RequireLost); the deregistration made again on the connection that came back
// reads the record and empties it. Control: without bus.BoundedOn, the write waits for an answer
// nothing sends and the row fails.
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

// A read of the holders of the controller notice lanes a session's topics name
// (Registry.ReadLaneHolders, which decides that session's consumer filter) whose read of the
// controller role's claim from the role bucket stream's leader (roleClaimFromLeader) reached the
// socket and died with it fails with bus.ErrRequestLostWithConnection at the drop, rather
// than waiting out its bound. The topic is a controller notice lane, so the claim is read: a
// stream message get, `$JS.API.STREAM.MSG.GET.KV_<role bucket>`, which the relay drops before the
// cut. The read waits until the test's give-up, so only the connection's loss ends it, at the drop
// (testnats' RequireLost); the read made again names the claim's holder. Control: without
// bus.BoundedOn, the read waits for an answer nothing sends and the row fails.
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

// A plan made again after a refused registration write (Registry.PlanInterestAfterConflict) whose
// read of the session's interest record from the bucket stream's leader (readInterest, readLeader)
// reached the socket and died with it fails with bus.ErrRequestLostWithConnection at the drop,
// rather than waiting out its bound. The read is bus.KeyValue.ReadFromLeader's, a
// stream message get, `$JS.API.STREAM.MSG.GET.KV_<interest bucket>`, which the relay drops before
// the cut. The plan waits until the test's give-up, so only the connection's loss ends it, at the
// drop (testnats' RequireLost); the plan made again is over the stored record, at its revision.
// Control: without bus.BoundedOn, the leader read waits for an answer nothing sends and the row
// fails.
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

// A read of a session's interest record from the bucket rather than the cache (Registry.RefreshAt,
// the read a relay restart makes of the session's row) whose request reached the socket and died
// with it fails with bus.ErrRequestLostWithConnection at the drop, rather than waiting out its
// bound. It is readInterest's other read, bus.KeyValue.ReadStored (latestStored for a caller that
// plans a write), and the record is the session's own row, so it is the direct get alone,
// `$JS.API.DIRECT.GET.KV_<interest bucket>.$KV.<interest bucket>.<session id>`, which the relay
// drops before the cut. The read waits until the test's give-up, so only the connection's loss
// ends it, at the drop (testnats' RequireLost); the read made again answers the record. Control:
// without bus.BoundedOn, the read waits for an answer nothing sends and the row fails.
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
