package session

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func windowedRead(t *testing.T, r *SessionRegistry) (*kvwatchtest.WindowWatch, *kvwatchtest.ReadWait) {
	t.Helper()
	awaitFollowing(t, "this listener's first read to complete", r.watch())
	r.watcher.End(testwait.Context(t))
	kv := r.watcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	waits := &kvwatchtest.ReadWait{}
	r.watcher = kvwatch.New("session registry", bus.NewKeyValue(kv.Legacy(), window, kv.Streams()), sessionCache{r}, waits.Option())
	t.Cleanup(r.StopWatch)
	t.Cleanup(window.LetThrough)
	r.watcher.Start()
	testwait.Receive(t, "the read's consumer to be made", window.Made())
	return window, waits
}

func listedOnceComplete(t *testing.T, r *SessionRegistry, window *kvwatchtest.WindowWatch, waits *kvwatchtest.ReadWait, want string) {
	t.Helper()
	window.Release()
	if endedUnfollowing(t, r, waits) {
		window.LetThrough()
	}
	awaitFollowing(t, "the read to complete", r.watch())
	if err := r.Servable(); err != nil {
		t.Fatalf("the copy cannot be served once its read completed: %v", err)
	}
	if got := listed(t, r); !slices.Equal(got, []string{want}) {
		t.Fatalf("listed once the read completed = %v, want %s: GET /v1/sessions answers this list", got, want)
	}
}

func endedUnfollowing(t *testing.T, r *SessionRegistry, waits *kvwatchtest.ReadWait) bool {
	t.Helper()
	testwait.Until(t, "the read's scan to end: the read completes, or waits past it", func() (bool, bool) {
		ended := r.watcher.Following() || waits.Waiting()
		return ended, ended
	})
	return !r.watcher.Following()
}

func TestASessionAnotherListenerRegisteredAsTheFirstReadStartsIsListedOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, other := givenUpRegistry(t, client), givenUpRegistry(t, client)
	awaitFollowing(t, "the other listener's first read to complete", other.watch())
	window, waits := windowedRead(t, r)
	if err := other.Put("ses_elsewhere", SessionEntry{SelfSubscribed: true, MachineID: "other-machine", Dir: "/test/ses_elsewhere", Title: "Registered Elsewhere"}); err != nil {
		t.Fatalf("register the session through the other listener: %v", err)
	}
	r.mu.RLock()
	_, held := r.cache.Get("ses_elsewhere")
	r.mu.RUnlock()
	if held {
		t.Fatal("this copy holds the other listener's session before its read began: the order this row forces did not hold")
	}
	listedOnceComplete(t, r, window, waits, "ses_elsewhere")
}

type answeredStreams struct {
	jetstream.JetStream
	then atomic.Pointer[func()]
}

func (s *answeredStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	stream, err := s.JetStream.Stream(ctx, name)
	if then := s.then.Swap(nil); then != nil {
		(*then)()
	}
	return stream, err
}

type heldEntryCache struct {
	sessionCache
	key     string
	held    atomic.Bool
	release chan struct{}
}

func (c *heldEntryCache) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	if c.held.Load() && entry.Key == c.key {
		<-c.release
	}
	c.sessionCache.Apply(entry, read)
}

// TestACopyIsNotCaughtUpWhileItsWatchIsReadAnew: a session gains PRIV, another session registers after
// it, and this listener's watch has brought neither. Its leader answers with the last of these writes.
// Then the session's entry is written again and the watch starts anew: its scan has brought the other
// session, and the copy still holds the entry without PRIV. It counts as caught up only once the scan
// has ended.
func TestACopyIsNotCaughtUpWhileItsWatchIsReadAnew(t *testing.T) {
	t.Parallel()
	const gaining, later = "ses_gaining", "ses_later"
	client := setupNATS(t)
	r, other := givenUpRegistry(t, client), givenUpRegistry(t, client)
	put := func(id string, projects ...string) {
		t.Helper()
		if err := other.Put(id, SessionEntry{SelfSubscribed: true, MachineID: "other-machine", Projects: projects}); err != nil {
			t.Fatalf("store %s's entry through the other listener: %v", id, err)
		}
	}
	projects := func(id string) ([]string, bool) {
		r.mu.RLock()
		defer r.mu.RUnlock()
		row, found := r.cache.Get(id)
		if !found {
			return nil, false
		}
		return row.entry.Projects, true
	}
	put(gaining, "INFRA")
	waitCaughtUp(t, "this copy to hold the session's first entry", r)
	awaitFollowing(t, "this listener's first read to complete", r.watch())
	r.watcher.End(testwait.Context(t))
	kv := r.watcher.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	streams := &answeredStreams{JetStream: kv.Streams()}
	scan := &heldEntryCache{sessionCache: sessionCache{r}, key: gaining, release: make(chan struct{})}
	r.watcher = kvwatch.New("session registry", bus.NewKeyValue(kv.Legacy(), window, streams), scan, kvwatchtest.WithoutStreamProbe())
	t.Cleanup(r.StopWatch)
	release := sync.OnceFunc(func() { close(scan.release) })
	t.Cleanup(release)
	t.Cleanup(window.LetThrough)
	window.Release()
	r.watcher.Start()
	awaitFollowing(t, "the watch that brings no later write to complete its read", r.watch())
	put(gaining, "INFRA", "PRIV")
	put(later, "INFRA")

	anew := func() {
		put(gaining, "INFRA", "PRIV")
		scan.held.Store(true)
		if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
			t.Errorf("read the watch anew: %v", err)
			return
		}
		testwait.Until(t, "the new scan to bring the later session", func() (bool, bool) {
			_, found := projects(later)
			return found, found
		})
	}
	streams.then.Store(&anew)
	caughtUp, err := r.CaughtUp(testwait.Context(t), 0)
	if t.Failed() {
		t.FailNow()
	}
	if held, _ := projects(gaining); err != nil || caughtUp || !slices.Equal(held, []string{"INFRA"}) {
		t.Fatalf("amid the new scan the copy is caught up: %t (%v), and names %v for the session; want it behind with INFRA alone", caughtUp, err, held)
	}

	release()
	awaitFollowing(t, "the new scan to end", r.watch())
	caughtUp, err = r.CaughtUp(testwait.Context(t), 0)
	if held, _ := projects(gaining); err != nil || !caughtUp || !slices.Equal(held, []string{"INFRA", "PRIV"}) {
		t.Fatalf("after the new scan the copy is caught up: %t (%v), and names %v for the session; want it caught up with INFRA and PRIV", caughtUp, err, held)
	}
}
