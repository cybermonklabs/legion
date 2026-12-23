package session

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gate holds one hook of a read until the test opens it. reached closes once the hook is held;
// done closes once the hook has run on, after the gate opened.
type gate struct {
	reached, release, done chan struct{}
	once                   sync.Once
}

func newGate(t *testing.T) *gate {
	g := &gate{reached: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *gate) open() { g.once.Do(func() { close(g.release) }) }

// pass holds the caller at the gate until it opens, then runs through, and says it ran.
func (g *gate) pass(through func()) {
	close(g.reached)
	<-g.release
	through()
	close(g.done)
}

// waitClosed waits for ch, which names what, failing the test after 10 s.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// holdingCache is the registry's cache with a test's gates in front of its hooks: the next apply
// of a key a test holds, and the next read's completion, wait for the test. A completion held is a
// read that has delivered every record and has not yet swept, the moment a list during a read sees.
type holdingCache struct {
	kvwatch.Cache
	mu         sync.Mutex
	applies    map[string]*gate
	completion *gate
	afterSweep func()
}

func (c *holdingCache) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.mu.Lock()
	g := c.applies[entry.Key]
	delete(c.applies, entry.Key)
	c.mu.Unlock()
	if g == nil {
		c.Cache.Apply(entry, read)
		return
	}
	g.pass(func() { c.Cache.Apply(entry, read) })
}

func (c *holdingCache) CompleteRead(read kvwatch.Read) {
	c.mu.Lock()
	g, afterSweep := c.completion, c.afterSweep
	c.completion, c.afterSweep = nil, nil
	c.mu.Unlock()
	if g == nil {
		c.Cache.CompleteRead(read)
		return
	}
	g.pass(func() {
		c.Cache.CompleteRead(read)
		if afterSweep != nil {
			afterSweep()
		}
	})
}

