package health

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheWaitForTheCopiedBucketsUsesTheClientsCurrentConnection(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	client := parttest.ConnectOn(t, uri, logger)
	start := time.Now()
	fake := clocktest.New(start)
	done := make(chan error, 1)
	go func() {
		done <- awaitCopiedBucketsOn(t.Context(), logger, client.JS, []string{bus.CIStateBucket}, &MissingBuckets{}, fake)
	}()
	fake.AwaitArmedAt(t, "the wait's second read", start.Add(bucketWaitInterval))

	parttest.ReplaceConnection(t, client)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream as the operator: %v", err)
	}
	config, _ := bus.CopiedBucketConfig(bus.CIStateBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the CI state bucket: %v", err)
	}
	fake.Set(start.Add(bucketWaitInterval))
	testwait.Until(t, "the wait to end once its bucket is there", func() ([]time.Time, bool) {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("the wait for the copied buckets = %v, want nil once the bucket is there", err)
			}
			return nil, true
		default:
		}
		armed := fake.Armed()
		if len(armed) > 0 {
			t.Fatalf("the wait asks again at %v with its bucket there and the client on a new connection, want it ended:\n%s", armed, logs.String())
		}
		return armed, false
	})
}
