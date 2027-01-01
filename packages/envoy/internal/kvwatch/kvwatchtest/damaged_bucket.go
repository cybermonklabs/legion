package kvwatchtest

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// StartDamagedBucket starts a server of t's own with a file-backed bucket that holds rows, each a key and
// its value, and returns a connection to it. The server lists the key whose value is damaged, and cannot
// read its record.
func StartDamagedBucket(t testing.TB, bucket, damaged string, rows ...[2]string) *nats.Conn {
	t.Helper()
	server, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage})
	if err != nil {
		t.Fatalf("create bucket %s: %v", bucket, err)
	}
	for _, row := range rows {
		if _, err := kv.Create(row[0], []byte(row[1])); err != nil {
			t.Fatalf("create %s: %v", row[0], err)
		}
	}
	server.FlipStored(t, "KV_"+bucket, []byte(damaged))
	return testnats.Connect(t, server.URL())
}
