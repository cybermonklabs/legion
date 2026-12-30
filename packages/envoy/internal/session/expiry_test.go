package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newTestRegistry(ttl time.Duration) *SessionRegistry {
	r := &SessionRegistry{
		now:       time.Now,
		ttl:       ttl,
		seenLocal: map[string]int64{},
	}
	r.cache = newSessionCopy(r)
	return r
}

func (r *SessionRegistry) applyWatched(entry natsgo.KeyValueEntry) {
	sessionCache{r}.Apply(kvwatch.LegacyEntry(entry), kvwatch.Read{})
}

func (r *SessionRegistry) sweep() {
	sessionCache{r}.BeginRead(kvwatch.Read{})
	sessionCache{r}.CompleteRead(kvwatch.Read{})
}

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

func watchedPut(t testing.TB, key string, revision uint64, created time.Time, item SessionEntry) watchedEntry {
	t.Helper()
	value, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal %s: %v", key, err)
	}
	return watchedEntry{key: key, value: value, revision: revision, created: created, op: natsgo.KeyValuePut}
}

func watchedDelete(key string, revision uint64) watchedEntry {
	return watchedEntry{key: key, revision: revision, created: time.Now(), op: natsgo.KeyValueDelete}
}

func watchedPurge(key string, revision uint64) watchedEntry {
	purge := watchedDelete(key, revision)
	purge.op = natsgo.KeyValuePurge
	return purge
}

func waitForCacheSize(t *testing.T, r *SessionRegistry, want int) {
	t.Helper()
	waitFor(t, fmt.Sprintf("the registry's expiry to leave %d rows", want), func() bool { return r.CacheSize() == want })
}

func lastSeenHeld(r *SessionRegistry, id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.seenLocal[id]
	return ok
}

func lastSeenUntil(r *SessionRegistry, id string) (time.Time, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	item, ok := r.expiryIndex[expiryKey{id: id, kind: expireLastSeen}]
	if !ok {
		return time.Time{}, false
	}
	return item.deadline, true
}

func fence(r *SessionRegistry, id string) (uint64, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	revision := r.cache.FenceFor(0, id)
	return revision, revision != 0
}

// TestRegistryReadsRaceWatchedWritesAndExpiry runs Get, List, LastSeen and LiveCount from several
// goroutines while one applies watcher puts and deletes and a short TTL has the expiry callback
// remove rows, for the race detector. Every read answers an entry that was written, and once the
// writes stop every entry, per-process last-seen time and fence leaves at its deadline.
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
// If this test fails because it is brittle, delete it.
func TestRegistryReadsRaceWatchedWritesAndExpiry(t *testing.T) {
	t.Parallel()
	const ttl = 20 * time.Millisecond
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
	stopped := sync.OnceFunc(func() {
		close(stop)
		wg.Wait()
	})
	defer stopped()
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
						t.Errorf("Get(%s).Port = %d, want %d", id, entry.Port, i+1)
						return
					}
					_ = r.LastSeen(context.Background(), id)
				}
				entries, err := r.List()
				if err != nil || len(entries) > len(ids) {
					t.Errorf("List = %d entries, %v; want at most %d", len(entries), err, len(ids))
					return
				}
				if live := r.LiveCount(); live > len(ids) {
					t.Errorf("LiveCount = %d, want at most %d", live, len(ids))
					return
				}
				passes[reader].Add(1)
			}
		})
	}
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

	type progress struct {
		Failed        bool
		Lapsed        bool
		Passes        [readers]int64
		PassesAtLapse [readers]int64
		Waves         int64
	}
	current := func() progress {
		p := progress{Failed: t.Failed()}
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
		for _, put := range puts[kept:] {
			put.revision, put.created = 1, time.Now()
			r.applyWatched(put)
		}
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
				seen, atLapse = true, current().Passes
			}
			p := current()
			p.Lapsed, p.PassesAtLapse = seen, atLapse
			done := seen && p.Waves >= 2
			for k, n := range p.Passes {
				done = done && n >= atLapse[k]+2
			}
			return p, p.Failed || done
		})
	}
	stopped()

	waitFor(t, "every row and last heartbeat to expire", func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return r.cache.Len() == 0 && len(r.seenLocal) == 0
	})
	r.sweep()
	if revision, held := fence(r, ids[0]); held {
		t.Fatalf("a completed read left fence %d for %s", revision, ids[0])
	}
	if live := r.LiveCount(); live != 0 {
		t.Fatalf("LiveCount after every deadline = %d, want 0", live)
	}
}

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
	r.mu.Lock()
	delete(r.seenLocal, id)
	r.mu.Unlock()
	if seen := r.LastSeen(context.Background(), id); seen != got.UpdatedAt {
		t.Fatalf("LastSeen(%s) = %d, want the rewritten registration's %d from the live entry", id, seen, got.UpdatedAt)
	}
}

