package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

// newTestRegistry is a registry with the given TTL built from a struct literal, as the cache's unit
// tests build one: no NATS, no watcher, and no expiry heap or timer until its first write. With no
// watcher the copy counts as following its bucket (SessionRegistry.following), so rows expire by
// their deadlines alone.
func newTestRegistry(ttl time.Duration) *SessionRegistry {
	r := &SessionRegistry{
		now:      time.Now,
		ttl:      ttl,
		lastSeen: map[string]lastSeenSession{},
	}
	r.cache = newSessionCopy(r)
	return r
}

// applyWatched applies one record as the session bucket's watcher delivers it
// (sessionCache.Apply), which is how the cache's own tests write to the copy.
func (r *SessionRegistry) applyWatched(entry natsgo.KeyValueEntry) {
	sessionCache{r}.Apply(kvwatch.LegacyEntry(entry), kvwatch.Read{})
}

// sweep runs a read of the bucket that delivers nothing, so the copy removes every row and fence
// entry it found no evidence of (kvwatch.Copy.CompleteRead): the one place the merged design
// drops a fence, in place of the lastSeen deadline that dropped it before.
func (r *SessionRegistry) sweep() {
	sessionCache{r}.BeginRead(kvwatch.Read{})
	sessionCache{r}.CompleteRead(kvwatch.Read{})
}

// watchedEntry is a nats.KeyValueEntry the session bucket's watcher could have delivered.
type watchedEntry struct {
	key      string
	value    []byte
	revision uint64
	created  time.Time
	op       natsgo.KeyValueOp
}

func (e watchedEntry) Bucket() string               { return "envoy_sessions" }
func (e watchedEntry) Key() string                  { return e.key }
func (e watchedEntry) Value() []byte                { return e.value }
func (e watchedEntry) Revision() uint64             { return e.revision }
func (e watchedEntry) Created() time.Time           { return e.created }
func (e watchedEntry) Delta() uint64                { return 0 }
func (e watchedEntry) Operation() natsgo.KeyValueOp { return e.op }

// watchedPut is the watcher's delivery of a put of item under key at revision, written at created.
func watchedPut(t testing.TB, key string, revision uint64, created time.Time, item SessionEntry) watchedEntry {
	t.Helper()
	value, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal %s: %v", key, err)
	}
	return watchedEntry{key: key, value: value, revision: revision, created: created, op: natsgo.KeyValuePut}
}

// watchedDelete is the watcher's delivery of a delete marker for key at revision.
func watchedDelete(key string, revision uint64) watchedEntry {
	return watchedEntry{key: key, revision: revision, created: time.Now(), op: natsgo.KeyValueDelete}
}

// watchedPurge is the watcher's delivery of a purge marker for key at revision.
func watchedPurge(key string, revision uint64) watchedEntry {
	purge := watchedDelete(key, revision)
	purge.op = natsgo.KeyValuePurge
	return purge
}

// waitUntil waits until condition holds. Its one bound is the test binary's deadline (waitFor):
// an expiry timer a loaded machine fires late is not a failure.
func waitUntil(t *testing.T, condition func() bool) {
	t.Helper()
	waitFor(t, "the registry's expiry", condition)
}

// waitForCacheSize waits, reading only CacheSize, until the cache holds want entries.
func waitForCacheSize(t *testing.T, r *SessionRegistry, want int) {
	t.Helper()
	waitUntil(t, func() bool { return r.CacheSize() == want })
}

// quiesceExpiryTimer stops r's expiry timer for a test that holds r's clock (heldClock) and moves
// it itself. The timer waits in real time for the wait it was last armed with, and moving the held
// clock does not re-arm it: once it fired, it would remove each row past its deadline on the held
// clock at a moment of the machine's real time, not at one the test chose. It is stopped under
// r.mu, the lock its callback takes. Stop answers false only when the timer has fired and its
// callback has not yet re-armed it; that callback runs once the lock is free, finds nothing due on
// the clock the test has not moved yet, and re-arms, so the next Stop finds it armed and stops it
// with no callback left to run. A test calls it before it moves its clock.
func quiesceExpiryTimer(t *testing.T, r *SessionRegistry) {
	t.Helper()
	waitFor(t, "the expiry timer to stop with no callback pending", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.expiryTimer.Stop()
	})
}