// holdApply holds the next apply of key.
func (c *holdingCache) holdApply(t *testing.T, key string) *gate {
	g := newGate(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.applies == nil {
		c.applies = map[string]*gate{}
	}
	c.applies[key] = g
	return g
}

// holdCompletion holds the next read's completion. afterSweep, when not nil, runs right after its
// sweep, before the watcher applies any later record, so it sees the copy the sweep left.
func (c *holdingCache) holdCompletion(t *testing.T, afterSweep func()) *gate {
	g := newGate(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.completion, c.afterSweep = g, afterSweep
	return g
}

// holdingRegistry opens a registry on the test's own session bucket whose watcher feeds it
// through a holdingCache and reads watcherNow, as its stale bound's clock, and waits for that
// watcher's first read to complete.
func holdingRegistry(t *testing.T, client *bus.Client, watcherNow func() time.Time, options ...SessionRegistryOption) (*SessionRegistry, *holdingCache) {
	t.Helper()
	r, err := OpenSessionRegistry(t.Context(), client.Conn, append([]SessionRegistryOption{WithSessionReplicas(1), WithSessionTTL(time.Minute)}, options...)...)
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	testwait.Until(t, "the opened registry's first read to complete", func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
	// The bucket is empty, so once the first read has completed nothing more reaches the cache
	// through the watcher replaced here.
	r.watcher.End(testwait.Context(t))
	held := &holdingCache{Cache: sessionCache{r}}
	r.watcher = kvwatch.New("session registry", r.watcher.KV(), held, kvwatch.WithNow(watcherNow))
	r.watcher.Start()
	testwait.Until(t, "the first read through the holding cache to complete", func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
	return r, held
}

// listed is the ids of the sessions List answers under the options include.
func listed(t *testing.T, r *SessionRegistry, include ...ListOption) []string {
	t.Helper()
	entries, err := r.List(include...)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return idsOf(entries)
}

// listedByIDs is the ids of the named sessions ListByIDs answers under the options include.
func listedByIDs(t *testing.T, r *SessionRegistry, ids []string, include ...ListOption) []string {
	t.Helper()
	entries, err := r.ListByIDs(ids, include...)
	if err != nil {
		t.Fatalf("ListByIDs(%v): %v", ids, err)
	}
	return idsOf(entries)
}

// sweptList is the ids of the sessions List answers, for a hook to read right after a sweep. List
// never fails, and a hook runs outside the test's goroutine, where it may not fail the test.
func sweptList(r *SessionRegistry) []string {
	entries, _ := r.List()
	return idsOf(entries)
}

func idsOf(entries []ListEntry) []string {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.SessionID)
	}
	return ids
}

func titleOf(t *testing.T, r *SessionRegistry, sessionID string) string {
	t.Helper()
	entry, err := r.Get(sessionID)
	if err != nil {
		t.Fatalf("Get(%s): %v", sessionID, err)
	}
	return entry.Title
}

func putRaw(t *testing.T, kv natsgo.KeyValue, sessionID string, entry SessionEntry) uint64 {
	t.Helper()
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode %s: %v", sessionID, err)
	}
	revision, err := kv.Put(sessionID, value)
	if err != nil {
		t.Fatalf("put %s: %v", sessionID, err)
	}
	return revision
}

// A heartbeat that lands while the read is under way, before the read applies the older value it
// delivered for the same session, wins: the older value is fenced out, and it still keeps the
// session through the sweep.
func TestAHeartbeatNewerThanTheReadsValueWinsAndIsKept(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, held := holdingRegistry(t, client, time.Now)
	putRaw(t, r.watcher.KV().Legacy(), "ses_beat", SessionEntry{Port: 1, MachineID: "m1", Title: "scanned", UpdatedAt: time.Now().UnixMilli()})
	// The current watcher has applied it, so the held apply below is the new read's.
	waitFor(t, 5*time.Second, func() bool {
		entry, err := r.Get("ses_beat")
		return err == nil && entry.Title == "scanned"
	})

	apply := held.holdApply(t, "ses_beat")
	completion := held.holdCompletion(t, nil)
	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitClosed(t, apply.reached, "the read to deliver ses_beat")
	if err := r.Put("ses_beat", SessionEntry{Port: 1, MachineID: "m1", Title: "heartbeat"}); err != nil {
		t.Fatalf("heartbeat during the read: %v", err)
	}
	apply.open()
	waitClosed(t, completion.reached, "the read to deliver every record")
	if got := titleOf(t, r, "ses_beat"); got != "heartbeat" {
		t.Fatalf("during the read ses_beat = %q, want the heartbeat's value over the older one the read delivered", got)
	}
	completion.open()
	waitClosed(t, completion.done, "the read's sweep")
	if got := titleOf(t, r, "ses_beat"); got != "heartbeat" {
		t.Fatalf("after the read ses_beat = %q, want the heartbeat's value", got)
	}
	if got := listed(t, r); !slices.Equal(got, []string{"ses_beat"}) {
		t.Fatalf("listed after the read = %v, want ses_beat kept", got)
	}
}

// A session registered while the read is under way, after the read delivered every record, is in
// the bucket: the sweep keeps it, before the watcher delivers its record.
func TestASessionRegisteredDuringTheReadIsKeptThroughTheSweep(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, held := holdingRegistry(t, client, time.Now)
	if err := r.Put("ses_before", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	var swept []string
	completion := held.holdCompletion(t, func() { swept = sweptList(r) })
	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitClosed(t, completion.reached, "the read to deliver every record")
	if err := r.Put("ses_during", SessionEntry{Port: 2, MachineID: "m1"}); err != nil {
		t.Fatalf("register during the read: %v", err)
	}
	completion.open()
	waitClosed(t, completion.done, "the read's sweep")
	if want := []string{"ses_before", "ses_during"}; !slices.Equal(swept, want) {
		t.Fatalf("listed right after the sweep = %v, want %v", swept, want)
	}
	waitFor(t, 5*time.Second, r.watcher.Following)
	if got, want := listed(t, r), []string{"ses_before", "ses_during"}; !slices.Equal(got, want) {
		t.Fatalf("listed after the read = %v, want %v", got, want)
	}
}

// A session deleted while the read is under way, after the read delivered its record, is gone
// once the read completes, and nothing brings it back.
func TestASessionDeletedDuringTheReadStaysGone(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, held := holdingRegistry(t, client, time.Now)
	for _, sessionID := range []string{"ses_gone", "ses_kept"} {
		if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
			t.Fatalf("Put %s: %v", sessionID, err)
		}
	}
	var swept []string
	completion := held.holdCompletion(t, func() { swept = sweptList(r) })
	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitClosed(t, completion.reached, "the read to deliver every record")
	if err := r.Delete(context.Background(), "ses_gone"); err != nil {
		t.Fatalf("Delete during the read: %v", err)
	}
	completion.open()
	waitClosed(t, completion.done, "the read's sweep")
	if want := []string{"ses_kept"}; !slices.Equal(swept, want) {
		t.Fatalf("listed right after the sweep = %v, want %v", swept, want)
	}
	waitFor(t, 5*time.Second, r.watcher.Following)
	if _, err := r.Refresh(context.Background(), "ses_gone"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Refresh(ses_gone) after the read = %v, want not found", err)
	}
	if got, want := listed(t, r), []string{"ses_kept"}; !slices.Equal(got, want) {
		t.Fatalf("listed after the read = %v, want %v", got, want)
	}
}

// delayingKV is a session bucket handle whose next write or Get of a key a test delays goes to the
// bucket at once and answers only once the test opens its gate, so the answer arrives after
// whatever the test does in between. A registration is written by compare-and-set, an Update at
// the revision it read (SessionRegistry.writeEntryAt), and a Put is what a test outside the
// registry makes. Create takes the write gate too, so every write call does.
type delayingKV struct {
	natsgo.KeyValue
	mu         sync.Mutex
	puts, gets map[string]*gate
}

func (kv *delayingKV) delay(t *testing.T, calls *map[string]*gate, key string) *gate {
	g := newGate(t)
	kv.mu.Lock()
	defer kv.mu.Unlock()
	if *calls == nil {
		*calls = map[string]*gate{}
	}
	(*calls)[key] = g
	return g
}

func (kv *delayingKV) take(calls map[string]*gate, key string) *gate {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	g := calls[key]
	delete(calls, key)
	return g
}

func (kv *delayingKV) Put(key string, value []byte) (uint64, error) {
	revision, err := kv.KeyValue.Put(key, value)
	return kv.wrote(key, revision, err)
}

func (kv *delayingKV) Create(key string, value []byte) (uint64, error) {
	revision, err := kv.KeyValue.Create(key, value)
	return kv.wrote(key, revision, err)
}

func (kv *delayingKV) Update(key string, value []byte, last uint64) (uint64, error) {
	revision, err := kv.KeyValue.Update(key, value, last)
	return kv.wrote(key, revision, err)
}

// wrote holds a write of key at its gate, when the test delayed one, and answers what the bucket
// answered.
func (kv *delayingKV) wrote(key string, revision uint64, err error) (uint64, error) {
	if g := kv.take(kv.puts, key); g != nil {
		g.pass(func() {})
	}
	return revision, err
}

func (kv *delayingKV) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.KeyValue.Get(key)
	if g := kv.take(kv.gets, key); g != nil {
		g.pass(func() {})
	}
	return entry, err
}

