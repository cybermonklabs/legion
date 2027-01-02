package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func (g *gate) pass(through func()) {
	close(g.reached)
	<-g.release
	through()
	close(g.done)
}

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

func (c *holdingCache) holdCompletion(t *testing.T, afterSweep func()) *gate {
	g := newGate(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.completion, c.afterSweep = g, afterSweep
	return g
}

func holdingRegistry(t *testing.T, client *bus.Client, watcherNow func() time.Time, options ...SessionRegistryOption) (*SessionRegistry, *holdingCache) {
	t.Helper()
	r := givenUpRegistry(t, client, options...)
	waitFollowing(t, r)
	held := &holdingCache{Cache: sessionCache{r}}
	rebuildWatcher(t, r, r.watcher.KV(), held, kvwatch.WithNow(watcherNow))
	return r, held
}

func listed(t *testing.T, r *SessionRegistry, include ...ListOption) []string {
	t.Helper()
	entries, err := r.List(include...)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return idsOf(entries)
}

func listedByIDs(t *testing.T, r *SessionRegistry, ids []string, include ...ListOption) []string {
	t.Helper()
	entries, err := r.ListByIDs(ids, include...)
	if err != nil {
		t.Fatalf("ListByIDs(%v): %v", ids, err)
	}
	return idsOf(entries)
}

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

func deliverFiller(t *testing.T, r *SessionRegistry) {
	t.Helper()
	var last uint64
	for range 20 {
		last = putRaw(t, r.watcher.KV().Legacy(), "ses_filler", SessionEntry{Port: 9, MachineID: "m1"})
	}
	waitFor(t, "the watcher to deliver every filler record", func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return r.cache.FenceFor(r.watcher.Epoch(), "ses_filler") >= last
	})
}

func TestAHeartbeatNewerThanTheReadsValueWinsAndIsKept(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, held := holdingRegistry(t, client, time.Now)
	putRaw(t, r.watcher.KV().Legacy(), "ses_beat", SessionEntry{Port: 1, MachineID: "m1", Title: "scanned", UpdatedAt: time.Now().UnixMilli()})
	waitFor(t, "the first watcher to apply ses_beat", func() bool {
		entry, err := r.Get("ses_beat")
		return err == nil && entry.Title == "scanned"
	})

	apply := held.holdApply(t, "ses_beat")
	completion := held.holdCompletion(t, nil)
	if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Receive(t, "the read to deliver ses_beat", apply.reached)
	if err := r.Put("ses_beat", SessionEntry{Port: 1, MachineID: "m1", Title: "heartbeat"}); err != nil {
		t.Fatalf("heartbeat during the read: %v", err)
	}
	apply.open()
	testwait.Receive(t, "the read to deliver every record", completion.reached)
	if got := titleOf(t, r, "ses_beat"); got != "heartbeat" {
		t.Fatalf("during the read ses_beat = %q, want the heartbeat's value over the older one the read delivered", got)
	}
	completion.open()
	testwait.Receive(t, "the read's sweep", completion.done)
	if got := titleOf(t, r, "ses_beat"); got != "heartbeat" {
		t.Fatalf("after the read ses_beat = %q, want the heartbeat's value", got)
	}
	if got := listed(t, r); !slices.Equal(got, []string{"ses_beat"}) {
		t.Fatalf("listed after the read = %v, want ses_beat kept", got)
	}
}

