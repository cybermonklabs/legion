//go:build natslive

package store_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The real state-batch writer, commitBatchSequence, stores its largest authority state and its
// longest header, a witnessed checkpoint's, through FANOUT's service import into STORE on R3 at
// the production limits. Every batch has 1,000 messages and the owner revision has 19 digits,
// the widest sequence the file store reads back. The file stores stay on the memory filesystem.
// The operator receives each last message before JetStream strips Nats-Request-Info, then reads
// the stored message back, so both the arrived and stored header blocks are measured. Owner-key
// and liveness CAS writes use jetstream.KeyValue.Update, not bus.PutKey, and their received and
// stored blocks prove the one expected-subject-sequence line each carries at that revision.
func TestTheRealLargestFanoutWritesFitTheirProductionLimitsAcrossTheImport(t *testing.T) {
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{StoreRoom: 16 << 20})
	fanouttest.RequireStoresInMemory(t, rig)
	ops := rig.ConnectOperators(t, 0)
	state, liveness := topology.FanoutStateFixedSettings(), topology.FanoutLivenessFixedSettings()
	if _, err := reconcile.Apply(testnats.Context(t), ops.Conn(state.Name()), []topology.Store{state, liveness}); err != nil {
		t.Fatalf("apply the production bucket rows: %v", err)
	}
	legacy, err := ops.Conn(state.Name()).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []topology.Store{state, liveness} {
		testnats.AwaitStreamCopies(t, legacy, row.Name(), row.Config().Replicas)
		s, err := ops.JetStream(row.Name()).Stream(testnats.Context(t), row.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Purge(testnats.Context(t), jetstream.WithPurgeSequence((1<<62)-10_000)); err != nil {
			t.Fatalf("set %s's next sequence to 19 digits: %v", row.Name(), err)
		}
		if s.CachedInfo().Config.MaxMsgSize != row.Config().MaxMsgSize {
			t.Fatalf("%s's deployed limit differs from its production row", row.Name())
		}
	}
	conn := rig.Connect(t, 0, rig.Fanout)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ownerKey := store.OwnerKey(listenerwire.RouterSlot)
	ownerSubject := stateSubject(ownerKey)
	owner, err := js.Publish(testnats.Context(t), ownerSubject, []byte("{}"))
	if err != nil {
		t.Fatalf("create the owner key: %v", err)
	}
	ownerKV, err := js.KeyValue(testnats.Context(t), topology.FanoutStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	ownerSub := longestWriteSubscription(t, ops.Conn(state.Name()), ownerSubject)
	ownerRevision, err := ownerKV.Update(testnats.Context(t), ownerKey, []byte("{}"), owner.Sequence)
	if err != nil {
		t.Fatalf("update the owner key through jetstream.KeyValue.Update: %v", err)
	}
	measureRealWrite(t, ops, ownerSub, state, ownerRevision, []byte("{}"), 70)
	identity := strings.Repeat("s", native.StreamIDMaxBytes)
	for _, row := range []struct {
		name, key string
		value     []byte
		witness   bool
	}{
		{"authority commit", store.AuthorityKey(listenerwire.RouterSlot, "P000000000"), largestRealBatchAuthority(t), false},
		{"witnessed checkpoint commit", listenerwire.CheckpointKey(listenerwire.RouterSlot), []byte("{}"), true},
	} {
		sub := longestWriteSubscription(t, ops.Conn(state.Name()), stateSubject(row.key))
		sequence, header := store.WriteLargestStateBatchForTest(t, js, ownerRevision, row.key, row.value, row.witness, identity)
		t.Logf("real %s: owner revision %d, stored sequence %d", row.name, ownerRevision, sequence)
		measureRealWrite(t, ops, sub, state, sequence, row.value, header)
	}
	kv, err := js.KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatal(err)
	}
	key := listenerwire.PartitionToken(listenerwire.RouterSlot)
	first, err := kv.Create(testnats.Context(t), key, []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: strings.Repeat("h", listenerwire.FanoutHolderMaxBytes), Term: native.JSONSequenceMax})
	if err != nil || len(value) != listenerwire.FanoutLivenessMaxBytes {
		t.Fatalf("encode the largest liveness value: %d bytes, %v", len(value), err)
	}
	sub := longestWriteSubscription(t, ops.Conn(liveness.Name()), "$KV."+topology.FanoutLivenessBucket+"."+key)
	revision, err := kv.Update(testnats.Context(t), key, value, first)
	if err != nil {
		t.Fatalf("renew the largest liveness value through jetstream.KeyValue.Update: %v", err)
	}
	measureRealWrite(t, ops, sub, liveness, revision, value, 70)
}