// lastSeenHeld reports whether the registry still holds a lastSeen record for id, expired or not.
func lastSeenHeld(r *SessionRegistry, id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.lastSeen[id]
	return ok
}

// fence is the revision the copy's fence holds for id, and whether it holds one. A registry built
// from a struct literal has no watcher, so its read epoch is the zero one (kvwatch.Copy.FenceFor).
func fence(r *SessionRegistry, id string) (uint64, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	revision := r.cache.FenceFor(0, id)
	return revision, revision != 0
}

// TestRegistryReadsRaceWatchedWritesAndExpiry runs Get, List, LastSeen and LiveCount from several
// goroutines while one applies watcher puts and deletes and a short TTL has the expiry callback
// remove rows, for the race detector. Every read answers an entry that was written, and once the
// writes stop every entry, lastSeen record and fence leaves at its deadline.
//
// The writer rewrites each of its ids within a few dozen applies, each time at a new deadline, and
// the expiry callback removes a row only at the deadline the row still holds (expireDue). A
// scheduler that holds the writer back for a TTL can still let one of its rows lapse, and the
// writer deletes rows too, so its rows say nothing of whether the callback has removed one. The
// test puts the other ids, the lapsing ones, once, while the writer and the readers run, and
// nothing writes them again: only the expiry callback can take one out of the copy, and a lapsing
// id gone from it is that callback's signal. The concurrent phase ends on facts, never on a span:
// once the signal is in, each reader has made two passes over the ids and one more that began
// after the signal, and the writer has made two waves, so reads meet the copy after an expiry
// removal while the writer runs; or at once when a reader reports a wrong answer. On either path
// every goroutine is stopped and joined before the test reads on, so a wrong answer ends as this
// test's failure.
func TestRegistryReadsRaceWatchedWritesAndExpiry(t *testing.T) {
	t.Parallel()
	const ttl = 20 * time.Millisecond
	// kept is how many of the ids the writer puts and deletes; the ids past it lapse.
	const kept = 32
	const readers = 3
	r := newTestRegistry(ttl)
	ids := make([]string, 40)
	puts := make([]watchedEntry, len(ids))
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_race_%02d", i)
		puts[i] = watchedPut(t, ids[i], 0, time.Time{}, SessionEntry{Port: i + 1, UpdatedAt: time.Now().UnixMilli()})
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	// stopped stops every goroutine and joins it, once, on every path out of the concurrent phase:
	// the deferred call covers a wait that gives up.
	stopped := sync.OnceFunc(func() {
		close(stop)
		wg.Wait()
	})
	defer stopped()
	// failed closes once a reader has reported a wrong answer, which ends the concurrent phase.
	failed := make(chan struct{})
	var failOnce sync.Once
	fail := func(format string, args ...any) {
		t.Helper()
		t.Errorf(format, args...)
		failOnce.Do(func() { close(failed) })
	}
	var began atomic.Int64
	var passes [readers]atomic.Int64
	var waves atomic.Int64
	for reader := range passes {
		wg.Go(func() {
			began.Add(1)
			for {
				select {
				case <-stop:
					return
				default:
				}
				for i, id := range ids {
					if entry, err := r.Get(id); err == nil && entry.Port != i+1 {
						fail("Get(%s).Port = %d, want %d", id, entry.Port, i+1)
						return
					}
					_ = r.LastSeen(id)
				}
				entries, err := r.List()
				if err != nil || len(entries) > len(ids) {
					fail("List = %d entries, %v; want at most %d", len(entries), err, len(ids))
					return
				}
				if live := r.LiveCount(); live > len(ids) {
					fail("LiveCount = %d, want at most %d", live, len(ids))
					return
				}
				passes[reader].Add(1)
			}
		})
	}
	// The writer starts once every reader has, so each wave it makes comes after the readers began.
	testwait.Until(t, "the readers to start", func() (int64, bool) {
		n := began.Load()
		return n, n == readers
	})
	wg.Go(func() {
		revision := uint64(0)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			revision++
			j := i % kept
			if i%7 == 0 {
				r.applyWatched(watchedDelete(ids[j], revision))
			} else {
				put := puts[j]
				put.revision, put.created = revision, time.Now()
				r.applyWatched(put)
			}
			if j == kept-1 {
				waves.Add(1)
			}
		}
	})

	// progress is what the concurrent phase has done, which a wait that gives up prints.
	type progress struct {
		Failed        bool
		Lapsed        bool           // the test has seen a lapsing id gone from the copy
		Passes        [readers]int64 // each reader's full passes over the ids
		PassesAtLapse [readers]int64 // each reader's passes when the test saw that
		Waves         int64          // the writer's full waves over its ids
	}
	current := func() progress {
		var p progress
		select {
		case <-failed:
			p.Failed = true
		default:
		}
		for k := range passes {
			p.Passes[k] = passes[k].Load()
		}
		p.Waves = waves.Load()
		return p
	}
	started := testwait.Until(t, "each reader's first pass over the ids and the writer's first wave, or a reader's failure", func() (progress, bool) {
		p := current()
		return p, p.Failed || (slices.Min(p.Passes[:]) >= 1 && p.Waves >= 1)
	})
	if !started.Failed {
		// Each lapsing row's deadline is one TTL from its put, which lands while the writer and
		// the readers run however late a loaded machine started them. No other write names these
		// ids, so the first revision passes the fence.
		for _, put := range puts[kept:] {
			put.revision, put.created = 1, time.Now()
			r.applyWatched(put)
		}
		// lapsed reads the copy itself under the shared lock, not Get, which answers a row past its
		// deadline absent before the expiry callback has removed it.
		lapsed := func() bool {
			r.mu.RLock()
			defer r.mu.RUnlock()
			for _, id := range ids[kept:] {
				if _, held := r.cache.Get(id); !held {
					return true
				}
			}
			return false
		}
		var seen bool
		var atLapse [readers]int64
		testwait.Until(t, "the expiry callback to remove a lapsing row, each reader's two passes over the ids and one more begun after that removal, and the writer's two waves, or a reader's failure", func() (progress, bool) {
			if !seen && lapsed() {
				// Read after the removal was seen: a reader that had made n passes then is in a
				// pass that may have begun before it, and its pass n+2 began after it.
				seen, atLapse = true, current().Passes
			}
			p := current()
			p.Lapsed, p.PassesAtLapse = seen, atLapse
			// Each reader had made a pass before the lapsing puts, so n+2 is its third pass at
			// the least, past the two it must make.
			done := seen && p.Waves >= 2
			for k, n := range p.Passes {
				done = done && n >= atLapse[k]+2
			}
			return p, p.Failed || done
		})
	}
	stopped()

	// The rows leave the copy itself, which the expiry callback empties: read under the shared
	// lock, not through Get, which answers a row past its deadline absent while the copy holds it.
	waitUntil(t, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return r.cache.Len() == 0 && len(r.lastSeen) == 0
	})
	// The fences outlive the rows: a completed read of the bucket is the one thing that drops
	// them (kvwatch.Copy.CompleteRead), and a read that delivers nothing drops them all.
	r.sweep()
	if revision, held := fence(r, ids[0]); held {
		t.Fatalf("a completed read left fence %d for %s", revision, ids[0])
	}
	if live := r.LiveCount(); live != 0 {
		t.Fatalf("LiveCount after every deadline = %d, want 0", live)
	}
}