// A heartbeat or a bucket read that a recreate of the session bucket overtakes is the old
// bucket's: its result reaches the cache after the new bucket's read has completed, and is
// dropped. Applied, its revision would fence out the new bucket's revisions, which number from 1
// again, and the copy would keep the old value past every later write to the new bucket.
func TestAResultFromABucketSinceRecreatedIsDropped(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		delay func(t *testing.T, kv *delayingKV) *gate
		call  func(r *SessionRegistry) error
	}{
		{
			name:  "a heartbeat",
			delay: func(t *testing.T, kv *delayingKV) *gate { return kv.delay(t, &kv.puts, "ses_a") },
			call: func(r *SessionRegistry) error {
				return r.Put("ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "old"})
			},
		},
		{
			name:  "a bucket read",
			delay: func(t *testing.T, kv *delayingKV) *gate { return kv.delay(t, &kv.gets, "ses_a") },
			call: func(r *SessionRegistry) error {
				_, err := r.Refresh(context.Background(), "ses_a")
				return err
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
			if err != nil {
				t.Fatalf("open session registry: %v", err)
			}
			t.Cleanup(r.StopWatch)
			delayed := &delayingKV{KeyValue: r.watcher.KV().Legacy()}
			useKV(t, r, delayed)
			// The old bucket's revisions run well past the new bucket's.
			for range 20 {
				putRaw(t, delayed.KeyValue, "ses_filler", SessionEntry{Port: 9, MachineID: "m1"})
			}
			if err := r.Put("ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "old"}); err != nil {
				t.Fatalf("Put: %v", err)
			}

			held := test.delay(t, delayed)
			done := make(chan error, 1)
			go func() { done <- test.call(r) }()
			waitClosed(t, held.reached, "the old bucket to answer the delayed call")

			js, err := client.Conn.JetStream()
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
				t.Fatalf("delete the session bucket: %v", err)
			}
			recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: time.Minute})
			putRaw(t, recreated, "ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "new", UpdatedAt: time.Now().UnixMilli()})
			putRaw(t, recreated, "ses_b", SessionEntry{Port: 2, MachineID: "m1", UpdatedAt: time.Now().UnixMilli()})
			if err := r.Rewatch(context.Background(), client.Conn); err != nil {
				t.Fatalf("Rewatch: %v", err)
			}
			waitFor(t, 5*time.Second, func() bool { return r.watcher.Epoch() == 1 && r.watcher.Following() })

			held.open()
			if err := <-done; err != nil {
				t.Fatalf("the delayed call: %v", err)
			}
			if got := titleOf(t, r, "ses_a"); got != "new" {
				t.Fatalf("ses_a = %q after the old bucket's answer, want the new bucket's", got)
			}
			if got, want := listed(t, r), []string{"ses_a", "ses_b"}; !slices.Equal(got, want) {
				t.Fatalf("listed = %v, want the new bucket's sessions %v", got, want)
			}
			putRaw(t, recreated, "ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "newer", UpdatedAt: time.Now().UnixMilli()})
			waitFor(t, 5*time.Second, func() bool {
				entry, err := r.Get("ses_a")
				return err == nil && entry.Title == "newer"
			})
		})
	}
}

// refreshed is what one Refresh answered.
type refreshed struct {
	entry SessionEntry
	err   error
}

// A Refresh whose bucket read a watch overtakes -- the epoch moved to a recreated bucket while the
// read was in flight -- is not applied, and answers the live entry the bucket returned, not the
// copy, which the new bucket's read has not yet given that session. Every Refresh caller is about
// to take something away from a session that looks gone.
func TestARefreshOvertakenByAWatchAnswersTheBucketsEntry(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	waitFor(t, 5*time.Second, r.watcher.Following)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.watcher.End(ctx)
	base := r.watcher.KV()
	delayed := &delayingKV{KeyValue: base.Legacy()}
	held := &holdingCache{Cache: sessionCache{r}}
	// No probe: the Rewatch below is the only thing that moves the epoch, so the new bucket's one
	// read is the one whose apply of ses_a the test holds.
	r.watcher = kvwatch.New("session registry", bus.NewKeyValue(delayed, delayed.watching(base.WatchHandle()), base.Streams()), held,
		kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(r.StopWatch)
	r.watcher.Start()
	waitFor(t, 5*time.Second, r.watcher.Following)

	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: time.Minute})
	putRaw(t, recreated, "ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "live", UpdatedAt: time.Now().UnixMilli()})

	get := delayed.delay(t, &delayed.gets, "ses_a")
	done := make(chan refreshed, 1)
	go func() {
		entry, err := r.Refresh(context.Background(), "ses_a")
		done <- refreshed{entry: entry, err: err}
	}()
	waitClosed(t, get.reached, "the bucket to answer the refresh's read")
	apply := held.holdApply(t, "ses_a")
	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitClosed(t, apply.reached, "the new bucket's read to deliver ses_a")
	if _, err := r.Get("ses_a"); !errors.Is(err, natsgo.ErrKeyNotFound) || r.watcher.Epoch() != 1 {
		t.Fatalf("before the refresh answers: Get(ses_a) = %v in epoch %d, want not found yet in epoch 1", err, r.watcher.Epoch())
	}

	get.open()
	got := <-done
	if got.err != nil || got.entry.Title != "live" {
		t.Fatalf("Refresh(ses_a) overtaken by the watch = %+v, %v; want the live entry the bucket returned", got.entry, got.err)
	}
	apply.open()
	waitClosed(t, apply.done, "the new bucket's read to apply ses_a")
	if got := titleOf(t, r, "ses_a"); got != "live" {
		t.Fatalf("ses_a = %q once the new bucket's read applied it, want its value", got)
	}
}

