package session

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

type sessionChange struct {
	Change
	entry SessionEntry
	live  bool
}

func watchSessionChanges(t *testing.T, r *SessionRegistry) (<-chan sessionChange, func()) {
	t.Helper()
	changes := make(chan sessionChange, 64)
	stop := r.OnChange(func(change Change) {
		entry, err := r.Get(change.SessionID)
		changes <- sessionChange{Change: change, entry: entry, live: err == nil}
	})
	t.Cleanup(stop)
	return changes, stop
}

func awaitSessionChange(t *testing.T, changes <-chan sessionChange, want func(sessionChange) bool, what string) sessionChange {
	t.Helper()
	label := "a change reported: " + what
	for {
		if change := testwait.Receive(t, label, changes); want(change) {
			return change
		}
	}
}

func TestChangesKeepTheirOrderInABucketMadeAgain(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := givenUpRegistry(t, client)
	cacheReady(t, "the session cache's first read to end", r)
	changes, stop := watchSessionChanges(t, r)
	defer stop()
	for _, epoch := range []string{"e1", "e2", "e3"} {
		for _, sessionID := range []string{"ses_kept", "ses_gone"} {
			if err := r.Put(sessionID, SessionEntry{MachineID: "m1", Delivery: DeliveryConsumer, Epoch: epoch}); err != nil {
				t.Fatalf("put %s: %v", sessionID, err)
			}
		}
	}
	_, before, err := r.GetOrdered("ses_kept")
	if err != nil {
		t.Fatal(err)
	}
	_, revision, err := r.GetRevision("ses_kept")
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetStreamUntilGiveUp(t, client.Conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket})
	putRaw(t, recreated, "ses_kept", SessionEntry{MachineID: "m2", Delivery: DeliveryConsumer, UpdatedAt: time.Now().UnixMilli()})
	if err := r.Rewatch(testwait.Context(t), client.Conn); err != nil {
		t.Fatalf("follow the bucket made again: %v", err)
	}
	for _, want := range []struct {
		sessionID string
		live      bool
	}{{"ses_kept", true}, {"ses_gone", false}} {
		change := awaitSessionChange(t, changes, func(c sessionChange) bool {
			return c.SessionID == want.sessionID && c.live == want.live && (!c.live || c.entry.MachineID == "m2")
		}, "the bucket made again to change "+want.sessionID)
		if change.Order <= before {
			t.Errorf("the change of %s in the bucket made again has order %d, want one past %d, the newest before it", want.sessionID, change.Order, before)
		}
	}
	if _, again, err := r.GetRevision("ses_kept"); err != nil || again >= revision {
		t.Fatalf("the plant did not take: ses_kept is at revision %d (%v), want one before %d, since the bucket's revisions begin anew", again, err, revision)
	}
}

