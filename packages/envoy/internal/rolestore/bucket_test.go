package rolestore_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStoreContract(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	client := bustest.Client(t, cluster.URL(), bustest.AnsweredOnTheWallClock(t)...)
	n := 0
	storetest.TestBucket(t, func(t *testing.T) roleservice.Bucket {
		n++
		config := &nats.KeyValueConfig{Bucket: fmt.Sprintf("contract_%d", n), Replicas: 3, Storage: nats.FileStorage}
		cluster.CreateKeyValue(t, client.Connection(), config)
		bucket, err := rolestore.OpenBucket(testwait.Context(t), client, config.Bucket)
		if err != nil {
			t.Fatal(err)
		}
		return bucket
	})
}

// The server says "not found" for a record in a block that it cannot open. A role whose lease is read
// that way has a holder.
func TestARecordThatCannotBeReadIsNotAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	const name, stream, leader = "unreadable", "KV_unreadable", 2
	cluster := testnats.StartCluster(t, 3)
	client := bustest.Client(t, cluster.URL(), bustest.AnsweredOnTheWallClock(t)...)
	// A small limit gives small blocks, so four fillers close the one that holds the record.
	kv := cluster.CreateKeyValue(t, client.Connection(), &nats.KeyValueConfig{
		Bucket: name, Replicas: 3, Storage: nats.FileStorage, History: 1, MaxBytes: 100_000,
	})
	if _, err := kv.Put("role", []byte("held")); err != nil {
		t.Fatal(err)
	}
	var last uint64
	for range 4 {
		revision, err := kv.Put("filler", make([]byte, 10_000))
		if err != nil {
			t.Fatal(err)
		}
		last = revision
	}
	cluster.AwaitStreamStored(t, "$G", stream, 3, last)
	server := cluster.Servers[leader]
	block := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "1.blk")
	server.Stop(t)
	if err := os.Chmod(block, 0); err != nil {
		t.Fatal(err)
	}
	server.Start(t)
	cluster.AwaitReady(t)
	cluster.AwaitStreamStored(t, "$G", stream, 3, last)
	cluster.MoveStreamLeader(t, stream, leader)

	bucket, err := rolestore.OpenBucket(testwait.Context(t), client, name)
	if err != nil {
		t.Fatal(err)
	}
	if record, err := bucket.Read(testwait.Context(t), "role"); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("the record is read as %+v (%v), want ErrUnreadableSubject", record, err)
	}
	if record, err := bucket.Read(testwait.Context(t), "nobody"); err != nil || record.Found {
		t.Errorf("a key that nobody wrote is read as %+v (%v), want none", record, err)
	}
	if err := os.Chmod(block, 0o640); err != nil {
		t.Fatal(err)
	}
	if record, err := bucket.Read(testwait.Context(t), "role"); err != nil || string(record.Value) != "held" {
		t.Errorf("once its block opens again the record is read as %+v (%v)", record, err)
	}
}
