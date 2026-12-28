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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func chunkSubjects(t *testing.T, conn *nats.Conn) int {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo("KV_"+bus.KnownSessionBucket, &nats.StreamInfoRequest{SubjectsFilter: "$KV." + bus.KnownSessionBucket + "." + kvchunk.Prefix + ">"})
	if err != nil {
		t.Fatalf("read the known-session stream's chunk subjects: %v", err)
	}
	return len(info.State.Subjects)
}

func TestTheKnownSessionStoresMarkerPassRunsOnItsTimerClock(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	row, _ := rig.known.cached("ses_known_marked")
	chunks := row.stored().Chunks
	if chunks == 0 {
		t.Fatal("the record is not chunked, so its rewrite leaves no chunk markers")
	}
	if subjects := chunkSubjects(t, rig.conn); subjects != chunks+rig.before {
		t.Fatalf("before the timer clock moves the bucket holds %d chunk subjects, want %d live chunks and %d due markers", subjects, chunks, rig.before)
	}
	rig.known.mu.RLock()
	markers := rig.known.markers.Due(rig.clock.Now())
	rig.known.mu.RUnlock()
	rig.timers.AwaitArmedAt(t, fmt.Sprintf("the background marker tick for the unpurged markers %v", markers), rig.timers.Now().Add(kvchunk.MarkerGrace))
	rig.timers.Advance(kvchunk.MarkerGrace)
	testwait.Until(t, "a background marker pass to purge every due marker", func() (string, bool) {
		rig.timers.AwaitArmedAt(t, "the next marker tick, which the pass arms as it ends,", rig.timers.Now().Add(kvchunk.MarkerGrace))
		subjects := chunkSubjects(t, rig.conn)
		rig.known.mu.RLock()
		unpurged := rig.known.markers.Due(rig.clock.Now())
		rig.known.mu.RUnlock()
		read := fmt.Sprintf("%d chunk subjects, unpurged markers %v", subjects, unpurged)
		if subjects == chunks && len(unpurged) == 0 {
			return read, true
		}
		if !rig.known.markerPurgeFailed.Swap(false) {
			t.Fatalf("a marker pass that ended without an error left %s, want %d live chunks and no due marker", read, chunks)
		}
		rig.timers.Advance(kvchunk.MarkerGrace)
		return read, false
	})
	requireKnownTopics(t, "the store after its background marker pass", rig.known, "ses_known_marked", kvchunktest.Topics("second", 400))
}

type markerRig struct {
	srv    *testnats.Server
	conn   *nats.Conn
	known  *KnownSessions
	clock  *knownClock
	timers *clocktest.Fake
	logs   *logtest.Buffer
	before int
}

