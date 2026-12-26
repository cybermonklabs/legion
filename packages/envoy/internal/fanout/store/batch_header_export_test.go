//go:build natslive

package store

import (
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// WriteLargestStateBatchForTest sends the longest batch through commitBatchSequence, the writer
// used by checkpoint, authority-floor and nonce writes. Its last message carries value at key,
// and, when witness is set, the checkpoint witness of the owner revision and identity. It returns
// the stored sequence and the last message's header length, built by the writer's stateBatchHeader.
func WriteLargestStateBatchForTest(t testing.TB, js jetstream.JetStream, ownerRevision uint64, key string, value []byte, witness bool, identity string) (uint64, int) {
	t.Helper()
	ownerSubject := stateSubject(OwnerKey(listenerwire.RouterSlot))
	entries := make([]batchEntry, maxBatchMessages)
	for i := range entries {
		entries[i] = batchEntry{key: ContextPrefix(listenerwire.RouterSlot) + "ses_header.context", value: []byte("{}")}
	}
	last := batchEntry{key: key, value: value}
	if witness {
		last.witness = &checkpointWitness{stored: ownerRevision, identity: identity}
	}
	entries[len(entries)-1] = last
	sequence, err := commitBatchSequence(t.Context(), handles{js: js}, ownerSubject, ownerRevision, entries)
	if err != nil {
		t.Fatalf("send the largest state batch through commitBatchSequence: %v", err)
	}
	header := stateBatchHeader(string(make([]byte, 32)), maxBatchMessages, ownerSubject, ownerRevision, last, true)
	if witness && (!native.ValidStreamID(identity) || len(identity) != native.StreamIDMaxBytes) {
		t.Fatalf("the witness's identity has %d bytes, want a valid identity of %d", len(identity), native.StreamIDMaxBytes)
	}
	return sequence, headerBlockBytes(header)
}
