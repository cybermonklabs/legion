//go:build natslive

package topology_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Each of fan-out's buckets, made as its fixed settings declare it through the applier production
// uses, in its store account of the account layout nativeaccounts renders (fanouttest's rig), on a
// three-server cluster, stores its largest value written as fan-out's storage user writes it, from
// the JetStream-disabled fan-out account across that account's service import, under the header
// block of the write that stores it, and its value limit is that value plus the block at its
// longest, a uint64's 20 digits in each sequence it expects, plus RequestInfoHeaderMaxBytes:
// nats-server holds a message's header block and its data together to the stream's max_msg_size
// (server/stream.go, v2.15.4), and the import adds a Nats-Request-Info line to the block that a
// three-copy stream counts before it removes it (server/jetstream_cluster.go,
// processClusteredInboundMsg), as an atomic batch's message does on any stream (server/stream.go,
// processJetStreamAtomicBatchMsg). The file store marks a stored sequence's bits 62 and 63 as a
// tombstone and an erased message, so a message at 2^62 or past is acknowledged and then read as
// none; so each bucket's stream is first purged, as the store account's operator, to just below
// 2^62, and every revision a write expects takes 19 digits, the widest the file store reads back.
// envoy_fanout stores the largest authority state, FanoutAuthorityStateMaxBytes, as the last
// message of a state batch of as many messages as FanoutStateBatchHeader's longest sequence, each
// message carrying FanoutStateBatchHeader's lines, no value longer than it states: the batch id
// from internal/id, the message's sequence and the revision of the owner key whose subject the
// header names, and on the last the commit. envoy_fanout_liveness stores the largest liveness
// record, a holder of FanoutHolderMaxBytes and a term of JSONSequenceMax, through the
// compare-and-set an owner's renewal makes, jetstream.KeyValue.Update. Each store is read back at
// its sequence as the operator: the stored data is the value and the stored header block the one
// sent, without the import's line.
func TestEachFanoutBucketStoresItsLargestValueUnderItsWritesHeaderAtItsLimit(t *testing.T) {
	t.Parallel()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	state, liveness := topology.FanoutStateFixedSettings(), topology.FanoutLivenessFixedSettings()
	ops := rig.ConnectOperators(t, 0)
	operator := ops.Conn(state.Name())
	if _, err := reconcile.Apply(testnats.Context(t), operator, []topology.Store{state, liveness}); err != nil {
		t.Fatalf("make fan-out's buckets in their store account through the applier: %v", err)
	}
	legacy, err := operator.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's legacy JetStream context: %v", err)
	}
	for _, store := range []topology.Store{state, liveness} {
		testnats.AwaitStreamCopies(t, legacy, store.Name(), store.Config().Replicas)
		stream, err := ops.JetStream(store.Name()).Stream(testnats.Context(t), store.Name())
		if err != nil {
			t.Fatalf("read %s: %v", store.Name(), err)
		}
		purgedThrough := fileStoreSequenceMax - 2*uint64(stateBatchMessages(t))
		if err := stream.Purge(testnats.Context(t), jetstream.WithPurgeSequence(purgedThrough)); err != nil {
			t.Fatalf("purge %s to sequence %d: %v", store.Name(), purgedThrough, err)
		}
	}
	fanout := rig.Connect(t, 0, rig.Fanout)
	js, err := jetstream.New(fanout, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream as fan-out's storage user: %v", err)
	}
	t.Run(topology.FanoutStateBucket, func(t *testing.T) {
		requireLargestStateBatchMessageStored(t, fanout, operator, js, state)
	})
	t.Run(topology.FanoutLivenessBucket, func(t *testing.T) {
		requireLargestLivenessRenewalStored(t, operator, js, liveness)
	})
}

const fileStoreSequenceMax uint64 = 1<<62 - 1

func stateBatchMessages(t *testing.T) int {
	t.Helper()
	sequence := headerValue(t, stateBatchHeader(t, true, nil), "Nats-Batch-Sequence")
	messages, err := strconv.Atoi(sequence)
	if err != nil {
		t.Fatalf("FanoutStateBatchHeader's longest batch sequence %q is no count: %v", sequence, err)
	}
	return messages
}