func newMarkerRig(t *testing.T, deny ...string) markerRig {
	t.Helper()
	seed, public := testnats.User(t)
	quoted := make([]string, len(deny))
	for i, subject := range deny {
		quoted[i] = fmt.Sprintf("%q", subject)
	}
	config := fmt.Sprintf("trace: true\nmax_payload: %d\njetstream {}\nauthorization {\n  users = [ { nkey: %q, permissions: "+
		"{ publish: { allow: [\">\"], deny: [%s] }, subscribe: { allow: [\">\"] } } } ]\n}\n",
		kvchunktest.MaxPayload, public, strings.Join(quoted, ", "))
	srv, uri := testnats.StartConfig(t, config, []string{"-DV", "-js"}, false)
	conn := bustest.Fixture(bustest.HeldClient(t, uri, bus.WithEnvironment(testnats.SeedOnly(seed))).Connection())
	clock := &knownClock{at: time.Now()}
	timers := clocktest.New(clock.Now())
	logs := &logtest.Buffer{}
	known, err := OpenKnownSessions(testwait.Context(t), conn, WithKnownSessionReplicas(1), WithKnownSessionClock(clock.Now),
		WithKnownSessionTimers(timers), WithKnownSessionLogger(slog.New(slog.NewTextHandler(logs, nil))),
		WithKnownSessionOpenWait(testwait.UntilGiveUp(t)), WithKnownSessionServeWait(testwait.UntilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	requireKnownBucket(t, known, logs)
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("the known-session cache did not become ready: %v", err)
	}
	replaced := 0
	for _, label := range []string{"first", "second"} {
		if err := register(t, known, KnownSession{SessionID: "ses_known_marked", Topics: kvchunktest.Topics(label, 400)}); err != nil {
			t.Fatalf("record the %s record: %v", label, err)
		}
		if label == "first" {
			row, _ := known.cached("ses_known_marked")
			replaced = row.stored().Chunks
		}
	}
	if replaced == 0 {
		t.Fatal("the first record was stored with no chunk, so its rewrite replaced none")
	}
	rig := markerRig{srv: srv, conn: conn, known: known, clock: clock, timers: timers, logs: logs, before: replaced}
	testwait.Until(t, "the watcher to deliver the markers of every replaced chunk", func() (int, bool) {
		known.mu.RLock()
		defer known.mu.RUnlock()
		due := len(known.markers.Due(clock.Now()))
		return due, due == replaced
	})
	clock.set(clock.Now().Add(kvchunk.MarkerGrace - time.Second))
	if purged, err := known.purgeChunkMarkers(testwait.Context(t)); err != nil || purged != 0 {
		t.Fatalf("a pass inside the grace purged %d markers (%v), want none", purged, err)
	}
	clock.set(clock.Now().Add(2 * time.Second))
	return rig
}

func (r markerRig) traceThrough(t *testing.T) []string {
	t.Helper()
	sentinel := fmt.Sprintf("trace.sentinel.%d", time.Now().UnixNano())
	if err := r.conn.Publish(sentinel, nil); err != nil {
		t.Fatalf("publish the trace sentinel: %v", err)
	}
	if err := r.conn.FlushTimeout(untilGiveUp(t)); err != nil {
		t.Fatalf("flush the trace sentinel: %v", err)
	}
	var log string
	testwait.Until(t, "the sentinel's trace line", func() (bool, bool) {
		log = r.srv.Log()
		traced := strings.Contains(log, "[PUB "+sentinel+" ")
		return traced, traced
	})
	return strings.Split(log, "\n")
}

func tracedPurgeSubjects(trace []string) []string {
	var subjects []string
	for _, line := range trace {
		_, rest, ok := strings.Cut(line, "<<- [PUB ")
		if !ok {
			_, rest, ok = strings.Cut(line, "<<- [HPUB ")
		}
		if subject, _, _ := strings.Cut(rest, " "); ok && strings.Contains(subject, ".API.STREAM.PURGE.") {
			subjects = append(subjects, subject)
		}
	}
	return subjects
}

// If this test fails because it is brittle, delete it.
func TestTheChunkMarkerPassSendsTheKnownSessionPurgeItsGrantMustAllow(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	purgeSubject := "$JS.API.STREAM.PURGE.KV_" + bus.KnownSessionBucket
	purged, err := rig.known.purgeChunkMarkers(testwait.Context(t))
	if err != nil || purged != rig.before {
		t.Fatalf("a pass under a grant that allows the purge purged %d markers (%v), want the %d due", purged, err, rig.before)
	}
	purges := tracedPurgeSubjects(rig.traceThrough(t))
	t.Logf("purges the server traced: %v", purges)
	if len(purges) != purged {
		t.Fatalf("the server traced %d purges for %d markers purged", len(purges), purged)
	}
	for _, subject := range purges {
		if subject != purgeSubject {
			t.Fatalf("the pass published to another purge subject, %s, besides %s", subject, purgeSubject)
		}
	}
	row, _ := rig.known.cached("ses_known_marked")
	if subjects := chunkSubjects(t, rig.conn); subjects != row.stored().Chunks {
		t.Fatalf("after the pass the bucket holds %d chunk subjects, want the record's live chunks alone", subjects)
	}
}

type purgeAnswer struct {
	purged int
	err    error
}

// If this test fails because it is brittle, delete it.
func TestAChunkMarkerPassTheGrantRefusesPurgesNothingWarnsOnceAndTheStoreServes(t *testing.T) {
	t.Parallel()
	purgeSubject := "$JS.API.STREAM.PURGE.KV_" + bus.KnownSessionBucket
	rig := newMarkerRig(t, purgeSubject)
	subjects := chunkSubjects(t, rig.conn)
	refusals := func() int {
		return strings.Count(rig.srv.Log(), "Permissions Violation for Publish to \""+purgeSubject)
	}
	for pass := range 2 {
		before := refusals()
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answered := make(chan purgeAnswer, 1)
		go func() {
			purged, err := rig.known.purgeChunkMarkers(ctx)
			answered <- purgeAnswer{purged: purged, err: err}
		}()
		var answer purgeAnswer
		got := false
		testwait.Until(t, fmt.Sprintf("pass %d's purge refused in the server's log, or the pass's own answer", pass), func() (int, bool) {
			select {
			case answer = <-answered:
				got = true
				return refusals() - before, true
			default:
			}
			seen := refusals() - before
			return seen, seen > 0
		})
		cancel()
		if !got {
			answer = testwait.Receive(t, fmt.Sprintf("pass %d's answer once its context was cancelled", pass), answered)
		}
		if answer.err == nil || answer.purged != 0 {
			t.Fatalf("pass %d under a grant that denies the purge purged %d markers (%v), want none and the error", pass, answer.purged, answer.err)
		}
		t.Logf("pass %d: %v", pass, answer.err)
	}
	rig.known.mu.RLock()
	kept := len(rig.known.markers.Due(rig.clock.Now()))
	rig.known.mu.RUnlock()
	if kept != rig.before {
		t.Fatalf("after two refused passes the store keeps %d markers, want the %d due for the next pass", kept, rig.before)
	}
	if after := chunkSubjects(t, rig.conn); after != subjects {
		t.Fatalf("a refused pass changed the bucket's chunk subjects from %d to %d", subjects, after)
	}
	if warnings := strings.Count(rig.logs.String(), "could not purge the markers of its replaced chunks"); warnings != 1 {
		t.Fatalf("two refused passes logged %d warnings, want one:\n%s", warnings, rig.logs.String())
	}
	var violations int
	for _, line := range rig.traceThrough(t) {
		if strings.Contains(line, "Permissions Violation for Publish to") {
			violations++
			if !strings.Contains(line, purgeSubject) {
				t.Fatalf("the grant refused another subject too: %s", strings.TrimSpace(line))
			}
		}
	}
	if violations == 0 {
		t.Fatal("the server logged no permissions violation; the grant did not refuse the purge")
	}
	requireKnownTopics(t, "the store after a refused pass", rig.known, "ses_known_marked", kvchunktest.Topics("second", 400))
}

func TestTheChunkMarkerPassLeavesARecordsOwnMarker(t *testing.T) {
	t.Parallel()
	rig := newMarkerRig(t)
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if err := register(t, rig.known, KnownSession{SessionID: "ses_known_deleted", Topics: []string{"notifications.team.deleted"}}); err != nil {
		t.Fatalf("record the session to delete: %v", err)
	}
	if err := kv.Delete("ses_known_deleted"); err != nil {
		t.Fatalf("delete the record: %v", err)
	}
	testwait.Until(t, "the store to drop the deleted record", func() (bool, bool) {
		_, ok := rig.known.Get("ses_known_deleted")
		return ok, !ok
	})
	rig.clock.set(rig.clock.Now().Add(kvchunk.MarkerGrace + time.Second))
	if _, err := rig.known.purgeChunkMarkers(testwait.Context(t)); err != nil {
		t.Fatalf("the pass: %v", err)
	}
	info, err := js.StreamInfo("KV_"+bus.KnownSessionBucket, &nats.StreamInfoRequest{SubjectsFilter: "$KV." + bus.KnownSessionBucket + ".ses_known_deleted"})
	if err != nil {
		t.Fatalf("read the deleted record's subject: %v", err)
	}
	if len(info.State.Subjects) != 1 {
		t.Fatalf("after the pass the deleted record's key holds %d subjects, want its one marker", len(info.State.Subjects))
	}
	if fresh := openKnownOn(t, rig.conn, stillNow()); fresh != nil {
		if _, ok := fresh.Get("ses_known_deleted"); ok {
			t.Fatal("a store opened after the pass answers a record for the deleted session")
		}
	}
}

func openKnownOn(t *testing.T, conn *nats.Conn, now func() time.Time, extra ...KnownSessionsOption) *KnownSessions {
	t.Helper()
	options := append(append(givenUpKnownOptions(t), WithKnownSessionReplicas(1), WithKnownSessionClock(now)), extra...)
	known, err := OpenKnownSessions(testwait.Context(t), conn, options...)
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	cacheReady(t, "the known-session store's first servable read", known)
	return known
}

func requireKnownBucket(t *testing.T, known *KnownSessions, logs *logtest.Buffer) {
	t.Helper()
	if known.watch() != nil {
		return
	}
	warned := strings.TrimSpace(logs.Lines("the known-session bucket is not open"))
	if warned == "" {
		t.Fatalf("the store's open did not open its bucket, and logged no line saying the bucket is not open; the store's log:\n%s", logs.String())
	}
	t.Fatalf("the store's open did not open its bucket: %s", warned)
}

func rawKnown(t *testing.T, conn *nats.Conn) nats.KeyValue {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	return kv
}

func useKnownKV(t *testing.T, known *KnownSessions, kv nats.KeyValue) {
	t.Helper()
	base := known.watch()
	base.Stop()
	known.startWatch(bus.NewKeyValue(kv, watchHandleFor(kv, base.KV().WatchHandle()), base.KV().Streams()))
	if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the rebuilt watcher: %v", err)
	}
}