// If this test fails because it is brittle, delete it.
func TestOnChangeReportsWritesDeletesAndAnotherListenersWrites(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	clock := clocktest.New(time.Now())
	writer := givenUpRegistry(t, client, WithSessionClock(clock.Now))
	follower := givenUpRegistry(t, client, WithSessionClock(clock.Now))
	cacheReady(t, "the session cache's first read to end", follower)
	waitFollowing(t, follower)
	changes, stop := watchSessionChanges(t, follower)

	if err := writer.Put("ses_remote", SessionEntry{MachineID: "m2", Delivery: DeliveryConsumer, Epoch: "e1"}); err != nil {
		t.Fatalf("put through the writer: %v", err)
	}
	first := awaitSessionChange(t, changes, func(c sessionChange) bool {
		return c.SessionID == "ses_remote" && c.live && c.entry.Delivery == DeliveryConsumer && c.entry.Epoch == "e1"
	}, "another listener's write of ses_remote")
	if first.Previous != nil || first.Entry == nil || first.Entry.MachineID != "m2" {
		t.Fatalf("the first write of ses_remote reported previous %+v and entry %+v, want no previous and m2's entry", first.Previous, first.Entry)
	}

	if err := writer.Put("ses_remote", SessionEntry{MachineID: "m3", Delivery: DeliveryConsumer, Epoch: "e2"}); err != nil {
		t.Fatalf("rewrite through the writer: %v", err)
	}
	moved := awaitSessionChange(t, changes, func(c sessionChange) bool {
		return c.SessionID == "ses_remote" && c.Entry != nil && c.Entry.Epoch == "e2"
	}, "another listener's rewrite of ses_remote")
	if moved.Previous == nil || moved.Previous.MachineID != "m2" || moved.Previous.Epoch != "e1" || moved.Entry.MachineID != "m3" {
		t.Fatalf("the rewrite of ses_remote reported previous %+v and entry %+v, want m2's entry at e1 and m3's", moved.Previous, moved.Entry)
	}

	if err := follower.Put("ses_local", SessionEntry{MachineID: "m1"}); err != nil {
		t.Fatalf("put through the follower: %v", err)
	}
	awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_local" && c.live },
		"the follower's own write of ses_local")

	if err := writer.Delete(context.Background(), "ses_remote"); err != nil {
		t.Fatalf("delete through the writer: %v", err)
	}
	deleted := awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_remote" && !c.live },
		"the delete of ses_remote")
	if deleted.Entry != nil || deleted.Previous == nil || deleted.Previous.MachineID != "m3" {
		t.Fatalf("the delete of ses_remote reported previous %+v and entry %+v, want m3's entry and none", deleted.Previous, deleted.Entry)
	}
	if _, newest, _ := follower.GetOrdered("ses_remote"); first.Order == 0 || moved.Order <= first.Order || deleted.Order <= moved.Order || newest < deleted.Order {
		t.Errorf("the write, the rewrite and the delete of ses_remote reported orders %d, %d and %d, and the newest change is %d; want each after the one before", first.Order, moved.Order, deleted.Order, newest)
	}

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
			if change.SessionID == "ses_after_stop" {
				t.Fatalf("a change was reported after stop: %+v", change)
			}
		default:
			return
		}
	}
}