// TestExpiryKeepsAnEntryRewrittenBetweenItsDeadlineAndItsCallback holds the registry's write lock
// while a fake clock fires the expiry timer, so the callback waits. The test then writes the
// session's next heartbeat as the watcher would. The callback must find the newer entry and keep it.
func TestExpiryKeepsAnEntryRewrittenBetweenItsDeadlineAndItsCallback(t *testing.T) {
	t.Parallel()
	const ttl = time.Minute
	fake := clocktest.New(time.Now())
	r := newTestRegistry(ttl)
	r.now, r.clock = fake.Now, fake
	const id = "ses_rewritten"
	deadline := fake.Now().Add(100 * time.Millisecond)
	r.applyWatched(watchedPut(t, id, 1, deadline.Add(-ttl), SessionEntry{Port: 1, UpdatedAt: deadline.Add(-ttl).UnixMilli()}))

	if armed := fake.Armed(); !slices.ContainsFunc(armed, deadline.Equal) {
		t.Fatalf("old expiry deadline %s was not armed; got %v", deadline, armed)
	}
	r.mu.Lock()
	join := fake.StartMove("fire the old expiry timer", deadline.Add(50*time.Millisecond))
	t.Cleanup(func() { join(t) })
	func() {
		defer r.mu.Unlock()
		testwait.Until(t, "the old expiry deadline to fire", func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, !slices.ContainsFunc(armed, deadline.Equal)
		})
		now := fake.Now()
		fresh := SessionEntry{Port: 2, UpdatedAt: now.UnixMilli()}
		// What applyWatched does with the watcher's next put; it takes the lock this test holds.
		value, err := json.Marshal(fresh)
		if err != nil {
			t.Fatalf("marshal %s: %v", id, err)
		}
		if err := r.cache.Delivered(kvwatch.Entry{Key: id, Value: value, Revision: 2, Created: now}); err != nil {
			t.Fatalf("deliver %s: %v", id, err)
		}
	}()
	join(t)

	got, err := r.Get(id)
	if err != nil {
		t.Fatalf("Get(%s) after the old deadline's callback: %v", id, err)
	}
	if got.Port != 2 {
		t.Fatalf("Get(%s).Port = %d, want the rewritten entry's 2", id, got.Port)
	}
	if size := r.CacheSize(); size != 1 {
		t.Fatalf("cache size = %d, want 1", size)
	}
	if seen := r.LastSeen(id); seen != 0 || lastSeenHeld(r, id) {
		t.Fatalf("LastSeen(%s) = %d (record held %v), want no record for a live session", id, seen, lastSeenHeld(r, id))
	}
}