func requireKnownTopics(t *testing.T, what string, known *KnownSessions, sessionID string, want []string) {
	t.Helper()
	record, ok := known.Get(sessionID)
	if !ok {
		t.Fatalf("%s answers no record for %s", what, sessionID)
	}
	if !slices.Equal(record.Topics, want) {
		t.Fatalf("%s answers %s's record with %d topics, want the %d written", what, sessionID, len(record.Topics), len(want))
	}
}

func TestAKnownSessionRecordPastTheMaxPayloadIsStoredInChunksAndAnsweredWhole(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	topics := kvchunktest.Topics("wide", 600)

	if err := register(t, known, KnownSession{SessionID: "ses_known_wide", Title: "wide", Topics: topics}); err != nil {
		t.Fatalf("record a known session of %d topics past the max payload: %v", len(topics), err)
	}
	requireKnownTopics(t, "the writer's store", known, "ses_known_wide", topics)
	other := openKnownOn(t, conn, stillNow())
	requireKnownTopics(t, "another listener's store", other, "ses_known_wide", topics)
	if got := matchedIDs(other, topics[len(topics)-1]); !slices.Equal(got, []string{"ses_known_wide"}) {
		t.Fatalf("another listener's store matches %v for the record's last topic, want ses_known_wide alone", got)
	}

	kv := rawKnown(t, conn)
	head, err := kv.Get("ses_known_wide")
	if err != nil {
		t.Fatalf("read the session's key: %v", err)
	}
	if !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("the session's key holds %.60q, want a manifest", head.Value())
	}
	chunks := kvchunktest.LiveChunkKeys(t, kv)
	if len(chunks) < 3 {
		t.Fatalf("the bucket holds %d chunks, want the record in 3 or more", len(chunks))
	}
	for _, key := range chunks {
		chunk, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read chunk %s: %v", key, err)
		}
		if len(chunk.Value()) > kvchunktest.MaxPayload {
			t.Fatalf("chunk %s holds %d bytes, past the server's max payload of %d", key, len(chunk.Value()), kvchunktest.MaxPayload)
		}
	}
}

