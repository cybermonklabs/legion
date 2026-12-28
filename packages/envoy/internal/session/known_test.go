package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func setupHeldNATS(t *testing.T) *bus.Client {
	t.Helper()
	return setupNATS(t, bustest.Held(t)...)
}

func openKnown(t *testing.T, now func() time.Time) *KnownSessions {
	t.Helper()
	return openKnownOn(t, setupNATS(t).Conn, now)
}

func matchedIDs(known *KnownSessions, topic string) []string {
	ids := []string{}
	known.MatchEach(topic, func(record KnownSession) { ids = append(ids, record.SessionID) })
	slices.Sort(ids)
	return ids
}

// If this test fails because it is brittle, delete it.
func TestKnownSessionsAnswerByIDAndByTopic(t *testing.T) {
	t.Parallel()
	known := openKnown(t, time.Now)
	topics := []string{"notifications.agent.ses_known", "notifications.team.deploy-squad"}
	if err := register(t, known, KnownSession{
		SessionID:    "ses_known",
		Title:        "a known session",
		Capabilities: []string{"aside"},
		Topics:       topics,
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	record, ok := known.Get("ses_known")
	if !ok {
		t.Fatal("Get answered no record for the session just written")
	}
	if record.Title != "a known session" || !slices.Equal(record.Topics, topics) {
		t.Fatalf("record = %#v, want the written title and topics", record)
	}
	if record.LastSeen <= 0 {
		t.Fatalf("record.LastSeen = %d, want the write's own stamp", record.LastSeen)
	}
	if got := matchedIDs(known, "notifications.team.deploy-squad"); !slices.Equal(got, []string{"ses_known"}) {
		t.Errorf("MatchEach of the team topic = %v, want the session", got)
	}
	if got := matchedIDs(known, "notifications.team.other"); len(got) != 0 {
		t.Errorf("MatchEach of an unfollowed topic = %v, want none", got)
	}
}

func TestKnownSessionsTouchKeepsTheRecordAndMovesLastSeen(t *testing.T) {
	t.Parallel()
	clock := &knownClock{at: time.Now()}
	known := openKnown(t, clock.Now)
	topics := []string{"notifications.team.deploy-squad"}
	if err := register(t, known, KnownSession{SessionID: "ses_touch", Topics: topics}); err != nil {
		t.Fatalf("record: %v", err)
	}
	first, _ := known.Get("ses_touch")
	clock.set(clock.Now().Add(KnownSessionRefreshAge + time.Minute))
	if err := known.TouchWithin(context.Background(), "ses_touch", registrationNaming(), nil); err != nil {
		t.Fatalf("touch: %v", err)
	}
	moved, ok := known.Get("ses_touch")
	if !ok {
		t.Fatal("the touched record is gone")
	}
	if moved.LastSeen != clock.Now().UnixMilli() || moved.LastSeen == first.LastSeen {
		t.Errorf("last_seen = %d, want the clock's %d (was %d)", moved.LastSeen, clock.Now().UnixMilli(), first.LastSeen)
	}
	if !slices.Equal(moved.Topics, topics) {
		t.Errorf("topics = %v, want the record's own %v", moved.Topics, topics)
	}
	if err := known.TouchWithin(context.Background(), "ses_unknown", registrationNaming(), nil); err != nil {
		t.Fatalf("touch of a session with no record: %v", err)
	}
	if _, ok := known.Get("ses_unknown"); ok {
		t.Error("a touch of a session with no record wrote one")
	}
}

// If this test fails because it is brittle, delete it.
func TestARewriteOfAKnownSessionRecordKeepsANewerBuildsKeys(t *testing.T) {
	t.Parallel()
	clock := &knownClock{at: time.Now()}
	known := openKnown(t, clock.Now)
	const sessionID = "ses_newer_build"
	const field, value = "newer_build_field", `{"kept":["by","both"]}`
	kv := watchHandle(known)
	storeNewer := func(title string) uint64 {
		t.Helper()
		raw := fmt.Sprintf(`{"session_id":%q,"title":%q,"capabilities":["aside"],"topics":["notifications.team.newer"],"last_seen":%d,%q:%s}`,
			sessionID, title, clock.Now().UnixMilli(), field, value)
		revision, err := kv.Put(sessionID, []byte(raw))
		if err != nil {
			t.Fatalf("put the newer build's record: %v", err)
		}
		awaitKnown(t, "the store's copy to hold the newer build's record", func() bool {
			record, ok := known.Get(sessionID)
			return ok && record.Title == title
		})
		return revision
	}
	requireKept := func(rewrite string, newer uint64, lastSeen int64) {
		t.Helper()
		entry, err := kv.Get(sessionID)
		if err != nil {
			t.Fatalf("read the record %s stored: %v", rewrite, err)
		}
		var stored map[string]json.RawMessage
		if err := json.Unmarshal(entry.Value(), &stored); err != nil {
			t.Fatalf("the record %s stored is no JSON object: %v: %s", rewrite, err, entry.Value())
		}
		if entry.Revision() == newer {
			t.Fatalf("the record is still the newer build's at revision %d: %s stored nothing: %s", newer, rewrite, entry.Value())
		}
		if got := string(stored["last_seen"]); got != fmt.Sprint(lastSeen) {
			t.Fatalf("the record's last_seen is %s after %s, want %d: %s", got, rewrite, lastSeen, entry.Value())
		}
		got, ok := stored[field]
		if !ok {
			t.Fatalf("%s dropped the newer build's key %q from the record: %s", rewrite, field, entry.Value())
		}
		if string(got) != value {
			t.Fatalf("%s rewrote the newer build's key %q as %s, want %s", rewrite, field, got, value)
		}
	}

	newer := storeNewer("written by a newer build")
	clock.set(clock.Now().Add(time.Second))
	if err := register(t, known, KnownSession{
		SessionID:    sessionID,
		Title:        "registered through this build",
		Capabilities: []string{"aside"},
		Topics:       []string{"notifications.team.newer"},
		Principal:    "ada@example.com",
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	requireKept("RecordRegistrationWithin", newer, clock.Now().UnixMilli())

	newer = storeNewer("written by a newer build again")
	storedAt := clock.Now().UnixMilli()
	clock.set(clock.Now().Add(time.Second))
	if err := known.ReconcileTopicsWithin(testwait.Context(t), sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return nil, true, nil }, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	requireKept("ReconcileTopicsWithin", newer, storedAt)

	newer = storeNewer("written by a newer build once more")
	clock.set(clock.Now().Add(time.Second))
	if err := known.TouchWithin(testwait.Context(t), sessionID, registrationNaming(), nil); err != nil {
		t.Fatalf("touch: %v", err)
	}
	requireKept("TouchWithin", newer, clock.Now().UnixMilli())

	t.Run("a forced registration write preserves newer-build fields from the admitted full leader record over a lagging cache", func(t *testing.T) {
		t.Parallel()
		const target, extKey = "ses_newer_build_lagging_cache", "newer_build_field"
		const olderVal, newerVal = `{"v":1}`, `{"v":2}`
		clock := &knownClock{at: time.Now()}
		known, cache := observedKnown(t, clock.Now)
		ctx := testwait.Context(t)
		kv := rawKnown(t, known.conn)
		raw := func(val string) []byte {
			return []byte(fmt.Sprintf(`{"session_id":%q,"title":"same","capabilities":["aside"],"topics":["notifications.team.kept"],"last_seen":%d,"principal":"person:ada@example.com","principal_recorded":true,"scope":{"principal":"person:ada@example.com","projects":["PUB"],"recorded_at":%d},%q:%s}`, target, clock.Now().UnixMilli(), clock.Now().UnixMilli(), extKey, val))
		}
		if _, err := kv.Put(target, raw(olderVal)); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the lagging cache to hold the older extension value", func() bool {
			_, unknown, _, ok := known.cachedAt(target, 0)
			return ok && string(unknown[extKey]) == olderVal
		})
		held := cache.holdApply(t, target)
		if _, err := kv.Put(target, raw(newerVal)); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the watcher to pause before delivering the newer build's record", held.reached)
		admission, err := known.AdmitRegistration(ctx, target, "person:ada@example.com", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		record := KnownSession{SessionID: target, Title: "same", Capabilities: []string{"aside"}, Topics: []string{"notifications.team.kept"}, Principal: "person:ada@example.com", Scope: NewKnownScope("person:ada@example.com", []string{"PUB"})}
		if err := known.RecordRegistrationWithin(ctx, admission.WroteRow(), record, nil); err != nil {
			t.Fatalf("the forced registration write answered %v", err)
		}
		entry, err := kv.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry.Value(), &fields); err != nil {
			t.Fatal(err)
		}
		if got := string(fields[extKey]); got != newerVal {
			t.Errorf("the forced registration write rolled %s back to %s from the lagging cache; want the admitted leader value %s", extKey, got, newerVal)
		}
	})
}

func TestAnInterestChangeOverADamagedRecordKeepsTheNewerBuildsKeysTheStoreHoldsForIt(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_newer_build_damaged"
	const field, value = "newer_build_field", `{"kept":["by","both"]}`
	topics := kvchunktest.Topics("newer", 400)
	for _, row := range []struct {
		name       string
		damaged    bool
		generation bool
		kept       bool
	}{
		{"a chunked record missing a chunk", true, false, true},
		{"a chunked record missing a chunk, whose copy at its revision is of another chunk generation", true, true, false},
		{"control: the chunked record whole", false, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := stillNow()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, now)
			ctx := testwait.Context(t)
			kv := rawKnown(t, conn)
			raw := fmt.Sprintf(`{"session_id":%q,"title":"written by a newer build","topics":[],"last_seen":%d,%q:%s}`, sessionID, now().UnixMilli(), field, value)
			if _, err := kv.Put(sessionID, []byte(raw)); err != nil {
				t.Fatalf("put the newer build's record: %v", err)
			}
			testwait.Eventually(t, "the store's copy to hold the newer build's record", func() bool {
				record, ok := known.Get(sessionID)
				return ok && record.Title == "written by a newer build"
			})
			if err := register(t, known, KnownSession{SessionID: sessionID, Title: "registered through this build", Topics: topics, Principal: "ada@example.com"}); err != nil {
				t.Fatalf("register: %v", err)
			}
			if row.damaged {
				chunks := kvchunktest.LiveChunkKeys(t, kv)
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			if row.generation {
				head, err := kv.Get(sessionID)
				if err != nil {
					t.Fatalf("read the head: %v", err)
				}
				held, _ := known.cached(sessionID)
				layout := held.stored()
				layout.Generation += "-another"
				watcher := known.watch()
				_, epoch := watcher.Handle()
				known.mu.Lock()
				outcome := known.records.Put(watcher, epoch, sessionID, newKnownRow(held.session(), layout), head.Revision())
				known.mu.Unlock()
				if outcome != kvwatch.Applied {
					t.Fatalf("control: the copy took the other generation's row as %v; the case needs it applied at the head's revision", outcome)
				}
			}
			if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return topics[:len(topics)-1], true, nil }, nil); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			handle, _ := known.watch().Handle()
			stored, err := handle.ReadFromLeader(ctx, sessionID)
			if err != nil {
				t.Fatalf("read the record from the leader: %v", err)
			}
			whole, _, _, err := kvchunk.Read(ctx, handle, sessionID, stored.Value, stored.Revision)
			if err != nil {
				t.Fatalf("read the record the interest change wrote whole: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(whole, &fields); err != nil {
				t.Fatalf("the record the interest change wrote is no JSON object: %v", err)
			}
			if got, ok := fields[field]; ok != row.kept || ok && string(got) != value {
				t.Errorf("the record the interest change wrote holds %s %s (present %t); want it present %t, as the newer build's %s", field, got, ok, row.kept, value)
			}
		})
	}
}