// TestRevisionFenceLeavesWithAReadAndAStaleReplayStaysAbsent removes a session, waits for its
// lastSeen record to leave one TTL later, and then replays the put the fence used to hold off, as
// a late watcher delivery would. The put is more than one TTL old, so the session must stay
// absent, with no LastSeen answer; the fence leaves at the next completed read of the bucket, not
// at the record's deadline, and a replay after that stays absent on its age alone (decodeLocked).
func TestRevisionFenceLeavesWithAReadAndAStaleReplayStaysAbsent(t *testing.T) {
	t.Parallel()
	const ttl = 100 * time.Millisecond
	r := newTestRegistry(ttl)
	// The live window is this registry's TTL, as production's is the bucket's maximum age today,
	// so a record past its deadline is past its live window too and reads live nowhere.
	r.liveWindow = ttl
	const id = "ses_fenced"
	created := time.Now()
	stale := watchedPut(t, id, 5, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()})
	r.applyWatched(stale)
	r.applyWatched(watchedDelete(id, 6))
	if revision, ok := fence(r, id); !ok || revision != 6 {
		t.Fatalf("fence after the delete = %d (held %v), want 6", revision, ok)
	}
	r.applyWatched(stale)
	if _, err := r.Get(id); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(%s) after a replay the fence holds off = %v, want ErrKeyNotFound", id, err)
	}

	waitUntil(t, func() bool { return !lastSeenHeld(r, id) })
	if r.LastSeen(id) != 0 {
		t.Fatalf("LastSeen %d after the record left; want 0", r.LastSeen(id))
	}
	// The fence leaves only with a completed read that found the bucket holds no such key.
	if revision, held := fence(r, id); !held || revision != 6 {
		t.Fatalf("fence after the record left = %d (held %v), want the delete's 6", revision, held)
	}
	r.sweep()

	// With the fence swept, the replay is just a record of the bucket again: it is past its
	// deadline, so it never reads as live, the expiry removes it at once, and the record its
	// removal writes leaves at its own deadline, a retention past the row's.
	r.applyWatched(stale)
	if _, err := r.Get(id); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(%s) after a stale replay = %v, want ErrKeyNotFound", id, err)
	}
	if live := r.LiveCount(); live != 0 {
		t.Fatalf("LiveCount %d after a stale replay; want 0", live)
	}
	waitForCacheSize(t, r, 0)
	waitUntil(t, func() bool { return r.LastSeen(id) == 0 })
}