func TestAKnownSessionRecordUnderTheMaxPayloadIsStoredWholeAsBefore(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	topics := kvchunktest.Topics("narrow", 10)
	if err := register(t, known, KnownSession{SessionID: "ses_known_narrow", Topics: topics}); err != nil {
		t.Fatalf("record a known session of %d topics: %v", len(topics), err)
	}
	kv := rawKnown(t, conn)
	head, err := kv.Get("ses_known_narrow")
	if err != nil {
		t.Fatalf("read the session's key: %v", err)
	}
	var stored KnownSession
	if err := json.Unmarshal(head.Value(), &stored); err != nil || !slices.Equal(stored.Topics, topics) {
		t.Fatalf("the session's key holds %.60q (%v), want the record whole as JSON", head.Value(), err)
	}
	if chunks := kvchunktest.LiveChunkKeys(t, kv); len(chunks) != 0 {
		t.Fatalf("the bucket holds chunks %v for a record that fits one message", chunks)
	}
}

func TestAKnownSessionRewriteThatShrinksOrGrowsLeavesNoStaleChunk(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	kv := rawKnown(t, conn)
	wide, narrow := kvchunktest.Topics("wide", 400), kvchunktest.Topics("narrow", 10)

	if err := register(t, known, KnownSession{SessionID: "ses_known_shrink", Topics: wide}); err != nil {
		t.Fatalf("record the chunked record: %v", err)
	}
	if len(kvchunktest.LiveChunkKeys(t, kv)) == 0 {
		t.Fatal("the record past the max payload was stored with no chunk")
	}
	if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: "ses_known_shrink", Topics: narrow}); err != nil {
		t.Fatalf("shrink the record: %v", err)
	}
	if chunks := kvchunktest.LiveChunkKeys(t, kv); len(chunks) != 0 {
		t.Fatalf("after the record shrank to one message the bucket still holds chunks %v", chunks)
	}
	requireKnownTopics(t, "the store after the shrink", known, "ses_known_shrink", narrow)

	if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: "ses_known_shrink", Topics: wide}); err != nil {
		t.Fatalf("grow the record again: %v", err)
	}
	grown := kvchunktest.LiveChunkKeys(t, kv)
	more := kvchunktest.Topics("more", 500)
	if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: "ses_known_shrink", Topics: more}); err != nil {
		t.Fatalf("grow the record further: %v", err)
	}
	further := kvchunktest.LiveChunkKeys(t, kv)
	for _, key := range grown {
		if slices.Contains(further, key) {
			t.Fatalf("after the record grew again the bucket still holds %s, a chunk of the record it replaced", key)
		}
	}
	if generations := kvchunktest.Generations(further); len(generations) != 1 {
		t.Fatalf("the bucket holds chunks of %d records %v, want the one stored", len(generations), generations)
	}
	requireKnownTopics(t, "the store after the growth", known, "ses_known_shrink", more)
}

type knownClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *knownClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *knownClock) set(at time.Time) {
	c.mu.Lock()
	c.at = at
	c.mu.Unlock()
}

func stillNow() func() time.Time {
	return (&knownClock{at: time.Now()}).Now
}

func TestAKnownSessionWriteStoppedAtAnyStepLeavesTheOldRecordAndItsChunksCollected(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &knownClock{at: time.Now()}
	known := openKnownOn(t, conn, clock.Now)
	other := openKnownOn(t, conn, stillNow())
	kv := rawKnown(t, conn)
	legacy := known.watch().KV().Legacy()
	old := kvchunktest.Topics("old", 400)
	if err := register(t, known, KnownSession{SessionID: "ses_known_crashed", Topics: old}); err != nil {
		t.Fatalf("record the old record: %v", err)
	}
	served := kvchunktest.LiveChunkKeys(t, kv)

	for _, stopped := range []struct {
		step, label string
		kv          nats.KeyValue
	}{
		{"between two chunks", "chunks", &kvchunktest.ChunkFailing{KeyValue: legacy, FailAt: 2}},
		{"between its chunks and its manifest", "manifest", &kvchunktest.HeadFailing{KeyValue: legacy, Key: "ses_known_crashed"}},
		{"after its chunks took past the write's bound", "bound", &kvchunktest.ChunkFailing{KeyValue: legacy, Before: func() {
			clock.set(clock.Now().Add(kvchunk.WriteBound))
		}}},
	} {
		useKnownKV(t, known, stopped.kv)
		err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: "ses_known_crashed", Topics: kvchunktest.Topics(stopped.label, 300)})
		if err == nil {
			t.Fatalf("a write stopped %s answered success", stopped.step)
		}
		t.Logf("a write stopped %s answered: %v", stopped.step, err)
		clock.set(time.Now())
		requireKnownTopics(t, "the store after a write stopped "+stopped.step, known, "ses_known_crashed", old)
		testwait.Until(t, "another listener's store to answer the old record", func() (int, bool) {
			record, ok := other.Get("ses_known_crashed")
			return len(record.Topics), ok && slices.Equal(record.Topics, old)
		})
	}
	useKnownKV(t, known, legacy)
	orphans := slices.DeleteFunc(kvchunktest.LiveChunkKeys(t, kv), func(key string) bool { return slices.Contains(served, key) })
	if len(orphans) == 0 {
		t.Fatal("the stopped writes left no chunk behind, want the chunks of the write whose manifest failed")
	}

	if collected, err := known.collectChunks(testwait.Context(t)); err != nil || collected != 0 {
		t.Fatalf("a collection inside the grace collected %d chunks (%v), want none", collected, err)
	}
	clock.set(time.Now().Add(kvchunk.Grace + 10*time.Minute))
	known.Disconnected()
	if collected, err := known.collectChunks(testwait.Context(t)); err != nil || collected != 0 {
		t.Fatalf("a collection while the cache does not follow its bucket collected %d chunks (%v), want none", collected, err)
	}
	if err := known.Rewatch(testwait.Context(t), conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	testwait.Until(t, "the store's cache to follow its bucket again", func() (bool, bool) {
		following := known.watch().Following()
		return following, following
	})
	collected, err := known.collectChunks(testwait.Context(t))
	if err != nil {
		t.Fatalf("collect the chunks past the grace: %v", err)
	}
	if collected != len(orphans) {
		t.Fatalf("the collection past the grace collected %d chunks, want the %d no record names", collected, len(orphans))
	}
	if after := kvchunktest.LiveChunkKeys(t, kv); !slices.Equal(after, served) {
		t.Fatalf("after the collection the bucket holds chunks %v, want the served record's %v", after, served)
	}
	clock.set(time.Now())
	requireKnownTopics(t, "the store after the collection", known, "ses_known_crashed", old)
}