func observedKnown(t *testing.T, now func() time.Time, extra ...KnownSessionsOption) (*KnownSessions, *holdingCache) {
	t.Helper()
	known := openKnownOn(t, setupNATS(t).Conn, now, extra...)
	held := &holdingCache{Cache: knownCache{known}}
	rebuildWatcher(t, known, known.watch().KV(), held, append([]kvwatch.Option{kvwatch.WithLogger(known.log)}, known.watchOptions...)...)
	return known, held
}

func TestKnownSessionsAnswerNoRecordPastTheRetention(t *testing.T) {
	t.Parallel()
	clock := &knownClock{at: time.Now()}
	known, cache := observedKnown(t, clock.Now,
		WithKnownSessionTimers(clocktest.New(clock.Now())),
		WithKnownSessionTouches(KnownSessionTouches{Ready: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}}))
	delivered := cache.holdApply(t, "ses_old")
	delivered.open()
	if err := register(t, known, KnownSession{
		SessionID: "ses_old",
		Topics:    []string{"notifications.team.deploy-squad"},
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	testwait.Receive(t, "the watcher to deliver ses_old's write back to the copy", delivered.done)
	clock.set(clock.Now().Add(KnownSessionRetention + time.Hour))
	if _, ok := known.Get("ses_old"); ok {
		t.Error("Get answered a record older than the retention")
	}
	if got := matchedIDs(known, "notifications.team.deploy-squad"); len(got) != 0 {
		t.Errorf("MatchEach answered %v for a record older than the retention", got)
	}
	known.mu.RLock()
	held := known.records.Len()
	known.mu.RUnlock()
	if held != 1 {
		t.Fatalf("the store holds %d records before the sweep, want the one it has not swept yet", held)
	}
	known.sweep()
	known.mu.RLock()
	held = known.records.Len()
	known.mu.RUnlock()
	if held != 0 {
		t.Errorf("the store holds %d records after the sweep, want none", held)
	}
	if got := matchedIDs(known, "notifications.team.deploy-squad"); len(got) != 0 {
		t.Errorf("MatchEach answered %v after the sweep, want none", got)
	}
}

func TestAReapATouchAClaimAndAStopWriteNothingOverARecordPastTheRetention(t *testing.T) {
	t.Parallel()
	const principal, sessionID = "person:ada@example.com", "ses_aged_writers"
	writers := []struct {
		name  string
		write func(ctx context.Context, known *KnownSessions, registration SessionEntry) error
	}{
		{"reap", func(ctx context.Context, known *KnownSessions, registration SessionEntry) error {
			return known.recordLastHeartbeat(ctx, sessionID, registration, nil)
		}},
		{"daily_touch", func(ctx context.Context, known *KnownSessions, registration SessionEntry) error {
			return known.touch(ctx, known.watch(), ListEntry{SessionID: sessionID, SessionEntry: registration}, known.now())
		}},
		{"claim", func(ctx context.Context, known *KnownSessions, registration SessionEntry) error {
			claim := ClaimRegistration{AdmissionToken: registration.AdmissionToken, UpdatedAt: registration.UpdatedAt}
			return known.RecordClaimScopeWithin(ctx, sessionID, []string{"PUB"}, claim, func(context.Context) (SessionEntry, bool, error) { return registration, true, nil }, nil)
		}},
		{"clean_stop", func(ctx context.Context, known *KnownSessions, registration SessionEntry) error {
			return known.RecordStopScopeWithin(ctx, sessionID, standing(registration, true), nil)
		}},
	}
	for _, row := range []struct {
		name    string
		age     time.Duration
		expired bool
	}{
		{"a record past the retention", KnownSessionRetention + time.Hour, true},
		{"control: a record inside the retention", 2 * 24 * time.Hour, false},
	} {
		for _, writer := range writers {
			t.Run(writer.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				clock := time.Now()
				known := openKnown(t, func() time.Time { return clock })
				ctx := testwait.Context(t)
				value, err := json.Marshal(KnownSession{SessionID: sessionID, Title: "the record's own", Capabilities: []string{"aside"}, Topics: []string{"notifications.team.kept"},
					LastSeen: clock.Add(-row.age).UnixMilli(), Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, []string{"PUB"})})
				if err != nil {
					t.Fatal(err)
				}
				before, err := known.watch().KV().Put(sessionID, value)
				if err != nil {
					t.Fatalf("write the record: %v", err)
				}
				registration := SessionEntry{MachineID: "test-machine", Title: "a later registration's", Capabilities: []string{"steer"}, Projects: []string{"PUB"},
					AdmissionToken: "admission-a", BrokerToken: true, UpdatedAt: clock.UnixMilli(), CredentialAt: clock.UnixMilli()}
				if err := writer.write(ctx, known, registration); err != nil {
					t.Fatalf("the %s write: %v", writer.name, err)
				}
				entry, err := known.watch().KV().Get(sessionID)
				if err != nil {
					t.Fatalf("read the stored record: %v", err)
				}
				switch {
				case row.expired && entry.Revision() != before:
					t.Errorf("the %s write wrote over a record past the retention: %s; want it left as it was, at revision %d", writer.name, entry.Value(), before)
				case !row.expired && entry.Revision() == before:
					t.Errorf("control: the %s write left a record inside the retention its scope covers at revision %d; want it written", writer.name, before)
				}
			})
		}
	}
}