// If this test fails because it is brittle, delete it.
func TestRevisionFenceLeavesWithAReadAndAStaleReplayStaysAbsent(t *testing.T) {
	t.Parallel()
	const ttl = 100 * time.Millisecond
	r := newTestRegistry(ttl)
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

	waitFor(t, id+"'s last heartbeat to expire", func() bool { return !lastSeenHeld(r, id) })
	if r.LastSeen(context.Background(), id) != 0 {
		t.Fatalf("LastSeen %d after the record left; want 0", r.LastSeen(context.Background(), id))
	}
	if revision, held := fence(r, id); !held || revision != 6 {
		t.Fatalf("fence after the record left = %d (held %v), want the delete's 6", revision, held)
	}
	r.sweep()

	r.applyWatched(stale)
	if _, err := r.Get(id); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(%s) after a stale replay = %v, want ErrKeyNotFound", id, err)
	}
	if live := r.LiveCount(); live != 0 {
		t.Fatalf("LiveCount %d after a stale replay; want 0", live)
	}
	waitForCacheSize(t, r, 0)
	waitFor(t, "the replay's last heartbeat to expire", func() bool { return r.LastSeen(context.Background(), id) == 0 })
}

// If this test fails because it is brittle, delete it.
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
	waitFor(t, "every row, last heartbeat and expiry to go", func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return r.cache.Len() == 0 && len(r.seenLocal) == 0 &&
			len(r.expiries) == 0 && len(r.expiryIndex) == 0
	})
	r.sweep()
	r.mu.RLock()
	defer r.mu.RUnlock()
	if got := r.cache.FenceFor(0, "ses_wave0_000"); got != 0 {
		t.Fatalf("a completed read left fence %d", got)
	}
}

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
			if live, size := r.LiveCount(), r.CacheSize(); live != 0 || size != 1 {
				t.Fatalf("LiveCount %d, CacheSize %d; want 0 and 1", live, size)
			}
			if revision, ok := fence(r, "ses_deleted"); !ok || revision != 3 {
				t.Fatalf("fence for ses_deleted = %d (held %v), want 3", revision, ok)
			}
			if seen := r.LastSeen(context.Background(), "ses_deleted"); seen != 0 {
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

// If this test fails because it is brittle, delete it.
func TestLastSeenRetentionKeepsTheRecordAndFenceThatLong(t *testing.T) {
	t.Parallel()
	const (
		ttl       = 50 * time.Millisecond
		retention = time.Second
	)
	clock := clocktest.New(time.Now())
	r := newTestRegistry(ttl)
	r.now = clock.Now
	r.lastSeenRetention = retention
	created := clock.Now()
	heartbeat := created.UnixMilli()
	stale := watchedPut(t, "ses_deleted", 1, created, SessionEntry{Port: 1, UpdatedAt: heartbeat})
	r.applyWatched(watchedPut(t, "ses_expired", 2, created, SessionEntry{Port: 2, UpdatedAt: heartbeat}))
	r.applyWatched(stale)
	r.applyWatched(watchedDelete("ses_deleted", 3))

	clock.Advance(4 * ttl)
	waitForCacheSize(t, r, 0)
	for _, id := range []string{"ses_expired", "ses_deleted"} {
		if got := r.LastSeen(context.Background(), id); got != heartbeat {
			t.Fatalf("LastSeen(%s) %s after it left = %d, want its heartbeat %d", id, clock.Now().Sub(created), got, heartbeat)
		}
	}
	for id, want := range map[string]time.Time{
		"ses_expired": created.Add(ttl).Add(retention),
		"ses_deleted": time.UnixMilli(heartbeat).Add(ttl).Add(retention),
	} {
		if until, held := lastSeenUntil(r, id); !held || !until.Equal(want) {
			t.Fatalf("%s's record is kept until %v (scheduled %v), want %v", id, until, held, want)
		}
	}
	if revision, ok := fence(r, "ses_deleted"); !ok || revision != 3 {
		t.Fatalf("fence for ses_deleted = %d (held %v), want 3 within the retention", revision, ok)
	}
	r.applyWatched(stale)
	if _, err := r.Get("ses_deleted"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_deleted) after a replay the fence holds off = %v, want ErrKeyNotFound", err)
	}
	if got := r.LastSeen(context.Background(), "ses_deleted"); got != heartbeat {
		t.Fatalf("LastSeen(ses_deleted) after a replay the fence holds off = %d, want %d", got, heartbeat)
	}

	clock.Advance(retention)
	waitFor(t, "every last heartbeat to expire at its retention", func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return len(r.seenLocal) == 0 && len(r.expiries) == 0
	})
	for _, id := range []string{"ses_expired", "ses_deleted"} {
		if got := r.LastSeen(context.Background(), id); got != 0 {
			t.Fatalf("LastSeen(%s) after the retention = %d, want 0", id, got)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestLastSeenRetentionShorterThanTheTTLKeepsOneTTL(t *testing.T) {
	t.Parallel()
	const ttl = 500 * time.Millisecond
	clock := clocktest.New(time.Now())
	r := newTestRegistry(ttl)
	r.now = clock.Now
	r.lastSeenRetention = time.Millisecond
	now := clock.Now()
	r.applyWatched(watchedPut(t, "ses_deleted", 1, now, SessionEntry{Port: 1, UpdatedAt: now.UnixMilli()}))
	deleted := clock.Now()
	r.applyWatched(watchedDelete("ses_deleted", 2))

	clock.Advance(50 * time.Millisecond)
	if got := r.LastSeen(context.Background(), "ses_deleted"); got != now.UnixMilli() {
		t.Fatalf("LastSeen(ses_deleted) %s after it left = %d, want its heartbeat %d", clock.Now().Sub(deleted), got, now.UnixMilli())
	}
	if revision, ok := fence(r, "ses_deleted"); !ok || revision != 2 {
		t.Fatalf("fence for ses_deleted = %d (held %v), want 2 within one TTL", revision, ok)
	}
	want := time.UnixMilli(now.UnixMilli()).Add(2 * ttl)
	if until, held := lastSeenUntil(r, "ses_deleted"); !held || !until.Equal(want) {
		t.Fatalf("the record is kept until %v (scheduled %v), want one TTL after its registration's expiry, %v", until, held, want)
	}
	clock.Advance(2 * ttl)
	waitFor(t, "ses_deleted's last heartbeat to expire", func() bool { return !lastSeenHeld(r, "ses_deleted") })
	r.sweep()
	if revision, ok := fence(r, "ses_deleted"); ok {
		t.Fatalf("a completed read left fence %d", revision)
	}
}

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
// registry reads a clock the test holds, so the heartbeat that expiry keeps is within its
// retention however long the machine takes before the row reads it. Its expiry timer runs on a fake
// nothing moves, which fires the cut's wait of zero as it is armed: on the wall clock, the retention
// the expiry then arms would fire against the held clock and arm itself again each retention for the
// rest of the test binary.
// If this test fails because it is brittle, delete it.
func TestSetTTLMovesEveryCachedRowsDeadline(t *testing.T) {
	t.Parallel()
	const id = "ses_maxage"
	clock := clocktest.New(time.Now())
	timers := clocktest.New(clock.Now())
	r := newTestRegistry(time.Hour)
	r.now, r.clock = clock.Now, timers
	r.lastSeenRetention = time.Minute
	created := clock.Now()
	r.applyWatched(watchedPut(t, id, 1, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()}))
	if got, ok := rowDeadline(r, id); !ok || !got.Equal(created.Add(time.Hour)) {
		t.Fatalf("the row's deadline = %v (held %v), want one TTL past its record %v", got, ok, created.Add(time.Hour))
	}

	r.SetTTL(2 * time.Hour)
	if got, ok := rowDeadline(r, id); !ok || !got.Equal(created.Add(2*time.Hour)) {
		t.Fatalf("the row's deadline after the raise = %v (held %v), want %v", got, ok, created.Add(2*time.Hour))
	}

	clock.Advance(2 * time.Millisecond)
	r.SetTTL(time.Millisecond)
	waitForCacheSize(t, r, 0)
	if got := r.LastSeen(context.Background(), id); got != created.UnixMilli() {
		t.Fatalf("LastSeen after the cut took the row = %d, want its last heartbeat %d", got, created.UnixMilli())
	}
	if armed := timers.Armed(); len(armed) != 1 {
		t.Fatalf("after the cut the expiry timer is pending at %v on the row's clock, want one deadline there, the kept heartbeat's retention", armed)
	}
}

func TestARowIsReadWhileTheBucketsMaximumAgeChanges(t *testing.T) {
	t.Parallel()
	const id = "ses_maxage_read"
	for name, read := range map[string]func(*SessionRegistry) error{
		"Get":         func(r *SessionRegistry) error { _, err := r.Get(id); return err },
		"GetRevision": func(r *SessionRegistry) error { _, _, err := r.GetRevision(id); return err },
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestRegistry(time.Hour)
			created := time.Now()
			r.applyWatched(watchedPut(t, id, 1, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()}))
			stop, stopped := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(stopped)
				for hours := time.Duration(2); ; hours = 5 - hours {
					select {
					case <-stop:
						return
					default:
						r.SetTTL(hours * time.Hour)
					}
				}
			}()
			for range 20000 {
				if err := read(r); err != nil {
					t.Errorf("read the row while the maximum age changes: %v", err)
					break
				}
			}
			close(stop)
			<-stopped
		})
	}
}