// If this test fails because it is brittle, delete it.
func TestAKnownSessionChunkCollectionBehindTheBucketSkipsAndWarns(t *testing.T) {
	t.Parallel()
	const id = "ses_known_chunk_stalled"
	ctx := testwait.Context(t)
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &knownClock{at: time.Now()}
	logs := &logtest.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	known := newKnownSessions(conn, knownSessionsOpts{now: clock.Now, log: log})
	opening, err := knownJetStream(conn, untilGiveUp(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := openKnownBucket(ctx, conn, 1, opening, untilGiveUp(t))
	if err != nil {
		t.Fatal(err)
	}
	cache := &holdingCache{Cache: knownCache{known}}
	gate := cache.holdApply(t, id)
	known.watcher = kvwatch.New("known session store", kv, cache, kvwatch.WithLogger(log), kvwatch.WithRequestWait(kv.DefaultWait()))
	known.chunkBarrierWait = 20 * time.Millisecond
	t.Cleanup(known.StopWatch)
	defer gate.open()
	known.watcher.Start()
	cacheReady(t, "the known-session store's first servable read", known)

	record, err := json.Marshal(KnownSession{
		SessionID: id, Topics: kvchunktest.Topics("stalled", 400), LastSeen: clock.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var manifest []byte
	written, err := kvchunk.Write(ctx, kv, id, record, nil, kvchunk.Layout{}, func(_ context.Context, _ bus.KeyValue, head []byte) (uint64, error) {
		manifest = head
		return 0, nil
	}, clock.Now, log, knownRecord, nil)
	if err != nil || !written.Layout.Chunked() {
		t.Fatalf("stage a chunked record: %v, %v", written, err)
	}
	testwait.Until(t, "the copy to take the unnamed chunks", func() (error, bool) {
		known.mu.RLock()
		defer known.mu.RUnlock()
		_, _, err := known.chunks.Join(manifest)
		return err, err == nil
	})
	beforeManifest, err := kv.ReadStreamState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	headSeq, err := kv.Put(id, manifest)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the manifest to reach Apply", gate.reached)
	if !known.watch().Following() {
		t.Fatal("the stalled copy no longer reports Following")
	}
	clock.set(clock.Now().Add(kvchunk.Grace + time.Second))
	collected, err := known.collectChunks(ctx)
	if err != nil {
		t.Fatalf("collect chunks: %v", err)
	}
	if live := kvchunktest.LiveChunkKeys(t, kv.Legacy()); !slices.Equal(live, written.Layout.Keys()) {
		t.Fatalf("collection deleted chunks the manifest still names: collected %d, live %v, want %v",
			collected, live, written.Layout.Keys())
	}
	if collected != 0 {
		t.Fatalf("collected %d chunks, want none", collected)
	}
	warning := fmt.Sprintf("level=WARN msg=%q store=%q applied_seq=%d last_seq=%d",
		"known session store skipped chunk collection: its cache is behind its bucket",
		"known session store", beforeManifest.LastSeq, headSeq)
	if got := logs.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, warning+"\n") {
		t.Fatalf("log = %s, want one warning with %s", got, warning)
	}
}

func TestAChunkedKnownSessionRecordWithAMissingChunkIsNoRecordNotAPartialOne(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	if err := register(t, known, KnownSession{SessionID: "ses_known_damaged", Topics: kvchunktest.Topics("damaged", 400)}); err != nil {
		t.Fatalf("record the record: %v", err)
	}
	kv := rawKnown(t, conn)
	chunks := kvchunktest.LiveChunkKeys(t, kv)
	if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
		t.Fatalf("delete a chunk: %v", err)
	}
	fresh := openKnownOn(t, conn, stillNow())
	if record, ok := fresh.Get("ses_known_damaged"); ok {
		t.Fatalf("a store that read the bucket afresh answered a record of %d topics for a record missing a chunk", len(record.Topics))
	}
}

var forgedKnownManifest = `{"chunked":{"generation":"AAAAAAAAAAAAAAAAAAAAAAAAAA","chunks":4611686018427387904,"bytes":10,"sha256":"` + strings.Repeat("0", 64) + `"}}`

func TestAForgedKnownSessionManifestIsNoRecordAndTheNextWriteReplacesIt(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	forged := forgedKnownManifest
	if !json.Valid([]byte(forged)) {
		t.Fatalf("the forged manifest %s is not valid JSON, so the case would not reach its chunk count", forged)
	}
	known := openKnownOn(t, conn, stillNow())
	if _, err := rawKnown(t, conn).Put("ses_known_forged", []byte(forged)); err != nil {
		t.Fatalf("store the forged manifest: %v", err)
	}
	fresh := openKnownOn(t, conn, stillNow())
	if record, ok := fresh.Get("ses_known_forged"); ok {
		t.Fatalf("a store that read the bucket afresh answered a record of %d topics for a forged manifest", len(record.Topics))
	}
	topics := kvchunktest.Topics("replacing", 10)
	if err := register(t, known, KnownSession{SessionID: "ses_known_forged", Topics: topics}); err != nil {
		t.Fatalf("the write over the forged manifest: %v", err)
	}
	testwait.Until(t, "a store that read the bucket afresh to answer the record that replaced it", func() (int, bool) {
		record, ok := fresh.Get("ses_known_forged")
		return len(record.Topics), ok && slices.Equal(record.Topics, topics)
	})
}

func TestAnInterestChangeReplacesARecordItCannotReadWholeWithTheHeadsOwnFields(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_interest_damaged"
	topics := append(kvchunktest.Topics("damaged", 400), "notifications.team.left")
	seed := func(t *testing.T, known *KnownSessions) {
		t.Helper()
		if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: sessionID, Title: "the damaged record's", Capabilities: []string{"aside"}, Topics: topics}); err != nil {
			t.Fatalf("record the record: %v", err)
		}
	}
	for _, row := range []struct {
		name   string
		forged bool
		store  func(t *testing.T, conn *nats.Conn, known *KnownSessions)
	}{
		{"a forged manifest", true, func(t *testing.T, conn *nats.Conn, _ *KnownSessions) {
			if _, err := rawKnown(t, conn).Put(sessionID, []byte(forgedKnownManifest)); err != nil {
				t.Fatalf("store the forged manifest: %v", err)
			}
		}},
		{"a chunked record missing a chunk", false, func(t *testing.T, conn *nats.Conn, known *KnownSessions) {
			seed(t, known)
			kv := rawKnown(t, conn)
			chunks := kvchunktest.LiveChunkKeys(t, kv)
			if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
				t.Fatalf("delete a chunk: %v", err)
			}
		}},
		{"control: a chunked record whole", false, func(t *testing.T, _ *nats.Conn, known *KnownSessions) {
			seed(t, known)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			row.store(t, conn, known)
			left := topics[:len(topics)-1]
			if err := known.ReconcileTopicsWithin(testwait.Context(t), sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return left, true, nil }, nil); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			record, found := openKnownOn(t, conn, stillNow()).Get(sessionID)
			if row.forged {
				if found && len(record.Topics) > 0 {
					t.Errorf("after an interest change over a forged manifest a store that read the bucket afresh answers a record of %d topics; want none, since the manifest shows no registration's", len(record.Topics))
				}
				return
			}
			if !found || record.Title != "the damaged record's" || !slices.Equal(record.Topics, left) {
				t.Errorf("after an interest change a store that read the bucket afresh answers a record titled %q with %d topics (found %t); want the head's own %q with the %d the change left",
					record.Title, len(record.Topics), found, "the damaged record's", len(left))
			}
		})
	}
}