// TestRevisionFencesStayBoundedAsSessionsComeAndGo registers waves of sessions, deletes half of
// each wave and lets the other half expire, and then waits: one TTL after the last of them left,
// the registry holds no entry, lastSeen record, fence or deadline for any of them (R3).
func TestRevisionFencesStayBoundedAsSessionsComeAndGo(t *testing.T) {
	t.Parallel()
	const ttl = 50 * time.Millisecond
	r := newTestRegistry(ttl)
	revision := uint64(0)
	for wave := range 3 {
		for i := range 100 {
			id := fmt.Sprintf("ses_wave%d_%03d", wave, i)
			revision++
			now := time.Now()
			r.applyWatched(watchedPut(t, id, revision, now, SessionEntry{Port: i + 1, UpdatedAt: now.UnixMilli()}))
			if i%2 == 0 {
				revision++
				r.applyWatched(watchedDelete(id, revision))
			}
		}
	}
	waitUntil(t, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return r.cache.Len() == 0 && len(r.lastSeen) == 0 &&
			len(r.expiries) == 0 && len(r.expiryIndex) == 0
	})
	// Each wave's fences leave with the next completed read of the bucket, so nothing it holds
	// outlives the bucket's own keys (kvwatch.Copy.CompleteRead).
	r.sweep()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if got := r.cache.FenceFor(0, "ses_wave0_000"); got != 0 {
		t.Fatalf("a completed read left fence %d", got)
	}
}

// TestNonPositiveTTLNeverRemovesOrSchedules writes, ages and deletes sessions in registries whose
// TTL is zero or negative: nothing expires, nothing is scheduled, and a delete keeps its fence.
func TestNonPositiveTTLNeverRemovesOrSchedules(t *testing.T) {
	t.Parallel()
	for _, ttl := range []time.Duration{0, -time.Second} {
		t.Run(ttl.String(), func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			r := newTestRegistry(ttl)
			r.now, r.clock = fake.Now, fake
			old := fake.Now().Add(-time.Hour)
			r.applyWatched(watchedPut(t, "ses_kept", 1, old, SessionEntry{Port: 1, UpdatedAt: old.UnixMilli()}))
			r.applyWatched(watchedPut(t, "ses_deleted", 2, old, SessionEntry{Port: 2, UpdatedAt: old.UnixMilli()}))
			r.applyWatched(watchedDelete("ses_deleted", 3))
			if armed := fake.Armed(); len(armed) != 0 {
				t.Fatalf("armed expiry deadlines %v, want none", armed)
			}
			fake.Advance(time.Hour)

			if _, err := r.Get("ses_kept"); err != nil {
				t.Fatalf("Get(ses_kept): %v", err)
			}
			// The row has no deadline to pass, so the cache keeps it; its registration is an hour
			// old, so nothing counts it live. A state is the record's age, never its membership of
			// the cache.
			if live, size := r.LiveCount(), r.CacheSize(); live != 0 || size != 1 {
				t.Fatalf("LiveCount %d, CacheSize %d; want 0 and 1", live, size)
			}
			if revision, ok := fence(r, "ses_deleted"); !ok || revision != 3 {
				t.Fatalf("fence for ses_deleted = %d (held %v), want 3", revision, ok)
			}
			if seen := r.LastSeen("ses_deleted"); seen != 0 {
				t.Fatalf("LastSeen(ses_deleted) = %d, want 0 with no TTL", seen)
			}
			r.mu.RLock()
			scheduled, timer := len(r.expiries), r.expiryTimer
			r.mu.RUnlock()
			if scheduled != 0 || timer != nil {
				t.Fatalf("scheduled %d deadlines (timer %v), want none", scheduled, timer)
			}
		})
	}
}

