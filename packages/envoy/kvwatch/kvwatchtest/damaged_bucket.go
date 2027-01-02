package kvwatchtest

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
)

// StartDamagedBucket starts a server of t's own with a file-backed bucket that holds rows, each a key and
// its value, and returns a connection to it. The server lists the key whose value is damaged, and cannot
// read its record.
func StartDamagedBucket(t testing.TB, bucket, damaged string, rows ...[2]string) *nats.Conn {
	t.Helper()
	return StartDamaged(t, nats.KeyValueConfig{Bucket: bucket}, []string{damaged}, rows...)
}

// StartDamaged is StartDamagedBucket with a bucket of config, and with each of the values in damaged
// damaged. Where the bucket keeps a history, rows can name a key again.
func StartDamaged(t testing.TB, config nats.KeyValueConfig, damaged []string, rows ...[2]string) *nats.Conn {
	t.Helper()
	server, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	config.Storage = nats.FileStorage
	kv, err := js.CreateKeyValue(&config)
	if err != nil {
		t.Fatalf("create bucket %s: %v", config.Bucket, err)
	}
	for _, row := range rows {
		if _, err := kv.Put(row[0], []byte(row[1])); err != nil {
			t.Fatalf("put %s: %v", row[0], err)
		}
	}
	bodies := make([][]byte, len(damaged))
	for i, value := range damaged {
		bodies[i] = []byte(value)
	}
	server.FlipStored(t, "KV_"+config.Bucket, bodies...)
	return testnats.Connect(t, server.URL())
}
