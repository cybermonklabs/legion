package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gate holds one call until the test opens it. reached closes once the call is held; done closes
// once it has run on, after the gate opened.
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

// holdingCache is the registry's cache with a test's gates in front of its hooks: the next apply
// of a key a test holds, the next read's beginning, and the next read's completion, wait for the
// test. A beginning held is a read whose watch has moved the watcher's epoch onto a new handle
// while the copy still reads under the old one. A completion held is a read that has delivered
// every record and has not yet swept, the moment a list during a read sees.
type holdingCache struct {
	kvwatch.Cache
	mu         sync.Mutex
	applies    map[string]*gate
	begin      *gate
	completion *gate
	afterSweep func()
}

func (c *holdingCache) BeginRead(read kvwatch.Read) {
	c.mu.Lock()
	g := c.begin
	c.begin = nil
	c.mu.Unlock()
	if g == nil {
		c.Cache.BeginRead(read)
		return
	}
	g.pass(func() { c.Cache.BeginRead(read) })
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

// holdBegin holds the next read's beginning.
func (c *holdingCache) holdBegin(t *testing.T) *gate {
	g := newGate(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.begin = g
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

// rewatchWhileGated rewatches reg onto conn while the test's cache gates (holdingCache,
// gatedRoleClaims) are armed and still closed, and fails t on an error. Rewatch runs on a goroutine
// of its own (testwait.Returns): a hook held at a gate holds the watcher's applyMu, which every
// cache hook runs under and which Rewatch's watch takes to install its watcher
// (kvwatch.Watcher.watch), so a read other than Rewatch's that took a gate first would hold
// Rewatch there for good, and the test then fails at the give-up naming Rewatch rather than hanging
// until the test binary's timeout, as these tests did when the watcher's own stream probe re-read
// a recreated bucket (confirmStream, armReread, reread, watch). The tests that call it turn that
// probe off (kvwatch.WithStreamProbeInterval), so only Rewatch's read reaches the new bucket; that
// read's watch has installed its watcher and released applyMu before its consumer can reach a
// gate, so Rewatch can return while that consumer is held there. The cache the registry runs on
// blocks in no hook (interestCache, roleCache), so a Rewatch there waits on applyMu only while a
// hook does its in-memory work.
func rewatchWhileGated(t *testing.T, reg *Registry, conn *natsgo.Conn) {
	t.Helper()
	var err error
	testwait.Returns(t, "Rewatch to return while the cache's gates are still closed", func() {
		err = reg.Rewatch(context.Background(), conn)
	})
	if err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
}

// delayingKV is an interest bucket handle whose next Get of a key a test delays reads the bucket at
// once and answers only once the test opens its gate, so the answer arrives after whatever the
// test does in between.
type delayingKV struct {
	natsgo.KeyValue
	mu   sync.Mutex
	gets map[string]*gate
}

func (kv *delayingKV) delayGet(t *testing.T, key string) *gate {
	g := newGate(t)
	kv.mu.Lock()
	defer kv.mu.Unlock()
	if kv.gets == nil {
		kv.gets = map[string]*gate{}
	}
	kv.gets[key] = g
	return g
}

func (kv *delayingKV) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.KeyValue.Get(key)
	kv.mu.Lock()
	g := kv.gets[key]
	delete(kv.gets, key)
	kv.mu.Unlock()
	if g != nil {
		g.pass(func() {})
	}
	return entry, err
}

// rebuiltRegistry opens a registry on the test's own buckets (openRegistry), waits for its first
// read to complete, and rebuilds its watcher, not yet started, over a delayingKV and with a
// holdingCache in front of its cache, so the test can hold that watcher's first read before it
// starts it. The buckets are empty, so nothing more reaches the cache through the watcher replaced
// here. The rebuilt watcher's Rewatch looks the bucket up with the time left to the shared give-up
// as its wait (kvwatch.WithRequestWait, untilGiveUp), as the watcher Open built has it
// (openOnScanClock), so a lookup the server answers late is not ended at kvwatch's own 10 s.
// options follow those, for a test that turns the watcher's stream probe off
// (kvwatch.WithStreamProbeInterval) so only its Rewatch reads a recreated bucket. The
// registry's clock is openRegistry's fake standing at registryClockStart, which nothing moves, so a
// case states a row's age against it (Registry.now).
func rebuiltRegistry(t *testing.T, conn *natsgo.Conn, options ...kvwatch.Option) (*Registry, *holdingCache, *delayingKV) {
	t.Helper()
	reg := openRegistry(t, conn)
	waitFor(t, reg.watcher.Following)
	reg.watcher.End(testwait.Context(t))
	delayed := &delayingKV{KeyValue: reg.watcher.KV().Legacy()}
	held := &holdingCache{Cache: interestCache{reg}}
	options = append([]kvwatch.Option{kvwatch.WithRequestWait(untilGiveUp(t))}, options...)
	reg.watcher = kvwatch.New("interest registry", bus.NewKeyValue(delayed, reg.watcher.KV().WatchHandle(), reg.watcher.KV().Streams()), held, options...)
	return reg, held, delayed
}

// cachedIDs is the sessions whose interest the cache holds, for a hook to read right after a
// sweep.
func cachedIDs(r *Registry) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, r.cache.Len())
	for id := range r.cache.All() {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// The interest list is refused until the copy has completed a read of the bucket, while the
// cache-only Cached answers what the copy holds and never reads the bucket.
func TestTheInterestListIsRefusedUntilAReadCompletes(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, held, delayed := rebuiltRegistry(t, conn)
	putInterest(t, delayed.KeyValue, Interest{SessionID: "ses_a", MachineID: "m1", Topics: []string{"notifications.a"}}, reg.now)
	completion := held.holdCompletion(t, nil)
	reg.watcher.Start()
	testwait.Receive(t, "the first read to deliver every record", completion.reached)

	if _, err := reg.List(); !errors.Is(err, kvwatch.ErrRefilling) {
		t.Fatalf("List before the first read completed = %v, want kvwatch.ErrRefilling", err)
	}
	if err := reg.Servable(); !errors.Is(err, kvwatch.ErrRefilling) {
		t.Fatalf("Servable before the first read completed = %v, want kvwatch.ErrRefilling", err)
	}
	if _, ok := reg.Cached("ses_a"); !ok {
		t.Fatal("Cached(ses_a) misses the interest the read delivered")
	}
	if _, ok := reg.Cached("ses_elsewhere"); ok {
		t.Fatal("Cached(ses_elsewhere) answered an interest the bucket does not hold")
	}

	completion.open()
	waitFor(t, reg.watcher.Following)
	items, err := reg.List()
	if err != nil {
		t.Fatalf("List after the read: %v", err)
	}
	if len(items) != 1 || items[0].SessionID != "ses_a" {
		t.Fatalf("List after the read = %+v, want ses_a's interest", items)
	}
}

// A read-through that a recreate of the interest bucket overtakes read the old bucket: its answer
// reaches the cache after the new bucket's read has completed, and is dropped. Applied, its
// revision would fence out the new bucket's revisions, which number from 1 again, and the copy
// would keep the old topics past every later write to the new bucket.
func TestAReadThroughOfABucketSinceRecreatedIsDropped(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, held, delayed := rebuiltRegistry(t, conn)
	reg.watcher.Start()
	waitFor(t, reg.watcher.Following)
	// The old bucket's revisions run well past the new bucket's.
	for range 20 {
		putInterest(t, delayed.KeyValue, Interest{SessionID: "ses_filler", MachineID: "m1", Topics: []string{"notifications.filler"}}, reg.now)
	}
	// The watcher's apply of ses_a is held, so the cache misses it and Get reads it through.
	apply := held.holdApply(t, "ses_a")
	putInterest(t, delayed.KeyValue, Interest{SessionID: "ses_a", MachineID: "m1", Topics: []string{"notifications.old"}}, reg.now)
	testwait.Receive(t, "the watcher to deliver ses_a", apply.reached)
	read := delayed.delayGet(t, "ses_a")
	done := make(chan error, 1)
	go func() {
		_, err := reg.Get(context.Background(), "ses_a")
		done <- err
	}()
	testwait.Receive(t, "the old bucket to answer the read-through", read.reached)
	apply.open()

	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
		t.Fatalf("delete the interest bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
	putInterest(t, recreated, Interest{SessionID: "ses_a", MachineID: "m1", Topics: []string{"notifications.new"}}, reg.now)
	if err := reg.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitFor(t, func() bool { return reg.watcher.Epoch() == 1 && reg.watcher.Following() })

	read.open()
	if err := testwait.Receive(t, "the read-through's answer once the old bucket's read is let through", done); err != nil {
		t.Fatalf("the read-through: %v", err)
	}
	if got := reg.Match("m1", "notifications.old"); len(got) != 0 {
		t.Fatalf("the old bucket's read-through reached the cache: %+v", got)
	}
	if got := reg.Match("m1", "notifications.new"); len(got) != 1 {
		t.Fatalf("ses_a's new-bucket interest = %+v, want it matched", got)
	}
	putInterest(t, recreated, Interest{SessionID: "ses_a", MachineID: "m1", Topics: []string{"notifications.newer"}}, reg.now)
	waitForMatches(t, reg, "the watcher to deliver ses_a's later write to the recreated bucket", "m1", "notifications.newer", 1)
}

// A read-through that began while the read was under way and answers only after the read's sweep
// adds an interest only when its revision passes the fence: one the bucket still holds is cached,
// and one deleted since the read-through read it is not brought back.
func TestAReadThroughSpanningTheReadsCompletionAddsOnlyWhatTheBucketHolds(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, held, delayed := rebuiltRegistry(t, conn)
	completion := held.holdCompletion(t, nil)
	reg.watcher.Start()
	testwait.Receive(t, "the read to deliver every record", completion.reached)

	reads := map[string]*gate{}
	done := make(chan error, 2)
	for _, sessionID := range []string{"ses_live", "ses_gone"} {
		putInterest(t, delayed.KeyValue, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{"notifications." + sessionID}}, reg.now)
		reads[sessionID] = delayed.delayGet(t, sessionID)
		go func() {
			_, err := reg.Get(context.Background(), sessionID)
			done <- err
		}()
		testwait.Receive(t, sessionID+"'s read-through to read the bucket", reads[sessionID].reached)
	}
	if err := delayed.KeyValue.Delete("ses_gone"); err != nil {
		t.Fatalf("delete ses_gone: %v", err)
	}
	gone, err := delayed.KeyValue.History("ses_gone")
	if err != nil {
		t.Fatalf("history of ses_gone: %v", err)
	}
	deleted := gone[len(gone)-1].Revision()

	completion.open()
	waitFor(t, func() bool {
		reg.mu.RLock()
		defer reg.mu.RUnlock()
		return reg.watcher.Following() && reg.cache.FenceFor(reg.watcher.Epoch(), "ses_gone") == deleted
	})
	for _, read := range reads {
		read.open()
	}
	for range reads {
		if err := testwait.Receive(t, "a read-through's answer once its read is let through", done); err != nil {
			t.Fatalf("a read-through: %v", err)
		}
	}
	if _, ok := reg.Cached("ses_live"); !ok {
		t.Fatal("ses_live's interest, which the bucket holds, is not cached")
	}
	if item, ok := reg.Cached("ses_gone"); ok {
		t.Fatalf("the read-through brought back ses_gone's deleted interest: %+v", item)
	}
	if got := cachedIDs(reg); !slices.Equal(got, []string{"ses_live"}) {
		t.Fatalf("cached = %v, want ses_live alone", got)
	}
}

// The reaper asks whether each session is live with no lock of the interest cache held, so a
// liveness check that waits on a bucket read stalls no write to the cache; an interest written
// again while its check was under way is kept, even when the check finds its session gone.
func TestTheReaperAsksLivenessOutsideTheCacheLockAndKeepsAnInterestWrittenSince(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, kv := coldRegistry(t, conn)
	stale := reg.now().Add(-20 * time.Minute).UnixMilli()
	for _, sessionID := range []string{"ses_dead", "ses_rewritten"} {
		putInterest(t, kv, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{"notifications.agent." + sessionID}, UpdatedAt: stale}, reg.now)
		if _, err := reg.Get(context.Background(), sessionID); err != nil {
			t.Fatalf("warm %s: %v", sessionID, err)
		}
	}

	asked := newGate(t)
	reaped := make(chan InterestSweep, 1)
	ctx := testwait.Context(t)
	go func() {
		sweep, err := reg.Reap(ctx, func(sessionID string) (bool, error) {
			if sessionID == "ses_rewritten" {
				asked.pass(func() {})
			}
			return false, nil
		}, interestLastWrite(reg), 10*time.Minute)
		if err != nil {
			t.Errorf("Reap: %v", err)
		}
		reaped <- sweep
	}()
	testwait.Receive(t, "the reaper to ask after ses_rewritten", asked.reached)
	written := make(chan error, 1)
	go func() {
		_, err := reg.Upsert(Interest{SessionID: "ses_rewritten", MachineID: "m1"}, []string{"notifications.ses_rewritten"})
		written <- err
	}()
	// The reaper stays at its liveness check until the gate opens below, so a reaper that held the
	// cache's lock there never lets this Upsert answer, and the wait gives up naming it.
	if err := testwait.Receive(t, "the Upsert's answer while the reaper waits on liveness, which a reaper holding the cache's lock never lets come", written); err != nil {
		t.Fatalf("Upsert while the reaper waits on liveness: %v", err)
	}
	asked.open()
	if sweep := testwait.Receive(t, "the reaper's result once its liveness check answered", reaped); sweep != (InterestSweep{Reaped: 1}) {
		t.Fatalf("Reap = %+v, want only ses_dead's interest deleted", sweep)
	}
	if _, err := kv.Get("ses_dead"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("ses_dead's interest after the reaper: %v, want it deleted", err)
	}
	if _, err := kv.Get("ses_rewritten"); err != nil {
		t.Fatalf("ses_rewritten's interest after the reaper: %v, want it kept", err)
	}
}

// A liveness check that could not read a session's record keeps that session's interest.
func TestTheReaperKeepsAnInterestWhoseSessionItCouldNotRead(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, kv := coldRegistry(t, conn)
	putInterest(t, kv, Interest{SessionID: "ses_unread", MachineID: "m1", Topics: []string{"notifications.unread"}, UpdatedAt: reg.now().Add(-20 * time.Minute).UnixMilli()}, reg.now)
	if _, err := reg.Get(context.Background(), "ses_unread"); err != nil {
		t.Fatalf("warm ses_unread: %v", err)
	}
	sweep, err := reg.Reap(testwait.Context(t), func(string) (bool, error) { return false, errors.New("the session bucket did not answer") }, interestLastWrite(reg), 10*time.Minute)
	if err != nil || sweep != (InterestSweep{}) {
		t.Fatalf("Reap = %+v, %v; want no changes", sweep, err)
	}
	if _, err := kv.Get("ses_unread"); err != nil {
		t.Fatalf("ses_unread's interest after the reaper: %v, want it kept", err)
	}
}

// The reaper judges the row its copy holds, and the row the bucket holds is another one while a
// recreated bucket's first read is under way: the copy holds no revision for the key then
// (kvwatch.Copy.FenceFor), and a registration on another listener has already written the
// session's row into the new bucket. A pass that deleted whatever revision the bucket answered
// would take that fresh row - a session's live registration, past no allowance, which no pass
// ever judged - and count it reaped. So the pass reads the row and its revision from the bucket
// and deletes only the row it judged, which the fresh row's UpdatedAt is not.
func TestTheReaperKeepsARowWrittenWhileItsCopyHeldNoRevisionForTheKey(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	// No stream probe: the watcher would read the recreated bucket by itself (confirmStream,
	// armReread), which leaves the test unable to tell whether Rewatch reads it.
	reg, held, delayed := rebuiltRegistry(t, conn, kvwatch.WithStreamProbeInterval(0))
	reg.watcher.Start()
	waitFor(t, reg.watcher.Following)

	stale := reg.now().Add(-20 * time.Minute).UnixMilli()
	putInterest(t, delayed.KeyValue, Interest{SessionID: "ses_x", MachineID: "m1", Topics: []string{"notifications.agent.ses_x"}, UpdatedAt: stale}, reg.now)
	waitFor(t, func() bool { _, ok := reg.Cached("ses_x"); return ok })

	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
		t.Fatalf("delete the interest bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
	fresh := reg.now().UnixMilli()
	putInterest(t, recreated, Interest{SessionID: "ses_x", MachineID: "m1", Topics: []string{"notifications.fresh"}, UpdatedAt: fresh}, reg.now)

	// The new bucket's read is under way and has not delivered ses_x yet, nor swept, so the copy
	// still holds the old bucket's row and no revision of the new bucket's for it.
	apply := held.holdApply(t, "ses_x")
	completion := held.holdCompletion(t, nil)
	rewatchWhileGated(t, reg, conn)
	testwait.Receive(t, "a read of the new bucket to deliver ses_x", apply.reached)
	if item, ok := reg.Cached("ses_x"); !ok || item.UpdatedAt != stale {
		t.Fatalf("precondition: the copy holds %+v (%v), want the old bucket's stale row", item, ok)
	}

	sweep, err := reg.Reap(testwait.Context(t), func(string) (bool, error) { return false, nil }, interestLastWrite(reg), 10*time.Minute)
	if err != nil {
		t.Fatalf("Reap: %v", err)
	}
	if _, err := recreated.Get("ses_x"); err != nil {
		t.Fatalf("ses_x's fresh row (updated_at %d) after a pass that judged the stale row (updated_at %d, %+v): %v, want it kept", fresh, stale, sweep, err)
	}
	if sweep != (InterestSweep{}) {
		t.Fatalf("Reap = %+v, want no changes: the bucket holds a row the pass never judged", sweep)
	}
	apply.open()
	completion.open()
	row, _, err := reg.RefreshAt(context.Background(), "ses_x")
	if err != nil || row.UpdatedAt != fresh {
		t.Fatalf("the bucket's row after the pass = %+v (%v), want the fresh one", row, err)
	}
}

// A role claim merges its topic into the row the bucket holds, under that row's revision, and
// never into the row its own copy holds: the claim carries no topic set of its own, so a write
// built from a stale row stores that row's topics back, dropping every topic a registration on
// another listener was answered 200 for since and putting back every topic an unsubscribe
// removed. The bucket refuses the write built from the stale row, and the claim builds it again
// from the row that refused it (UpsertWithin).
func TestARoleClaimKeepsATopicAnotherWriterAddedToTheRow(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, _, delayed := rebuiltRegistry(t, conn)
	reg.watcher.Start()
	waitFor(t, reg.watcher.Following)

	const sessionID = "ses_role_claim_fence"
	const kept, added = "notifications.kept", "notifications.added"
	const role, roleTopic = "legion-controller", "notifications.role.legion-controller"
	putInterest(t, delayed.KeyValue, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{kept}}, reg.now)
	waitFor(t, func() bool { _, ok := reg.Cached(sessionID); return ok })
	// From here the copy is delivered nothing: it holds the row the claim would merge into, and
	// the bucket holds the row another listener's registration stored after it.
	reg.StopWatch()
	putInterest(t, delayed.KeyValue, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{added, kept}}, reg.now)

	if _, _, err := reg.SetRole(sessionID, "m1", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, sessionID, err)
	}
	row, _, err := reg.RefreshAt(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the row the role claim left: %v", err)
	}
	if want := []string{added, kept, roleTopic}; !slices.Equal(row.Topics, want) {
		t.Fatalf("the row after the role claim holds %v, want %v: the topic the other listener's registration added is the row's too", row.Topics, want)
	}
}