func TestNilKnownSessionsAnswersNothingAndPanicsNowhere(t *testing.T) {
	t.Parallel()
	var known *KnownSessions
	if known.Opened() {
		t.Error("a nil store reports itself open")
	}
	if record, ok := known.Get("ses_any"); ok || record.SessionID != "" {
		t.Errorf("Get on a nil store = %#v, %v, want no record", record, ok)
	}
	known.MatchEach("notifications.team.deploy-squad", func(record KnownSession) {
		t.Errorf("MatchEach on a nil store visited %#v", record)
	})
	if err := known.ReconcileTopicsWithin(context.Background(), "ses_any", SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return nil, true, nil }, nil); err != nil {
		t.Errorf("ReconcileTopicsWithin on a nil store = %v, want nil", err)
	}
	if err := known.TouchWithin(context.Background(), "ses_any", registrationNaming(), nil); err != nil {
		t.Errorf("TouchWithin on a nil store = %v, want nil", err)
	}
	if err := known.Rewatch(context.Background(), nil); err != nil {
		t.Errorf("Rewatch on a nil store = %v, want nil", err)
	}
	if err := known.WaitForCacheReady(context.Background()); err != nil {
		t.Errorf("WaitForCacheReady on a nil store = %v, want nil", err)
	}
	known.Disconnected()
	known.StopWatch()
	known.EndWatch(context.Background())
}

