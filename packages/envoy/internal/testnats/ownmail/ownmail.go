// Package ownmail has what a live test of a session's own mail needs beside the message servers: the stores of fan-out
// and the read service, and the start of each of the two.
package ownmail

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// StreamID is the id that CreateStores gives the stream name.
func StreamID(name string) string { return "the-" + strings.ToLower(name) }

// CreateStores makes the stores that fan-out and the read service use, on three servers each. Of the projects, private
// alone is private.
func CreateStores(t testing.TB, admin *nats.Conn, private string) {
	t.Helper()
	all := map[string]nats.StreamConfig{
		bus.Stream: {
			Name: bus.Stream, Subjects: slices.Concat(bus.StreamSubjects(), []string{native.SessionListPrefix + ">", native.DeadLetterPrefix + ">"}),
			Storage: nats.FileStorage, Discard: nats.DiscardNew, DenyDelete: true, DenyPurge: true,
		},
		"KV_" + native.TransfersBucket: topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.TransfersBucket, History: 1, Storage: nats.FileStorage}}.Config(),
	}
	for _, store := range topology.Declared() {
		switch store.Name() {
		case native.MailboxStream, "KV_" + native.FanoutBucket, "KV_" + topology.FanoutLivenessBucket, "KV_" + topology.SessionRecordsBucket,
			"KV_" + topology.PrivateProjectsBucket, "KV_" + topology.PresenceBucket:
			all[store.Name()] = store.Config()
		}
	}
	if len(all) != 8 {
		t.Fatalf("the topology declares %q, and fan-out and the read service need 6 stores of it", slices.Sorted(maps.Keys(all)))
	}
	for name, made := range all {
		made.Replicas, made.MaxBytes = 3, 64<<20
		made.Metadata = maps.Clone(made.Metadata)
		if made.Metadata == nil {
			made.Metadata = map[string]string{}
		}
		made.Metadata[bus.StreamIDMetadataKey] = StreamID(name)
		testnats.CreateStreamOn(t, admin, made)
	}
	now := time.Now()
	running, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now.Add(-time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	Put(t, admin, native.PresenceBucket, native.ReadServiceKey, running)
	Put(t, admin, topology.PrivateProjectsBucket, private, []byte("123 committed"))
	Put(t, admin, topology.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, []byte(now.UTC().Format(time.RFC3339)))
}

// CompareLists writes what the read service stores once it has compared every session's list with fan-out's, and before
// which it says of no message that it was handled. Fan-out's record of the log's loss is in the store before.
func CompareLists(t testing.TB, admin *nats.Conn) {
	t.Helper()
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := js.GetLastMsg("KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+key)
	if err != nil {
		t.Fatal(err)
	}
	loss, err := native.DecodeFanoutLoss(kept.Data)
	if err != nil {
		t.Fatal(err)
	}
	done, err := stores.EncodeCompared(stores.Compared{LogID: loss.StreamID + "." + loss.Value, RecordsID: StreamID("KV_" + topology.SessionRecordsBucket)})
	if err != nil {
		t.Fatal(err)
	}
	duty, err := stores.EncodeDuty(stores.Duty{Holder: strings.Repeat("a", 32), Since: 1, DoneFor: done, FirstSeen: done})
	if err != nil {
		t.Fatal(err)
	}
	Put(t, admin, topology.SessionRecordsBucket, "duty.lists", duty)
}

// Put writes the first value of key in bucket.
func Put(t testing.TB, admin *nats.Conn, bucket, key string, value []byte) {
	t.Helper()
	if _, err := kvpublish.Update(testnats.Context(t), admin, "$KV."+bucket+"."+key, value, 0); err != nil {
		t.Fatalf("put %s in %s: %v", key, bucket, err)
	}
}

// Run runs the service who until stop is called or the test ends, and returns once handler says that it is ready.
func Run(t testing.TB, who string, run func(ctx context.Context) error, handler http.Handler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	over := make(chan struct{})
	var ended error
	go func() {
		defer close(over)
		ended = run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, who+" to stop", over)
	})
	testwait.Eventually(t, who+" to be ready", func() bool {
		select {
		case <-over:
			t.Fatalf("%s has stopped: %v", who, ended)
		default:
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return answer.Code == http.StatusOK
	})
	return func() {
		cancel()
		testwait.Receive(t, who+" to stop", over)
	}
}