func TestAnInterestChangeOverACachedRecordMissingAChunkEndsItsCountOnTheStoreThatCachedIt(t *testing.T) {
	t.Parallel()
	const sessionID, after = "ses_known_cached_damaged", "ses_known_cached_after"
	const removed = "notifications.team.removed"
	left := kvchunktest.Topics("cached", 400)
	topics := append(slices.Clone(left), removed)
	for _, row := range []struct {
		name    string
		damaged bool
	}{
		{"a chunk of the cached record deleted", true},
		{"control: the cached record whole", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			kv := rawKnown(t, conn)
			if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: sessionID, Topics: topics}); err != nil {
				t.Fatalf("record the record: %v", err)
			}
			requireKnownTopics(t, "the store that wrote the record", known, sessionID, topics)
			if row.damaged {
				chunks := kvchunktest.LiveChunkKeys(t, kv)
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			if err := known.ReconcileTopicsWithin(testwait.Context(t), sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return left, true, nil }, nil); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			if _, err := kv.Put(after, []byte(fmt.Sprintf(`{"session_id":%q,"last_seen":%d}`, after, stillNow()().UnixMilli()))); err != nil {
				t.Fatalf("write a record after the interest change: %v", err)
			}
			testwait.Until(t, "the store to read the record written after the interest change", func() (bool, bool) {
				_, ok := known.Get(after)
				return ok, ok
			})
			if slices.Contains(matchedIDs(known, removed), sessionID) {
				t.Errorf("after the interest change took %s off, the store that cached the record still counts it for that topic", removed)
			}
			if !slices.Contains(matchedIDs(known, left[len(left)-1]), sessionID) {
				t.Errorf("after the interest change the store that cached the record does not count it for %s, a topic the change left", left[len(left)-1])
			}
			requireKnownTopics(t, "the store that cached the record", known, sessionID, left)
		})
	}
}

