package kvwatchtest

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
)

// SmallBlocks is a file-backed bucket whose stream starts a new message block after 32 kB, for CloseNewest.
func SmallBlocks(bucket string) *nats.KeyValueConfig {
	return &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, MaxBytes: 100_000}
}

// CloseNewest stores value under key as the newest record of a SmallBlocks bucket, in a message block apart
// from the older records and from the later ones, and restarts server so that it cannot open that block. The
// server then lists the key, cannot read its record, and lets no new consumer past it. open gives the block
// back. It skips t as root, which opens every file.
func CloseNewest(t testing.TB, server *testnats.Server, bucket, key, value string) (open func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root opens a file that has no permissions")
	}
	js, err := testnats.Connect(t, server.URL()).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bucket)
	if err != nil {
		t.Fatalf("open bucket %s: %v", bucket, err)
	}
	const filler = "filler"
	put := func(key string, value []byte) {
		if _, err := kv.Put(key, value); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	startBlock := func() {
		for range 4 {
			put(filler, make([]byte, 10_000))
		}
	}
	startBlock()
	put(key, []byte(value))
	startBlock()
	if err := js.PurgeStream("KV_"+bucket, &nats.StreamPurgeRequest{Subject: testnats.KVSubject(bucket, filler)}); err != nil {
		t.Fatalf("purge the filler: %v", err)
	}
	server.Stop(t)
	block := blockOf(t, filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", "KV_"+bucket, "msgs"), value)
	permit := func(mode os.FileMode) {
		if err := os.Chmod(block, mode); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("set the permissions of %s to %v: %v", block, mode, err)
		}
	}
	permit(0)
	open = func() { permit(0o640) }
	t.Cleanup(open)
	server.Start(t)
	return open
}

func blockOf(t testing.TB, messages, value string) string {
	t.Helper()
	blocks, err := filepath.Glob(filepath.Join(messages, "*.blk"))
	if err != nil {
		t.Fatalf("list the message blocks: %v", err)
	}
	var holding []string
	for _, block := range blocks {
		stored, err := os.ReadFile(block)
		if err != nil {
			t.Fatalf("read a message block: %v", err)
		}
		if bytes.Contains(stored, []byte(value)) {
			holding = append(holding, block)
		}
	}
	if len(holding) != 1 || len(blocks) < 3 {
		t.Fatalf("of the message blocks %v, %v hold %q; want one, with a block before it and one after it", blocks, holding, value)
	}
	return holding[0]
}
