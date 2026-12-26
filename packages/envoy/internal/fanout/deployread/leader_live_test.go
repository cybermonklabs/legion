//go:build natslive

package deployread_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/deployread"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The live mode reads each owner key and each checkpoint at envoy_fanout's leader, by a stream
// message get naming last_by_subj, and never by a direct get, which any copy of the bucket answers:
// a copy behind the key's last write answers an older checkpoint or no owner, and the read would
// revert a healthy apply. It takes what the leader answers, a key that holds no value as none, and
// the pass records stored from the apply on, walked back along the pass chain through a validation
// record, oldest first.
func TestTheDeployReadReadsItsKeysAtTheLeader(t *testing.T) {
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{StoreRoom: fanouttest.ReplicaLossStoreRoom})
	fanouttest.RequireStoresInMemory(t, rig)
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	ctx := testnats.Context(t)

	control := uint64(5)
	values := map[string][]byte{
		store.OwnerKey(0):             encodeFanout(t, listenerwire.FanoutOwner{Term: 2, Holder: "envoy-fanout-a", Phase: listenerwire.FanoutPhaseActive, CopyFenceSeq: 3, MailboxFenceSeq: 4, ControlFenceSeq: &control}),
		listenerwire.CheckpointKey(0): encodeFanout(t, listenerwire.FanoutCheckpoint{SourceStreamID: "notifications", SourceSeq: 9, MailboxStreamID: "mailboxes"}),
		store.OwnerKey(1):             encodeFanout(t, listenerwire.FanoutOwner{Term: 1, Holder: "envoy-fanout-b", Phase: listenerwire.FanoutPhaseActive, CopyFenceSeq: 6, MailboxFenceSeq: 7}),
	}
	readinessBody, err := json.Marshal(listenerwire.Health{Service: listenerwire.FanoutReadinessService, Partitions: 2, Status: listenerwire.HealthHealthy})
	if err != nil {
		t.Fatal(err)
	}
	values["readiness"] = readinessBody
	state, err := ops.JetStream(fanouttest.StateStream).KeyValue(ctx, topology.FanoutStateBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutStateBucket, err)
	}
	for key, value := range values {
		if _, err := state.Put(ctx, key, value); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	readinessStored, err := state.Get(ctx, "readiness")
	if err != nil {
		t.Fatal(err)
	}

	writer, err := jetstream.New(rig.Connect(t, 2, rig.Writer))
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	publish := func(msg *natsgo.Msg) bus.SubjectMessage {
		t.Helper()
		ack, err := writer.PublishMsg(ctx, msg)
		if err != nil {
			t.Fatalf("store a message on %s: %v", msg.Subject, err)
		}
		stored, err := ops.Leader(bus.Stream).MessageAt(ctx, bus.Stream, ack.Sequence)
		if err != nil {
			t.Fatalf("read the message at %d: %v", ack.Sequence, err)
		}
		return stored
	}
	pass := func(predecessor uint64) bus.SubjectMessage {
		t.Helper()
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{
			PredecessorSeq: predecessor, AuthorityIndexSeq: 1,
			Projects:        []listenerwire.CatchupPassProject{{Project: "INFRA", Outcome: listenerwire.CatchupPassSucceeded}},
			ControlStreamID: "control", NotificationsStreamID: "notifications", CoveredSeq: 1, CoveredAt: time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("encode a pass record: %v", err)
		}
		return publish(&natsgo.Msg{Subject: native.AuthorityPassSubject, Data: body})
	}
	before := pass(0)
	appliedAt := before.Time.Add(time.Nanosecond)
	validation := publish(&natsgo.Msg{Subject: native.AuthorityPassSubject, Header: natsgo.Header{
		listenerwire.CatchupAuthorityValidationHeader: {native.FormatSequence(before.Sequence)},
	}})
	first := pass(validation.Sequence)
	second := pass(first.Sequence)

	conn, proxy := rig.ConnectFanout(t, 1)
	gets := map[string]*testnats.RecordedAnswers{}
	for p := range uint32(2) {
		for _, key := range []string{store.OwnerKey(p), listenerwire.CheckpointKey(p)} {
			gets[key] = proxy.RecordAnswers(fanouttest.MessageGet(fanouttest.StateStream), `"last_by_subj":"`+fanouttest.StateSubject(key)+`"`)
		}
	}
	gets["readiness"] = proxy.RecordAnswers(fanouttest.MessageGet(fanouttest.StateStream), `"last_by_subj":"`+fanouttest.StateSubject("readiness")+`"`)
	proxy.TakeSubjects(t)
	clk := clocktest.New(time.Now())
	clk.MoveAtEachArm(t)
	records, err := deployread.Read(ctx, deployread.Stack{Client: &bus.Client{Conn: conn}, Partitions: 2, Clock: clk, Log: slog.Default()}, appliedAt)
	if err != nil {
		t.Fatalf("the live mode's read: %v", err)
	}

	for _, subject := range proxy.TakeSubjects(t) {
		if strings.HasPrefix(subject, "$JS.API.DIRECT.GET.") {
			t.Errorf("the live mode sent a direct get, %s, which any copy of the stream answers", subject)
		}
	}
	for key, recorded := range gets {
		reads := 1
		if strings.HasPrefix(key, "checkpoint.") {
			reads = 2
		}
		if got := len(recorded.Answers()); got < reads {
			t.Errorf("the live mode sent %d stream message gets of %s naming last_by_subj, want one for each of its %d reads", got, key, reads)
		}
	}
	if got := records.Readiness; !bytes.Equal(got.Data, readinessStored.Value()) || got.Seq != readinessStored.Revision() || !got.Time.Equal(readinessStored.Created()) {
		t.Errorf("readiness read %+v, want server-stored sequence %d, time %s and body %q", got, readinessStored.Revision(), readinessStored.Created(), readinessStored.Value())
	}
	dir := t.TempDir()
	if err := records.Write(dir); err != nil {
		t.Fatal(err)
	}
	replayed, err := deployread.ReadRecords(dir)
	if err != nil {
		t.Fatal(err)
	}
	window, err := replayed.Window()
	if err != nil {
		t.Fatal(err)
	}
	if got := window.Readiness; !bytes.Equal(got.Data, readinessStored.Value()) || got.Seq != readinessStored.Revision() || !got.Time.Equal(readinessStored.Created()) {
		t.Errorf("recorded readiness read %+v, want server-stored sequence %d, time %s and body %q", got, readinessStored.Revision(), readinessStored.Created(), readinessStored.Value())
	}
	if len(records.Owners) != 2 || len(records.Readings[0].Checkpoints) != 2 || len(records.Readings[1].Checkpoints) != 2 {
		t.Fatalf("the live mode read %d owner keys and %d and %d checkpoints, want each of 2 partitions'", len(records.Owners), len(records.Readings[0].Checkpoints), len(records.Readings[1].Checkpoints))
	}
	for p, owner := range records.Owners {
		if want := values[store.OwnerKey(uint32(p))]; !bytes.Equal(owner, want) {
			t.Errorf("the live mode read partition %d's owner key as %q, want %q", p, owner, want)
		}
	}
	for i, reading := range records.Readings {
		for p, checkpoint := range reading.Checkpoints {
			if want := values[listenerwire.CheckpointKey(uint32(p))]; !bytes.Equal(checkpoint, want) {
				t.Errorf("the live mode read partition %d's checkpoint in reading %d as %q, want %q", p, i+1, checkpoint, want)
			}
		}
	}
	var passes []uint64
	for _, stored := range records.Passes {
		passes = append(passes, stored.Seq)
	}
	if want := []uint64{first.Sequence, second.Sequence}; !slices.Equal(passes, want) {
		t.Errorf("the live mode read the pass records at %v, want those stored from the apply on, %v", passes, want)
	}
}

func encodeFanout[T listenerwire.FanoutWireType](t *testing.T, v T) []byte {
	t.Helper()
	data, err := listenerwire.EncodeFanout(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	return data
}