func TestAnInterestChangeOverADamagedRecordKeepsItsRegistrationKeyAndPrincipalAndRecordsNoScopeFromTheEntry(t *testing.T) {
	t.Parallel()
	const (
		sessionID          = "ses_known_damaged_keyed"
		principal, another = "person:ada@example.com", "person:grace@example.com"
		key, hash          = "the-registrations-key", "the-registrations-proof-hash"
	)
	errContinuity := errors.New("changing the registration principal requires its current key or proof")
	topics := kvchunktest.Topics("keyed", 400)
	left := topics[:len(topics)-1]
	for _, row := range []struct {
		name    string
		damaged bool
	}{
		{"a chunked record missing a chunk", true},
		{"control: the chunked record whole", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			ctx := testwait.Context(t)
			if err := register(t, known, KnownSession{SessionID: sessionID, Title: "the PRIV registration's", Capabilities: []string{"priv-cap"}, Topics: topics, Principal: principal,
				KeyThumbprint: key, ProofHash: hash, Scope: NewKnownScope(principal, []string{"PRIV"})}); err != nil {
				t.Fatalf("record the registration: %v", err)
			}
			if row.damaged {
				kv := rawKnown(t, conn)
				chunks := kvchunktest.LiveChunkKeys(t, kv)
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			if err := known.ReconcileTopicsWithin(ctx, sessionID, SessionEntry{}, false, func(context.Context) ([]string, bool, error) { return left, true, nil }, nil); err != nil {
				t.Fatalf("record the interest change: %v", err)
			}
			t.Run("another key with no proof gets the stored key and hash and no proof", func(t *testing.T) {
				admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
				if err != nil {
					t.Fatalf("admit the next registration as %s: %v", principal, err)
				}
				if gotKey, gotHash, issued, _ := admission.RegistrationKey("another-key", "", false); issued || gotKey != key || gotHash != hash {
					t.Errorf("a registration presenting another key and no proof gets key %q, hash %q and a fresh proof %t; want the stored %q and %q and no proof", gotKey, gotHash, issued, key, hash)
				}
			})
			t.Run("another principal presenting another key and no proof is refused before the clear", func(t *testing.T) {
				_, err := known.AdmitRegistration(ctx, sessionID, another, nil, func(held Admission) error {
					if stored, _, allowed, _ := held.RegistrationKey("another-key", "", false); stored != "" && !allowed {
						return errContinuity
					}
					return nil
				})
				if !errors.Is(err, errContinuity) {
					t.Errorf("the admission as %s answered %v; want it refused before the clear, %v", another, err, errContinuity)
				}
				if record, found, err := known.Read(ctx, sessionID); err != nil || !found || record.Principal != principal || !record.PrincipalRecorded {
					t.Errorf("the leader's record names %q, recorded %t (found %t, %v); want %s recorded", record.Principal, record.PrincipalRecorded, found, err, principal)
				}
			})
			if !row.damaged {
				return
			}
			t.Run("the record keeps the head's own scope, title and capabilities, so a token without PRIV is shown nothing of it", func(t *testing.T) {
				record, found, err := known.Read(ctx, sessionID)
				if err != nil || !found {
					t.Fatalf("Read after the interest change = %t, %v; want the record", found, err)
				}
				if !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), []string{"PRIV"}) {
					t.Errorf("the record written over the damaged PRIV one holds the scope %v, recorded %t under %s; want the head's [PRIV], recorded", record.ScopeProjects(), record.ScopeRecorded(), principal)
				}
				if record.Title != "the PRIV registration's" || !slices.Equal(record.Capabilities, []string{"priv-cap"}) {
					t.Errorf("the record written over the damaged one is titled %q with %v; want the head's own", record.Title, record.Capabilities)
				}
				if extra := slices.DeleteFunc(slices.Clone(record.Topics), func(topic string) bool { return slices.Contains(topics, topic) }); len(extra) > 0 {
					t.Errorf("the record holds %v, which the head did not; want no topic the head lacked", extra)
				}
			})
		})
	}
}

func TestAKnownSessionWriteOverACopiedManifestLeavesTheOwnersChunks(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	kv := rawKnown(t, conn)
	topics := kvchunktest.Topics("owner", 400)
	if err := register(t, known, KnownSession{SessionID: "ses_known_owner", Topics: topics}); err != nil {
		t.Fatalf("record the owner: %v", err)
	}
	head, err := kv.Get("ses_known_owner")
	if err != nil {
		t.Fatalf("read the owner's manifest: %v", err)
	}
	chunks := kvchunktest.LiveChunkKeys(t, kv)
	if _, err := kv.Put("ses_known_copy", head.Value()); err != nil {
		t.Fatalf("store the copy: %v", err)
	}
	testwait.Until(t, "the store to hold the copy as a row", func() (bool, bool) {
		_, ok := known.cached("ses_known_copy")
		return ok, ok
	})
	if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: "ses_known_copy", Topics: []string{"notifications.team.copy"}}); err != nil {
		t.Fatalf("the write over the copy: %v", err)
	}
	if live := kvchunktest.LiveChunkKeys(t, kv); !slices.Equal(live, chunks) {
		t.Fatalf("after the write over the copy the bucket holds chunks %v, want the owner's %v", live, chunks)
	}
	requireKnownTopics(t, "a store that read the bucket afresh", openKnownOn(t, conn, stillNow()), "ses_known_owner", topics)

	if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: "ses_known_owner", Topics: kvchunktest.Topics("again", 400)}); err != nil {
		t.Fatalf("the owner's rewrite: %v", err)
	}
	for _, key := range kvchunktest.LiveChunkKeys(t, kv) {
		if slices.Contains(chunks, key) {
			t.Fatalf("after the owner's own rewrite the bucket still holds %s, a chunk of the record it replaced", key)
		}
	}
}

