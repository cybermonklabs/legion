//go:build natslive

package fanoutready_test

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	stream    = "KV_" + fanoutready.Bucket
	readiness = "$KV." + fanoutready.Bucket + "." + fanoutready.Key
)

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

func withSlot(body listenerwire.Health, slot, phase string) listenerwire.Health {
	body.OwnerPhases = append([]listenerwire.FanoutOwnerPhase(nil), body.OwnerPhases...)
	for i := range body.OwnerPhases {
		if body.OwnerPhases[i].Slot == slot {
			body.OwnerPhases[i].Phase = phase
		}
	}
	return body
}

func TestTheReadinessReaderCountsOnlyAFreshOwnedEntryAsOwned(t *testing.T) {
	storage := natsgrant.CatchupStore()
	answer, err := natsgrant.CatchupAnswer(testnats.CatchupIdentity)
	if err != nil {
		t.Fatalf("the answering grant of %s: %v", testnats.CatchupIdentity, err)
	}
	testnats.UseCatchupKindGrants(
		testnats.Grant{Publish: testnats.GrantRules{Allow: storage.Publish, Deny: storage.PublishDeny}, Subscribe: testnats.GrantRules{Allow: storage.Subscribe, Deny: storage.SubscribeDeny}},
		testnats.Grant{Publish: testnats.GrantRules{Allow: answer.Publish, Deny: answer.PublishDeny}, Subscribe: testnats.GrantRules{Allow: answer.Subscribe, Deny: answer.SubscribeDeny}},
	)
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold:  time.Minute,
		DispatchIdentities: []string{"readiness-reader"},
	})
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
		testnats.AwaitSettledStream(t, admin, stream)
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
	t.Run("max_partitions_read_once", func(t *testing.T) {
		owned(t, freshly(t, ownedBody(native.FanoutMaxPartitions, true)))
	})
	t.Run("partitions_above_max", func(t *testing.T) {
		ownership := freshly(t, ownedBody(native.FanoutMaxPartitions+1, false))
		notOwned(t, ownership)
		if want := "carries 257 partitions, above the 256 of native.FanoutMaxPartitions"; !strings.Contains(ownership.Reason, want) {
			t.Errorf("the reader refused 257 partitions for %q, want the bound in its reason (%q)", ownership.Reason, want)
		}
	})
	t.Run("owner_phases_above_max", func(t *testing.T) {
		body := ownedBody(native.FanoutMaxPartitions, true)
		body.OwnerPhases = append(body.OwnerPhases, body.OwnerPhases[0])
		ownership := freshly(t, body)
		notOwned(t, ownership)
		if want := "lists 258 owner phases, above the 257"; !strings.Contains(ownership.Reason, want) {
			t.Errorf("the reader refused 258 owner phases for %q, want the entry bound in its reason (%q)", ownership.Reason, want)
		}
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
	t.Run("follower_holds_an_older_entry", func(t *testing.T) {
		stored := put(t, encode(t, ownedBody(4, false)))
		config.AllowDirect = false
		if _, err := admin.UpdateStream(&config, natsgo.Context(testnats.Context(t))); err != nil {
			t.Fatalf("leave direct answers to the lagging replica: %v", err)
		}
		cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, stream)
		t.Cleanup(func() {
			config.AllowDirect = true
			if _, err := admin.UpdateStream(&config, natsgo.Context(testnats.Context(t))); err != nil {
				t.Errorf("restore direct gets: %v", err)
			}
			cluster.AwaitStreamApplied(t, testnats.CatchupStoreAccount, stream)
		})
		other := ownedBody(4, false)
		other.Service = "envoy-listener"
		for _, row := range []struct {
			name string
			data []byte
			at   time.Time
			edit func(natsgo.Header)
		}{
			{"foreign", encode(t, other), stored.Add(-time.Second), nil},
			{"fresh_owned", encode(t, ownedBody(4, false)), stored.Add(-time.Second), nil},
			{"stale", encode(t, ownedBody(4, false)), stored.Add(-fanoutready.Freshness - time.Second), nil},
			{"missing_stream", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Del(natsgo.JSStream) }},
			{"wrong_stream", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Set(natsgo.JSStream, "KV_other") }},
			{"duplicate_stream", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Add(natsgo.JSStream, stream) }},
			{"missing_subject", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Del(natsgo.JSSubject) }},
			{"wrong_subject", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Set(natsgo.JSSubject, "$KV.envoy_fanout.wake-key") }},
			{"duplicate_subject", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Add(natsgo.JSSubject, readiness) }},
			{"missing_sequence", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Del(natsgo.JSSequence) }},
			{"invalid_sequence", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Set(natsgo.JSSequence, "invalid") }},
			{"zero_sequence", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Set(natsgo.JSSequence, "0") }},
			{"duplicate_sequence", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Add(natsgo.JSSequence, "1") }},
			{"missing_timestamp", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Del(natsgo.JSTimeStamp) }},
			{"invalid_timestamp", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Set(natsgo.JSTimeStamp, "invalid") }},
			{"duplicate_timestamp", encode(t, ownedBody(4, false)), stored, func(h natsgo.Header) { h.Add(natsgo.JSTimeStamp, stored.UTC().Format(time.RFC3339Nano)) }},
			{"refused_answer", nil, stored, func(h natsgo.Header) {
				clear(h)
				h.Set("Status", "500")
				h.Set("Description", "read refused")
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				copyConn := cluster.Connect(t, 2, cluster.Operator)
				sub, err := copyConn.Subscribe("$JS.API.DIRECT.GET."+stream+"."+readiness, func(msg *natsgo.Msg) {
					reply := natsgo.NewMsg(msg.Reply)
					reply.Header.Set(natsgo.JSStream, stream)
					reply.Header.Set(natsgo.JSSubject, readiness)
					reply.Header.Set(natsgo.JSSequence, "1")
					reply.Header.Set(natsgo.JSTimeStamp, row.at.UTC().Format(time.RFC3339Nano))
					if row.edit != nil {
						row.edit(reply.Header)
					}
					reply.Data = row.data
					_ = msg.RespondMsg(reply)
				})
				if err != nil {
					t.Fatalf("subscribe the lagging replica: %v", err)
				}
				t.Cleanup(func() { _ = sub.Unsubscribe() })
				if err := copyConn.FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatalf("flush the lagging replica's subscription: %v", err)
				}
				cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, "$JS.API.DIRECT.GET."+stream+"."+readiness)
				ownership := read(t, reader, stored)
				if row.name == "fresh_owned" {
					owned(t, ownership)
				} else {
					notOwned(t, ownership)
				}
			})
		}
		t.Run("retry_after_a_newer_entry", func(t *testing.T) {
			newer, older := encode(t, other), encode(t, ownedBody(4, false))
			var answers atomic.Int64
			copyConn := cluster.Connect(t, 2, cluster.Operator)
			sub, err := copyConn.Subscribe("$JS.API.DIRECT.GET."+stream+"."+readiness, func(msg *natsgo.Msg) {
				reply := natsgo.NewMsg(msg.Reply)
				reply.Header.Set(natsgo.JSStream, stream)
				reply.Header.Set(natsgo.JSSubject, readiness)
				reply.Header.Set(natsgo.JSTimeStamp, stored.UTC().Format(time.RFC3339Nano))
				reply.Header.Set(natsgo.JSSequence, "3")
				reply.Data = newer
				if answers.Add(1) > 1 {
					reply.Header.Set(natsgo.JSSequence, "2")
					reply.Data = older
				}
				_ = msg.RespondMsg(reply)
			})
			if err != nil {
				t.Fatalf("subscribe the lagging replica: %v", err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			if err := copyConn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the lagging replica's subscription: %v", err)
			}
			cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, "$JS.API.DIRECT.GET."+stream+"."+readiness)
			retrying := new(fanoutready.Reader)
			for _, want := range []string{"the newer entry of another service", "the older entry the retry reads"} {
				ownership, err := retrying.Read(testwait.Context(t), reader, stored)
				if err != nil {
					t.Fatalf("read %s: %v", want, err)
				}
				if ownership.Owned || ownership.Reason == "" {
					t.Fatalf("one reader answered %+v for %s, want not owned with its reason", ownership, want)
				}
			}
			owned(t, read(t, reader, stored))
		})
	})
	t.Run("refused_read", func(t *testing.T) {
		stored := put(t, encode(t, ownedBody(4, false)))
		denied := &bus.Client{Conn: cluster.Connect(t, 1, cluster.Dispatch(t, "readiness-reader"))}
		notOwned(t, read(t, denied, stored.Add(time.Second)))
	})
	t.Run("not_found", func(t *testing.T) {
		if err := admin.DeleteStream(stream, natsgo.Context(testnats.Context(t))); err != nil {
			t.Fatalf("delete %s: %v", stream, err)
		}
		cluster.AwaitMetaApplied(t)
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
