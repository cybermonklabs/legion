package session

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sessionChange is one id OnChange reported, with what Get answered for it at the time, as the
// relay that follows the cache reads it.
type sessionChange struct {
	sessionID string
	entry     SessionEntry
	live      bool
}

func watchSessionChanges(t *testing.T, r *SessionRegistry) (<-chan sessionChange, func()) {
	t.Helper()
	changes := make(chan sessionChange, 64)
	stop := r.OnChange(func(sessionID string) {
		entry, err := r.Get(sessionID)
		changes <- sessionChange{sessionID: sessionID, entry: entry, live: err == nil}
	})
	t.Cleanup(stop)
	return changes, stop
}

func awaitSessionChange(t *testing.T, changes <-chan sessionChange, want func(sessionChange) bool, what string) sessionChange {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case change := <-changes:
			if want(change) {
				return change
			}
		case <-deadline:
			t.Fatalf("no change reported: %s", what)
		}
	}
}

func TestOnChangeReportsWritesDeletesAndAnotherListenersWrites(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	writer, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open the writing registry: %v", err)
	}
	follower, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open the following registry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := follower.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("follower cache ready: %v", err)
	}
	changes, stop := watchSessionChanges(t, follower)

	// Another listener's write reaches the follower through its watcher.
	if err := writer.Put("ses_remote", SessionEntry{MachineID: "m2", Delivery: DeliveryConsumer, Epoch: "e1"}); err != nil {
		t.Fatalf("put through the writer: %v", err)
	}
	awaitSessionChange(t, changes, func(c sessionChange) bool {
		return c.sessionID == "ses_remote" && c.live && c.entry.Delivery == DeliveryConsumer && c.entry.Epoch == "e1"
	}, "another listener's write of ses_remote")

	// The follower's own write is reported at once.
	if err := follower.Put("ses_local", SessionEntry{MachineID: "m1"}); err != nil {
		t.Fatalf("put through the follower: %v", err)
	}
	awaitSessionChange(t, changes, func(c sessionChange) bool { return c.sessionID == "ses_local" && c.live },
		"the follower's own write of ses_local")

	// A delete, whoever made it, leaves the session missing when it is reported.
	if err := writer.Delete(context.Background(), "ses_remote"); err != nil {
		t.Fatalf("delete through the writer: %v", err)
	}
	awaitSessionChange(t, changes, func(c sessionChange) bool { return c.sessionID == "ses_remote" && !c.live },
		"the delete of ses_remote")

	// Once stopped, nothing more is reported.
	stop()
	if err := follower.Put("ses_after_stop", SessionEntry{MachineID: "m1"}); err != nil {
		t.Fatalf("put after stop: %v", err)
	}
	if _, err := follower.Get("ses_after_stop"); err != nil {
		t.Fatalf("read ses_after_stop: %v", err)
	}
	for {
		select {
		case change := <-changes:
			if change.sessionID == "ses_after_stop" {
				t.Fatalf("a change was reported after stop: %+v", change)
			}
		default:
			return
		}
	}
}

// A lapse is reported to a callback that was already listening when it happened. The row is
// seeded with a deadline the registry's own expiry timer cannot reach while the test runs -- the
// timer is armed on real time, for half a minute away -- and the registry's clock is moved past
// that deadline afterwards, so PruneLapsed is what finds the lapse and nothing can have swept it
// before OnChange was registered.
func TestOnChangeReportsALapseOncePruneLapsedFindsIt(t *testing.T) {
	t.Parallel()
	moved := &clock{}
	r := newTestRegistry(5 * time.Minute)
	r.now = moved.Now
	now := moved.Now()
	// ses_live's heartbeat is now, since a row's state is read from its own UpdatedAt and List
	// answers the live rows alone.
	hold(t, r, map[string]cachedSession{
		"ses_live":   {entry: SessionEntry{MachineID: "m1", Delivery: DeliveryConsumer, UpdatedAt: now.UnixMilli()}, expiresAt: now.Add(10 * time.Minute)},
		"ses_lapsed": {entry: SessionEntry{MachineID: "m1", Delivery: DeliveryConsumer, UpdatedAt: now.Add(-6 * time.Minute).UnixMilli()}, expiresAt: now.Add(30 * time.Second)},
	})
	changes, _ := watchSessionChanges(t, r)
	moved.advance(time.Minute)

	r.PruneLapsed()

	change := awaitSessionChange(t, changes, func(c sessionChange) bool { return c.sessionID == "ses_lapsed" }, "the lapse of ses_lapsed")
	if change.live {
		t.Fatalf("ses_lapsed is still live when its lapse is reported: %+v", change)
	}
	if _, err := r.Get("ses_lapsed"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_lapsed) after its lapse: %v, want ErrKeyNotFound", err)
	}
	entries, err := r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 1 || entries[0].SessionID != "ses_live" {
		t.Fatalf("List after the lapse = %+v, want ses_live alone", entries)
	}
	r.PruneLapsed()
	select {
	case again := <-changes:
		t.Fatalf("a change was reported with nothing lapsed: %+v", again)
	default:
	}
}

// lapseRecorder is what OnLapse reported, in order.
type lapseRecorder struct {
	mu     sync.Mutex
	lapsed []string
}

func (l *lapseRecorder) record(sessionID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lapsed = append(l.lapsed, sessionID)
}

func (l *lapseRecorder) read() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lapsed)
}