// A Refresh whose read the revision fence drops answers the entry the bucket returned. The fence
// holds a revision of the bucket incarnation the copy still follows -- here a delete there -- and a
// bucket recreated under the watcher, which has not yet found it, numbers its revisions from 1
// again, so the new bucket's live session reads below that fence. Answered from the copy, the
// session would be gone. A read the fence drops still answers as Get would for its row: once the
// row is past its TTL, it is not found.
func TestARefreshTheFenceDropsAnswersTheBucketsEntry(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionClock(now.Now))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFor(t, 5*time.Second, r.watcher.Following)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.watcher.End(ctx)
	// No probe, so nothing finds the recreate below while the test runs.
	r.watcher = kvwatch.New("session registry", r.watcher.KV(), sessionCache{r}, kvwatch.WithStreamProbeInterval(0))
	r.watcher.Start()
	waitFor(t, 5*time.Second, r.watcher.Following)

	for range 20 {
		putRaw(t, r.watcher.KV().Legacy(), "ses_filler", SessionEntry{Port: 9, MachineID: "m1"})
	}
	if err := r.Put("ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "old"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := r.Delete(context.Background(), "ses_a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: time.Minute})
	putRaw(t, recreated, "ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "new", UpdatedAt: time.Now().UnixMilli()})
	if r.watcher.Epoch() != 0 {
		t.Fatalf("epoch %d, want the watcher still on the first bucket's epoch 0", r.watcher.Epoch())
	}

	entry, err := r.Refresh(context.Background(), "ses_a")
	if err != nil || entry.Title != "new" {
		t.Fatalf("Refresh(ses_a) below the fence = %+v, %v; want the live entry the bucket returned", entry, err)
	}
	now.advance(2 * time.Minute)
	if _, err := r.Refresh(context.Background(), "ses_a"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Refresh(ses_a) below the fence past its TTL = %v, want not found", err)
	}
}

// clock is the registry's injected clock: the real time moved on by what the test advanced it, so
// the creation times the server stamps on records and the registry's own time agree until the test
// moves past a session's TTL without waiting it out.
type clock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// heldRead is a registry whose read of the bucket holdAReadPastTheLiveWindow holds, with the
// clocks it moves and the record ses_old registered.
type heldRead struct {
	r                       *SessionRegistry
	completion              *gate
	registryNow, watcherNow *clocktest.Fake
	heartbeat               SessionEntry
	rows                    [2]string
}