// A registration's write judges the row the bucket holds and not the one its copy holds, even
// where that judgement is to write nothing: a heartbeat whose plan merges to the row the copy
// holds would otherwise be answered 200 from that row with nothing stored and no
// compare-and-swap made, while the bucket holds the row a registration on another listener was
// answered 200 for. The row moved under the plan, so the write is refused and the route plans
// again over what the bucket holds and filters the session's consumer on that plan
// (UpsertPlanned, cmd/listener's registerSession).
func TestAPlannedWriteThatWouldStoreNothingIsRefusedWhenTheRowMoved(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg, _, delayed := rebuiltRegistry(t, conn)
	reg.watcher.Start()
	waitFor(t, reg.watcher.Following)

	const sessionID = "ses_planned_skip_fence"
	const kept, added = "notifications.kept", "notifications.added"
	// The row is stamped at the registry's clock's present, so a heartbeat that merges to it is
	// young enough to leave alone (InterestRefreshAge) and the plan below would store nothing.
	putInterest(t, delayed.KeyValue, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{kept}, UpdatedAt: reg.now().UnixMilli()}, reg.now)
	waitFor(t, func() bool { _, ok := reg.Cached(sessionID); return ok })
	plan, err := reg.PlanInterest(context.Background(), sessionID, []string{kept})
	if err != nil {
		t.Fatalf("plan the registration of %s: %v", sessionID, err)
	}

	// From here the copy is delivered nothing: it holds the row the plan read, and the bucket
	// holds the row another listener's registration stored after it.
	reg.StopWatch()
	putInterest(t, delayed.KeyValue, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{added, kept}, UpdatedAt: reg.now().UnixMilli()}, reg.now)

	row, _, err := reg.UpsertPlanned(context.Background(), Interest{SessionID: sessionID, MachineID: "m1"}, plan, nil)
	if !errors.Is(err, ErrInterestPlanConflict) {
		t.Fatalf("the planned write answered %+v (%v), want %v: the row it would have answered from is not the one the bucket holds", row, err, ErrInterestPlanConflict)
	}
	stored, _, err := reg.RefreshAt(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the row the refused write left: %v", err)
	}
	if want := []string{added, kept}; !slices.Equal(stored.Topics, want) {
		t.Fatalf("the row after the refused write holds %v, want %v: a refused write stores nothing", stored.Topics, want)
	}
}

