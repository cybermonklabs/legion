package health

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACopiedBucketReadLostWithItsConnectionIsReadAgainAtTheNextTick(t *testing.T) {
	t.Parallel()
	const bucket = "listener_bucket_read_loss"
	uri := testnats.URL(t)
	direct := testnats.Connect(t, uri)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	missing := &MissingBuckets{}
	logs := &logtest.Buffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	checkCopiedBuckets(context.Background(), logger, js, []string{bucket}, missing)
	if got := missing.list(); !slices.Equal(got, []string{bucket}) {
		t.Fatalf("a read before the bucket exists left missing = %v, want [%s]", got, bucket)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)

	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + bucket)
	ticked := make(chan bucketReads, 1)
	go func() {
		ticked <- checkCopiedBuckets(context.Background(), logger, client.JS(), []string{bucket}, missing)
	}()
	testwait.Receive(t, "the hold to withhold the bucket read's reply", held.Withheld())
	hold.Cut()
	reads := testwait.Receive(t, "the tick whose bucket read the drop lost", ticked)
	if client.Connection().Status() == nats.CONNECTED {
		t.Fatalf("the tick answered %+v only once the client was connected again, want it answered while the client was disconnected", reads)
	}
	if err := reads.unread[bucket]; !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the tick whose read the drop lost left the bucket unread with %v, want bus.ErrRequestLostWithConnection", err)
	}
	if got := missing.list(); !slices.Equal(got, []string{bucket}) {
		t.Fatalf("after the lost read missing = %v, want [%s] as the last read found it", got, bucket)
	}
	if lines := logs.Lines("listener could not read whether its KV buckets exist"); !strings.Contains(lines, `"level":"WARN"`) ||
		!strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("the tick whose read the drop lost logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
	}
	hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return client.Connection().Status().String(), client.Connection().Status() == nats.CONNECTED
	})
	if reads := checkCopiedBuckets(context.Background(), logger, client.JS(), []string{bucket}, missing); !slices.Equal(reads.present, []string{bucket}) || len(missing.list()) != 0 {
		t.Fatalf("the next tick once the connection was back read %+v and left missing = %v, want the bucket present and none missing", reads, missing.list())
	}
}
