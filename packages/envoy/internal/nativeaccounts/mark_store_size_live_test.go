//go:build natslive

package nativeaccounts_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A three-copy envoy_session_ends made from its fixed settings stores the two largest end-key
// writes as they reach it through their accounts' imports. Each write carries the Nats-Request-Info
// line the import adds, which the stream counts before it strips it. The two writes are an owner's
// end (a) at MarkEndMaxBytes, from the account of an owner whose token is at its bound, under its
// 32-hex Nats-Msg-Id, and the operator's compare-and-set end (b) at MarkEndMaxBytes, through
// ENDTOOL's import, at a 19-digit sequence. Each is stored with its own header block alone.
func TestTheLargestEndKeyWritesThroughTheirImportsAreStored(t *testing.T) {
	token := strings.Repeat("o", native.MarkOwnerMaxBytes)
	sid := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1, Owners: []string{token}})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Marks: true, Partitions: 1, Owners: []string{token}})
	ctx := testnats.Context(t)

	// The bucket is made again so that its writes land at sequences of 19 digits, below the 2^62 a
	// file store keeps.
	ends := topology.SessionEndsFixedSettings().Config()
	ends.FirstSeq = 1<<62 - 8
	store, err := ops.AccountConn(nativeaccounts.StoreAccount).JetStream()
	if err != nil {
		t.Fatalf("open %s's JetStream: %v", nativeaccounts.StoreAccount, err)
	}
	if err := store.DeleteStream(ends.Name); err != nil {
		t.Fatalf("delete %s: %v", ends.Name, err)
	}
	if _, err := store.AddStream(&ends); err != nil {
		t.Fatalf("make %s from its fixed settings at three copies: %v", ends.Name, err)
	}
	if ends.Replicas != 3 {
		t.Fatalf("%s's fixed settings hold %d copies, want 3", ends.Name, ends.Replicas)
	}

	end := func(kind string) []byte {
		value, err := native.EncodeMarkEnd(native.MarkEnd{Kind: kind, N: native.JSONSequenceMax, Actor: strings.Repeat("a", native.MarkActorMaxBytes), BindingGeneration: native.JSONSequenceMax})
		if err != nil || len(value) != native.MarkEndMaxBytes {
			t.Fatalf("the longest end (%s) encodes to %d bytes, %v; want MarkEndMaxBytes, %d", kind, len(value), err, native.MarkEndMaxBytes)
		}
		return value
	}
	requireStoredBlock := func(what, stream string, seq uint64, want string) {
		t.Helper()
		block, err := ops.Leader(stream).StoredHeaderBlock(ctx, stream, seq)
		if err != nil || string(block) != want {
			t.Errorf("%s is stored at %d with the header block %q, %v; want %q, its own", what, seq, block, err, want)
		}
	}

	ownerKey, err := native.MarkEndKey(token, sid, false)
	if err != nil {
		t.Fatalf("the owner's end key: %v", err)
	}
	owner, err := jetstream.New(rig.Connect(t, 0, rig.Owners[token]))
	if err != nil {
		t.Fatalf("open the owner's JetStream: %v", err)
	}
	id := fmt.Sprintf("%032x", 0xe0d)
	put, err := owner.PublishMsg(ctx, &natsgo.Msg{Subject: "$KV." + native.EndsBucket + "." + ownerKey, Header: natsgo.Header{jetstream.MsgIDHeader: []string{id}}, Data: end(native.MarkEndCaseA)})
	if err != nil {
		t.Errorf("%s refused the owner's longest end from %s: %v", ends.Name, nativeaccounts.OwnerAccountOf(token), err)
	} else {
		requireStoredBlock("the owner's end", ends.Name, put.Sequence, "NATS/1.0\r\n"+jetstream.MsgIDHeader+": "+id+"\r\n\r\n")
	}

	opKey, err := native.MarkEndKey(token, sid, true)
	if err != nil {
		t.Fatalf("the operator's end key: %v", err)
	}
	first := stored(t, ops.AccountConn(nativeaccounts.StoreAccount), "$KV."+native.EndsBucket+"."+opKey, nil, []byte("{}"))
	if digits := len(strconv.FormatUint(first.Sequence, 10)); digits != 19 {
		t.Fatalf("the .op key's first write is at %d, %d digits; want 19", first.Sequence, digits)
	}
	seq, err := fanouttest.NewOperator(t, rig, 0, ops).End(ctx, token, sid, native.JSONSequenceMax, strings.Repeat("a", native.MarkActorMaxBytes), native.JSONSequenceMax)
	if err != nil {
		t.Fatalf("%s refused the operator's longest end through %s's import at the sequence %d: %v", ends.Name, nativeaccounts.EndToolAccount, first.Sequence, err)
	}
	requireStoredBlock("the operator's end", ends.Name, seq, "NATS/1.0\r\n"+jetstream.ExpectedLastSubjSeqHeader+": "+strconv.FormatUint(first.Sequence, 10)+"\r\n\r\n")
}
