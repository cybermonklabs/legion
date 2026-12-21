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

// requireLostAtTheReconnect arms relay to drop the next send of its subject, makes call on a
// goroutine of its own, and cuts every link of the relay once that send is out. The request must
// still be pending before the cut and have answered bus.ErrRequestLostWithConnection once the
// connection is back: at the drop, or at the latest at the reconnect. call and every request it
// makes wait until the test's give-up (relayedRegistry), so a call that waits out its bound
// instead fails the wait for its answer.
func requireLostAtTheReconnect(t *testing.T, relay *testnats.UnansweredRelay, conn *natsgo.Conn, what string, call func(context.Context) error) {
	t.Helper()
	relay.Arm(1)
	ctx := testwait.Context(t)
	answers := make(chan error, 1)
	go func() { answers <- call(ctx) }()
	testwait.Until(t, "the relay to count a send of "+relay.Subject(), func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= 1
	})
	select {
	case err := <-answers:
		t.Fatalf("%s answered %v before the relay's links were cut, while the request the relay dropped was still out", what, err)
	default:
	}
	before := conn.Stats().Reconnects
	relay.Drop()
	testwait.Until(t, "the connection to reconnect through the relay", func() (uint64, bool) {
		reconnects := conn.Stats().Reconnects
		return reconnects, reconnects > before
	})
	if err := testwait.Receive(t, what+", whose connection was cut under it, to answer", answers); !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s whose connection was cut under it answered %v; want %v, at the reconnect", what, err, bus.ErrRequestLostWithConnection)
	}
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
// deregistration waits until the test's give-up, so only the connection's loss ends it
// (requireLostAtTheReconnect); the deregistration made again on the connection that came back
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
	if _, err := registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("%s claims %s: %v", holder, role, err)
	}
	deregister := func(ctx context.Context) error {
		_, err := registry.Remove(ctx, holder, nil, RoleReleaseAuthority{Force: true}, nil)
		return err
	}

	requireLostAtTheReconnect(t, relay, conn, "the write of "+holder+"'s row with no topics", deregister)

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

// A read of the holders of the controller notice lanes a session's topics name
// (Registry.ReadLaneHolders, which decides that session's consumer filter) whose read of the
// controller role's claim from the role bucket stream's leader (roleClaimFromLeader) reached the
// socket and died with it fails with bus.ErrRequestLostWithConnection at the drop, rather
// than waiting out its bound. The topic is a controller notice lane, so the claim is read: a
// stream message get, `$JS.API.STREAM.MSG.GET.KV_<role bucket>`, which the relay drops before the
// cut. The read waits until the test's give-up, so only the connection's loss ends it
// (requireLostAtTheReconnect); the read made again names the claim's holder. Control: without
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
	if _, err := registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("%s claims %s: %v", holder, role, err)
	}

	requireLostAtTheReconnect(t, relay, conn, "the read of "+lane+"'s holder", func(ctx context.Context) error {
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
// the cut. The plan waits until the test's give-up, so only the connection's loss ends it
// (requireLostAtTheReconnect); the plan made again is over the stored record, at its revision.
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

	requireLostAtTheReconnect(t, relay, conn, "the plan of "+sessionID+"'s registration after a conflict", func(ctx context.Context) error {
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
// ends it (requireLostAtTheReconnect); the read made again answers the record. Control: without
// bus.BoundedOn, the read waits for an answer nothing sends and the row fails.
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

	requireLostAtTheReconnect(t, relay, conn, "the read of "+sessionID+"'s interest record", func(ctx context.Context) error {
		_, _, err := registry.RefreshAt(ctx, sessionID)
		return err
	})

	again := testwait.Context(t)
	if record, revision, err := registry.RefreshAt(again, sessionID); err != nil || revision == 0 || !slices.Contains(record.Topics, topic) {
		t.Fatalf("the read of %s's interest record again after the reconnect = %+v at revision %d, %v; want the stored record holding %s", sessionID, record, revision, err, topic)
	}
}