func requireWidestReadable(t *testing.T, what string, revision uint64) {
	t.Helper()
	if digits := len(strconv.FormatUint(revision, 10)); revision > fileStoreSequenceMax || digits != len(strconv.FormatUint(fileStoreSequenceMax, 10)) {
		t.Fatalf("UNKNOWN: %s is at revision %d, %d digits, not among the widest the file store reads back", what, revision, digits)
	}
}

func requireLargestStateBatchMessageStored(t *testing.T, writer, operator *natsgo.Conn, js jetstream.JetStream, state topology.Store) {
	t.Helper()
	longest := stateBatchHeader(t, true, nil)
	owner, err := js.Publish(testnats.Context(t), headerValue(t, longest, jetstream.ExpectedLastSubjSeqSubjHeader), []byte("{}"))
	if err != nil {
		t.Fatalf("store the owner key FanoutStateBatchHeader names: %v", err)
	}
	requireWidestReadable(t, "the owner key FanoutStateBatchHeader names", owner.Sequence)
	value := largestAuthorityState(t)
	subject := "$KV." + topology.FanoutStateBucket + ".authority.0.P000000000"
	filler := "$KV." + topology.FanoutStateBucket + ".context.0.s.c"
	batch := id.New()
	messages := stateBatchMessages(t)
	var last native.Headers
	var answer []byte
	for sequence := 1; sequence <= messages; sequence++ {
		commit := sequence == messages
		last = stateBatchHeader(t, commit, map[string]string{
			"Nats-Batch-Id":                     batch,
			"Nats-Batch-Sequence":               strconv.Itoa(sequence),
			jetstream.ExpectedLastSubjSeqHeader: strconv.FormatUint(owner.Sequence, 10),
		})
		msg := &natsgo.Msg{Subject: filler, Header: natsgo.Header(last.Map()), Data: []byte("{}")}
		if commit {
			msg.Subject, msg.Data = subject, value
		}
		if sequence > 1 && !commit {
			if err := writer.PublishMsg(msg); err != nil {
				t.Fatalf("send message %d of the state batch: %v", sequence, err)
			}
			continue
		}
		reply, err := writer.RequestMsgWithContext(testnats.Context(t), msg)
		if err != nil {
			t.Fatalf("send message %d of the state batch: %v", sequence, err)
		}
		if !commit && len(reply.Data) > 0 {
			t.Fatalf("the stream answered the state batch's first message with %s, want it taken into the open batch", reply.Data)
		}
		answer = reply.Data
	}
	sent := headerBlockLen(t, last)
	widest := headerBlockLen(t, longest)
	var ack struct {
		Stream string              `json:"stream"`
		Seq    uint64              `json:"seq"`
		Batch  string              `json:"batch"`
		Count  int                 `json:"count"`
		Error  *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer, &ack); err != nil {
		t.Fatalf("decode the stream's answer to the state batch's commit %s: %v", answer, err)
	}
	if ack.Error != nil {
		t.Fatalf("%s refused the largest authority state, %d bytes, written across fan-out's import under a state batch message's header block of %d bytes, with a value limit of %d: %v",
			state.Name(), len(value), sent, state.Bucket.MaxValueSize, ack.Error)
	}
	if ack.Stream != state.Name() || ack.Batch != batch || ack.Count != messages {
		t.Fatalf("the stream acknowledged %s, want the batch %s of %d messages in %s", answer, batch, messages, state.Name())
	}
	requireStoredAtTheLimit(t, operator, state, ack.Seq, value, sent, widest)
}

