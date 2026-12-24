//go:build natslive

package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// HandledComplete trusts the reader durable's information, nothing pending past the last delivery
// the reader took, only where the durable's consumer leader is the server that leads the bucket's
// stream: a consumer leader counts its pending messages on its own server's copy of the stream,
// which on a follower can lag the leader. With the message at S - 1 gone and nothing after it, the
// replay is not complete while the durable is led from a follower, however long it waits, and is
// once the durable is led from the stream's leader.
func TestTheHandledReplayTrustsOnlyADurableTheStreamLeaderLeads(t *testing.T) {
	w := startWorld(t)
	const partitions = readerPartitions
	sid := sessionOf(t, "ses_leader", 0, partitions)
	notifications := w.streamID(t, bus.Stream)
	positions := "KV_" + native.PositionsBucket
	durable := scan.ReaderDurable(native.PositionsBucket, 0)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	handled := func(p *native.NativePosition) {
		p.Outcome, p.ReadSeq, p.MailboxSeq, p.SourceStreamID, p.SourceSeq = native.OutcomeHandled, 3, 3, notifications, 3
	}
	w.positionWriter(t, sid, ctxN(1)).write(t, handled)
	gap := w.positionWriter(t, sid, ctxN(2))
	last := gap.write(t, handled)
	js := w.ops.JetStream(positions)
	s, err := js.Stream(testnats.Context(t), positions)
	if err != nil {
		t.Fatalf("read %s: %v", positions, err)
	}
	if err := s.Purge(testnats.Context(t), jetstream.WithPurgeSubject("$KV."+native.PositionsBucket+"."+gap.key)); err != nil {
		t.Fatalf("purge %s's message: %v", gap.key, err)
	}
	info, err := s.Info(testnats.Context(t))
	if err != nil || info.Cluster == nil || len(info.Cluster.Replicas) == 0 {
		t.Fatalf("read %s's cluster: %+v, %v", positions, info, err)
	}
	leader, follower := info.Cluster.Leader, info.Cluster.Replicas[0].Name
	moveConsumerLeader(t, js, positions, durable, follower)

	reader, err := owner.ReadPositions(testnats.Context(t), partitions, durable, store.ReaderPosition{StreamID: w.streamID(t, positions), Seq: last}, store.WithHandled())
	if err != nil {
		t.Fatalf("the owner's position reader with the handled replay: %v", err)
	}
	t.Cleanup(reader.Stop)
	testwait.Until(t, "the replay to take the handled position below S", func() (bool, bool) {
		_, found := reader.Handled(sid, ctxN(1))
		return found, found
	})
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		done, err := reader.HandledComplete(testnats.Context(t))
		if err != nil {
			t.Fatalf("HandledComplete: %v", err)
		}
		if done {
			t.Fatalf("with the durable led from %s, a follower of %s's leader %s, HandledComplete answered true; want false until a stream leader's copy counts it", follower, positions, leader)
		}
	}
	moveConsumerLeader(t, js, positions, durable, leader)
	testwait.Until(t, "the handled replay to pass S - 1 once the durable is led from the stream's leader", func() (bool, bool) {
		done, err := reader.HandledComplete(testnats.Context(t))
		if err != nil {
			t.Fatalf("HandledComplete: %v", err)
		}
		return done, done
	})
}

// moveConsumerLeader makes the server named want the leader of stream's durable, asking its leader
// to step down with want preferred until want leads it; each read and step-down waits at most a
// second, and a step-down is asked again only once the durable has a leader that is not want.
func moveConsumerLeader(t *testing.T, js jetstream.JetStream, stream, durable, want string) {
	t.Helper()
	request, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": want}})
	if err != nil {
		t.Fatalf("encode the step-down request: %v", err)
	}
	conn := js.Conn()
	testwait.Until(t, "the durable "+durable+" to be led by "+want, func() (string, bool) {
		reply, err := conn.Request("$JS.API.CONSUMER.INFO."+stream+"."+durable, nil, time.Second)
		if err != nil {
			return "info: " + err.Error(), false
		}
		var info struct {
			Cluster *jetstream.ClusterInfo `json:"cluster"`
			Error   *jetstream.APIError    `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &info); err != nil || info.Error != nil || info.Cluster == nil || info.Cluster.Leader == "" {
			return "no leader yet: " + string(reply.Data), false
		}
		if info.Cluster.Leader == want {
			return want, true
		}
		if _, err := conn.Request("$JS.API.CONSUMER.LEADER.STEPDOWN."+stream+"."+durable, request, time.Second); err != nil {
			return "step-down: " + err.Error(), false
		}
		time.Sleep(500 * time.Millisecond)
		return info.Cluster.Leader, false
	})
}

// leadDurableFromStreamLeader makes the server that leads stream the leader of its durable too,
// so HandledComplete may count the durable's information.
func leadDurableFromStreamLeader(t *testing.T, js jetstream.JetStream, stream, durable string) {
	t.Helper()
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	info, err := s.Info(testnats.Context(t))
	if err != nil || info.Cluster == nil || info.Cluster.Leader == "" {
		t.Fatalf("read %s's leader: %+v, %v", stream, info, err)
	}
	moveConsumerLeader(t, js, stream, durable, info.Cluster.Leader)
}
