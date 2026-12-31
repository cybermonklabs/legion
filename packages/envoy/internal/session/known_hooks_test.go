//go:build testhooks

package session

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAWatchThatEndsBeforeTheFirstReadOfALateOpenIsRepairedByTheStore(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	client := bustest.Client(t, grant.URL, append(givenUpOptions(t),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithCopiedBucketNoGrantBackoff(100*time.Millisecond),
	)...)
	conn := bustest.Fixture(client.Conn)
	grant.Grant(t, "nothing.this.store.uses")
	held := &heldFirstWatch{reached: make(chan struct{}), release: make(chan struct{})}
	known, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionBucketWrap(held.wrap),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond))...)
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(known.StopWatch)
	t.Cleanup(held.let)

	grant.Grant(t, slices.DeleteFunc(knownBucketGrant(), func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.")
	})...)
	awaitKnown(t, "the store to open the bucket", func() bool {
		return known.watch() != nil
	})
	testwait.Receive(t, "the first watch's create to reach the bucket", held.reached)
	awaitKnown(t, "the repair that opened the bucket to retire while the first watch's create waits", func() bool {
		return !repairRunning(known)
	})
	held.let()
	awaitKnown(t, "the first watch of the bucket to end", func() bool {
		return known.watch().Err() != nil
	})
	if known.Opened() {
		t.Fatal("the store reports its bucket open over a watch that ended before any read of it")
	}

	grant.Grant(t, knownBucketGrant()...)
	awaitKnown(t, "the store to repair the watch that ended before its first read", known.Opened)
	const written = "ses_after_the_ended_watch"
	const topic = "notifications.team.ended-watch"
	if err := register(t, known, KnownSession{SessionID: written, Topics: []string{topic}}); err != nil {
		t.Fatalf("record through the repaired store: %v", err)
	}
	if got := matchedIDs(known, topic); !slices.Equal(got, []string{written}) {
		t.Errorf("the repaired store answered %v for the topic of the record just written, want %q", got, written)
	}
	awaitKnown(t, "the repair to retire once it had nothing left to repair", func() bool {
		return !repairRunning(known)
	})
}

type heldFirstWatch struct {
	first   sync.Once
	letOnce sync.Once
	reached chan struct{}
	release chan struct{}
}

func (h *heldFirstWatch) let() { h.letOnce.Do(func() { close(h.release) }) }

func (h *heldFirstWatch) wrap(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), &heldFirstWatchJS{KeyValue: kv.WatchHandle(), h: h}, kv.Streams())
}

type heldFirstWatchJS struct {
	jetstream.KeyValue
	h *heldFirstWatch
}

func (j *heldFirstWatchJS) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	first := false
	j.h.first.Do(func() {
		first = true
		close(j.h.reached)
	})
	if first {
		select {
		case <-j.h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return j.KeyValue.Watch(ctx, keys, opts...)
}