type stallingFirstWatch struct {
	jetstream.KeyValue
	after   int
	mu      sync.Mutex
	watched int
}

func (k *stallingFirstWatch) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	k.mu.Lock()
	k.watched++
	first := k.watched == 1
	k.mu.Unlock()
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil || !first {
		return watcher, err
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		scanning, forwarded := true, 0
		for entry := range watcher.Updates() {
			switch {
			case entry == nil && scanning:
				scanning = false
			case scanning && forwarded == k.after:
			default:
				forwarded++
				updates <- entry
			}
		}
	}()
	return &forwardedKeyWatcher{KeyWatcher: watcher, updates: updates}, nil
}

type forwardedKeyWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w *forwardedKeyWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// If this test fails because it is brittle, delete it.
func TestAStoreWhoseFirstScanTimedOutOpensOnlyOnceItsRescanCompletes(t *testing.T) {
	t.Parallel()
	client := setupNATS(t, bustest.AnsweredOnTheWallClock(t)...)
	const topic = "notifications.team.timed-out-scan"
	ids := []string{"ses_timeout_1", "ses_timeout_2", "ses_timeout_3"}
	filling := openKnownOn(t, client.Conn, time.Now)
	ctx := testwait.Context(t)
	for _, id := range ids {
		if err := register(t, filling, KnownSession{SessionID: id, Topics: []string{topic}}); err != nil {
			t.Fatalf("write the record of %s: %v", id, err)
		}
	}
	filling.StopWatch()
	raw, err := bus.OpenKeyValue(ctx, client.Conn, client.JS(), bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}

	fake := clocktest.New(time.Now())
	after := func(d time.Duration, f func()) kvwatch.Timer { return fake.AfterFunc(d, f) }
	const idle = 200 * time.Millisecond
	known := newKnownSessions(client.Conn, knownSessionsOpts{
		now: time.Now,
		watch: []kvwatch.Option{
			kvwatch.WithNow(fake.Now),
			kvwatch.WithScanIdleTimeout(idle),
			kvwatch.WithAfterFunc(after),
			kvwatch.WithScanIdleAfterFunc(after),
		},
	})
	t.Cleanup(known.StopWatch)
	known.startWatch(bus.NewKeyValue(raw.Legacy(), &stallingFirstWatch{KeyValue: raw.WatchHandle(), after: 1}, raw.Streams()))
	watcher := known.watch()

	testwait.Until(t, "the first scan to deliver its one record", func() (int, bool) {
		known.mu.RLock()
		defer known.mu.RUnlock()
		held := known.records.Len()
		return held, held == 1
	})
	fake.AwaitArmedAt(t, "the first scan's idle limit", fake.Now().Add(idle))
	fake.Advance(idle)
	rereadAt := fake.Now().Add(5 * time.Second)
	testwait.Until(t, "the watcher to become ready after the scan times out (else this test says nothing about a scan the idle timer ended)", func() (bool, bool) {
		ready := watcher.Ready()
		return ready, ready
	})
	if known.Opened() {
		t.Fatal("the store reports its bucket open over a first scan the idle timer ended: a publish would count its recipients against the one record that scan delivered")
	}
	if got := matchedIDs(known, topic); len(got) != 0 {
		t.Fatalf("the store answered %v over a first scan the idle timer ended, want nothing until a read completes", got)
	}

	fake.AwaitArmedAt(t, "the re-read after the first scan timed out", rereadAt)
	fake.Advance(5 * time.Second)
	testwait.Until(t, "the store to report its bucket open once a read completes after the idle timer ended the first", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	if got := matchedIDs(known, topic); !slices.Equal(got, ids) {
		t.Fatalf("the store answered %v at the moment it reported its bucket open, want every record the bucket holds, %v", got, ids)
	}
}

func knownOverGrant(t *testing.T, first, longest, refused time.Duration, clientNow func() time.Time, extra ...KnownSessionsOption) (*KnownSessions, *nats.Conn, *testnats.NkeyGrant, func() string) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	// A bus client reports a refusal immediately and selects the no-grant backoff.
	client := bustest.Client(t, grant.URL, append(givenUpOptions(t),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithCopiedBucketNoGrantBackoff(refused),
		bus.WithReconnectErrClock(clientNow),
	)...)
	conn := bustest.Fixture(client.Conn)
	logs := &lockedWriter{}
	options := append(append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(first, longest),
	), extra...)
	known, err := OpenKnownSessions(t.Context(), conn, options...)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	cacheReady(t, "the known-session store's first servable read", known)
	if !known.Opened() {
		t.Fatal("the store does not report its bucket open before the grant is taken away")
	}
	if known.retryFirst != first {
		t.Fatalf("a store given a first retry wait of %s has %s", first, known.retryFirst)
	}
	return known, conn, grant, logs.String
}

