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
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func setupHeldNATS(t *testing.T) *bus.Client {
	t.Helper()
	return setupNATS(t, bustest.Held(t)...)
}

// openKnown opens the known-session store on a client of the package's shared NATS server
// (givenUpClient), with a clock the test moves (openKnownOn).
func openKnown(t *testing.T, now func() time.Time) *KnownSessions {
	t.Helper()
	return openKnownOn(t, givenUpClient(t).Conn, now)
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
	if err := known.RecordWithin(context.Background(), KnownSession{
		SessionID:    "ses_known",
		Title:        "a known session",
		Capabilities: []string{"aside"},
		Topics:       topics,
	}, nil); err != nil {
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
	if err := known.RecordWithin(context.Background(), KnownSession{SessionID: "ses_touch", Topics: topics}, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	first, _ := known.Get("ses_touch")
	clock.set(clock.Now().Add(KnownSessionRefreshAge + time.Minute))
	if err := known.TouchWithin(context.Background(), "ses_touch", nil); err != nil {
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
	if err := known.TouchWithin(context.Background(), "ses_unknown", nil); err != nil {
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
	storeNewer := func(title string) {
		t.Helper()
		raw := fmt.Sprintf(`{"session_id":%q,"title":%q,"capabilities":["aside"],"topics":["notifications.team.newer"],"last_seen":%d,%q:%s}`,
			sessionID, title, clock.Now().UnixMilli(), field, value)
		if _, err := kv.Put(sessionID, []byte(raw)); err != nil {
			t.Fatalf("put the newer build's record: %v", err)
		}
		awaitKnown(t, "the store's copy to hold the newer build's record", func() bool {
			record, ok := known.Get(sessionID)
			return ok && record.Title == title
		})
	}
	requireKept := func(rewrite string) {
		t.Helper()
		entry, err := kv.Get(sessionID)
		if err != nil {
			t.Fatalf("read the record %s stored: %v", rewrite, err)
		}
		var stored map[string]json.RawMessage
		if err := json.Unmarshal(entry.Value(), &stored); err != nil {
			t.Fatalf("the record %s stored is no JSON object: %v: %s", rewrite, err, entry.Value())
		}
		wantLastSeen := clock.Now().UnixMilli()
		if got := string(stored["last_seen"]); got != fmt.Sprint(wantLastSeen) {
			t.Fatalf("the record's last_seen is %s, want %s's %d: the rewrite stored nothing: %s", got, rewrite, wantLastSeen, entry.Value())
		}
		got, ok := stored[field]
		if !ok {
			t.Fatalf("%s dropped the newer build's key %q from the record: %s", rewrite, field, entry.Value())
		}
		if string(got) != value {
			t.Fatalf("%s rewrote the newer build's key %q as %s, want %s", rewrite, field, got, value)
		}
	}

	storeNewer("written by a newer build")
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
	requireKept("RecordRegistrationWithin")

	storeNewer("written by a newer build again")
	clock.set(clock.Now().Add(time.Second))
	if err := known.RecordWithin(testwait.Context(t), KnownSession{
		SessionID:    sessionID,
		Title:        "its topics changed through this build",
		Capabilities: []string{"aside"},
		Topics:       []string{"notifications.team.newer"},
	}, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	requireKept("RecordWithin")

	storeNewer("written by a newer build once more")
	clock.set(clock.Now().Add(time.Second))
	if err := known.TouchWithin(testwait.Context(t), sessionID, nil); err != nil {
		t.Fatalf("touch: %v", err)
	}
	requireKept("TouchWithin")
}

// observedKnown is openKnown with the store's watcher feeding its cache through a holdingCache, so
// a test can wait for the watcher to deliver back a record the store wrote through (holdApply on
// the record's key, opened at once). Once the first read has completed it rebuilds the store's
// watcher (rebuildWatcher) as startWatch builds it, over the same bucket, with the store's logger
// and watch options, as holdingRegistry rebuilds the session registry's, and returns once the
// replacement's own first read has completed, so a delivery the gate meets after that is of a write
// the test makes.
func observedKnown(t *testing.T, now func() time.Time, extra ...KnownSessionsOption) (*KnownSessions, *holdingCache) {
	t.Helper()
	known := openKnownOn(t, givenUpClient(t).Conn, now, extra...)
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
	if err := known.RecordWithin(testwait.Context(t), KnownSession{
		SessionID: "ses_old",
		Topics:    []string{"notifications.team.deploy-squad"},
	}, nil); err != nil {
		t.Fatalf("record: %v", err)
	}
	waitClosed(t, delivered.done, "the watcher to deliver ses_old's write back to the copy")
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
	if err := known.RecordWithin(context.Background(), KnownSession{SessionID: "ses_any"}, nil); err != nil {
		t.Errorf("RecordWithin on a nil store = %v, want nil", err)
	}
	if err := known.TouchWithin(context.Background(), "ses_any", nil); err != nil {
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
		if err := filling.RecordWithin(ctx, KnownSession{SessionID: id, Topics: []string{topic}}, nil); err != nil {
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
	// The moves on this store keep the store's 10 s serve wait, which ends each must-fail move with
	// the failure its row expects.
	options := append(append(givenUpKnownOptions(t),
		WithKnownSessionServeWait(knownBucketServeWait),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(first, longest),
	), extra...)
	known, err := OpenKnownSessions(t.Context(), conn, options...)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	cacheReady(t, known)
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

// awaitKnown waits for what to hold. Its one bound is the test binary's deadline (waitFor): a
// repair a loaded machine makes late is not a failure.
func awaitKnown(t *testing.T, what string, holds func() bool) {
	t.Helper()
	waitFor(t, what, holds)
}

// If this test fails because it is brittle, delete it.
func TestAFailedMoveToARecoveredConnectionIsRepairedByTheStore(t *testing.T) {
	t.Parallel()
	known, conn, grant, logged := knownOverBusGrant(t, 200*time.Millisecond, time.Second)
	before := watchHandle(known)

	grant.Grant(t, "nothing.this.store.uses")
	if err := known.Rewatch(testwait.Context(t), conn); err == nil {
		t.Fatal("the move succeeded while the user's grant named none of the bucket's subjects; this test says nothing about a move that failed")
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
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: repaired, Topics: []string{topic}}, nil); err != nil {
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
	if err := known.Rewatch(testwait.Context(t), conn); err == nil {
		t.Fatal("the move succeeded while the user's grant named none of the bucket's subjects; this test says nothing about a move that failed")
	}
	if !repairRunning(known) {
		t.Fatal("no repair runs after a move that failed")
	}
	fake.AwaitArmedAt(t, "the retry after a move that failed", fake.Now().Add(known.retryFirst))

	grant.Grant(t, knownBucketGrant()...)
	if err := known.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("the move of the next connection event, once the cluster took this listener back: %v", err)
	}
	moved := watchHandle(known)
	if moved == before {
		t.Fatal("the move that succeeded left the watcher on the handle it had")
	}
	fake.Advance(5 * time.Second)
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
	awaitKnown(t, "the retry to end at the stop", func() bool {
		return !repairRunning(known)
	})
	select {
	case <-known.stopped:
	default:
		t.Fatal("StopWatch did not close stopped")
	}
	retired := watchHandle(known)

	// The cluster takes the listener back: a store that stopped refuses new repair arms
	// (armRepairLocked), leaves no retry timers armed, and moves nothing.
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
		// The store re-arms a refused open at this backoff; the listener's client sets it too.
		bus.WithCopiedBucketNoGrantBackoff(100*time.Millisecond),
	)...)
	conn := bustest.Fixture(client.Conn)

	const topic = "notifications.team.late-open-repair"
	held := []string{"ses_late_repair_1", "ses_late_repair_2", "ses_late_repair_3"}
	filling := openKnownFillingStore(t, grant.URL, seed)
	ctx := testwait.Context(t)
	for _, id := range held {
		if err := filling.RecordWithin(ctx, KnownSession{SessionID: id, Topics: []string{topic}}, nil); err != nil {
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
	waitClosed(t, reading, "the store to install its first read of the bucket once the grant arrived")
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
	if err := known.RecordWithin(ctx, KnownSession{SessionID: written, Topics: []string{writtenTopic}}, nil); err != nil {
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
	// The grant carries the bucket only while bustest.Client starts, which waits for $JS.API.INFO.
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	client := bustest.Client(t, grant.URL, append(givenUpOptions(t),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		// The store re-arms a refused open at this backoff; the listener's client sets it too.
		bus.WithCopiedBucketNoGrantBackoff(100*time.Millisecond),
	)...)
	conn := bustest.Fixture(client.Conn)
	grant.Grant(t, "nothing.this.store.uses")
	known, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		withKnownSessionRetry(100*time.Millisecond, 500*time.Millisecond))...)
	if err != nil {
		t.Fatalf("open the store over a bucket its user may not open: %v", err)
	}
	t.Cleanup(known.StopWatch)

	grant.Grant(t, slices.DeleteFunc(knownBucketGrant(), func(subject string) bool {
		return strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.")
	})...)
	awaitKnown(t, "the store to open the bucket", func() bool {
		return known.watch() != nil
	})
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
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: written, Topics: []string{topic}}, nil); err != nil {
		t.Fatalf("record through the repaired store: %v", err)
	}
	if got := matchedIDs(known, topic); !slices.Equal(got, []string{written}) {
		t.Errorf("the repaired store answered %v for the topic of the record just written, want %q", got, written)
	}
	awaitKnown(t, "the repair to retire once it had nothing left to repair", func() bool {
		return !repairRunning(known)
	})
}

// knownOverBusGrant is knownOverGrant on a bus client's connection, as the listener opens the store:
// a refused move ends at the refusal, and the store re-arms it at the client's no-grant backoff.
func knownOverBusGrant(t *testing.T, first, longest time.Duration) (*KnownSessions, *nats.Conn, *testnats.NkeyGrant, func() string) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, knownBucketGrant()...)
	client := bustest.Client(t, grant.URL, append(givenUpOptions(t),
		bus.WithEnvironment(testnats.SeedOnly(seed)),
		// The store re-arms a refused move at this backoff; the listener's client sets it too.
		bus.WithCopiedBucketNoGrantBackoff(first),
	)...)
	conn := bustest.Fixture(client.Conn)
	logs := &lockedWriter{}
	known, err := OpenKnownSessions(t.Context(), conn, append(givenUpKnownOptions(t),
		WithKnownSessionReplicas(1),
		WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		withKnownSessionRetry(first, longest),
	)...)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	cacheReady(t, known)
	if !known.Opened() {
		t.Fatal("the store does not report its bucket open before the grant is taken away")
	}
	return known, conn, grant, logs.String
}