// TestLastSeenRetentionKeepsTheRecordAndFenceThatLong lets a session expire and removes another in
// a registry whose retention is longer than its TTL: LastSeen answers each one's final heartbeat,
// and the fence holds off a stale replay, until the retention has passed since the session left
// the cache, well past one TTL, and both leave together after it. The registry reads a clock the
// row holds (heldClock), so "within the retention" is the row's own clock, however long the
// machine takes between two lines.
func TestLastSeenRetentionKeepsTheRecordAndFenceThatLong(t *testing.T) {
	t.Parallel()
	const (
		ttl       = 50 * time.Millisecond
		retention = time.Second
	)
	clock := &heldClock{now: time.Now()}
	r := newTestRegistry(ttl)
	r.now = clock.Now
	r.lastSeenRetention = retention
	created := clock.Now()
	heartbeat := created.UnixMilli()
	stale := watchedPut(t, "ses_deleted", 1, created, SessionEntry{Port: 1, UpdatedAt: heartbeat})
	r.applyWatched(watchedPut(t, "ses_expired", 2, created, SessionEntry{Port: 2, UpdatedAt: heartbeat}))
	r.applyWatched(stale)
	deleted := clock.Now()
	r.applyWatched(watchedDelete("ses_deleted", 3))

	// Several TTLs after both left, well inside the retention.
	clock.advance(4 * ttl)
	waitForCacheSize(t, r, 0)
	for _, id := range []string{"ses_expired", "ses_deleted"} {
		if got := r.LastSeen(id); got != heartbeat {
			t.Fatalf("LastSeen(%s) %s after it left = %d, want its heartbeat %d", id, clock.Now().Sub(created), got, heartbeat)
		}
	}
	// Each record is kept for the retention from the moment its session left the live view: the
	// expired one at its own deadline, the deleted one at its delete.
	for id, left := range map[string]time.Time{"ses_expired": created.Add(ttl), "ses_deleted": deleted} {
		r.mu.RLock()
		until := r.lastSeen[id].expiresAt
		r.mu.RUnlock()
		if want := left.Add(retention); !until.Equal(want) {
			t.Fatalf("%s's record is kept until %v, want the retention after it left, %v", id, until, want)
		}
	}
	if revision, ok := fence(r, "ses_deleted"); !ok || revision != 3 {
		t.Fatalf("fence for ses_deleted = %d (held %v), want 3 within the retention", revision, ok)
	}
	r.applyWatched(stale)
	if _, err := r.Get("ses_deleted"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_deleted) after a replay the fence holds off = %v, want ErrKeyNotFound", err)
	}
	if got := r.LastSeen("ses_deleted"); got != heartbeat {
		t.Fatalf("LastSeen(ses_deleted) after a replay the fence holds off = %d, want %d", got, heartbeat)
	}

	clock.advance(retention)
	waitUntil(t, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return len(r.lastSeen) == 0 && len(r.expiries) == 0
	})
	for _, id := range []string{"ses_expired", "ses_deleted"} {
		if got := r.LastSeen(id); got != 0 {
			t.Fatalf("LastSeen(%s) after the retention = %d, want 0", id, got)
		}
	}
}