func repairRunning(known *KnownSessions) bool {
	known.repairMu.Lock()
	defer known.repairMu.Unlock()
	return known.repairing
}

func watchHandle(known *KnownSessions) nats.KeyValue {
	return known.watch().KV().Legacy()
}

const knownBackLine = "the known-session cache is back"

func awaitKnown(t *testing.T, what string, holds func() bool) {
	t.Helper()
	waitFor(t, what, holds)
}

// If this test fails because it is brittle, delete it.
func TestAFailedMoveToARecoveredConnectionIsRepairedByTheStore(t *testing.T) {
	t.Parallel()
	known, conn, grant, logged := knownOverGrant(t, 200*time.Millisecond, time.Second, 400*time.Millisecond, time.Now)
	before := watchHandle(known)

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(testwait.Context(t), conn); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("the move after revoking the bucket grant failed with %v, want a broker refusal", err)
	}
	if watchHandle(known) != before {
		t.Fatal("the watcher moved to a new handle over a move that failed, want it left on the one it had")
	}
	if !repairRunning(known) {
		t.Fatal("no repair runs after a move that failed: nothing else moves the watcher off the connection the listener has left")
	}

	grant.Grant(t, knownBucketGrant()...)
	awaitKnown(t, "the store's own repair to move the watcher", func() bool {
		return watchHandle(known) != before
	})
	awaitKnown(t, "the repair to retire once it had nothing left to repair", func() bool {
		return !repairRunning(known)
	})
	if lines := strings.Count(logged(), knownBackLine); lines != 1 {
		t.Errorf("the repair logged %d lines, want the one that reports the move it made:\n%s", lines, logged())
	}

	awaitKnown(t, "the repaired store to report its bucket open", known.Opened)
	const repaired = "ses_after_the_repair"
	const topic = "notifications.team.repaired-move"
	if err := register(t, known, KnownSession{SessionID: repaired, Topics: []string{topic}}); err != nil {
		t.Fatalf("record through the repaired store: %v", err)
	}
	if got := matchedIDs(known, topic); !slices.Equal(got, []string{repaired}) {
		t.Errorf("the repaired store answered %v for the topic of the record just written, want %q", got, repaired)
	}
}

