//go:build natslive

package fanoutready_test

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

const (
	stream    = "KV_" + fanoutready.Bucket
	readiness = "$KV." + fanoutready.Bucket + "." + fanoutready.Key
)

// ownedBody is fan-out's readiness body of partitions partitions, each owner active, and the
// router's slot active too where router is set.
func ownedBody(partitions int, router bool) listenerwire.Health {
	body := listenerwire.Health{Partitions: partitions, Service: listenerwire.FanoutReadinessService, Status: listenerwire.HealthHealthy}
	for p := range partitions {
		body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: strconv.Itoa(p), Phase: listenerwire.FanoutReadinessActive})
	}
	if router {
		body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: listenerwire.FanoutRouterSlot, Phase: listenerwire.FanoutReadinessActive})
	}
	return body
}

// withSlot is body with slot's entry in phase.
func withSlot(body listenerwire.Health, slot, phase string) listenerwire.Health {
	body.OwnerPhases = append([]listenerwire.FanoutOwnerPhase(nil), body.OwnerPhases...)
	for i := range body.OwnerPhases {
		if body.OwnerPhases[i].Slot == slot {
			body.OwnerPhases[i].Phase = phase
		}
	}
	return body
}

// The reader, connected as catch-up's storage identity on a three-member cluster, answers owned
// only for a fresh entry whose body names fan-out, carries its partition count and lists every
// partition's slot once, each listed slot, the router's included, active: in the scanning and the
// read-once layout, and for an entry stored exactly Freshness before the read. It answers not
// owned, with a reason, for no entry, an entry a second older, a body that does not decode, one
// naming another service, one with no partition count or no slot list, a partition or the router
// in any phase but active (fan-out's acquiring, damaged, and retiring, a phase fan-out does not
// name), a partition missing from the list, a slot listed twice, a slot that is neither a partition
// nor the router, an entry only a copy that is behind still holds as fan-out's, a refusal the
// server answers and a bucket that is not found; a read its connection failed is an error.
func TestTheReadinessReaderCountsOnlyAFreshOwnedEntryAsOwned(t *testing.T) {
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: time.Minute})
	store := testnats.CatchupFanoutStore()
	config := store.Config()
	operator := cluster.Connect(t, 0, cluster.Operator)
	admin, err := operator.JetStream()
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	if _, err := admin.AddStream(&config, natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("make %s: %v", config.Name, err)
	}
	cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, config.Name)
	reader := &bus.Client{Conn: cluster.ConnectCatchup(t, 1, natscred.CatchupStoreUser)}
	// put stores data as the readiness entry and answers the time its stream's leader stored it.
	put := func(t *testing.T, data []byte) time.Time {
		t.Helper()
		ack, err := admin.Publish(readiness, data, natsgo.Context(testnats.Context(t)))
		if err != nil {
			t.Fatalf("store the readiness entry %s: %v", data, err)
		}
		stored, err := (&bus.Client{Conn: operator}).MessageAt(testwait.Context(t), stream, ack.Sequence)
		if err != nil {
			t.Fatalf("read the readiness entry at %d: %v", ack.Sequence, err)
		}
		return stored.Time
	}
	encode := func(t *testing.T, body listenerwire.Health) []byte {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the readiness body: %v", err)
		}
		return data
	}
	read := func(t *testing.T, client *bus.Client, now time.Time) fanoutready.Ownership {
		t.Helper()
		ownership, err := fanoutready.Read(testwait.Context(t), client, now)
		if err != nil {
			t.Fatalf("read the readiness entry: %v", err)
		}
		return ownership
	}
	owned := func(t *testing.T, ownership fanoutready.Ownership) {
		t.Helper()
		if !ownership.Owned {
			t.Fatalf("the reader answered not owned (%s), want owned", ownership.Reason)
		}
	}
	notOwned := func(t *testing.T, ownership fanoutready.Ownership) {
		t.Helper()
		if ownership.Owned || ownership.Reason == "" {
			t.Fatalf("the reader answered %+v, want not owned with its reason", ownership)
		}
	}
	// freshly reads body, stored a second before the read.
	freshly := func(t *testing.T, body listenerwire.Health) fanoutready.Ownership {
		t.Helper()
		return read(t, reader, put(t, encode(t, body)).Add(time.Second))
	}

	t.Run("missing_key", func(t *testing.T) {
		notOwned(t, read(t, reader, time.Now()))
	})
	t.Run("fresh", func(t *testing.T) {
		owned(t, freshly(t, ownedBody(4, false)))
	})
	t.Run("read_once_layout", func(t *testing.T) {
		owned(t, freshly(t, ownedBody(2, true)))
	})
	t.Run("at_the_freshness_bound", func(t *testing.T) {
		stored := put(t, encode(t, ownedBody(4, false)))
		owned(t, read(t, reader, stored.Add(fanoutready.Freshness)))
	})
	t.Run("older", func(t *testing.T) {
		stored := put(t, encode(t, ownedBody(4, false)))
		notOwned(t, read(t, reader, stored.Add(fanoutready.Freshness+time.Second)))
	})
	t.Run("undecodable", func(t *testing.T) {
		notOwned(t, read(t, reader, put(t, []byte("fan-out owns its partitions")).Add(time.Second)))
	})
	t.Run("other_service", func(t *testing.T) {
		body := ownedBody(4, false)
		body.Service = "envoy-listener"
		notOwned(t, freshly(t, body))
	})
	t.Run("no_partitions", func(t *testing.T) {
		body := ownedBody(4, false)
		body.Partitions = 0
		notOwned(t, freshly(t, body))
	})
	t.Run("no_list", func(t *testing.T) {
		body := ownedBody(4, false)
		body.OwnerPhases = nil
		notOwned(t, freshly(t, body))
	})
	for _, phase := range []string{"acquiring", "damaged", "retiring"} {
		t.Run("partition_"+phase, func(t *testing.T) {
			notOwned(t, freshly(t, withSlot(ownedBody(4, false), "2", phase)))
		})
	}
	t.Run("router_acquiring", func(t *testing.T) {
		notOwned(t, freshly(t, withSlot(ownedBody(2, true), listenerwire.FanoutRouterSlot, "acquiring")))
	})
	t.Run("missing_partition", func(t *testing.T) {
		body := ownedBody(3, false)
		body.OwnerPhases = append(body.OwnerPhases[:1], body.OwnerPhases[2:]...)
		notOwned(t, freshly(t, body))
	})
	t.Run("duplicate_slot", func(t *testing.T) {
		body := ownedBody(2, false)
		body.OwnerPhases = append(body.OwnerPhases, body.OwnerPhases[0])
		notOwned(t, freshly(t, body))
	})
	for _, slot := range []string{"2", "01", "-1", "routers"} {
		t.Run("slot_"+slot+"_outside", func(t *testing.T) {
			body := ownedBody(2, false)
			body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: slot, Phase: listenerwire.FanoutReadinessActive})
			notOwned(t, freshly(t, body))
		})
	}
	// The stream allows no direct get (CatchupFanoutStore), so a direct get reaches only this
	// stand-in for a copy that is behind, which still holds fan-out's entry of a second before
	// the leader's, now another service's. The storage identity may make no direct get, so the
	// reader reads as the operator here, whose grant would let a read at a copy through.
	t.Run("follower_holds_an_older_entry", func(t *testing.T) {
		other := ownedBody(4, false)
		other.Service = "envoy-listener"
		stored := put(t, encode(t, other))
		older := encode(t, ownedBody(4, false))
		copyConn := cluster.Connect(t, 2, cluster.Operator)
		answer := func(msg *natsgo.Msg) {
			reply := natsgo.NewMsg(msg.Reply)
			reply.Header.Set("Nats-Stream", stream)
			reply.Header.Set("Nats-Subject", readiness)
			reply.Header.Set("Nats-Sequence", "1")
			reply.Header.Set("Nats-Time-Stamp", stored.Add(-time.Second).UTC().Format(time.RFC3339Nano))
			reply.Data = older
			_ = msg.RespondMsg(reply)
		}
		for _, subject := range []string{"$JS.API.DIRECT.GET." + stream, "$JS.API.DIRECT.GET." + stream + ".>"} {
			if _, err := copyConn.Subscribe(subject, answer); err != nil {
				t.Fatalf("subscribe the copy that is behind to %s: %v", subject, err)
			}
		}
		if err := copyConn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the copy's subscriptions: %v", err)
		}
		cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, "$JS.API.DIRECT.GET."+stream+"."+readiness)
		notOwned(t, read(t, &bus.Client{Conn: cluster.Connect(t, 2, cluster.Operator)}, stored.Add(time.Second)))
	})
	t.Run("refused_read", func(t *testing.T) {
		stored := put(t, encode(t, ownedBody(4, false)))
		restore := reader.AnswerStreamReadsForTest(func(bus.StreamRead, func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
			return bus.SubjectMessage{}, &jetstream.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"}
		})
		defer restore()
		notOwned(t, read(t, reader, stored.Add(time.Second)))
	})
	t.Run("not_found", func(t *testing.T) {
		if err := admin.DeleteStream(stream, natsgo.Context(testnats.Context(t))); err != nil {
			t.Fatalf("delete %s: %v", stream, err)
		}
		notOwned(t, read(t, reader, time.Now()))
	})
	t.Run("connection_failed", func(t *testing.T) {
		closed := cluster.ConnectCatchup(t, 1, natscred.CatchupStoreUser)
		closed.Close()
		if ownership, err := fanoutready.Read(testwait.Context(t), &bus.Client{Conn: closed}, time.Now()); err == nil {
			t.Fatalf("the reader on a closed connection answered %+v, want the connection's error", ownership)
		}
	})
}