// A lapse - the cache dropping an entry at its own deadline, the bucket's maximum age, with no
// record deleting it, which no watch event reports - reaches OnLapse, found by the expiry timer
// (expireDue) or by PruneLapsed. Nothing else that removes an entry does: a delete or a purge
// the watcher delivers, and this registry's own delete, each report a change (OnChange) and no
// lapse. The consumer sweep arms its next list on a lapse alone, since a record that left by a
// delete had its consumer deleted by whoever deleted it.
func TestOnLapseReportsALapsedEntryAndNoDelete(t *testing.T) {
	t.Parallel()
	const ttl = time.Minute
	t.Run("the expiry timer's lapse", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		r := newTestRegistry(ttl)
		r.now, r.clock = fake.Now, fake
		lapses := &lapseRecorder{}
		t.Cleanup(r.OnLapse(lapses.record))
		changes, _ := watchSessionChanges(t, r)
		created := fake.Now()
		r.applyWatched(watchedPut(t, "ses_lapsing", 1, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()}))
		awaitSessionChange(t, changes, func(c sessionChange) bool { return c.sessionID == "ses_lapsing" && c.live }, "the put of ses_lapsing")
		if got := lapses.read(); len(got) != 0 {
			t.Fatalf("OnLapse reported %v for a put, want nothing", got)
		}

		// The move waits for the timer's function, expireDue, to return, and that function calls
		// the hooks before it does.
		fake.Advance(ttl)

		if got := lapses.read(); !slices.Equal(got, []string{"ses_lapsing"}) {
			t.Fatalf("OnLapse reported %v once the entry's deadline passed, want [ses_lapsing]", got)
		}
		if _, err := r.Get("ses_lapsing"); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("Get(ses_lapsing) after its lapse: %v, want ErrKeyNotFound", err)
		}
	})
	t.Run("a lapse PruneLapsed finds", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		r := newTestRegistry(ttl)
		// The registry reads the fake and arms its expiry timer on the real clock, a minute away,
		// so PruneLapsed is what finds the lapse.
		r.now = fake.Now
		lapses := &lapseRecorder{}
		t.Cleanup(r.OnLapse(lapses.record))
		created := fake.Now()
		r.applyWatched(watchedPut(t, "ses_pruned", 1, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()}))
		r.applyWatched(watchedPut(t, "ses_kept", 2, created.Add(ttl), SessionEntry{Port: 2, UpdatedAt: created.Add(ttl).UnixMilli()}))
		// Past ses_pruned's deadline, which a row passes only once the clock is beyond it, and short
		// of ses_kept's.
		fake.Advance(ttl + time.Second)

		r.PruneLapsed()

		if got := lapses.read(); !slices.Equal(got, []string{"ses_pruned"}) {
			t.Fatalf("OnLapse reported %v after PruneLapsed, want [ses_pruned]", got)
		}
		r.PruneLapsed()
		if got := lapses.read(); len(got) != 1 {
			t.Fatalf("OnLapse reported %v after a second PruneLapsed with nothing lapsed, want the one lapse", got)
		}
	})
	t.Run("a delete and a purge the watcher delivers", func(t *testing.T) {
		t.Parallel()
		r := newTestRegistry(ttl)
		lapses := &lapseRecorder{}
		t.Cleanup(r.OnLapse(lapses.record))
		changes, _ := watchSessionChanges(t, r)
		now := time.Now()
		r.applyWatched(watchedPut(t, "ses_deleted", 1, now, SessionEntry{Port: 1, UpdatedAt: now.UnixMilli()}))
		r.applyWatched(watchedPut(t, "ses_purged", 2, now, SessionEntry{Port: 2, UpdatedAt: now.UnixMilli()}))

		r.applyWatched(watchedDelete("ses_deleted", 3))
		purge := watchedDelete("ses_purged", 4)
		purge.op = natsgo.KeyValuePurge
		r.applyWatched(purge)

		// OnLapse's functions run before OnChange's for the work of one hold of the lock, so a
		// removal reported to OnChange has already reached OnLapse, if it was to.
		for _, sessionID := range []string{"ses_deleted", "ses_purged"} {
			awaitSessionChange(t, changes, func(c sessionChange) bool { return c.sessionID == sessionID && !c.live }, "the removal of "+sessionID)
		}
		if got := lapses.read(); len(got) != 0 {
			t.Fatalf("OnLapse reported %v for a delete and a purge the watcher delivered, want nothing", got)
		}
	})
	t.Run("this registry's own delete", func(t *testing.T) {
		t.Parallel()
		client := setupNATS(t)
		r, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(ttl))
		if err != nil {
			t.Fatalf("open the registry: %v", err)
		}
		t.Cleanup(r.StopWatch)
		if err := r.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("the registry's cache: %v", err)
		}
		lapses := &lapseRecorder{}
		t.Cleanup(r.OnLapse(lapses.record))
		changes, _ := watchSessionChanges(t, r)
		if err := r.Put("ses_stopped", SessionEntry{MachineID: "m1"}); err != nil {
			t.Fatalf("put ses_stopped: %v", err)
		}
		awaitSessionChange(t, changes, func(c sessionChange) bool { return c.sessionID == "ses_stopped" && c.live }, "the put of ses_stopped")

		if err := r.Delete(testwait.Context(t), "ses_stopped"); err != nil {
			t.Fatalf("delete ses_stopped: %v", err)
		}

		awaitSessionChange(t, changes, func(c sessionChange) bool { return c.sessionID == "ses_stopped" && !c.live }, "the delete of ses_stopped")
		if got := lapses.read(); len(got) != 0 {
			t.Fatalf("OnLapse reported %v for the registry's own delete, want nothing", got)
		}
	})
}