// holdAReadPastTheLiveWindow opens a registry with a 1 m live window and a 1 m TTL, holds its next
// read of the bucket once that read has delivered every record, and moves the registry's clock
// past the live window and both rows' bucket deadlines, with the watcher's clock still at the
// read's start, inside the stale bound: the copy is still servable, so GET /v1/sessions answers
// from it. ses_old registers once, before the read; ses_stalled registered 90 s before the read and
// already reads unresponsive when it begins. The registry and watcher clocks start together and
// stay held until the test moves them, so setup time ages neither the registry's row view nor the
// watcher's stale episode.
func holdAReadPastTheLiveWindow(t *testing.T) heldRead {
	t.Helper()
	client := setupNATS(t)
	start := time.Now()
	h := heldRead{registryNow: clocktest.New(start), watcherNow: clocktest.New(start), rows: [...]string{"ses_old", "ses_stalled"}}
	r, holding := holdingRegistry(t, client, h.watcherNow.Now, WithSessionClock(h.registryNow.Now), WithSessionLiveWindow(time.Minute))
	h.r = r
	if err := r.Put("ses_old", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	heartbeat, err := r.Get("ses_old")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	h.heartbeat = heartbeat
	putRaw(t, r.watcher.KV().Legacy(), "ses_stalled", SessionEntry{Port: 2, MachineID: "m1", UpdatedAt: start.Add(-90 * time.Second).UnixMilli()})
	testwait.Until(t, "ses_stalled to read unresponsive", func() (State, bool) {
		_, state := r.Lookup("ses_stalled")
		return state, state == Unresponsive
	})

	h.completion = holding.holdCompletion(t, nil)
	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Receive(t, "the read to deliver every record", h.completion.reached)
	// The stalled-row observation confirmed the original watch delivered both records, and the
	// held read has delivered both too. Capture their KV deadlines together, then recover Created
	// from each deadline minus the TTL so setup time cannot leave either deadline ahead.
	var deadlines [len(h.rows)]time.Time
	r.mu.RLock()
	ttl := r.ttl
	for i, id := range h.rows {
		if cs, ok := r.cache.Get(id); ok {
			deadlines[i] = cs.expiresAt
		}
	}
	r.mu.RUnlock()
	if ttl != time.Minute || deadlines[0].IsZero() || deadlines[1].IsZero() {
		t.Fatalf("the held read left deadlines %v at a TTL of %s, want one for each of %v at 1m", deadlines, ttl, h.rows)
	}
	var created time.Time
	for _, deadline := range deadlines {
		if at := deadline.Add(-ttl); at.After(created) {
			created = at
		}
	}
	h.registryNow.Set(created)
	h.registryNow.Advance(2 * time.Minute)
	for i, deadline := range deadlines {
		if !deadline.After(start) || !deadline.Before(h.registryNow.Now()) {
			t.Fatalf("%s's deadline = %v, want it after the held episode's start %v and before the registry's clock %v", h.rows[i], deadline, start, h.registryNow.Now())
		}
	}
	if err := r.Servable(); err != nil {
		t.Fatalf("the copy is not servable during the read (%v): GET /v1/sessions would answer 503, not this List", err)
	}
	return h
}

// While a read of the bucket is under way, a listing and the live count with AtStaleEpisodeStart
// drop no row for age: a row that read live when the
// read began is still listed and counted live, with or without the ids filter, inside the stale
// bound, since the copy cannot see the heartbeats that renewed its session meanwhile. A row that
// already read unresponsive then still reads unresponsive: the read moves no row's state either
// way. Once the watcher's clock passes the stale bound, half the 1 m TTL, with the read still
// held, the copy is refused and the listing judges its rows at the registry's clock again: none
// reads live. Once the read completes, every row is judged by its own registration's age again,
// and the sweep removes what has lapsed.
func TestAKeptRowReadsLiveThroughAReadAndByItsAgeAfterIt(t *testing.T) {
	t.Parallel()
	h := holdAReadPastTheLiveWindow(t)
	r, rows, atStart := h.r, h.rows[:], AtStaleEpisodeStart()
	if got := listed(t, r, atStart); !slices.Equal(got, []string{"ses_old"}) {
		t.Fatalf("listed during the read = %v, want ses_old, which read live when the read began", got)
	}
	if got := listedByIDs(t, r, rows, atStart); !slices.Equal(got, []string{"ses_old"}) {
		t.Fatalf("listed by ids during the read = %v, want ses_old, which read live when the read began", got)
	}
	all, err := r.List(IncludeUnresponsive(), atStart)
	states := map[string]State{}
	for _, entry := range all {
		states[entry.SessionID] = entry.State
	}
	if err != nil || len(all) != 2 || states["ses_old"] != Live || states["ses_stalled"] != Unresponsive {
		t.Fatalf("listed with the unresponsive rows during the read = %+v, %v; want ses_old live and ses_stalled unresponsive", all, err)
	}
	if byID, err := r.ListByIDs(rows, IncludeUnresponsive(), atStart); err != nil || !reflect.DeepEqual(byID, all) {
		t.Fatalf("listed by ids with the unresponsive rows during the read = %+v, %v; want the rows List answers, %+v", byID, err, all)
	}
	if got := r.LiveCount(atStart); got != 1 {
		t.Fatalf("LiveCount during the read = %d, want 1", got)
	}

	// Past the stale bound on the watcher's clock alone, the copy is refused, and the listing,
	// which never refuses, judges the rows at the registry's clock again: neither reads live.
	h.watcherNow.Advance(31 * time.Second)
	if err := r.Servable(); !errors.Is(err, kvwatch.ErrRefilling) {
		t.Fatalf("Servable 31s into the held read = %v, want %v: the stale bound is half the 1m TTL", err, kvwatch.ErrRefilling)
	}
	if got := listed(t, r, atStart); len(got) != 0 {
		t.Fatalf("listed past the stale bound during the read = %v, want no live session: the rows are judged at the registry's clock again", got)
	}
	if got := listedByIDs(t, r, rows, atStart); len(got) != 0 {
		t.Fatalf("listed by ids past the stale bound during the read = %v, want no live session", got)
	}

	h.completion.open()
	testwait.Receive(t, "the read's sweep", h.completion.done)
	testwait.Until(t, "the copy to follow its bucket again", func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
	// The expiry timer may already have removed the lapsed row once the copy followed again, so
	// each answer here holds whether the row is still there, unresponsive, or already removed.
	if got := listed(t, r, atStart); len(got) != 0 {
		t.Fatalf("listed after the read = %v, want no live session: ses_old registered more than its 1m window before the registry's clock", got)
	}
	if got := listedByIDs(t, r, rows, atStart); len(got) != 0 {
		t.Fatalf("listed by ids after the read = %v, want no live session", got)
	}
	if _, state := r.Lookup("ses_old"); state == Live {
		t.Fatalf("Lookup(ses_old) after the read = %s, want it judged by its age again", state)
	}
	if _, err := r.Get("ses_old"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_old) after the read = %v, want not found past its deadline", err)
	}
	if got := r.LiveCount(atStart); got != 0 {
		t.Fatalf("LiveCount after the read = %d, want 0", got)
	}
	r.PruneLapsed()
	if all, err := r.List(IncludeUnresponsive(), atStart); err != nil || len(all) != 0 {
		t.Fatalf("listed with the unresponsive rows after the sweep = %+v, %v; want none: the row lapsed", all, err)
	}
	if _, state := r.Lookup("ses_old"); state != Gone {
		t.Fatalf("Lookup(ses_old) after the sweep = %s, want %s", state, Gone)
	}
	if got := r.LastSeen("ses_old"); got != h.heartbeat.UpdatedAt {
		t.Fatalf("LastSeen(ses_old) after the sweep = %d, want its last heartbeat %d", got, h.heartbeat.UpdatedAt)
	}
}

// During a stale episode only a listing or live count that asks for it (AtStaleEpisodeStart)
// judges a row at the episode's start. The one-session reads (Lookup, Get, LastSeen), a listing and
// the live count without the option judge each row at the current time, as they do while the copy
// follows its bucket, so every decision that reads them acts on the session's state now: here
// ses_old, which read live when the held read began and has not registered since, reads
// unresponsive and past its deadline to them, while the listing with the option still lists it.
func TestOneSessionReadsAndAPlainListingJudgeAtTheCurrentTimeDuringAStaleEpisode(t *testing.T) {
	t.Parallel()
	h := holdAReadPastTheLiveWindow(t)
	r, rows := h.r, h.rows[:]
	if got := listed(t, r, AtStaleEpisodeStart()); !slices.Equal(got, []string{"ses_old"}) {
		t.Fatalf("listed with AtStaleEpisodeStart during the read = %v, want ses_old, which read live when the read began", got)
	}
	if got := listedByIDs(t, r, rows, AtStaleEpisodeStart()); !slices.Equal(got, []string{"ses_old"}) {
		t.Fatalf("listed by ids with AtStaleEpisodeStart during the read = %v, want ses_old, which read live when the read began", got)
	}
	// Each check below reports with t.Errorf and one shared phrase, so a run that judges every
	// read at the episode's start reports all six.
	if _, state := r.Lookup("ses_old"); state != Unresponsive {
		t.Errorf("Lookup(ses_old) during the read = %s, want %s: judged at the stale episode's start, not at the current time", state, Unresponsive)
	}
	if _, err := r.Get("ses_old"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("Get(ses_old) during the read = %v, want %v past its deadline: judged at the stale episode's start, not at the current time", err, natsgo.ErrKeyNotFound)
	}
	if got := r.LastSeen("ses_old"); got != h.heartbeat.UpdatedAt {
		t.Errorf("LastSeen(ses_old) during the read = %d, want its last heartbeat %d past its deadline: judged at the stale episode's start, not at the current time", got, h.heartbeat.UpdatedAt)
	}
	if got := listed(t, r); len(got) != 0 {
		t.Errorf("listed without AtStaleEpisodeStart during the read = %v, want no live session: judged at the stale episode's start, not at the current time", got)
	}
	if got := listedByIDs(t, r, rows); len(got) != 0 {
		t.Errorf("listed by ids without AtStaleEpisodeStart during the read = %v, want no live session: judged at the stale episode's start, not at the current time", got)
	}
	if got := r.LiveCount(); got != 0 {
		t.Errorf("LiveCount without AtStaleEpisodeStart during the read = %d, want 0: judged at the stale episode's start, not at the current time", got)
	}
}

// A disconnect stops the copy following its bucket before any read begins, and a listing with
// AtStaleEpisodeStart drops no row for age from then either: a row live at the disconnect is still
// listed live while the copy cannot see the bucket, inside the stale bound, and is judged by its
// age again once the read after the reconnect completes. A one-session read judges it at the
// current time throughout.
func TestAKeptRowReadsLiveWhileTheCopyIsDisconnected(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	start := time.Now()
	registryNow, watcherNow := clocktest.New(start), clocktest.New(start)
	r, _ := holdingRegistry(t, client, watcherNow.Now, WithSessionClock(registryNow.Now), WithSessionLiveWindow(time.Minute), WithSessionTTL(time.Hour))
	if err := r.Put("ses_held", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	r.Disconnected()
	registryNow.Advance(2 * time.Minute)
	if r.watcher.Following() || r.Servable() != nil {
		t.Fatalf("after the disconnect: following %v, servable %v; want not following and servable", r.watcher.Following(), r.Servable())
	}
	atStart := AtStaleEpisodeStart()
	if got := listed(t, r, atStart); !slices.Equal(got, []string{"ses_held"}) {
		t.Fatalf("listed while disconnected = %v, want ses_held, live at the disconnect", got)
	}
	if got := listedByIDs(t, r, []string{"ses_held"}, atStart); !slices.Equal(got, []string{"ses_held"}) {
		t.Fatalf("listed by ids while disconnected = %v, want ses_held, live at the disconnect", got)
	}
	if _, state := r.Lookup("ses_held"); state != Unresponsive {
		t.Fatalf("Lookup(ses_held) while disconnected = %s, want %s: a one-session read judges at the current time", state, Unresponsive)
	}

	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Until(t, "the read after the reconnect to complete", func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
	if got := listed(t, r, atStart); len(got) != 0 {
		t.Fatalf("listed after the read = %v, want none: ses_held registered 2m ago on a 1m window", got)
	}
	if got := listedByIDs(t, r, []string{"ses_held"}, atStart); len(got) != 0 {
		t.Fatalf("listed by ids after the read = %v, want none: ses_held registered 2m ago on a 1m window", got)
	}
	if _, state := r.Lookup("ses_held"); state != Unresponsive {
		t.Fatalf("Lookup(ses_held) after the read = %s, want %s", state, Unresponsive)
	}
}

// A disconnect that lands while a read is completing - after the watcher has decided to hand the
// read to the cache, before the cache's sweep returns - takes from that read the right to restore
// following, so the copy goes on not following its bucket. Its stale episode runs on from the
// read's start, and a listing and the live count with AtStaleEpisodeStart still drop no row for
// age: a row live when the read began is still listed and counted live, inside the stale bound. A
// one-session read judges it at the current time.
func TestAKeptRowReadsLiveAfterADisconnectDuringTheReadsCompletion(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	start := time.Now()
	registryNow, watcherNow := clocktest.New(start), clocktest.New(start)
	r, held := holdingRegistry(t, client, watcherNow.Now, WithSessionClock(registryNow.Now), WithSessionLiveWindow(time.Minute), WithSessionTTL(time.Hour))
	if err := r.Put("ses_old", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	completion := held.holdCompletion(t, nil)
	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Receive(t, "the read to deliver every record", completion.reached)
	r.Disconnected()
	completion.open()
	testwait.Receive(t, "the read's sweep", completion.done)
	registryNow.Advance(2 * time.Minute)
	if r.watcher.Following() || r.Servable() != nil {
		t.Fatalf("after a disconnect during the completion: following %v, servable %v; want not following and servable", r.watcher.Following(), r.Servable())
	}
	atStart := AtStaleEpisodeStart()
	if got := listed(t, r, atStart); !slices.Equal(got, []string{"ses_old"}) {
		t.Fatalf("listed = %v, want ses_old, live when the read began", got)
	}
	if got := listedByIDs(t, r, []string{"ses_old"}, atStart); !slices.Equal(got, []string{"ses_old"}) {
		t.Fatalf("listed by ids = %v, want ses_old, live when the read began", got)
	}
	if _, state := r.Lookup("ses_old"); state != Unresponsive {
		t.Fatalf("Lookup(ses_old) = %s, want %s: a one-session read judges at the current time", state, Unresponsive)
	}
	if got := r.LiveCount(atStart); got != 1 {
		t.Fatalf("LiveCount = %d, want 1", got)
	}
}

// Past the stale bound the copy is refused (Servable), and a listing and the live count with
// AtStaleEpisodeStart judge its rows at the time of the reading again, not at the moment it stopped
// following: a session that has not registered for 3 hours, past the 1-hour gone horizon, is
// neither listed nor counted, however long no read completes. Neither refuses, so this is what a
// reader that does not ask Servable first reports. The watcher reads the registry's clock here, so
// the bound is passed on it.
func TestAKeptRowIsJudgedByItsAgePastTheStaleBound(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	start := time.Now()
	now := clocktest.New(start)
	r := registryWatchingOn(t, client, now.Now, WithSessionClock(now.Now), WithSessionLiveWindow(time.Minute), WithSessionTTL(10*time.Hour))
	if err := r.Put("ses_gone", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	r.Disconnected()
	now.Advance(3 * time.Hour)
	if r.Servable() == nil {
		t.Fatal("the copy is servable 3 hours after the disconnect with no read since, want it refused past the stale bound")
	}
	if _, state := r.Lookup("ses_gone"); state != Gone {
		t.Fatalf("Lookup(ses_gone) past the stale bound = %s, want %s: its registration is 3 hours old", state, Gone)
	}
	atStart := AtStaleEpisodeStart()
	if got := r.LiveCount(atStart); got != 0 {
		t.Fatalf("LiveCount past the stale bound = %d, want 0", got)
	}
	if all, err := r.List(IncludeUnresponsive(), atStart); err != nil || len(all) != 0 {
		t.Fatalf("listed with the unresponsive rows past the stale bound = %+v, %v; want none", all, err)
	}
	if byID, err := r.ListByIDs([]string{"ses_gone"}, IncludeUnresponsive(), atStart); err != nil || len(byID) != 0 {
		t.Fatalf("listed by ids with the unresponsive rows past the stale bound = %+v, %v; want none", byID, err)
	}
}

// registryWatchingOn opens a registry on the test's own session bucket whose watcher reads
// watcherNow, as its stale bound's clock, with no stream probe, and waits for that watcher's
// first read to complete.
func registryWatchingOn(t *testing.T, client *bus.Client, watcherNow func() time.Time, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	r, err := OpenSessionRegistry(t.Context(), client.Conn, append([]SessionRegistryOption{WithSessionReplicas(1)}, options...)...)
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	testwait.Until(t, "the registry's first read to complete", func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
	r.watcher.End(testwait.Context(t))
	r.watcher = kvwatch.New("session registry", r.watcher.KV(), sessionCache{r}, kvwatch.WithNow(watcherNow), kvwatch.WithStreamProbeInterval(0))
	r.watcher.Start()
	testwait.Until(t, "the first read on the watcher's clock to complete", func() (bool, bool) {
		following := r.watcher.Following()
		return following, following
	})
	return r
}

// A session bucket recreated with another TTL expires its rows by its own: the read of the new
// bucket adopts its MaxAge.
func TestABucketRecreatedWithAnotherTTLMovesTheExpiry(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionClock(now.Now))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFor(t, 5*time.Second, r.watcher.Following)

	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: 3 * time.Minute})
	putRaw(t, recreated, "ses_long", SessionEntry{Port: 1, MachineID: "m1", UpdatedAt: time.Now().UnixMilli()})
	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return r.watcher.Epoch() == 1 && r.watcher.Following() })
	if got := r.TTL(); got != 3*time.Minute {
		t.Fatalf("TTL after the recreate = %s, want the new bucket's 3m", got)
	}

	now.advance(2 * time.Minute)
	if _, err := r.Get("ses_long"); err != nil {
		t.Fatalf("Get(ses_long) 2m after its write = %v, want it live under the new bucket's 3m TTL", err)
	}
	now.advance(2 * time.Minute)
	if _, err := r.Get("ses_long"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_long) 4m after its write = %v, want it expired", err)
	}
}