// A lapse is reported to a callback that was already listening when it happened. The expiry timer
// runs on a fake nothing moves, so the lapse reported is the one PruneLapsed found.
// If this test fails because it is brittle, delete it.
func TestOnChangeReportsALapseOncePruneLapsedFindsIt(t *testing.T) {
	t.Parallel()
	moved := clocktest.New(time.Now())
	r := newTestRegistry(5 * time.Minute)
	r.now, r.clock = moved.Now, clocktest.New(moved.Now())
	now := moved.Now()
	hold(t, r, map[string]cachedSession{
		"ses_live":   {entry: SessionEntry{MachineID: "m1", Delivery: DeliveryConsumer, UpdatedAt: now.UnixMilli()}, expiresAt: now.Add(10 * time.Minute)},
		"ses_lapsed": {entry: SessionEntry{MachineID: "m1", Delivery: DeliveryConsumer, UpdatedAt: now.Add(-6 * time.Minute).UnixMilli()}, expiresAt: now.Add(30 * time.Second)},
	})
	changes, _ := watchSessionChanges(t, r)
	moved.Advance(time.Minute)

	r.PruneLapsed()

	change := awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_lapsed" }, "the lapse of ses_lapsed")
	if change.live {
		t.Fatalf("ses_lapsed is still live when its lapse is reported: %+v", change)
	}
	if change.Entry != nil || change.Previous == nil || change.Previous.UpdatedAt != now.Add(-6*time.Minute).UnixMilli() {
		t.Fatalf("the lapse of ses_lapsed reported previous %+v and entry %+v, want its lapsed entry and none", change.Previous, change.Entry)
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

// If this test fails because it is brittle, delete it.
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
		awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_lapsing" && c.live }, "the put of ses_lapsing")
		if got := lapses.read(); len(got) != 0 {
			t.Fatalf("OnLapse reported %v for a put, want nothing", got)
		}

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
		r.now = fake.Now
		lapses := &lapseRecorder{}
		t.Cleanup(r.OnLapse(lapses.record))
		created := fake.Now()
		r.applyWatched(watchedPut(t, "ses_pruned", 1, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()}))
		r.applyWatched(watchedPut(t, "ses_kept", 2, created.Add(ttl), SessionEntry{Port: 2, UpdatedAt: created.Add(ttl).UnixMilli()}))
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
	for _, pastDeadline := range []bool{false, true} {
		name := "a completed read before the cached deadline"
		if pastDeadline {
			name = "a completed read past the cached deadline"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			r := newTestRegistry(ttl)
			r.now = fake.Now
			created := fake.Now()
			r.applyWatched(watchedPut(t, "ses_swept", 1, created, SessionEntry{Port: 1, UpdatedAt: created.UnixMilli()}))
			lapses := &lapseRecorder{}
			t.Cleanup(r.OnLapse(lapses.record))
			changes, _ := watchSessionChanges(t, r)
			if pastDeadline {
				fake.Advance(ttl + time.Second)
			}

			r.sweep()

			if got := lapses.read(); !slices.Equal(got, []string{"ses_swept"}) {
				t.Fatalf("OnLapse reported %v after the completed read, want [ses_swept]", got)
			}
			change := awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_swept" }, "the completed read's removal")
			if change.live || r.CacheSize() != 0 {
				t.Fatalf("the swept row is still live: change %+v, cache size %d", change, r.CacheSize())
			}
			if got := r.LastSeen(t.Context(), "ses_swept"); got != created.UnixMilli() {
				t.Fatalf("LastSeen(ses_swept) = %d, want the retained heartbeat %d", got, created.UnixMilli())
			}
			r.sweep()
			r.PruneLapsed()
			if got := lapses.read(); len(got) != 1 {
				t.Fatalf("OnLapse reported %v after removing nothing more, want the one lapse", got)
			}
			select {
			case change := <-changes:
				t.Fatalf("the read-swept row reported a second change: %+v", change)
			default:
			}
		})
	}
	t.Run("a delete and a purge the watcher delivers past the cached deadline", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		r := newTestRegistry(ttl)
		r.now = fake.Now
		now := fake.Now()
		r.applyWatched(watchedPut(t, "ses_deleted", 1, now, SessionEntry{Port: 1, UpdatedAt: now.UnixMilli()}))
		r.applyWatched(watchedPut(t, "ses_purged", 2, now, SessionEntry{Port: 2, UpdatedAt: now.UnixMilli()}))
		fake.Advance(ttl + time.Second)
		lapses := &lapseRecorder{}
		t.Cleanup(r.OnLapse(lapses.record))
		changes, _ := watchSessionChanges(t, r)

		r.applyWatched(watchedDelete("ses_deleted", 3))
		purge := watchedDelete("ses_purged", 4)
		purge.op = natsgo.KeyValuePurge
		r.applyWatched(purge)
		r.sweep()

		for _, sessionID := range []string{"ses_deleted", "ses_purged"} {
			awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == sessionID && !c.live }, "the removal of "+sessionID)
		}
		if got := lapses.read(); len(got) != 0 {
			t.Fatalf("OnLapse reported %v for a delete and a purge the watcher delivered, want nothing", got)
		}
		select {
		case change := <-changes:
			t.Fatalf("the delete and purge reported an extra change: %+v", change)
		default:
		}
	})
	t.Run("this registry's own delete", func(t *testing.T) {
		t.Parallel()
		r := givenUpRegistry(t, setupNATS(t))
		if err := r.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("the registry's cache: %v", err)
		}
		lapses := &lapseRecorder{}
		t.Cleanup(r.OnLapse(lapses.record))
		changes, _ := watchSessionChanges(t, r)
		if err := r.Put("ses_stopped", SessionEntry{MachineID: "m1"}); err != nil {
			t.Fatalf("put ses_stopped: %v", err)
		}
		awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_stopped" && c.live }, "the put of ses_stopped")

		if err := r.Delete(testwait.Context(t), "ses_stopped"); err != nil {
			t.Fatalf("delete ses_stopped: %v", err)
		}

		awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_stopped" && !c.live }, "the delete of ses_stopped")
		if got := lapses.read(); len(got) != 0 {
			t.Fatalf("OnLapse reported %v for the registry's own delete, want nothing", got)
		}
	})
}

