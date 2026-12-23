package session

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnkeys"
)

// A failed move leaves the known-session store serving its copy for two minutes. Past that
// bound it omits counts and records until the background repair reads the bucket again.
func TestAStaleStoreLeavesTheCountsOutPastItsBound(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	seed, public := testnkeys.User(t)
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	// The bus client returns the server's refusal instead of waiting for a reply that will not come.
	client := bustest.Client(t, grant.URL, bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithReconnectErrClock(clock.Now))
	conn := bustest.Fixture(client.Connection())
	repairs := make(chan error, 2)
	known := openKnownOn(t, conn, time.Now,
		withKnownSessionWatch(kvwatch.WithNow(clock.Now)),
		WithKnownSessionTimers(clock),
		WithKnownSessionRepairs(func(err error) {
			select {
			case repairs <- err:
			default:
			}
		}))
	if !known.Opened() {
		t.Fatal("the store is not open before the grant is taken away")
	}
	const stale = "ses_stale_store"
	const topic = "notifications.team.stale-store"
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: stale, Topics: []string{topic}}, nil); err != nil {
		t.Fatalf("record: %v", err)
	}

	// The connection drops and the move to the recovered one fails: the copy stops following its
	// bucket, and its stale episode begins at the disconnect.
	grant.Grant(t, "nothing.this.store.uses")
	known.Disconnected()
	if err := known.Rewatch(testwait.Context(t), conn); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("move after revoking the bucket grant = %v, want a broker refusal", err)
	}
	retryAt := clock.Now().Add(bus.CopiedBucketNoGrantBackoff)
	clock.AwaitArmedAt(t, "the retry after the grant refusal", retryAt)
	clock.Advance(2 * time.Minute)
	if !known.Opened() {
		t.Fatal("the store stopped answering before the stale bound passed")
	}
	if _, ok := known.Get(stale); !ok {
		t.Error("Get answered no record at the stale bound, want the record the copy holds")
	}
	if got := matchedIDs(known, topic); !slices.Equal(got, []string{stale}) {
		t.Errorf("MatchEach answered %v at the stale bound, want %q", got, stale)
	}

	clock.Advance(time.Second)
	if known.Opened() {
		t.Fatal("the store reports itself open past the stale bound: a publish would count its recipients against a copy that stopped following its bucket")
	}
	if record, ok := known.Get(stale); ok {
		t.Errorf("Get answered %#v past the stale bound, want no record, as a listener with no bucket answers", record)
	}
	if got := matchedIDs(known, topic); len(got) != 0 {
		t.Errorf("MatchEach answered %v past the stale bound, want none", got)
	}

	grant.Grant(t, knownBucketGrant()...)
	clock.Set(retryAt)
	if err := testwait.Receive(t, "the retry after restoring the grant", repairs); err != nil {
		t.Fatalf("retry after restoring the grant: %v", err)
	}
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the repaired store's read to complete: %v", err)
	}
	if !known.Opened() {
		t.Error("the store is not open after repair")
	}
	if _, ok := known.Get(stale); !ok {
		t.Error("the repaired store answers no record of the session written before the failed move")
	}
	if got := matchedIDs(known, topic); !slices.Equal(got, []string{stale}) {
		t.Errorf("MatchEach answered %v after repair, want %q", got, stale)
	}

	retireAt := clock.Now().Add(known.retryFirst)
	clock.AwaitArmedAt(t, "the retry that finds no repair left", retireAt)
	clock.Set(retireAt)
	if err := testwait.Receive(t, "the last retry to finish", repairs); err != nil {
		t.Fatalf("last retry: %v", err)
	}
	if repairRunning(known) {
		t.Error("the retry did not retire once it had nothing left to repair")
	}
}

// heldClock is a clock that moves only when the test advances it.
type heldClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *heldClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *heldClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