func TestASessionRegisteredDuringTheReadIsKeptThroughTheSweep(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, held := holdingRegistry(t, client, time.Now)
	if err := r.Put("ses_before", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	var swept []string
	completion := held.holdCompletion(t, func() { swept = sweptList(r) })
	if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Receive(t, "the read to deliver every record", completion.reached)
	if err := r.Put("ses_during", SessionEntry{Port: 2, MachineID: "m1"}); err != nil {
		t.Fatalf("register during the read: %v", err)
	}
	completion.open()
	testwait.Receive(t, "the read's sweep", completion.done)
	if want := []string{"ses_before", "ses_during"}; !slices.Equal(swept, want) {
		t.Fatalf("listed right after the sweep = %v, want %v", swept, want)
	}
	waitFollowing(t, r)
	if got, want := listed(t, r), []string{"ses_before", "ses_during"}; !slices.Equal(got, want) {
		t.Fatalf("listed after the read = %v, want %v", got, want)
	}
}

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
	if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Receive(t, "the read to deliver every record", completion.reached)
	if err := r.Delete(context.Background(), "ses_gone"); err != nil {
		t.Fatalf("Delete during the read: %v", err)
	}
	completion.open()
	testwait.Receive(t, "the read's sweep", completion.done)
	if want := []string{"ses_kept"}; !slices.Equal(swept, want) {
		t.Fatalf("listed right after the sweep = %v, want %v", swept, want)
	}
	waitFollowing(t, r)
	if _, err := r.Refresh(testwait.Context(t), "ses_gone"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Refresh(ses_gone) after the read = %v, want not found", err)
	}
	if got, want := listed(t, r), []string{"ses_kept"}; !slices.Equal(got, want) {
		t.Fatalf("listed after the read = %v, want %v", got, want)
	}
}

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

func TestAResultFromABucketSinceRecreatedIsDropped(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		delay func(t *testing.T, kv *delayingKV) *gate
		call  func(ctx context.Context, r *SessionRegistry) error
	}{
		{
			name:  "a heartbeat",
			delay: func(t *testing.T, kv *delayingKV) *gate { return kv.delay(t, &kv.puts, "ses_a") },
			call: func(_ context.Context, r *SessionRegistry) error {
				return r.Put("ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "old"})
			},
		},
		{
			name:  "a bucket read",
			delay: func(t *testing.T, kv *delayingKV) *gate { return kv.delay(t, &kv.gets, "ses_a") },
			call: func(ctx context.Context, r *SessionRegistry) error {
				_, err := r.Refresh(ctx, "ses_a")
				return err
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			r := givenUpRegistry(t, client)
			delayed := &delayingKV{KeyValue: r.watcher.KV().Legacy()}
			r.callThrough(t, delayed)
			for range 20 {
				putRaw(t, delayed.KeyValue, "ses_filler", SessionEntry{Port: 9, MachineID: "m1"})
			}
			if err := r.Put("ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "old"}); err != nil {
				t.Fatalf("Put: %v", err)
			}

			held := test.delay(t, delayed)
			done := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() { done <- test.call(ctx, r) }()
			testwait.Receive(t, "the old bucket to answer the delayed call", held.reached)

			js, err := jetStreamUntilGiveUp(t, client.Conn)
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
				t.Fatalf("delete the session bucket: %v", err)
			}
			recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket})
			putRaw(t, recreated, "ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "new", UpdatedAt: time.Now().UnixMilli()})
			putRaw(t, recreated, "ses_b", SessionEntry{Port: 2, MachineID: "m1", UpdatedAt: time.Now().UnixMilli()})
			if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
				t.Fatalf("Rewatch: %v", err)
			}
			waitFor(t, "the watcher to follow the recreated bucket", func() bool { return r.watcher.Epoch() == 1 && r.watcher.Following() })

			held.open()
			if err := testwait.Receive(t, "the delayed call to answer once its gate opened", done); err != nil {
				t.Fatalf("the delayed call: %v", err)
			}
			if got := titleOf(t, r, "ses_a"); got != "new" {
				t.Fatalf("ses_a = %q after the old bucket's answer, want the new bucket's", got)
			}
			if got, want := listed(t, r), []string{"ses_a", "ses_b"}; !slices.Equal(got, want) {
				t.Fatalf("listed = %v, want the new bucket's sessions %v", got, want)
			}
			putRaw(t, recreated, "ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "newer", UpdatedAt: time.Now().UnixMilli()})
			waitFor(t, "the watcher to apply ses_a's newer value", func() bool {
				entry, err := r.Get("ses_a")
				return err == nil && entry.Title == "newer"
			})
		})
	}
}

type refreshed struct {
	entry SessionEntry
	err   error
}