func TestOnDeleteReportsADeliveredDeleteThisRegistryDidNotMake(t *testing.T) {
	t.Parallel()
	const ttl = time.Minute
	holding := func(t *testing.T, now func() time.Time, sessionIDs ...string) (r *SessionRegistry, deletes, lapses *lapseRecorder) {
		t.Helper()
		r = newTestRegistry(ttl)
		r.now = now
		written := now()
		for i, sessionID := range sessionIDs {
			r.applyWatched(watchedPut(t, sessionID, uint64(i+1), written, SessionEntry{Port: i + 1, UpdatedAt: written.UnixMilli()}))
		}
		deletes, lapses = &lapseRecorder{}, &lapseRecorder{}
		t.Cleanup(r.OnDelete(deletes.record))
		t.Cleanup(r.OnLapse(lapses.record))
		return r, deletes, lapses
	}
	for _, row := range []struct {
		name   string
		marker func(key string, revision uint64) watchedEntry
	}{
		{"a delivered delete marker of a held row", watchedDelete},
		{"a delivered purge marker of a held row", watchedPurge},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, deletes, lapses := holding(t, time.Now, "ses_ended")
			marker := row.marker("ses_ended", 2)

			r.applyWatched(marker)
			r.applyWatched(marker)

			if got := deletes.read(); !slices.Equal(got, []string{"ses_ended"}) {
				t.Fatalf("OnDelete reported %v for the marker delivered twice, want [ses_ended] once", got)
			}
			if got := lapses.read(); len(got) != 0 {
				t.Fatalf("OnLapse reported %v for a delivered marker, want nothing", got)
			}
		})
	}
	t.Run("a marker for a key the copy holds no row for", func(t *testing.T) {
		t.Parallel()
		r, deletes, _ := holding(t, time.Now, "ses_held")

		r.applyWatched(watchedDelete("ses_never_held", 2))
		r.applyWatched(watchedPurge("ses_never_held", 3))

		if got := deletes.read(); len(got) != 0 {
			t.Fatalf("OnDelete reported %v for markers of a key the copy held no row for, want nothing", got)
		}
	})
	t.Run("a malformed put and a put that is not its key's registration", func(t *testing.T) {
		t.Parallel()
		now := time.Now()
		r, deletes, _ := holding(t, time.Now, "ses_malformed", "ses_unbound")

		r.applyWatched(watchedEntry{key: "ses_malformed", value: []byte("not a record"), revision: 3, created: now, op: natsgo.KeyValuePut})
		r.applyWatched(watchedPut(t, "ses_unbound", 4, now, SessionEntry{SessionID: "ses_other", MachineID: "m1", UpdatedAt: now.UnixMilli()}))

		if size := r.CacheSize(); size != 0 {
			t.Fatalf("the copy holds %d rows after two puts it does not keep, want none", size)
		}
		if got := deletes.read(); len(got) != 0 {
			t.Fatalf("OnDelete reported %v for two puts the copy does not keep, want nothing", got)
		}
	})
	t.Run("a lapse PruneLapsed finds and a completed read's sweep", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		r, deletes, lapses := holding(t, fake.Now, "ses_lapsed")
		fake.Advance(ttl + time.Second)
		r.PruneLapsed()
		r.applyWatched(watchedPut(t, "ses_swept", 2, fake.Now(), SessionEntry{Port: 2, UpdatedAt: fake.Now().UnixMilli()}))

		r.sweep()

		if got := lapses.read(); !slices.Equal(got, []string{"ses_lapsed", "ses_swept"}) {
			t.Fatalf("OnLapse reported %v, want the lapse and the read's removal [ses_lapsed ses_swept]", got)
		}
		if got := deletes.read(); len(got) != 0 {
			t.Fatalf("OnDelete reported %v for a lapse and a read's removal, want nothing", got)
		}
	})
	for _, row := range []struct {
		name string
		stop func(t *testing.T, r *SessionRegistry, now *clocktest.Fake, sessionID string)
	}{
		{"Delete", func(t *testing.T, r *SessionRegistry, _ *clocktest.Fake, sessionID string) {
			if err := r.Delete(testwait.Context(t), sessionID); err != nil {
				t.Fatalf("delete %s: %v", sessionID, err)
			}
		}},
		{"DeleteIf", func(t *testing.T, r *SessionRegistry, now *clocktest.Fake, sessionID string) {
			outcome, err := r.DeleteIf(testwait.Context(t), sessionID, DeleteConditions{NotRegisteredAfter: now.Now().UnixMilli()})
			if err != nil || outcome != EntryDeleted {
				t.Fatalf("conditionally delete %s: %s, %v; want %s", sessionID, outcome, err, EntryDeleted)
			}
		}},
		{"the reaper's delete", func(t *testing.T, r *SessionRegistry, now *clocktest.Fake, sessionID string) {
			now.Advance(3 * time.Minute)
			if reaped := r.ReapSessions(testwait.Context(t), SessionReaper{}); reaped != 1 {
				t.Fatalf("the reaper's pass deleted %d records, want %s's", reaped, sessionID)
			}
		}},
	} {
		t.Run("this registry's own delete, "+row.name+", with its marker delivered in flight and after", func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			now := clocktest.New(time.Now())
			r := reapingRegistry(t, client, now.Now)
			const sessionID = "ses_stopped_here"
			if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1"}); err != nil {
				t.Fatalf("put %s: %v", sessionID, err)
			}
			delivering := &deliveringDeleteKV{KeyValue: r.watcher.KV().Legacy(), t: t, r: r, key: sessionID, delivered: make(chan natsgo.KeyValueEntry, 1)}
			r.callThrough(t, delivering)
			deletes := &lapseRecorder{}
			t.Cleanup(r.OnDelete(deletes.record))
			changes, _ := watchSessionChanges(t, r)

			row.stop(t, r, now, sessionID)

			marker := testwait.Receive(t, "the marker "+sessionID+"'s delete delivered from its bucket call", delivering.delivered)
			if marker == nil {
				t.FailNow()
			}
			awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == sessionID && !c.live }, "the removal of "+sessionID)
			r.applyWatched(marker)

			if got := deletes.read(); len(got) != 0 {
				t.Fatalf("OnDelete reported %v for this registry's own delete, want nothing", got)
			}
		})
	}
}

type deliveringDeleteKV struct {
	natsgo.KeyValue
	t         *testing.T
	r         *SessionRegistry
	key       string
	delivered chan natsgo.KeyValueEntry
}

func (kv *deliveringDeleteKV) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if err := kv.KeyValue.Delete(key, opts...); err != nil || key != kv.key {
		return err
	}
	kv.deliver(key)
	return nil
}

func (kv *deliveringDeleteKV) deliver(key string) {
	history, err := kv.KeyValue.History(key)
	if err != nil || len(history) == 0 || history[len(history)-1].Operation() != natsgo.KeyValueDelete {
		kv.t.Errorf("the history of %s after its delete ends in no delete marker (read: %v)", key, err)
		kv.delivered <- nil
		return
	}
	marker := history[len(history)-1]
	kv.r.applyWatched(marker)
	kv.delivered <- marker
}
