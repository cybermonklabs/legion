package session

import (
	"context"
	"encoding/json"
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
	return openKnownOn(t, setupHeldNATS(t).Conn, now)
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
	if err := seedRecord(context.Background(), known, KnownSession{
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
	if err := seedRecord(context.Background(), known, KnownSession{SessionID: "ses_touch", Topics: topics}); err != nil {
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
		testwait.Eventually(t, "the store's copy to hold the newer build's record", func() bool {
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
	if err := known.RecordWithin(context.Background(), KnownSession{SessionID: sessionID}, registrationNaming(), false, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	requireKept("RecordWithin", newer, storedAt)

	newer = storeNewer("written by a newer build once more")
	clock.set(clock.Now().Add(time.Second))
	if err := known.TouchWithin(context.Background(), sessionID, registrationNaming(), nil); err != nil {
		t.Fatalf("touch: %v", err)
	}
	requireKept("TouchWithin", newer, clock.Now().UnixMilli())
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
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: topics[:len(topics)-1]}, registrationNaming(), false, nil); err != nil {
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
	known := openKnownOn(t, setupHeldNATS(t).Conn, now, extra...)
	previous := known.watch()
	previous.End(testwait.Context(t))
	held := &holdingCache{Cache: knownCache{known}}
	replacement := kvwatch.New("known session store", previous.KV(), held,
		append([]kvwatch.Option{kvwatch.WithLogger(known.log)}, known.watchOptions...)...)
	known.openMu.Lock()
	known.watcher = replacement
	known.openMu.Unlock()
	replacement.Start()
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the replaced watcher's first read did not complete: %v", err)
	}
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
	if err := seedRecord(context.Background(), known, KnownSession{
		SessionID: "ses_old",
		Topics:    []string{"notifications.team.deploy-squad"},
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	testwait.Eventually(t, "the watcher to deliver ses_old's write back to the copy", func() bool {
		select {
		case <-delivered.done:
			return true
		default:
			return false
		}
	})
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
	if err := known.RecordWithin(context.Background(), KnownSession{SessionID: "ses_any"}, registrationNaming(), false, nil); err != nil {
		t.Errorf("RecordWithin on a nil store = %v, want nil", err)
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
		if err := seedRecord(ctx, filling, KnownSession{SessionID: id, Topics: []string{topic}}); err != nil {
			t.Fatalf("write the record of %s: %v", id, err)
		}
	}
	filling.StopWatch()
	raw, err := bus.OpenKeyValue(ctx, client.Conn, client.JS(), bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}

	fake := clocktest.New(time.Now())
	rereadAt := fake.Now().Add(5 * time.Second)
	known := newKnownSessions(client.Conn, knownSessionsOpts{
		now: time.Now,
		watch: []kvwatch.Option{
			kvwatch.WithScanIdleTimeout(200 * time.Millisecond),
			kvwatch.WithAfterFunc(func(d time.Duration, f func()) kvwatch.Timer {
				return fake.AfterFunc(d, f)
			}),
			kvwatch.WithScanIdleAfterFunc(func(d time.Duration, f func()) kvwatch.Timer {
				return time.AfterFunc(d, f)
			}),
		},
	})
	t.Cleanup(known.StopWatch)
	known.startWatch(bus.NewKeyValue(raw.Legacy(), &stallingFirstWatch{KeyValue: raw.WatchHandle(), after: 1}, raw.Streams()))
	watcher := known.watch()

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

func knownOverGrant(t *testing.T, first, longest time.Duration, extra ...KnownSessionsOption) (*KnownSessions, *nats.Conn, *testnats.NkeyGrant, func() string) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	// A bus client reports a refusal immediately and selects the no-grant backoff.
	// A raw connection leaves the move unanswered so these tests exercise the store's retry waits.
	conn, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant carries the bucket: %v", err)
	}
	bustest.Fixture(conn)
	t.Cleanup(conn.Close)
	logs := &lockedWriter{}
	options := append([]KnownSessionsOption{
		WithKnownSessionReplicas(1),
		WithKnownSessionOpenWait(testwait.UntilGiveUp(t)),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(first, longest),
	}, extra...)
	known, err := OpenKnownSessions(t.Context(), conn, options...)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the known-session cache did not become ready: %v", err)
	}
	if !known.Opened() {
		t.Fatal("the store does not report its bucket open before the grant is taken away")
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

func awaitKnown(t *testing.T, within time.Duration, what string, holds func() bool) {
	t.Helper()
	if !testwait.Holds(within, 10*time.Millisecond, holds) {
		t.Fatalf("%s within %s", what, within)
	}
}

// If this test fails because it is brittle, delete it.
func TestAFailedMoveToARecoveredConnectionIsRepairedByTheStore(t *testing.T) {
	t.Parallel()
	known, conn, grant, logged := knownOverGrant(t, 200*time.Millisecond, time.Second)
	before := watchHandle(known)

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(context.Background(), conn); err == nil {
		t.Fatal("the move succeeded while the user's grant named none of the bucket's subjects; this test says nothing about a move that failed")
	}
	if watchHandle(known) != before {
		t.Fatal("the watcher moved to a new handle over a move that failed, want it left on the one it had")
	}
	if !repairRunning(known) {
		t.Fatal("no repair runs after a move that failed: nothing else moves the watcher off the connection the listener has left")
	}

	grant.Grant(t, knownBucketGrant()...)
	awaitKnown(t, 60*time.Second, "the store's own repair did not move the watcher", func() bool {
		return watchHandle(known) != before
	})
	awaitKnown(t, 60*time.Second, "the repair did not retire once it had nothing left to repair", func() bool {
		return !repairRunning(known)
	})
	if lines := strings.Count(logged(), knownBackLine); lines != 1 {
		t.Errorf("the repair logged %d lines, want the one that reports the move it made:\n%s", lines, logged())
	}

	awaitKnown(t, 60*time.Second, "the repaired store did not report its bucket open", known.Opened)
	const repaired = "ses_after_the_repair"
	const topic = "notifications.team.repaired-move"
	if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: repaired, Topics: []string{topic}}); err != nil {
		t.Fatalf("record through the repaired store: %v", err)
	}
	if got := matchedIDs(known, topic); !slices.Equal(got, []string{repaired}) {
		t.Errorf("the repaired store answered %v for the topic of the record just written, want %q", got, repaired)
	}
}

// If this test fails because it is brittle, delete it.
func TestAMoveThatSucceedsEndsTheStoresRetry(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	known, conn, grant, logged := knownOverGrant(t, 5*time.Second, 5*time.Second, WithKnownSessionTimers(fake))
	before := watchHandle(known)

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(context.Background(), conn); err == nil {
		t.Fatal("the move succeeded while the user's grant named none of the bucket's subjects; this test says nothing about a move that failed")
	}
	if !repairRunning(known) {
		t.Fatal("no repair runs after a move that failed")
	}
	fake.AwaitArmedAt(t, "the retry after a move that failed", fake.Now().Add(known.retryFirst))

	grant.Grant(t, knownBucketGrant()...)
	if err := known.Rewatch(context.Background(), conn); err != nil {
		t.Fatalf("the move of the next connection event, once the cluster took this listener back: %v", err)
	}
	moved := watchHandle(known)
	if moved == before {
		t.Fatal("the move that succeeded left the watcher on the handle it had")
	}
	fake.Advance(5 * time.Second)
	awaitKnown(t, 60*time.Second, "the retry did not end after a move that succeeded", func() bool {
		return !repairRunning(known)
	})
	if watchHandle(known) != moved {
		t.Error("the retry moved the watcher again: the move the connection event made is the newer one")
	}
	if lines := strings.Count(logged(), knownBackLine); lines != 1 {
		t.Errorf("the store logged %d lines saying it is back, want the one the connection event's move wrote and none from the retry after it:\n%s", lines, logged())
	}
}

func TestAStopEndsTheStoresRetry(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	known, conn, grant, _ := knownOverGrant(t, 200*time.Millisecond, time.Second, WithKnownSessionTimers(fake))
	before := watchHandle(known)

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(context.Background(), conn); err == nil {
		t.Fatal("the move succeeded while the user's grant named none of the bucket's subjects; this test says nothing about a move that failed")
	}
	if watchHandle(known) != before {
		t.Fatal("the watcher moved to a new handle over a move that failed, want it left on the one it had")
	}
	if !repairRunning(known) {
		t.Fatal("no repair runs after a move that failed")
	}
	fake.AwaitArmedAt(t, "the retry after a move that failed", fake.Now().Add(known.retryFirst))

	known.StopWatch()
	awaitKnown(t, 60*time.Second, "the retry did not end at the stop", func() bool {
		return !repairRunning(known)
	})
	retired := watchHandle(known)

	grant.Grant(t, knownBucketGrant()...)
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
	conn, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant carries the bucket: %v", err)
	}
	bustest.Fixture(conn)
	t.Cleanup(conn.Close)

	const topic = "notifications.team.late-open-repair"
	held := []string{"ses_late_repair_1", "ses_late_repair_2", "ses_late_repair_3"}
	filling := openKnownFillingStore(t, grant.URL, seed)
	ctx := testwait.Context(t)
	for _, id := range held {
		if err := seedRecord(ctx, filling, KnownSession{SessionID: id, Topics: []string{topic}}); err != nil {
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
	known, err := OpenKnownSessions(t.Context(), conn,
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond),
		withKnownSessionWatch(kvwatch.WithAfterFunc(after)))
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
	select {
	case <-reading:
	case <-time.After(60 * time.Second):
		t.Fatal("the store did not open the bucket within 60s of the grant")
	}
	known.Disconnected()
	release()
	awaitKnown(t, 60*time.Second, "the first read of the bucket did not end", known.watch().Ready)
	if known.Opened() {
		t.Fatal("the first read completed over the disconnect said inside it; this test says nothing about a read a disconnect overlapped")
	}
	if strings.Contains(logged(), openLine) {
		t.Fatalf("the store said its bucket is open before a read of it completed:\n%s", logged())
	}

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(context.Background(), conn); err == nil {
		t.Fatal("the move succeeded while the user's grant named none of the bucket's subjects; this test says nothing about a move that failed")
	}

	grant.Grant(t, knownBucketGrant()...)
	awaitKnown(t, 60*time.Second, "the store did not repair itself after the move that failed during its first read", known.Opened)
	if got := matchedIDs(known, topic); !slices.Equal(got, held) {
		t.Errorf("the repaired store answered %v, want every record the bucket holds, %v", got, held)
	}
	if _, ok := known.Get(held[0]); !ok {
		t.Errorf("the repaired store answers no record of %s, which the bucket holds", held[0])
	}
	const written = "ses_after_the_late_repair"
	const writtenTopic = "notifications.team.late-open-written"
	if err := seedRecord(ctx, known, KnownSession{SessionID: written, Topics: []string{writtenTopic}}); err != nil {
		t.Fatalf("record through the repaired store: %v", err)
	}
	if got := matchedIDs(known, writtenTopic); !slices.Equal(got, []string{written}) {
		t.Errorf("the repaired store answered %v for the topic of the record just written, want %q", got, written)
	}
	awaitKnown(t, 60*time.Second, "the repair did not retire once it had nothing left to repair", func() bool {
		return !repairRunning(known)
	})

	awaitKnown(t, 60*time.Second, "the store did not say its bucket is open", func() bool {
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
	grant := testnats.StartNkeyGranted(t, public, "nothing.this.store.uses")
	conn, err := testnats.ConnectSeed(t, grant.URL, seed)
	if err != nil {
		t.Fatalf("connect as the user whose grant does not carry the bucket: %v", err)
	}
	bustest.Fixture(conn)
	t.Cleanup(conn.Close)
	known, err := OpenKnownSessions(t.Context(), conn,
		WithKnownSessionReplicas(1),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond))
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(known.StopWatch)

	grant.Grant(t, slices.DeleteFunc(knownBucketGrant(), func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.")
	})...)
	awaitKnown(t, 60*time.Second, "the store did not open the bucket", func() bool {
		return known.watch() != nil
	})
	awaitKnown(t, 60*time.Second, "the first watch of the bucket did not end", func() bool {
		return known.watch().Err() != nil
	})
	if known.Opened() {
		t.Fatal("the store reports its bucket open over a watch that ended before any read of it")
	}

	grant.Grant(t, knownBucketGrant()...)
	awaitKnown(t, 60*time.Second, "the store did not repair the watch that ended before its first read", known.Opened)
	const written = "ses_after_the_ended_watch"
	const topic = "notifications.team.ended-watch"
	if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: written, Topics: []string{topic}}); err != nil {
		t.Fatalf("record through the repaired store: %v", err)
	}
	if got := matchedIDs(known, topic); !slices.Equal(got, []string{written}) {
		t.Errorf("the repaired store answered %v for the topic of the record just written, want %q", got, written)
	}
	awaitKnown(t, 60*time.Second, "the repair did not retire once it had nothing left to repair", func() bool {
		return !repairRunning(known)
	})
}