// A removal whose cache answers the session's row at a fence of 0 stores nothing over a bucket
// that holds no row of the session. The fence is 0 between a watch that moved the watcher onto a
// recreated bucket and that watch's read beginning (kvwatch.Copy.FenceFor), while the copy still
// holds the old bucket's row: a write at revision 0 creates the key, so a removal written there
// would store a row no registration wrote, the old row less the topics removed. The removal reads
// the row from the stream's leader instead, which holds none. Rows: a removal of every topic, and
// of one of two.
func TestARemovalOverACacheFencedAtZeroStoresNoRow(t *testing.T) {
	t.Parallel()
	for _, removal := range []struct {
		name   string
		topics []string
	}{
		{"every_topic", nil},
		{"one_topic", []string{"notifications.a"}},
	} {
		t.Run(removal.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			reg, held, _ := rebuiltRegistry(t, conn, kvwatch.WithStreamProbeInterval(0))
			reg.watcher.Start()
			waitFor(t, reg.watcher.Following)
			const sessionID = "ses_removal_fenced_at_zero"
			if _, err := reg.Upsert(Interest{SessionID: sessionID, MachineID: "m1"}, []string{"notifications.a", "notifications.b"}); err != nil {
				t.Fatalf("upsert %s: %v", sessionID, err)
			}
			waitForMatches(t, reg, "the watcher to deliver "+sessionID+"'s row", "m1", "notifications.a", 1)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			if err := js.DeleteKeyValue(bus.InterestBucket); err != nil {
				t.Fatalf("delete the interest bucket: %v", err)
			}
			recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage})
			begin := held.holdBegin(t)
			rewatched := make(chan error, 1)
			go func() { rewatched <- reg.Rewatch(context.Background(), conn) }()
			testwait.Receive(t, "the watch onto the recreated bucket to reach its read's beginning", begin.reached)
			reg.mu.RLock()
			_, epoch := reg.watcher.Handle()
			fence := reg.cache.FenceFor(epoch, sessionID)
			_, cached := reg.cache.Get(sessionID)
			reg.mu.RUnlock()
			if fence != 0 || !cached {
				t.Fatalf("UNKNOWN: the cache holds %s's row %t at fence %d, not the old row at 0, so the case tests nothing", sessionID, cached, fence)
			}
			if _, err := reg.Remove(testwait.Context(t), sessionID, removal.topics, RoleReleaseAuthority{Force: true}, nil); err != nil {
				t.Errorf("the removal of %v from %s answered %v", removal.topics, sessionID, err)
			}
			if entry, err := recreated.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
				stored := "nothing"
				if entry != nil {
					stored = string(entry.Value())
				}
				t.Errorf("after the removal the recreated bucket holds %s for %s (%v), want no row: no registration wrote one", stored, sessionID, err)
			}
			begin.open()
			if err := testwait.Receive(t, "Rewatch to return once its read began", rewatched); err != nil {
				t.Fatalf("Rewatch: %v", err)
			}
		})
	}
}
