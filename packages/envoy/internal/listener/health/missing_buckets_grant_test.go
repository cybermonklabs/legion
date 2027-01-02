package health

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func refusedBucketReads(trace string, cid uint64, bucket string) int {
	connection := fmt.Sprintf(" cid:%d ", cid)
	refusal := `->> [-ERR Permissions Violation for Publish to "$JS.API.STREAM.INFO.KV_` + bucket + `"]`
	count := 0
	for line := range strings.SplitSeq(trace, "\n") {
		if strings.Contains(line, refusal) && (cid == 0 || strings.Contains(line, connection)) {
			count++
		}
	}
	return count
}

func TestAStartWaitsThroughARequiredBucketGrantBackoff(t *testing.T) {
	t.Parallel()
	const bucket = bus.CIStateBucket
	const subject = "$JS.API.STREAM.INFO.KV_" + bucket
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, ">")
	start := time.Now()
	fake := clocktest.New(start)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test-machine", logs)
	client, err := bus.Connect([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithLogger(logger.Slog()), bus.WithReconnectErrClock(fake.Now))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	if _, err := bus.CreateCopiedBucket(t.Context(), client.Conn, client.JS(), bucket, 1); err != nil {
		t.Fatalf("create the required bucket: %v", err)
	}
	grant.Grant(t, "$JS.API.INFO")
	cid, err := client.Conn.GetClientID()
	if err != nil {
		t.Fatalf("read the listener connection's ID: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- awaitCopiedBucketsOn(ctx, logger, client.JS, []string{bucket}, &MissingBuckets{}, fake)
	}()
	const backoff = bus.CopiedBucketNoGrantBackoff
	fake.AwaitArmedAt(t, "start's first wait", start.Add(bucketWaitInterval))
	for i := 1; i <= 3; i++ {
		fake.Set(start.Add(time.Duration(i) * bucketWaitInterval))
		fake.AwaitArmedAt(t, "start's next wait", start.Add(time.Duration(i+1)*bucketWaitInterval))
	}
	fake.Set(start.Add(backoff - bucketWaitInterval))
	fake.AwaitArmedAt(t, "start's next wait at the end of backoff", start.Add(backoff))
	if got := refusedBucketReads(grant.Log(), cid, bucket); got != 1 {
		t.Fatalf("startup's refused reads during backoff = %d, want 1", got)
	}
	testwait.Next(t, "startup's async refusal warning", logs.Stream(), func(line string) bool {
		return strings.Contains(line, "envoy nats async error") && strings.Contains(line, subject) &&
			strings.Contains(line, `"level":"WARN"`)
	})
	if text := logs.String(); strings.Count(text, "envoy nats async error") != 1 ||
		strings.Contains(text, "listener could not read whether its KV buckets exist") {
		t.Fatalf("startup should log one async refusal and no repeated read failures:\n%s", text)
	}

	grant.Grant(t, subject)
	fake.Set(start.Add(backoff))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("startup wait after the grant arrived: %v", err)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("startup did not finish after the grant arrived")
	}
	if got := refusedBucketReads(grant.Log(), cid, bucket); got != 1 {
		t.Fatalf("startup's refused reads after the grant arrived = %d, want 1", got)
	}
	t.Log("startup: 1 refused read, 1 async refusal WARN, 0 failed-read WARNs; the wait finished when the grant arrived")
}
