package session

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withKnownSessionAttemptContext bounds each attempt of the background repair by the context bound
// returns in place of repairAttemptTimeout (attemptContext), so a row ends an attempt itself
// rather than waiting the bound out. It is test-only: no deployment sets it.
func withKnownSessionAttemptContext(bound func(context.Context) (context.Context, context.CancelFunc)) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.attemptBound = bound }
}

// F6 (INFRA-8447, t-callers; carried from #4278's repair_bound_test.go): the background retry's
// attempt lets repairMu go once its bound ends (retryRepair, attemptContext), though its request
// for the bucket was never answered, so a reconnect hook's move (repairOnce) and the next attempt
// are not held behind it. The attempt's request is the create of the bucket, which
// bus.EnsureKeyValue sends on a test fixture's connection (bustest.Fixture) again until its
// context ends: the lookup before it finds no bucket, and the proxy withholds
// every STREAM.CREATE of the bucket's stream, so the server never answers one. Each create waits an
// hour (WithKnownSessionOpenWait), and the client's start hang guard, which bounds the create too,
// is an hour (bus.WithStartHangGuard), both past the test's end: nothing but the attempt's bound
// ends an attempt.
//
// The row reads no clock to decide. The test ends each attempt's bound itself
// (withKnownSessionAttemptContext). Each attempt asks for its bound while it holds repairMu, and
// the retry is one goroutine that takes repairMu again for its next attempt, so attempt n+1 asking
// for its bound is attempt n having let the lock go. The row ends three bounds and counts three
// such releases. The store's first attempt is made on a context already ended, so its create sends
// nothing and it arms the retry at once.
//
// The control is the attempt run on the store's context rather than its bound (retryRepair): the
// end of the bound ends nothing, attempt 1 holds repairMu with its create unanswered, and the row
// fails at its wait for attempt 2, at the test's deadline.
func TestTheRetrysAttemptLetsItsLockGoAtItsBound(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	t.Cleanup(proxy.Restore)
	client, err := bus.ConnectOwningStream([]string{proxy.URL()}, bus.WithReplicas(1), bus.WithStartHangGuard(time.Hour))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Connection())
	creates := proxy.Withhold("$JS.API.STREAM.CREATE.KV_"+bus.KnownSessionBucket, "")
	bounds := make(chan context.CancelFunc)
	ended, endOpen := context.WithCancel(t.Context())
	endOpen()
	known, err := OpenKnownSessions(ended, client.Connection(),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(&lockedWriter{}, nil))),
		withKnownSessionRetry(10*time.Millisecond, 10*time.Millisecond),
		WithKnownSessionOpenWait(time.Hour),
		withKnownSessionAttemptContext(func(ctx context.Context) (context.Context, context.CancelFunc) {
			attempt, end := context.WithCancel(ctx)
			select {
			case bounds <- end:
			case <-ctx.Done():
			}
			return attempt, end
		}))
	if err != nil {
		t.Fatalf("open the store over a bucket whose create is withheld: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if !repairRunning(known) {
		t.Fatal("the store's background retry is not running; the row needs it")
	}

	end := testwait.Receive(t, "the retry's first attempt to ask for its bound", bounds)
	testwait.Receive(t, "the first attempt's create to reach the proxy, which withholds it", creates.Held())
	for n := 1; n <= 3; n++ {
		end()
		end = testwait.Receive(t, fmt.Sprintf("attempt %d to ask for its bound, which it does only once attempt %d let repairMu go at the end of its bound", n+1, n), bounds)
	}
	end()
}