// If this test fails because it is brittle, delete it.
func TestAMoveThatSucceedsEndsTheStoresRetry(t *testing.T) {
	t.Parallel()
	const refused = 7 * time.Second
	fake := clocktest.New(time.Now())
	known, conn, grant, logged := knownOverGrant(t, 5*time.Second, 11*time.Second, refused, fake.Now, WithKnownSessionTimers(fake))
	before := watchHandle(known)

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(testwait.Context(t), conn); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("the move after revoking the bucket grant failed with %v, want a broker refusal", err)
	}
	if !repairRunning(known) {
		t.Fatal("no repair runs after a move that failed")
	}
	fake.AwaitArmedAt(t, "the retry after a refused move, at the grant's backoff", fake.Now().Add(refused))

	grant.Grant(t, knownBucketGrant()...)
	if err := known.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("the move of the next connection event, once the cluster took this listener back: %v", err)
	}
	moved := watchHandle(known)
	if moved == before {
		t.Fatal("the move that succeeded left the watcher on the handle it had")
	}
	fake.Advance(refused)
	awaitKnown(t, "the retry to end after a move that succeeded", func() bool {
		return !repairRunning(known)
	})
	if watchHandle(known) != moved {
		t.Error("the retry moved the watcher again: the move the connection event made is the newer one")
	}
	if lines := strings.Count(logged(), knownBackLine); lines != 1 {
		t.Errorf("the store logged %d lines saying it is back, want the one the connection event's move wrote and none from the retry after it:\n%s", lines, logged())
	}
}

// A refused move arms the retry at the grant's backoff and not at the store's own first wait.
// The two have different lengths here, so the armed time tells which of them it was.
func TestAStopEndsTheStoresRetry(t *testing.T) {
	t.Parallel()
	const refused = 400 * time.Millisecond
	fake := clocktest.New(time.Now())
	known, conn, grant, _ := knownOverGrant(t, 200*time.Millisecond, time.Second, refused, fake.Now, WithKnownSessionTimers(fake))
	before := watchHandle(known)

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(context.Background(), conn); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("the move after revoking the bucket grant failed with %v, want a broker refusal", err)
	}
	if watchHandle(known) != before {
		t.Fatal("the watcher moved to a new handle over a move that failed, want it left on the one it had")
	}
	if !repairRunning(known) {
		t.Fatal("no repair runs after a move that failed")
	}
	fake.AwaitArmedAt(t, "the retry after a refused move, at the grant's backoff", fake.Now().Add(refused))

	known.StopWatch()
	awaitKnown(t, "the retry to end at the stop", func() bool {
		return !repairRunning(known)
	})
	select {
	case <-known.stopped:
	default:
		t.Fatal("StopWatch did not close stopped")
	}
	retired := watchHandle(known)

	grant.Grant(t, knownBucketGrant()...)
	known.repairMu.Lock()
	known.armRepairLocked(known.retryFirst)
	repairing := known.repairing
	known.repairMu.Unlock()
	if repairing {
		t.Fatal("StopWatch allowed a new repair")
	}
	fake.AwaitArmedWhere(t, "all store timers to stop", func(armed []time.Time) bool {
		return len(armed) == 0
	})
	for range 3 {
		fake.Advance(known.retryMax + time.Second)
	}
	if repairRunning(known) {
		t.Error("a repair was armed after the stop")
	}
	if watchHandle(known) != retired {
		t.Error("a stopped store moved its watcher to a new handle, want it left on the one it had")
	}
}

