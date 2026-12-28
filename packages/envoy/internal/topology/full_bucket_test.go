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

// Three file replicas of the 90 MiB bucket exceed the shared 64 MiB /dev/shm on test actions.
func TestABucketTheProvisioningStepMadeRefusesAPutAtItsByteLimitAndKeepsEveryKey(t *testing.T) {
	t.Parallel()
	h := hubOn(t, testnats.LargeFileStoreLimit.StartCluster(t, 3))
	bucket := topology.InterestBucket
	row := rowNamed(t, "KV_"+bucket)
	if _, err := h.apply(t, []topology.Store{row}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	h.cluster.AwaitBucket(t, bucket)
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
	const mib = 1 << 20
	limit := int64((20*row.Measured.Bytes + mib - 1) / mib * mib)
	full := func(err error) bool {
		var answer *nats.APIError
		return errors.As(err, &answer) && answer.ErrorCode == 10077 && answer.Description == "maximum bytes exceeded"
	}
	stored, last, nextRecordBytes := 0, uint64(0), int64(0)
	var refusal error
	for n := 1; n <= int(limit/fullBucketValueBytes)+1; n++ {
		key := fmt.Sprintf("session-%d", n)
		value := fullBucketValue(n)
		nextRecordBytes = int64(topology.StoredRecordBytes(len(testnats.KVSubject(bucket, key)), 0, fullBucketValueBytes))
		refusal = testwait.Until(t, fmt.Sprintf("%s stored, or bucket %s too full to store it", key, bucket), func() (error, bool) {
			revision, err := kv.Put(key, value)
			if err == nil {
				last = revision
			}
			if !full(err) {
				return err, true
			}
			info, readErr := h.admin.StreamInfo(row.Name())
			if readErr != nil {
				t.Fatalf("read stream %s after a refused put: %v", row.Name(), readErr)
			}
			return err, info.Config.MaxBytes-int64(info.State.Bytes) < nextRecordBytes
		})
		if refusal != nil {
			break
		}
		stored = n
	}
	if !full(refusal) {
		t.Fatalf("after %d stored keys of %d B under the expected byte limit of %d B the put answered %v, want nats-server's full-store refusal (10077, maximum bytes exceeded)", stored, fullBucketValueBytes, limit, refusal)
	}
	if stored == 0 {
		t.Fatal("the bucket refused the first key")
	}
	h.cluster.AwaitStreamStored(t, "$G", row.Name(), 3, last)
	info, err := h.admin.StreamInfo(row.Name())
	if err != nil {
		t.Fatalf("read stream %s: %v", row.Name(), err)
	}
	if info.Config.MaxBytes != limit {
		t.Fatalf("stream %s has a byte limit of %d B, want %d B from twice its tenfold measured stock rounded up to a MiB", row.Name(), info.Config.MaxBytes, limit)
	}
	if room := limit - int64(info.State.Bytes); room < 0 || room >= nextRecordBytes {
		t.Fatalf("the full bucket holds %d B under its byte limit of %d B, want less than one more %d B record of room", info.State.Bytes, limit, nextRecordBytes)
	}
	if info.State.Msgs != uint64(stored) {
		t.Fatalf("the full bucket holds %d records, want the %d keys it took", info.State.Msgs, stored)
	}
	for n := 1; n <= stored; n++ {
		key := fmt.Sprintf("session-%d", n)
		entry, err := h.admin.GetLastMsg(row.Name(), testnats.KVSubject(bucket, key))
		if err != nil {
			t.Fatalf("read stored key %s: %v", key, err)
		}
		if !slices.Equal(entry.Data, fullBucketValue(n)) {
			t.Fatalf("stored key %s holds another value than it was put with", key)
		}
	}
}