// The leader-answered refresh is Refresh with the leader of the bucket's stream answering the
// read, and answers what Refresh answers: the record for a session whose registration stands,
// not found for one the bucket does not hold, and not found for a record past its deadline,
// which the cache measures by the bucket's maximum age. The row runs the two reads side by side
// over the same three rows, since the one thing that may differ between them is who answers the
// read, and a single in-process server, which holds one copy of the bucket and cannot be made to
// lag, answers both the same way.
func TestTheLeaderRefreshAnswersAsRefreshDoes(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionClock(now.Now))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFor(t, 5*time.Second, r.watcher.Following)
	if err := r.Put("ses_live", SessionEntry{Port: 1, MachineID: "m1", Title: "live"}); err != nil {
		t.Fatalf("register ses_live: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	leader, leaderErr := r.RefreshFromLeader(ctx, "ses_live")
	direct, directErr := r.Refresh(ctx, "ses_live")
	if leaderErr != nil || leader.Title != "live" {
		t.Fatalf("RefreshFromLeader(ses_live) = %+v, %v; want the record the bucket holds", leader, leaderErr)
	}
	if directErr != nil || !reflect.DeepEqual(leader, direct) {
		t.Fatalf("RefreshFromLeader(ses_live) = %+v, Refresh(ses_live) = %+v, %v; want the same record", leader, direct, directErr)
	}

	if _, err := r.RefreshFromLeader(ctx, "ses_missing"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("RefreshFromLeader(ses_missing) = %v, want %v", err, natsgo.ErrKeyNotFound)
	}
	if _, err := r.Refresh(ctx, "ses_missing"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("Refresh(ses_missing) = %v, want %v: the two answer a session the bucket does not hold alike", err, natsgo.ErrKeyNotFound)
	}

	now.advance(2 * time.Minute)
	if _, err := r.RefreshFromLeader(ctx, "ses_live"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("RefreshFromLeader(ses_live) past its deadline = %v, want %v", err, natsgo.ErrKeyNotFound)
	}
	if _, err := r.Refresh(ctx, "ses_live"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("Refresh(ses_live) past its deadline = %v, want %v: the two judge a record past its deadline alike", err, natsgo.ErrKeyNotFound)
	}
}

// The bucket's maximum age drops a record's message and leaves its key with none, while a delete
// or a purge leaves its marker there. The newest leader refresh answers both not found, as
// RefreshFromLeader does, and reports the first alone as absent, which is what tells a session's
// lapse from its stop. A key the bucket never held is absent too. A record the bucket holds is not,
// and neither is one the registry reads past its deadline while the bucket still holds it.
func TestTheNewestLeaderRefreshTellsAKeyWithNoMessageFromAMarker(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := &clock{}
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionClock(now.Now))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFor(t, 5*time.Second, r.watcher.Following)
	for _, sessionID := range []string{"ses_live", "ses_lapsed", "ses_stopped", "ses_purged"} {
		if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", Title: sessionID}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
	}
	ctx := testwait.Context(t)
	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream("KV_"+bus.SessionBucket, &natsgo.StreamPurgeRequest{Subject: testnats.KVSubject(bus.SessionBucket, "ses_lapsed")}); err != nil {
		t.Fatalf("remove the message of ses_lapsed as the bucket's maximum age does: %v", err)
	}
	if err := r.Delete(ctx, "ses_stopped"); err != nil {
		t.Fatalf("delete ses_stopped: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Purge("ses_purged"); err != nil {
		t.Fatalf("purge ses_purged: %v", err)
	}
	for _, row := range []struct {
		sessionID     string
		found, absent bool
	}{
		{"ses_live", true, false},
		{"ses_lapsed", false, true},
		{"ses_stopped", false, false},
		{"ses_purged", false, false},
		{"ses_never", false, true},
	} {
		entry, absent, err := r.RefreshNewestFromLeader(ctx, row.sessionID)
		found := err == nil && entry.Title == row.sessionID
		if found != row.found || absent != row.absent || (!row.found && !errors.Is(err, natsgo.ErrKeyNotFound)) {
			t.Errorf("RefreshNewestFromLeader(%s) = %+v, absent %t, %v; want found %t and absent %t", row.sessionID, entry, absent, err, row.found, row.absent)
		}
	}
	now.advance(2 * time.Minute)
	if _, absent, err := r.RefreshNewestFromLeader(ctx, "ses_live"); !errors.Is(err, natsgo.ErrKeyNotFound) || absent {
		t.Errorf("RefreshNewestFromLeader(ses_live) past its deadline = absent %t, %v; want not found and not absent", absent, err)
	}
}