func TestAKnownSessionWriteFromACopyBehindTheBucketDeletesOnlyChunksNoHeadNames(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_behind"
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	other := openKnownOn(t, conn, stillNow())
	other.StopWatch()
	kv := rawKnown(t, conn)

	if err := register(t, known, KnownSession{SessionID: sessionID, Topics: kvchunktest.Topics("g0", 400)}); err != nil {
		t.Fatalf("record G0 from listener A: %v", err)
	}
	g0 := kvchunktest.HeadLayout(t, kv, sessionID)
	known.StopWatch()
	if err := seedRecord(testwait.Context(t), other, KnownSession{SessionID: sessionID, Topics: kvchunktest.Topics("g1", 400)}); err != nil {
		t.Fatalf("record G1 from listener B: %v", err)
	}
	g1 := kvchunktest.HeadLayout(t, kv, sessionID)
	if g1.Generation == g0.Generation {
		t.Fatalf("G1's head names G0's generation %s, want one of its own", g0.Generation)
	}
	if held, ok := known.cached(sessionID); !ok || held.stored().Generation != g0.Generation {
		t.Fatalf("once G1 landed listener A's copy holds generation %q (%v), want G0's %s: the row says nothing about a copy behind the bucket",
			held.stored().Generation, ok, g0.Generation)
	}

	topics := kvchunktest.Topics("g2", 400)
	if err := seedRecord(testwait.Context(t), known, KnownSession{SessionID: sessionID, Topics: topics}); err != nil {
		t.Fatalf("record G2 from listener A's copy behind the bucket: %v", err)
	}
	g2 := kvchunktest.HeadLayout(t, kv, sessionID)
	if g2.Generation == g0.Generation || g2.Generation == g1.Generation {
		t.Fatalf("after G2's write the head names generation %s, want one neither G0 (%s) nor G1 (%s) names", g2.Generation, g0.Generation, g1.Generation)
	}
	live := kvchunktest.LiveChunkKeys(t, kv)
	for _, key := range g2.Keys() {
		if !slices.Contains(live, key) {
			t.Fatalf("after G2's write the bucket holds no %s, a chunk its head names", key)
		}
	}
	requireKnownTopics(t, "a store that read the bucket afresh", openKnownOn(t, conn, stillNow()), sessionID, topics)
	for _, key := range g1.Keys() {
		if !slices.Contains(live, key) {
			t.Fatalf("after G2's write the bucket holds no %s, a chunk of G1, which listener A's copy never held: the write deleted the head's chunks, not its copy's", key)
		}
	}
	for _, key := range g0.Keys() {
		if slices.Contains(live, key) {
			t.Fatalf("after G2's write the bucket still holds %s, a chunk of G0, the record listener A's copy held", key)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEarlierBuildReadsAChunkedKnownSessionRecordAsTheSameSession(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	known := openKnownOn(t, conn, stillNow())
	registered := []string{"notifications.dispatch.issue.K-0.>"}
	for i := range 400 {
		registered = append(registered, fmt.Sprintf("notifications.dispatch.issue.K-0.t%04d-%s", i, strings.Repeat("x", 270)))
	}
	record := KnownSession{SessionID: "ses_known_overlap", Title: "overlap", Capabilities: []string{"steer"}, Topics: registered}
	if err := register(t, known, record); err != nil {
		t.Fatalf("record the session: %v", err)
	}
	head, err := rawKnown(t, conn).Get("ses_known_overlap")
	if err != nil {
		t.Fatalf("read the session's key: %v", err)
	}
	if !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("the session's key holds %.60q, want a manifest", head.Value())
	}
	var earlier KnownSession
	if err := json.Unmarshal(head.Value(), &earlier); err != nil {
		t.Fatalf("an earlier build's decode of the manifest: %v, want the session", err)
	}
	if earlier.SessionID != record.SessionID || earlier.Title != "overlap" || !slices.Equal(earlier.Capabilities, []string{"steer"}) || earlier.LastSeen == 0 {
		t.Fatalf("an earlier build reads the manifest as %+v, want ses_known_overlap titled overlap with its capability and last-seen time", earlier)
	}
	if want := []string{"notifications.dispatch.issue.K-0.>"}; !slices.Equal(earlier.Topics, want) {
		t.Fatalf("an earlier build reads the topics %v, want the covering %v", earlier.Topics, want)
	}
	requireKnownTopics(t, "this build's store", openKnownOn(t, conn, stillNow()), "ses_known_overlap", registered)
}