func TestARefreshOvertakenByAWatchAnswersTheBucketsEntry(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := givenUpRegistry(t, client)
	waitFollowing(t, r)
	base := r.watcher.KV()
	delayed := &delayingKV{KeyValue: base.Legacy()}
	held := &holdingCache{Cache: sessionCache{r}}
	rebuildWatcher(t, r, bus.NewKeyValue(delayed, delayed.watching(base.WatchHandle()), base.Streams()), held, kvwatchtest.WithoutStreamProbe())
	deliverFiller(t, r)

	js, err := jetStreamUntilGiveUp(t, client.Conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket})
	putRaw(t, recreated, "ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "live", UpdatedAt: time.Now().UnixMilli()})

	get := delayed.delay(t, &delayed.gets, "ses_a")
	done := make(chan refreshed, 1)
	ctx := testwait.Context(t)
	go func() {
		entry, err := r.Refresh(ctx, "ses_a")
		done <- refreshed{entry: entry, err: err}
	}()
	testwait.Receive(t, "the bucket to answer the refresh's read", get.reached)
	apply := held.holdApply(t, "ses_a")
	if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Receive(t, "the new bucket's read to deliver ses_a", apply.reached)
	if _, err := r.Get("ses_a"); !errors.Is(err, natsgo.ErrKeyNotFound) || r.watcher.Epoch() != 1 || r.watcher.Following() {
		t.Fatalf("while the new bucket's read is held: Get(ses_a) = %v in epoch %d, following %t; want not found yet in epoch 1, and not following", err, r.watcher.Epoch(), r.watcher.Following())
	}

	get.open()
	got := testwait.Receive(t, "the overtaken Refresh to answer once its gate opened", done)
	if got.err != nil || got.entry.Title != "live" {
		t.Fatalf("Refresh(ses_a) overtaken by the watch = %+v, %v; want the live entry the bucket returned", got.entry, got.err)
	}
	apply.open()
	testwait.Receive(t, "the new bucket's read to apply ses_a", apply.done)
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
//
// Neither bucket has a maximum age of its own (agelessSessionBucket, and a recreate that names
// none), so the server keeps the filler records the first bucket's watcher must deliver, and the
// new session's record, however long the machine takes. The registry, which finds no age on its
// bucket, expires its rows by the TTL it was opened with, on a clock the test holds: the record is
// within that TTL until the test moves the clock one TTL past the Created the server stamped on it.
func TestARefreshTheFenceDropsAnswersTheBucketsEntry(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	agelessSessionBucket(t, client)
	clock := clocktest.New(time.Now())
	r := givenUpRegistry(t, client, WithSessionTTL(time.Minute), WithSessionClock(clock.Now))
	waitFollowing(t, r)
	rebuildWatcher(t, r, r.watcher.KV(), sessionCache{r}, kvwatchtest.WithoutStreamProbe())

	deliverFiller(t, r)
	if err := r.Put("ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "old"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := r.Delete(context.Background(), "ses_a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	waitCaughtUp(t, "the watcher to apply ses_a's Put and Delete", r)
	ctx := testwait.Context(t)
	js, err := jetStreamUntilGiveUp(t, client.Conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket})
	putRaw(t, recreated, "ses_a", SessionEntry{Port: 1, MachineID: "m1", Title: "new", UpdatedAt: time.Now().UnixMilli()})
	if r.watcher.Epoch() != 0 {
		t.Fatalf("epoch %d, want the watcher still on the first bucket's epoch 0", r.watcher.Epoch())
	}

	entry, err := r.Refresh(ctx, "ses_a")
	if err != nil || entry.Title != "new" {
		t.Fatalf("Refresh(ses_a) below the fence = %+v, %v; want the live entry the bucket returned", entry, err)
	}
	clock.Set(recordCreated(t, recreated, "ses_a").Add(time.Minute + time.Millisecond))
	if _, err := r.Refresh(ctx, "ses_a"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Refresh(ses_a) below the fence past its TTL = %v, want not found", err)
	}
}

type heldRead struct {
	r                       *SessionRegistry
	completion              *gate
	registryNow, watcherNow *clocktest.Fake
	heartbeat               SessionEntry
	rows                    [2]string
}

func holdAReadPastTheLiveWindow(t *testing.T) heldRead {
	t.Helper()
	client := setupNATS(t)
	start := time.Now()
	h := heldRead{registryNow: clocktest.New(start), watcherNow: clocktest.New(start), rows: [...]string{"ses_old", "ses_stalled"}}
	r, holding := holdingRegistry(t, client, h.watcherNow.Now, WithSessionTTL(time.Minute), WithSessionClock(h.registryNow.Now), WithSessionLiveWindow(time.Minute))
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
	if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Receive(t, "the read to deliver every record", h.completion.reached)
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
	if entry, _ := r.Lookup("ses_old"); entry.UpdatedAt != h.heartbeat.UpdatedAt {
		t.Fatalf("Lookup(ses_old) during the read answered %+v, want the record the copy holds, last registered at %d", entry, h.heartbeat.UpdatedAt)
	}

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
	if got := r.LastSeenEntry(t.Context(), "ses_old").UpdatedAt; got != h.heartbeat.UpdatedAt {
		t.Fatalf("LastSeen(ses_old) after the sweep = %d, want its last heartbeat %d", got, h.heartbeat.UpdatedAt)
	}
}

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
	if _, state := r.Lookup("ses_old"); state != Unresponsive {
		t.Errorf("Lookup(ses_old) during the read = %s, want %s: judged at the stale episode's start, not at the current time", state, Unresponsive)
	}
	if _, err := r.Get("ses_old"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("Get(ses_old) during the read = %v, want %v past its deadline: judged at the stale episode's start, not at the current time", err, natsgo.ErrKeyNotFound)
	}
	if got := r.LastSeenEntry(t.Context(), "ses_old").UpdatedAt; got != h.heartbeat.UpdatedAt {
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

func TestAListWithGoneHasOneRowForASessionThatAgesDuringAStaleEpisode(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	start := time.Now()
	registryNow, watcherNow := clocktest.New(start), clocktest.New(start)
	r, _ := holdingRegistry(t, client, watcherNow.Now, WithSessionClock(registryNow.Now), WithSessionLiveWindow(time.Minute), WithSessionGoneHorizon(10*time.Minute), WithSessionTTL(time.Hour))
	if err := r.Put("ses_held", SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	requireRow := func(when string, want State) {
		t.Helper()
		options := []ListOption{AtStaleEpisodeStart(), IncludeUnresponsive(), WithGone()}
		all, err := r.List(options...)
		byID, byIDErr := r.ListByIDs([]string{"ses_held"}, options...)
		if err := errors.Join(err, byIDErr); err != nil {
			t.Fatalf("list %s: %v", when, err)
		}
		for list, rows := range map[string][]ListEntry{"List": all, "ListByIDs": byID} {
			if len(rows) != 1 || rows[0].SessionID != "ses_held" || rows[0].State != want {
				t.Errorf("%s %s = %+v, want ses_held once, %s", list, when, rows, want)
			}
		}
	}
	r.Disconnected()
	for _, step := range []struct {
		wait time.Duration
		now  State
	}{{2 * time.Minute, Unresponsive}, {9 * time.Minute, Gone}} {
		registryNow.Advance(step.wait)
		if _, state := r.Lookup("ses_held"); state != step.now {
			t.Fatalf("Lookup(ses_held) while disconnected = %s, want %s", state, step.now)
		}
		requireRow(fmt.Sprintf("while disconnected, of a session that reads %s now", step.now), Live)
	}
	if err := r.Rewatch(context.Background(), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitFollowing(t, r)
	requireRow("once the copy follows again", Gone)
}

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

func registryWatchingOn(t *testing.T, client *bus.Client, watcherNow func() time.Time, options ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	r := givenUpRegistry(t, client, options...)
	waitFollowing(t, r)
	rebuildWatcher(t, r, r.watcher.KV(), sessionCache{r}, kvwatch.WithNow(watcherNow), kvwatchtest.WithoutStreamProbe())
	return r
}

// A session bucket recreated with another TTL expires its rows by its own: the read of the new
// bucket adopts its MaxAge.
//
// The recreated bucket keeps ses_long for a day, so the read of the new bucket finds it however
// long the machine takes; the registry reads a clock the test holds, and the expiry is checked at
// moments computed from the record's own Created. What the row proves about MaxAge: the registry
// adopts the age the recreated bucket carries as its TTL, and measures the row's deadline as that
// age past the record's Created, so the row is live a millisecond before that deadline, past the
// first bucket's TTL, and gone a millisecond after it. That the server itself drops the record at
// that age is the server's own behaviour, which this row never measured.
//
// The test asks the server for Created before the move. Asked after the wait for the new bucket, it
// would give the read time to end, and a watcher that reports the old bucket's Following would pass.
func TestABucketRecreatedWithAnotherTTLMovesTheExpiry(t *testing.T) {
	t.Parallel()
	const firstTTL, maxAge = time.Minute, 24 * time.Hour
	client := setupNATS(t)
	clock := clocktest.New(time.Now())
	r := givenUpRegistry(t, client, WithSessionTTL(firstTTL), WithSessionClock(clock.Now))
	waitFollowing(t, r)

	js, err := jetStreamUntilGiveUp(t, client.Conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: maxAge})
	putRaw(t, recreated, "ses_long", SessionEntry{Port: 1, MachineID: "m1", UpdatedAt: time.Now().UnixMilli()})
	expires := recordCreated(t, recreated, "ses_long").Add(maxAge)
	if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitFor(t, "the watcher to follow the recreated bucket", func() bool { return r.watcher.Epoch() == 1 && r.watcher.Following() })
	if got := r.TTL(); got != maxAge {
		t.Fatalf("TTL after the recreate = %s, want the new bucket's %s", got, maxAge)
	}

	clock.Set(expires.Add(-time.Millisecond))
	if _, err := r.Get("ses_long"); err != nil {
		t.Fatalf("Get(ses_long) a millisecond before the new bucket's %s from its write = %v, want it live", maxAge, err)
	}
	clock.Set(expires.Add(time.Millisecond))
	if _, err := r.Get("ses_long"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_long) a millisecond past the new bucket's %s from its write = %v, want it expired", maxAge, err)
	}
}

// The leader-answered refresh is Refresh with the leader of the bucket's stream answering the
// read, and answers what Refresh answers: the record for a session whose registration stands,
// not found for one the bucket does not hold, and not found for a record past its deadline,
// which the cache measures by the bucket's maximum age. The row runs the two reads side by side
// over the same three rows, since the one thing that may differ between them is who answers the
// read, and a single in-process server, which holds one copy of the bucket and cannot be made to
// lag, answers both the same way.
//
// The bucket has no maximum age of its own, so the server keeps ses_live for every read however
// long the machine takes, and its deadline is the registry's TTL past the record's Created,
// measured on a clock the test holds: the record is past it only once the test moves that clock.
// If this test fails because it is brittle, delete it.
func TestTheLeaderRefreshAnswersAsRefreshDoes(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	agelessSessionBucket(t, client)
	clock := clocktest.New(time.Now())
	r := givenUpRegistry(t, client, WithSessionTTL(time.Minute), WithSessionClock(clock.Now))
	waitFollowing(t, r)
	if err := r.Put("ses_live", SessionEntry{Port: 1, MachineID: "m1", Title: "live"}); err != nil {
		t.Fatalf("register ses_live: %v", err)
	}
	ctx := testwait.Context(t)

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

	clock.Set(recordCreated(t, r.watcher.KV().Legacy(), "ses_live").Add(time.Minute + time.Millisecond))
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
	now := clocktest.New(time.Now())
	r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute), WithSessionClock(now.Now))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(r.StopWatch)
	waitFor(t, "the opened registry to follow its bucket", r.watcher.Following)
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
	now.Advance(2 * time.Minute)
	if _, absent, err := r.RefreshNewestFromLeader(ctx, "ses_live"); !errors.Is(err, natsgo.ErrKeyNotFound) || absent {
		t.Errorf("RefreshNewestFromLeader(ses_live) past its deadline = absent %t, %v; want not found and not absent", absent, err)
	}
}
