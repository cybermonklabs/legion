package topology_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const fullBucketValueBytes = 256 << 10

func fullBucketValue(n int) []byte {
	return slices.Repeat([]byte{byte('a' + n%26)}, fullBucketValueBytes)
}

// The interest bucket as the provisioning makes it from its row (the operator's buckets create,
// then the apply, which adopts it), at the row's own byte limit, refuses the put that would pass
// that limit with nats-server's full-store answer (10077, maximum bytes exceeded), which a
// program's bucket handle (bus.KeyValue) passes on, and keeps every key it took, each with its
// value. Each stored record is larger than its value, so the limit holds fewer than limit ÷ value
// size of them, and the put after that many must be refused. The break it catches is a row whose
// bucket takes a put past its limit, which a row with no byte limit does.
func TestABucketTheProvisioningStepMadeRefusesAPutAtItsByteLimitAndKeepsEveryKey(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	bucket := topology.InterestBucket
	row := rowNamed(t, "KV_"+bucket)
	h.applied(t, []topology.Store{row})
	conn := testnats.Connect(t, h.cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := bus.OpenKeyValue(testwait.Context(t), conn, js, bucket)
	if err != nil {
		t.Fatalf("open the bucket %s: %v", bucket, err)
	}
	limit := row.Bucket.MaxBytes
	stored := 0
	var refusal error
	for n := 1; n <= int(limit/fullBucketValueBytes)+1; n++ {
		if _, err := kv.Put(fmt.Sprintf("session-%d", n), fullBucketValue(n)); err != nil {
			refusal = err
			break
		}
		stored = n
	}
	var answer *nats.APIError
	if !errors.As(refusal, &answer) || answer.ErrorCode != 10077 || answer.Description != "maximum bytes exceeded" {
		t.Fatalf("after %d stored keys of %d B under the row's byte limit of %d B the put answered %v, want nats-server's full-store refusal (10077, maximum bytes exceeded)", stored, fullBucketValueBytes, limit, refusal)
	}
	if stored == 0 {
		t.Fatal("the bucket refused the first key")
	}
	info, err := h.admin.StreamInfo(row.Name())
	if err != nil {
		t.Fatalf("read stream %s: %v", row.Name(), err)
	}
	if info.State.Msgs != uint64(stored) {
		t.Fatalf("the full bucket holds %d records, want the %d keys it took", info.State.Msgs, stored)
	}
	reader, err := h.admin.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open the bucket %s: %v", bucket, err)
	}
	for n := 1; n <= stored; n++ {
		key := fmt.Sprintf("session-%d", n)
		entry, err := reader.Get(key)
		if err != nil {
			t.Fatalf("read stored key %s: %v", key, err)
		}
		if !slices.Equal(entry.Value(), fullBucketValue(n)) {
			t.Fatalf("stored key %s holds another value than it was put with", key)
		}
	}
}
