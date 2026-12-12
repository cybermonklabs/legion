package session

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// sessionChange is one change OnChange reported, with what Get answered for its session at the
// time, as the relay that follows the cache reads it.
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

// Each change reports the entry the follower's cache held before it, none for an entry the cache
// first loads, and the entry the change left, none for a delete: another listener's first write and
// its rewrite, the follower's own write, and a delete.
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

	// Another listener's write reaches the follower through its watcher, as the first entry the
	// follower holds of the session.
	if err := writer.Put("ses_remote", SessionEntry{MachineID: "m2", Delivery: DeliveryConsumer, Epoch: "e1"}); err != nil {
		t.Fatalf("put through the writer: %v", err)
	}
	first := awaitSessionChange(t, changes, func(c sessionChange) bool {
		return c.SessionID == "ses_remote" && c.live && c.entry.Delivery == DeliveryConsumer && c.entry.Epoch == "e1"
	}, "another listener's write of ses_remote")
	if first.Previous != nil || first.Entry == nil || first.Entry.MachineID != "m2" {
		t.Fatalf("the first write of ses_remote reported previous %+v and entry %+v, want no previous and m2's entry", first.Previous, first.Entry)
	}

	// Its rewrite names the entry the follower held before it.
	if err := writer.Put("ses_remote", SessionEntry{MachineID: "m3", Delivery: DeliveryConsumer, Epoch: "e2"}); err != nil {
		t.Fatalf("rewrite through the writer: %v", err)
	}
	moved := awaitSessionChange(t, changes, func(c sessionChange) bool {
		return c.SessionID == "ses_remote" && c.Entry != nil && c.Entry.Epoch == "e2"
	}, "another listener's rewrite of ses_remote")
	if moved.Previous == nil || moved.Previous.MachineID != "m2" || moved.Previous.Epoch != "e1" || moved.Entry.MachineID != "m3" {
		t.Fatalf("the rewrite of ses_remote reported previous %+v and entry %+v, want m2's entry at e1 and m3's", moved.Previous, moved.Entry)
	}

	// The follower's own write is reported at once.
	if err := follower.Put("ses_local", SessionEntry{MachineID: "m1"}); err != nil {
		t.Fatalf("put through the follower: %v", err)
	}
	awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_local" && c.live },
		"the follower's own write of ses_local")

	// A delete, whoever made it, leaves the session missing when it is reported, and names the
	// entry it removed.
	if err := writer.Delete(context.Background(), "ses_remote"); err != nil {
		t.Fatalf("delete through the writer: %v", err)
	}
	deleted := awaitSessionChange(t, changes, func(c sessionChange) bool { return c.SessionID == "ses_remote" && !c.live },
		"the delete of ses_remote")
	if deleted.Entry != nil || deleted.Previous == nil || deleted.Previous.MachineID != "m3" {
		t.Fatalf("the delete of ses_remote reported previous %+v and entry %+v, want m3's entry and none", deleted.Previous, deleted.Entry)
	}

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
			if change.SessionID == "ses_after_stop" {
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