// If this test fails because it is brittle, delete it.
func TestAFailedMoveDuringTheFirstReadOfALateOpenIsRepairedByTheStore(t *testing.T) {
	t.Parallel()
	const openLine = "the known-session bucket is open"
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	client := bustest.Client(t, grant.URL, append(givenUpOptions(t),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithCopiedBucketNoGrantBackoff(100*time.Millisecond),
	)...)
	conn := bustest.Fixture(client.Conn)

	const topic = "notifications.team.late-open-repair"
	held := []string{"ses_late_repair_1", "ses_late_repair_2", "ses_late_repair_3"}
	filling := openKnownFillingStore(t, grant.URL, seed)
	for _, id := range held {
		if err := register(t, filling, KnownSession{SessionID: id, Topics: []string{topic}}); err != nil {
			t.Fatalf("write the record of %s: %v", id, err)
		}
	}
	filling.StopWatch()

	reading := make(chan struct{})
	var installed sync.Once
	after := func(d time.Duration, f func()) kvwatch.Timer {
		installed.Do(func() { close(reading) })
		return time.AfterFunc(d, f)
	}

	grant.Grant(t, "nothing.this.store.uses")
	logs := &lockedWriter{}
	logged := logs.String
	known, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond),
		withKnownSessionWatch(kvwatch.WithAfterFunc(after)))...)
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() {
		t.Fatal("the store reports its bucket open while its user may not open it")
	}

	known.mu.Lock()
	var unlocked sync.Once
	release := func() { unlocked.Do(known.mu.Unlock) }
	defer release()
	grant.Grant(t, knownBucketGrant()...)
	testwait.Receive(t, "the store to install its first read of the bucket once the grant arrived", reading)
	known.Disconnected()
	release()
	awaitKnown(t, "the first read of the bucket to end", known.watch().Ready)
	if known.Opened() {
		t.Fatal("the first read completed over the disconnect said inside it; this test says nothing about a read a disconnect overlapped")
	}
	if strings.Contains(logged(), openLine) {
		t.Fatalf("the store said its bucket is open before a read of it completed:\n%s", logged())
	}

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(testwait.Context(t), conn); err == nil {
		t.Fatal("the move succeeded while the user's grant named none of the bucket's subjects; this test says nothing about a move that failed")
	}

	grant.Grant(t, knownBucketGrant()...)
	awaitKnown(t, "the store to repair itself after the move that failed during its first read", known.Opened)
	if got := matchedIDs(known, topic); !slices.Equal(got, held) {
		t.Errorf("the repaired store answered %v, want every record the bucket holds, %v", got, held)
	}
	if _, ok := known.Get(held[0]); !ok {
		t.Errorf("the repaired store answers no record of %s, which the bucket holds", held[0])
	}
	const written = "ses_after_the_late_repair"
	const writtenTopic = "notifications.team.late-open-written"
	if err := register(t, known, KnownSession{SessionID: written, Topics: []string{writtenTopic}}); err != nil {
		t.Fatalf("record through the repaired store: %v", err)
	}
	if got := matchedIDs(known, writtenTopic); !slices.Equal(got, []string{written}) {
		t.Errorf("the repaired store answered %v for the topic of the record just written, want %q", got, written)
	}
	awaitKnown(t, "the repair to retire once it had nothing left to repair", func() bool {
		return !repairRunning(known)
	})

	awaitKnown(t, "the store to say its bucket is open", func() bool {
		return strings.Contains(logged(), openLine)
	})
	if lines := strings.Count(logged(), openLine); lines != 1 {
		t.Errorf("the store said its bucket is open %d times, want one line:\n%s", lines, logged())
	}
	if lines := strings.Count(logged(), knownBackLine); lines != 1 {
		t.Errorf("the repair logged %d lines saying the store is back, want the one that reports the move it made:\n%s", lines, logged())
	}
}

// If this test fails because it is brittle, delete it.
func TestAWatchThatEndsBeforeTheFirstReadOfALateOpenIsRepairedByTheStore(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	client := bustest.Client(t, grant.URL, append(givenUpOptions(t),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		bus.WithCopiedBucketNoGrantBackoff(100*time.Millisecond),
	)...)
	conn := bustest.Fixture(client.Conn)
	grant.Grant(t, "nothing.this.store.uses")
	held := &heldFirstWatch{reached: make(chan struct{}), release: make(chan struct{})}
	known, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionBucketWrap(held.wrap),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond))...)
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(known.StopWatch)
	t.Cleanup(held.let)

	grant.Grant(t, slices.DeleteFunc(knownBucketGrant(), func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.")
	})...)
	awaitKnown(t, "the store to open the bucket", func() bool {
		return known.watch() != nil
	})
	testwait.Receive(t, "the first watch's create to reach the bucket", held.reached)
	awaitKnown(t, "the repair that opened the bucket to retire while the first watch's create waits", func() bool {
		return !repairRunning(known)
	})
	held.let()
	awaitKnown(t, "the first watch of the bucket to end", func() bool {
		return known.watch().Err() != nil
	})
	if known.Opened() {
		t.Fatal("the store reports its bucket open over a watch that ended before any read of it")
	}

	grant.Grant(t, knownBucketGrant()...)
	awaitKnown(t, "the store to repair the watch that ended before its first read", known.Opened)
	const written = "ses_after_the_ended_watch"
	const topic = "notifications.team.ended-watch"
	if err := register(t, known, KnownSession{SessionID: written, Topics: []string{topic}}); err != nil {
		t.Fatalf("record through the repaired store: %v", err)
	}
	if got := matchedIDs(known, topic); !slices.Equal(got, []string{written}) {
		t.Errorf("the repaired store answered %v for the topic of the record just written, want %q", got, written)
	}
	awaitKnown(t, "the repair to retire once it had nothing left to repair", func() bool {
		return !repairRunning(known)
	})
}

var errWriteUnanswered = errors.New("the write landed and its answer was lost")

type writesLandUnanswered struct{ nats.KeyValue }

func (h writesLandUnanswered) Update(key string, value []byte, last uint64) (uint64, error) {
	if _, err := h.KeyValue.Update(key, value, last); err != nil {
		return 0, err
	}
	return 0, errWriteUnanswered
}