func requireLargestLivenessRenewalStored(t *testing.T, operator *natsgo.Conn, js jetstream.JetStream, liveness topology.Store) {
	t.Helper()
	kv, err := js.KeyValue(testnats.Context(t), topology.FanoutLivenessBucket)
	if err != nil {
		t.Fatalf("open %s: %v", topology.FanoutLivenessBucket, err)
	}
	key := listenerwire.PartitionToken(listenerwire.RouterSlot)
	first, err := kv.Create(testnats.Context(t), key, []byte("{}"))
	if err != nil {
		t.Fatalf("create the router slot's liveness key: %v", err)
	}
	requireWidestReadable(t, "the router slot's liveness key", first)
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutLiveness{Holder: strings.Repeat("h", listenerwire.FanoutHolderMaxBytes), Term: native.JSONSequenceMax})
	if err != nil {
		t.Fatalf("encode the largest liveness record: %v", err)
	}
	if len(value) != listenerwire.FanoutLivenessMaxBytes {
		t.Fatalf("UNKNOWN: the largest liveness record encodes to %d bytes, want FanoutLivenessMaxBytes = %d", len(value), listenerwire.FanoutLivenessMaxBytes)
	}
	sent := headerBlockLen(t, compareAndSetHeader(first))
	revision, err := kv.Update(testnats.Context(t), key, value, first)
	if err != nil {
		t.Fatalf("%s refused the largest liveness record, %d bytes, written across fan-out's import under the compare-and-set's header block of %d bytes, with a value limit of %d: %v",
			liveness.Name(), len(value), sent, liveness.Bucket.MaxValueSize, err)
	}
	requireStoredAtTheLimit(t, operator, liveness, revision, value, sent, headerBlockLen(t, compareAndSetHeader(math.MaxUint64)))
}

func requireStoredAtTheLimit(t *testing.T, conn *natsgo.Conn, store topology.Store, seq uint64, value []byte, sent, widest int) {
	t.Helper()
	header, data := storedRecord(t, conn, store.Name(), seq)
	if !bytes.Equal(data, value) || len(header) != sent {
		t.Fatalf("%s holds a %d-byte header block and %d data bytes at %d, want the %d-byte block sent and the %d-byte value written there",
			store.Name(), len(header), len(data), seq, sent, len(value))
	}
	if len(value)+widest+topology.RequestInfoHeaderMaxBytes != int(store.Bucket.MaxValueSize) {
		t.Errorf("%s's value limit is %d, want its largest value, %d bytes, plus the write's header block at a uint64's widest revision, %d bytes, plus RequestInfoHeaderMaxBytes, %d bytes",
			store.Name(), store.Bucket.MaxValueSize, len(value), widest, topology.RequestInfoHeaderMaxBytes)
	}
}

func largestAuthorityState(t *testing.T) []byte {
	t.Helper()
	passSeq := uint64(native.JSONSequenceMax)
	state := listenerwire.FanoutAuthorityState{
		Project: "P000000000",
		Keys:    []string{},
		PassSeq: &passSeq,
		PassAt:  time.Date(2999, 12, 31, 23, 59, 59, 123456789, time.UTC),
	}
	size := func() int {
		t.Helper()
		raw, err := listenerwire.EncodeFanout(state)
		if err != nil {
			t.Fatalf("encode an authority state of %d keys: %v", len(state.Keys), err)
		}
		return len(raw)
	}
	key := func(i int) string { return fmt.Sprintf("o%07d.r", i) }
	base := size()
	state.Keys = []string{key(0)}
	one := size() - base
	count := 1 + (listenerwire.FanoutAuthorityStateMaxBytes-base-one)/(one+1)
	room := listenerwire.FanoutAuthorityStateMaxBytes - base - one - (count-1)*(one+1)
	state.Keys = make([]string, count)
	for i := range count {
		state.Keys[i] = key(i)
	}
	state.Keys[count-1] += strings.Repeat(`"`, room/2) + strings.Repeat("x", room%2)
	raw, err := listenerwire.EncodeFanout(state)
	if err != nil {
		t.Fatalf("encode the largest authority state: %v", err)
	}
	if len(raw) != listenerwire.FanoutAuthorityStateMaxBytes {
		t.Fatalf("UNKNOWN: the largest authority state encodes to %d bytes, want FanoutAuthorityStateMaxBytes = %d", len(raw), listenerwire.FanoutAuthorityStateMaxBytes)
	}
	return raw
}
