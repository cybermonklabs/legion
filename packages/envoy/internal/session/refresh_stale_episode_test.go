package session

import (
	"errors"
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// During a stale episode the copy serves, a Refresh the cache takes and one its revision fence
// drops are answered at two moments. The copy holds ses_fenced as cached-higher, at a revision of
// the old bucket above the recreated bucket's first, and the watcher, with no stream probe, stays
// on the old bucket's epoch. The recreated bucket, with the same one-hour TTL, holds fenced-answer
// for ses_fenced at its first revision and accepted-answer for ses_accepted, a key the fence holds
// nothing for. The copy is disconnected with the watcher's clock held, so it is not following and
// still servable. While the registry's clock is before both new records' deadlines, the fenced
// read answers fenced-answer, the bucket's otherwise valid record. Once the registry's clock alone
// passes both deadlines, the accepted read is answered through Get, at the episode's start, and
// answers accepted-answer; the fenced read is answered uncached (uncachedLocked), at the current
// time, and is not found. Neither replaces cached-higher or lowers its fence.
func TestARefreshDuringAStaleEpisodeKeepsAcceptedAndFencedAnswersDistinct(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	start := time.Now()
	registryNow, watcherNow := clocktest.New(start), clocktest.New(start)
	r := registryWatchingOn(t, client, watcherNow.Now, WithSessionClock(registryNow.Now), WithSessionTTL(time.Hour))
	ctx := testwait.Context(t)
	// fenceOf is the revision the copy's fence holds for key in the old bucket's epoch, 0 for none.
	fenceOf := func(key string) uint64 {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return r.cache.FenceFor(0, key)
	}

	// ses_fenced's own later revisions raise its fence, and the last of them stays cached.
	old := r.watcher.KV().Legacy()
	for range 4 {
		putRaw(t, old, "ses_fenced", SessionEntry{Port: 1, MachineID: "m1", Title: "earlier", UpdatedAt: start.UnixMilli()})
	}
	cachedRevision := putRaw(t, old, "ses_fenced", SessionEntry{Port: 1, MachineID: "m1", Title: "cached-higher", UpdatedAt: start.UnixMilli()})
	cached := testwait.Until(t, "the watcher to deliver ses_fenced's cached-higher record", func() (SessionEntry, bool) {
		entry, err := r.Get("ses_fenced")
		return entry, err == nil && entry.Title == "cached-higher"
	})
	if got := fenceOf("ses_fenced"); got != cachedRevision {
		t.Fatalf("the copy's fence for ses_fenced = %d once cached-higher is cached, want its revision %d", got, cachedRevision)
	}

	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: time.Hour})
	// written is the Created and the revision of key's record in the recreated bucket, read back
	// from that bucket once title is written there.
	written := func(key, title string, port int) (time.Time, uint64) {
		t.Helper()
		revision := putRaw(t, recreated, key, SessionEntry{Port: port, MachineID: "m1", Title: title, UpdatedAt: start.UnixMilli()})
		stored, err := recreated.Get(key)
		if err != nil {
			t.Fatalf("read %s back from the recreated bucket: %v", key, err)
		}
		entry, err := DecodeEntry(key, stored.Value())
		if err != nil || entry.Title != title || stored.Revision() != revision {
			t.Fatalf("the recreated bucket holds %s = %+v, %v at revision %d, want %s at revision %d", key, entry, err, stored.Revision(), title, revision)
		}
		return stored.Created(), revision
	}
	fencedCreated, fencedRevision := written("ses_fenced", "fenced-answer", 2)
	acceptedCreated, acceptedRevision := written("ses_accepted", "accepted-answer", 3)
	if fencedRevision != 1 || cachedRevision <= fencedRevision {
		t.Fatalf("fenced-answer is at revision %d of the recreated bucket and the copy holds cached-higher at %d, want the bucket's first revision below it", fencedRevision, cachedRevision)
	}
	if got := fenceOf("ses_fenced"); got != cachedRevision {
		t.Fatalf("the copy's fence for ses_fenced = %d after the recreate, want cached-higher's %d", got, cachedRevision)
	}
	if got := fenceOf("ses_accepted"); got != 0 {
		t.Fatalf("the copy's fence for ses_accepted = %d, want none, below accepted-answer's revision %d", got, acceptedRevision)
	}
	if epoch := r.watcher.Epoch(); epoch != 0 {
		t.Fatalf("epoch %d after the recreate, want the watcher still on the old bucket's epoch 0", epoch)
	}

	r.Disconnected()
	if r.watcher.Following() || r.Servable() != nil {
		t.Fatalf("after the disconnect: following %v, servable %v; want not following and servable", r.watcher.Following(), r.Servable())
	}
	ttl := r.TTL()
	if ttl != time.Hour {
		t.Fatalf("the registry's TTL = %s, want the recreated bucket's 1h", ttl)
	}
	fencedDeadline, acceptedDeadline := fencedCreated.Add(ttl), acceptedCreated.Add(ttl)
	if now := registryNow.Now(); !now.Before(fencedDeadline) || !now.Before(acceptedDeadline) {
		t.Fatalf("the registry's clock %v, want it before fenced-answer's deadline %v and accepted-answer's %v", now, fencedDeadline, acceptedDeadline)
	}
	if entry, err := r.Refresh(ctx, "ses_fenced"); err != nil || entry.Title != "fenced-answer" {
		t.Fatalf("Refresh(ses_fenced) before its deadline = %+v, %v; want fenced-answer, the record the recreated bucket returned", entry, err)
	}
	if got, err := r.Get("ses_fenced"); err != nil || !reflect.DeepEqual(got, cached) {
		t.Fatalf("Get(ses_fenced) after the fenced Refresh = %+v, %v; want cached-higher unchanged, %+v", got, err, cached)
	}

	later := fencedCreated
	if acceptedCreated.After(later) {
		later = acceptedCreated
	}
	registryNow.Set(later.Add(ttl).Add(time.Second))
	episodeStart, servable := r.watcher.StaleEpisode()
	for _, row := range []struct {
		title    string
		deadline time.Time
	}{{"fenced-answer", fencedDeadline}, {"accepted-answer", acceptedDeadline}} {
		if !episodeStart.Before(row.deadline) || !row.deadline.Before(registryNow.Now()) {
			t.Fatalf("%s's deadline %v, want it after the stale episode's start %v and before the registry's clock %v", row.title, row.deadline, episodeStart, registryNow.Now())
		}
	}
	if err := r.Servable(); !servable || err != nil {
		t.Fatalf("past both deadlines on the registry's clock: servable %v (%v), want servable, with the watcher's clock held inside the stale bound", servable, err)
	}

	if entry, err := r.Refresh(ctx, "ses_accepted"); err != nil || entry.Title != "accepted-answer" {
		t.Fatalf("the accepted answer: Refresh(ses_accepted) past its deadline = %+v, %v; want accepted-answer, which the cache took and Get judges at the episode's start %v", entry, err, episodeStart)
	}
	if got := fenceOf("ses_accepted"); got != acceptedRevision {
		t.Fatalf("the copy's fence for ses_accepted = %d after its Refresh, want accepted-answer's revision %d, the record the cache took", got, acceptedRevision)
	}
	if entry, err := r.Refresh(ctx, "ses_fenced"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the fenced answer: Refresh(ses_fenced) past its deadline = %+v, %v; want %v, the read the fence drops judged at the current time %v", entry, err, natsgo.ErrKeyNotFound, registryNow.Now())
	}
	if got, err := r.Get("ses_fenced"); err != nil || !reflect.DeepEqual(got, cached) {
		t.Fatalf("Get(ses_fenced) after both Refreshes = %+v, %v; want cached-higher unchanged, %+v", got, err, cached)
	}
	if got := fenceOf("ses_fenced"); got != cachedRevision {
		t.Fatalf("the copy's fence for ses_fenced = %d after both Refreshes, want cached-higher's %d intact", got, cachedRevision)
	}
}