func (h writesLandUnanswered) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return landsUnansweredJS{KeyValue: inner}
}

type landsUnansweredJS struct{ jetstream.KeyValue }

func (j landsUnansweredJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if _, err := j.KeyValue.Update(ctx, key, value, last); err != nil {
		return 0, err
	}
	return 0, errWriteUnanswered
}

func TestARegistrationWriteSentAgainAfterItsAnswerWasLost(t *testing.T) {
	t.Parallel()
	const (
		person  = "ada@example.com"
		service = "example-fleet"
	)
	clock := time.Now()
	now := func() time.Time { return clock }
	revisionOf := func(t *testing.T, known *KnownSessions, sessionID string) uint64 {
		t.Helper()
		entry, err := known.watch().KV().Get(sessionID)
		if err != nil {
			t.Fatalf("read %s's record from the bucket: %v", sessionID, err)
		}
		return entry.Revision()
	}
	admit := func(t *testing.T, known *KnownSessions, sessionID, principal string) Admission {
		t.Helper()
		if err := register(t, known, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.first"}, Principal: service}); err != nil {
			t.Fatalf("record the first registration: %v", err)
		}
		admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
		if err != nil {
			t.Fatalf("admit the registration as %q: %v", principal, err)
		}
		return admission
	}

	t.Run("case: the first attempt landed with its answer lost", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_retry_landed"
		admission := admit(t, known, sessionID, service)
		useKnownKV(t, known, writesLandUnanswered{known.watch().KV().Legacy()})
		record := KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.second"}, Principal: service}
		if err := known.RecordRegistrationWithin(testwait.Context(t), admission, record, nil); !errors.Is(err, errWriteUnanswered) {
			t.Fatalf("the first attempt answered %v; want its lost answer, %v", err, errWriteUnanswered)
		}
		landed := revisionOf(t, known, sessionID)
		err := known.RecordRegistrationAgainWithin(testwait.Context(t), testwait.Context(t), admission, record, nil)
		if !errors.Is(err, ErrRecordStands) || !errors.Is(err, ErrRecordWrittenSince) || errors.Is(err, ErrPrincipalUnrecorded) {
			t.Fatalf("the retry answered %v; want ErrRecordStands beside ErrRecordWrittenSince, for the route's 200", err)
		}
		if got := revisionOf(t, known, sessionID); got != landed {
			t.Errorf("the retry moved the record from revision %d to %d; want it left as the first attempt wrote it", landed, got)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != service {
			t.Errorf("the bucket's record names %q; want the registration's %q", stored, service)
		}
	})

	t.Run("control: a record another principal's registration wrote since is left as it is", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_retry_written_since"
		admission := admit(t, known, sessionID, person)
		since := behindCopy(t, known, sessionID, []string{"notifications.team.between"}, clock.UnixMilli(), service, service)
		err := known.RecordRegistrationAgainWithin(testwait.Context(t), testwait.Context(t), admission, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.second"}, Principal: person}, nil)
		if !errors.Is(err, ErrPrincipalUnrecorded) || !errors.Is(err, ErrRecordWrittenSince) || errors.Is(err, ErrRecordStands) {
			t.Fatalf("the retry answered %v; want ErrPrincipalUnrecorded beside ErrRecordWrittenSince, for the route's 503", err)
		}
		if got := revisionOf(t, known, sessionID); got != since {
			t.Errorf("the retry moved the record from revision %d to %d; want the record written since left as it is", since, got)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != service {
			t.Errorf("the bucket's record names %q; want the later registration's %q", stored, service)
		}
	})

	t.Run("control: a retry of a write that never landed writes the record", func(t *testing.T) {
		t.Parallel()
		known := openKnown(t, now)
		const sessionID = "ses_retry_unlanded"
		admission := admit(t, known, sessionID, person)
		if err := known.RecordRegistrationAgainWithin(testwait.Context(t), testwait.Context(t), admission, KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.second"}, Principal: person}, nil); err != nil {
			t.Fatalf("the retry answered %v; want nil", err)
		}
		if stored := storedPrincipal(t, known, sessionID); stored != person {
			t.Errorf("the bucket's record names %q; want the registration's %q", stored, person)
		}
	})
}

type heldFirstWatch struct {
	first   sync.Once
	letOnce sync.Once
	reached chan struct{}
	release chan struct{}
}

func (h *heldFirstWatch) let() { h.letOnce.Do(func() { close(h.release) }) }

func (h *heldFirstWatch) wrap(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv.Legacy(), &heldFirstWatchJS{KeyValue: kv.WatchHandle(), h: h}, kv.Streams())
}

type heldFirstWatchJS struct {
	jetstream.KeyValue
	h *heldFirstWatch
}

func (j *heldFirstWatchJS) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	first := false
	j.h.first.Do(func() {
		first = true
		close(j.h.reached)
	})
	if first {
		select {
		case <-j.h.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return j.KeyValue.Watch(ctx, keys, opts...)
}