func longestWriteSubscription(t *testing.T, conn *natsgo.Conn, subject string) *natsgo.Subscription {
	t.Helper()
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return sub
}

func measureRealWrite(t *testing.T, ops fanouttest.Operators, sub *natsgo.Subscription, row topology.Store, sequence uint64, value []byte, headerBytes int) {
	t.Helper()
	arrived, err := sub.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("receive %s's real write in the store account: %v", row.Name(), err)
	}
	blockBytes := func(header natsgo.Header) int {
		n := len("NATS/1.0\r\n") + len("\r\n")
		for name, values := range header {
			for _, value := range values {
				n += len(name) + len(": ") + len(value) + len("\r\n")
			}
		}
		return n
	}
	record := (&world{ops: ops}).rawRecord(t, row.Name(), "the real writer", row.Name(), map[string]any{"seq": sequence})
	header, err := natsgo.DecodeHeadersMsg(record.header)
	if err != nil {
		t.Fatalf("decode the stored header block: %v", err)
	}
	message := &jetstream.RawStreamMsg{Header: header, Data: record.data}
	if !bytes.Equal(message.Data, value) || len(record.header) != headerBytes {
		t.Fatalf("%s stores raw header=%d data=%d, want header=%d and the %d-byte value", row.Name(), len(record.header), len(message.Data), headerBytes, len(value))
	}
	ri := arrived.Header.Get("Nats-Request-Info")
	if !strings.Contains(ri, `"acc":"FANOUT"`) || message.Header.Get("Nats-Request-Info") != "" {
		t.Fatalf("request info arrived as %q and stored as %q", ri, message.Header.Get("Nats-Request-Info"))
	}
	if arrived.Header.Get("Nats-Batch-Id") == "" {
		if len(message.Header) != 1 || message.Header.Get(jetstream.ExpectedLastSubjSeqHeader) == "" {
			t.Fatalf("jetstream.KeyValue.Update stored %v, want only the expected-subject-sequence line", message.Header)
		}
	}
	if len(value)+blockBytes(arrived.Header) > int(row.Bucket.MaxValueSize) {
		t.Fatalf("the arrived header and value exceed %s's production limit %d", row.Name(), row.Bucket.MaxValueSize)
	}
	if len(value)+headerBytes+topology.RequestInfoHeaderMaxBytes > int(row.Bucket.MaxValueSize) {
		t.Fatalf("the real write with RequestInfoHeaderMaxBytes exceeds %s's production limit", row.Name())
	}
	t.Logf("REAL-WRITE %s sequence=%d stored-header=%d arrived-header=%d body=%d max_msg_size=%d request-info=%s headers=%v", row.Name(), sequence, headerBytes, blockBytes(arrived.Header), len(value), row.Bucket.MaxValueSize, ri, message.Header)
}

func largestRealBatchAuthority(t *testing.T) []byte {
	t.Helper()
	passSeq := uint64(native.JSONSequenceMax)
	state := listenerwire.FanoutAuthorityState{Project: "P000000000", Keys: []string{}, PassSeq: &passSeq, PassAt: time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC)}
	encode := func() []byte {
		raw, err := listenerwire.EncodeFanout(state)
		if err != nil {
			t.Fatalf("encode the largest authority state: %v", err)
		}
		return raw
	}
	base := len(encode())
	state.Keys = []string{fmt.Sprintf("o%07d.r", 0)}
	one := len(encode()) - base
	count := 1 + (listenerwire.FanoutAuthorityStateMaxBytes-base-one)/(one+1)
	room := listenerwire.FanoutAuthorityStateMaxBytes - base - one - (count-1)*(one+1)
	state.Keys = make([]string, count)
	for i := range count {
		state.Keys[i] = fmt.Sprintf("o%07d.r", i)
	}
	state.Keys[count-1] += strings.Repeat(`"`, room/2) + strings.Repeat("x", room%2)
	raw := encode()
	if len(raw) != listenerwire.FanoutAuthorityStateMaxBytes {
		t.Fatalf("largest authority state=%d bytes, want %d", len(raw), listenerwire.FanoutAuthorityStateMaxBytes)
	}
	return raw
}