// TestLastSeenRetentionShorterThanTheTTLKeepsOneTTL asks for a retention shorter than the TTL: the
// record is still kept one TTL, and the fence stays until a completed read of the bucket drops it.
// The registry reads a clock the row holds (heldClock), as the row above does.
func TestLastSeenRetentionShorterThanTheTTLKeepsOneTTL(t *testing.T) {
	t.Parallel()
	const ttl = 500 * time.Millisecond
	clock := &heldClock{now: time.Now()}
	r := newTestRegistry(ttl)
	r.now = clock.Now
	r.lastSeenRetention = time.Millisecond
	now := clock.Now()
	r.applyWatched(watchedPut(t, "ses_deleted", 1, now, SessionEntry{Port: 1, UpdatedAt: now.UnixMilli()}))
	deleted := clock.Now()
	r.applyWatched(watchedDelete("ses_deleted", 2))

	// Many retentions later, well inside one TTL.
	clock.advance(50 * time.Millisecond)
	if got := r.LastSeen("ses_deleted"); got != now.UnixMilli() {
		t.Fatalf("LastSeen(ses_deleted) %s after it left = %d, want its heartbeat %d", clock.Now().Sub(deleted), got, now.UnixMilli())
	}
	if revision, ok := fence(r, "ses_deleted"); !ok || revision != 2 {
		t.Fatalf("fence for ses_deleted = %d (held %v), want 2 within one TTL", revision, ok)
	}
	r.mu.RLock()
	until := r.lastSeen["ses_deleted"].expiresAt
	r.mu.RUnlock()
	if want := deleted.Add(ttl); !until.Equal(want) {
		t.Fatalf("the record is kept until %v, want one TTL after the delete, %v", until, want)
	}
	clock.advance(ttl)
	waitUntil(t, func() bool { return !lastSeenHeld(r, "ses_deleted") })
	r.sweep()
	if revision, ok := fence(r, "ses_deleted"); ok {
		t.Fatalf("a completed read left fence %d", revision)
	}
}

// rowDeadline is the deadline the cache holds for id, and whether it holds a row for it at all.
func rowDeadline(r *SessionRegistry, id string) (time.Time, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cs, ok := r.cache.Get(id)
	if !ok {
		return time.Time{}, false
	}
	return cs.expiresAt, true
}

// A pass of the listener's reaper that reads another maximum age from the bucket moves every
// cached row's deadline with it, so the cache expires rows by the age the bucket itself keeps
// them for: a raise pushes each deadline out by the difference, leaving it one new TTL from the
// moment the record was written, and a cut that puts a row's deadline in the past takes the row
// at once through the expiry timer, which keeps its last heartbeat as any other expiry does. The
// registry reads a clock the test holds (heldClock), so the heartbeat that expiry keeps is within
// its retention however long the machine takes before the row reads it.
func TestSetTTLMovesEveryCachedRowsDeadline(t *testing.T) {
	t.Parallel()
	const id = "ses_maxage"
	clock := &heldClock{now: time.Now()}
	r := newTestRegistry(time.Hour)
	r.now = clock.Now
	r.lastSeenRetention = time.Minute
	created := clock.Now()
	r.applyWatched(watchedPut(t, id, 1, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()}))
	if got, ok := rowDeadline(r, id); !ok || !got.Equal(created.Add(time.Hour)) {
		t.Fatalf("the row's deadline = %v (held %v), want one TTL past its record %v", got, ok, created.Add(time.Hour))
	}

	r.SetTTL(2 * time.Hour)
	if got := r.TTL(); got != 2*time.Hour {
		t.Fatalf("TTL after the raise = %s, want 2h", got)
	}
	if got, ok := rowDeadline(r, id); !ok || !got.Equal(created.Add(2*time.Hour)) {
		t.Fatalf("the row's deadline after the raise = %v (held %v), want %v", got, ok, created.Add(2*time.Hour))
	}

	// A maximum age shorter than the row's age: its new deadline has already passed.
	clock.advance(2 * time.Millisecond)
	r.SetTTL(time.Millisecond)
	waitForCacheSize(t, r, 0)
	if got := r.LastSeen(id); got != created.UnixMilli() {
		t.Fatalf("LastSeen after the cut took the row = %d, want its last heartbeat %d", got, created.UnixMilli())
	}
}
