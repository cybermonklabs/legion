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
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The consumer's barrier is held before delivery. Another listener then writes a chunked record,
// and only the barrier is released: the leader's answers must apply the chunks before the
// manifest, even though Unmarked names the record first. No later consumer delivery can repair it.
func TestAKnownSessionWrittenAfterTheReadBarrierIsHeldWholeFromTheLeader(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_leader_chunks"
	known, other, kv, logs := knownLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the known-session leader read")
	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	known.watchOptions = append(known.watchOptions, kvwatch.WithLogger(slog.New(logs)))
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, kv.Streams()))
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the read's stored barrier before its delivery", window.Barrier())

	topics := kvchunktest.Topics("leader", 600)
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: "written after the barrier", Topics: topics}); err != nil {
		t.Fatalf("record the session through the other listener: %v", err)
	}
	kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	if _, held := known.cached(sessionID); held {
		t.Fatal("the consumer delivered the post-barrier record while its deliveries were held")
	}
	window.PassBarrier()
	waitKnownLeaderRead(t, known, logs)

	record, held := known.Get(sessionID)
	if !held || record.Title != "written after the barrier" || !slices.Equal(record.Topics, topics) {
		t.Fatalf("the completed leader verification holds %s = (held %t, title %q, %d topics), want the whole post-barrier record with %d topics while consumer deliveries remain held", sessionID, held, record.Title, len(record.Topics), len(topics))
	}
	var matched []string
	known.MatchEach(topics[len(topics)-1], func(record KnownSession) { matched = append(matched, record.SessionID) })
	if !slices.Equal(matched, []string{sessionID}) {
		t.Fatalf("the completed leader verification matches %v for the last topic, want %s alone", matched, sessionID)
	}
}

// A filtered read lists the manifest, then its leader read is held on a real connection. Another
// listener replaces that chunk generation before the read reaches the server. The new chunks
// were written after the list and are outside the watch's filter; only dependency reads can bring
// them into the copy. Every consumer delivery after the barrier remains held.
func TestAKnownSessionReplacedAfterTheKeyListIsHeldWholeFromTheLeader(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_leader_replaced"
	known, other, kv, logs := knownLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the known-session replacement read")
	relay, leaderConn := knownLeaderRelay(t, kv)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	relay.HoldNext(release)

	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	known.watchOptions = append(known.watchOptions, kvwatch.WithLogger(slog.New(logs)), kvwatch.WithKeys(sessionID))
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, knownLeaderReadsOn{JetStream: kv.Streams(), conn: leaderConn}))
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the read's stored barrier before its delivery", window.Barrier())
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: "listed generation", Topics: kvchunktest.Topics("listed", 600)}); err != nil {
		t.Fatalf("record the generation the read will list: %v", err)
	}
	listed := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	window.PassBarrier()
	testwait.Until(t, "the manifest's leader read after the key list to reach the relay", func() (int, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "the held manifest's read")
		sent := relay.Sent()
		return sent, sent > 0
	})

	topics := kvchunktest.Topics("replacement", 600)
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: "replacement generation", Topics: topics}); err != nil {
		t.Fatalf("replace the manifest while its leader read is held: %v", err)
	}
	replacement := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	if replacement.Generation == listed.Generation {
		t.Fatal("the replacement kept the listed chunk generation")
	}
	if _, held := known.cached(sessionID); held {
		t.Fatal("the consumer delivered the record while its post-barrier deliveries were held")
	}
	let()
	waitKnownLeaderRead(t, known, logs)

	record, held := known.Get(sessionID)
	if !held || record.Title != "replacement generation" || !slices.Equal(record.Topics, topics) {
		t.Fatalf("the completed leader verification holds %s = (held %t, title %q, %d topics), want the whole replacement with %d topics whose chunks were written after the key list", sessionID, held, record.Title, len(record.Topics), len(topics))
	}
}

// The leader answers a manifest, and its chunks are deleted before the leader is asked for them:
// another listener rewrote the record in between, as a rewrite deletes the chunks it replaced. The
// first chunk read is held on a real connection while the rewrite lands. The missing chunk makes
// the read ask for the manifest again, which now names the rewrite's chunks, and those are read
// too. Every consumer delivery after the barrier stays held, so only the leader's reads fill the
// copy.
func TestAKnownSessionRewrittenBetweenItsManifestAndChunkReadsIsHeldWholeFromTheLeader(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_leader_moved"
	known, other, kv, logs := knownLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the rewritten known-session read")
	relay, leaderConn := knownLeaderRelay(t, kv)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	// The first leader read, the listed manifest's, passes, and the second, a chunk's, is held.
	relay.HoldNext(release)
	relay.PassThenDrop(1, 0)

	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	known.watchOptions = append(known.watchOptions, kvwatch.WithLogger(slog.New(logs)), kvwatch.WithKeys(sessionID))
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, knownLeaderReadsOn{JetStream: kv.Streams(), conn: leaderConn}))
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the read's stored barrier before its delivery", window.Barrier())
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: "first generation", Topics: kvchunktest.Topics("first", 600)}); err != nil {
		t.Fatalf("record the generation the leader answers first: %v", err)
	}
	first := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	window.PassBarrier()
	testwait.Until(t, "a chunk read after the manifest's to reach the relay, or the read to complete without one", func() (int, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "the held chunk's read")
		sent := relay.Sent()
		return sent, sent >= 2 || known.watch().Following()
	})

	topics := kvchunktest.Topics("rewrite", 600)
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: "rewritten generation", Topics: topics}); err != nil {
		t.Fatalf("rewrite the record while a chunk read is held: %v", err)
	}
	if slices.Contains(kvchunktest.Generations(kvchunktest.LiveChunkKeys(t, kv.Legacy())), first.Generation) {
		t.Fatal("the rewrite left the first generation's chunks in the bucket: the order this row forces did not hold")
	}
	let()
	waitKnownLeaderRead(t, known, logs)

	record, held := known.Get(sessionID)
	if !held || record.Title != "rewritten generation" || !slices.Equal(record.Topics, topics) {
		t.Fatalf("the completed leader verification holds %s = (held %t, title %q, %d topics), want the whole rewrite with %d topics, read in place of the manifest whose chunks it deleted", sessionID, held, record.Title, len(record.Topics), len(topics))
	}
}

// Each dependency attempt loses one chunk to a rewrite while that chunk's real leader read is
// held. The writer stops at the retry bound, leaving a valid, stable generation: one extra attempt
// would complete the read. Exhaustion must instead keep the old cached record, apply none of the
// new chunks, and report the failed read once the controlled clock passes the stale bound.
func TestAKnownSessionRewrittenUnderEveryDependencyAttemptFailsTheReadAndReportsReadErr(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_leader_retry_bound"
	known, other, kv, logs := knownLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the exhausted known-session read")
	relay, leaderConn := knownLeaderRelay(t, kv)
	holdNext := func() func() {
		release := make(chan struct{})
		var once sync.Once
		let := func() { once.Do(func() { close(release) }) }
		t.Cleanup(let)
		relay.HoldNext(release)
		return let
	}
	letChunk := holdNext()
	// Only the manifest is listed: a second initial key could steal the chunk's hold.
	relay.PassThenDrop(1, 0)

	var (
		clockMu sync.Mutex
		now     = time.Now()
		rereads atomic.Int32
	)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	old, err := json.Marshal(KnownSession{SessionID: sessionID, Title: "previous cached record", LastSeen: now.UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	// A record retained from an earlier read, absent from this read's empty scan.
	knownCache{known}.Apply(kvwatch.Entry{Key: sessionID, Value: old, Revision: 1, Created: now, Op: kvwatch.OpPut}, kvwatch.Read{})
	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	known.watchOptions = append(known.watchOptions,
		kvwatch.WithLogger(slog.New(logs)), kvwatch.WithKeys(sessionID),
		kvwatch.WithNow(clock), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithAfterFunc(func(d time.Duration, _ func()) kvwatch.Timer {
			if d == 5*time.Second {
				rereads.Add(1)
			}
			return heldTimer{}
		}))
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, knownLeaderReadsOn{JetStream: kv.Streams(), conn: leaderConn}))
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the read's stored barrier before its delivery", window.Barrier())

	topics := kvchunktest.Topics("retry_bound", 300)
	write := func(title string) kvchunk.Layout {
		t.Helper()
		if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: title, Topics: topics}); err != nil {
			t.Fatalf("write %q through the other listener: %v", title, err)
		}
		layout := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
		if layout.Chunks < 2 || layout.Chunks >= 16 {
			t.Fatalf("the record has %d chunks, want a small dependency batch of 2 to 15", layout.Chunks)
		}
		return layout
	}
	layout := write("first generation")
	window.PassBarrier()
	sends := 1 + layout.Chunks // The initial manifest, then its whole dependency batch.
	const rewrites = 5         // Independent of the implementation's attempt limit.
	for attempt := 1; attempt <= rewrites; attempt++ {
		testwait.Until(t, "the held chunk's whole dependency batch to be sent before rearming the relay", func() (int, bool) {
			kvwatchtest.RequireNoSettleFailure(t, logs, "the held dependency batch")
			sent := relay.Sent()
			return sent, sent >= sends
		})
		replacement := write(fmt.Sprintf("rewrite %d", attempt))
		if replacement.Generation == layout.Generation || slices.Contains(kvchunktest.Generations(kvchunktest.LiveChunkKeys(t, kv.Legacy())), layout.Generation) {
			t.Fatalf("rewrite %d did not replace generation %s and delete its chunks while a chunk read was held", attempt, layout.Generation)
		}
		// No late chunk request can steal this hold: the entire batch was sent above.
		letManifest := holdNext()
		letChunk()
		testwait.Until(t, "the replacement manifest's leader read to reach the relay", func() (int, bool) {
			kvwatchtest.RequireNoSettleFailure(t, logs, "the held replacement manifest")
			sent := relay.Sent()
			return sent, sent == 1
		})
		if attempt < rewrites {
			letChunk = holdNext()
		}
		letManifest()
		layout = replacement
		sends = layout.Chunks
	}
	// Every timer is held, including the re-read this failure arms. No later read can repair it.
	testwait.Until(t, "dependency verification to fail and arm its re-read, or incorrectly complete", func() (int32, bool) {
		armed := rereads.Load()
		return armed, armed > 0 || known.watch().Following()
	})
	if known.watch().Following() || known.Opened() {
		t.Fatalf("the read completed after %d manifest rewrites, want dependency verification to fail at its rewrite bound", rewrites)
	}
	if record, held := known.cached(sessionID); !held || record.Title != "previous cached record" || len(record.Topics) != 0 {
		t.Fatalf("the failed read holds %s = (held %t, title %q, %d topics), want the previous cached record unchanged", sessionID, held, record.Title, len(record.Topics))
	}
	known.mu.RLock()
	chunks := known.chunks.Fenced()
	known.mu.RUnlock()
	if chunks != 0 {
		t.Fatalf("the failed read applied %d chunk answers, want none of its partial dependency answers applied", chunks)
	}
	if err := known.ReadErr(); err != nil {
		t.Fatalf("ReadErr after dependency exhaustion = %v, want nil within the stale bound", err)
	}
	clockMu.Lock()
	now = now.Add(2*time.Minute + time.Second)
	clockMu.Unlock()
	err = known.ReadErr()
	want := fmt.Sprintf("resolve key %s of KV bucket %s before the read completes: it was rewritten under each of %d reads from the stream's leader",
		sessionID, kv.Bucket(), rewrites)
	if !errors.Is(err, kvwatch.ErrUnverified) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "over 1 reads") {
		t.Fatalf("ReadErr past the 2m stale bound = %v, want %v reporting one failed read and %q", err, kvwatch.ErrUnverified, want)
	}
}

// Four independently scheduled rewrites leave attempt five stable. Changing the resolver's
// bound must not change how many generations this writer makes.
func TestAKnownSessionRewrittenBeforeTheLastDependencyAttemptCompletesTheRead(t *testing.T) {
	t.Parallel()
	const sessionID, rewrites = "ses_known_last_dependency_attempt", 4
	known, other, kv, logs := knownLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the last-attempt known-session read")
	relay, leaderConn := knownLeaderRelay(t, kv)
	holdNext := func() func() {
		release := make(chan struct{})
		var once sync.Once
		let := func() { once.Do(func() { close(release) }) }
		t.Cleanup(let)
		relay.HoldNext(release)
		return let
	}
	letChunk := holdNext()
	relay.PassThenDrop(1, 0)
	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	known.watchOptions = append(known.watchOptions, kvwatch.WithKeys(sessionID))
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, knownLeaderReadsOn{JetStream: kv.Streams(), conn: leaderConn}))
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the boundary read's stored barrier before its delivery", window.Barrier())
	var topics []string
	write := func(generation int) kvchunk.Layout {
		t.Helper()
		topics = kvchunktest.Topics(fmt.Sprintf("last_attempt_%d", generation), 300)
		if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: fmt.Sprintf("generation %d", generation), Topics: topics}); err != nil {
			t.Fatalf("write boundary generation %d: %v", generation, err)
		}
		layout := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
		if layout.Chunks < 2 || layout.Chunks >= 16 {
			t.Fatalf("the boundary record has %d chunks, want a dependency batch of 2 to 15", layout.Chunks)
		}
		return layout
	}
	layout := write(0)
	window.PassBarrier()
	sends := 1 + layout.Chunks
	for rewrite := 1; rewrite <= rewrites; rewrite++ {
		testwait.Until(t, "the boundary attempt's whole chunk batch to reach the relay", func() (int, bool) {
			kvwatchtest.RequireNoSettleFailure(t, logs, "the last-attempt dependency read")
			sent := relay.Sent()
			return sent, sent >= sends
		})
		replacement := write(rewrite)
		if replacement.Generation == layout.Generation || slices.Contains(kvchunktest.Generations(kvchunktest.LiveChunkKeys(t, kv.Legacy())), layout.Generation) {
			t.Fatalf("boundary rewrite %d did not replace generation %s and remove its chunks while the chunk request was held", rewrite, layout.Generation)
		}
		letManifest := holdNext()
		letChunk()
		testwait.Until(t, "the boundary rewrite's manifest request to reach the relay", func() (int, bool) {
			kvwatchtest.RequireNoSettleFailure(t, logs, "the last-attempt replacement manifest")
			sent := relay.Sent()
			return sent, sent == 1
		})
		if rewrite < rewrites {
			letChunk = holdNext()
		}
		letManifest()
		layout = replacement
		sends = layout.Chunks
	}
	waitKnownLeaderRead(t, known, logs)
	if current := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID); current.Generation != layout.Generation {
		t.Fatal("the fifth dependency attempt's stable manifest changed")
	}
	record, held := known.Get(sessionID)
	if !held || record.Title != "generation 4" || !slices.Equal(record.Topics, topics) {
		t.Fatalf("the fifth dependency attempt holds (held %t, title %q, %d topics), want stable generation 4 with all %d topics after exactly four rewrites", held, record.Title, len(record.Topics), len(topics))
	}
	var matched []string
	known.MatchEach(topics[len(topics)-1], func(record KnownSession) { matched = append(matched, record.SessionID) })
	if !slices.Equal(matched, []string{sessionID}) {
		t.Fatalf("the fifth dependency attempt matches %v for the final topic, want %s alone", matched, sessionID)
	}
}

// A real chunk request is unanswered when its connection closes. Other answers in that batch
// must not be applied, and an unchanged manifest is not evidence that the record is damaged.
func TestADependencyTransportFailureKeepsTheKnownSessionAndFailsTheRead(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_dependency_transport"
	known, other, kv, logs := knownLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the dependency transport read")
	relay, leaderConn := knownLeaderRelay(t, kv)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	relay.HoldNext(release)
	relay.PassThenDrop(1, 0)
	clock := clocktest.New(time.Now())
	var rereads atomic.Int32
	old, err := json.Marshal(KnownSession{SessionID: sessionID, Title: "previous cached record", LastSeen: clock.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	knownCache{known}.Apply(kvwatch.Entry{Key: sessionID, Value: old, Revision: 1, Created: clock.Now(), Op: kvwatch.OpPut}, kvwatch.Read{})
	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	known.watchOptions = append(known.watchOptions, kvwatch.WithKeys(sessionID),
		kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithAfterFunc(func(d time.Duration, _ func()) kvwatch.Timer {
			if d == 5*time.Second {
				rereads.Add(1)
			}
			return heldTimer{}
		}))
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, knownLeaderReadsOn{JetStream: kv.Streams(), conn: leaderConn}))
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the transport-failure read's stored barrier before delivery", window.Barrier())
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: "unanswered dependency", Topics: kvchunktest.Topics("transport", 600)}); err != nil {
		t.Fatalf("store the record whose dependency request will fail: %v", err)
	}
	layout := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	if layout.Chunks < 2 || layout.Chunks > 16 {
		t.Fatalf("the transport record has %d chunks, want a partial dependency batch of 2 to 16", layout.Chunks)
	}
	before := leaderConn.Stats().InMsgs
	window.PassBarrier()
	testwait.Until(t, "the held dependency request and the other chunk answers to reach the real connection", func() (nats.Statistics, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "the dependency transport read before its connection fails")
		stats := leaderConn.Stats()
		return stats, relay.Sent() == 1+layout.Chunks && stats.InMsgs >= before+uint64(layout.Chunks)
	})
	leaderConn.Close()
	testwait.Until(t, "the dependency transport failure to arm a reread, or incorrectly complete", func() (int32, bool) {
		armed := rereads.Load()
		return armed, armed > 0 || known.watch().Following()
	})
	if known.watch().Following() || known.Opened() {
		t.Fatal("the dependency transport failure completed the read, want an unanswered dependency to fail it")
	}
	if record, held := known.cached(sessionID); !held || record.Title != "previous cached record" || len(record.Topics) != 0 {
		t.Fatalf("the dependency transport failure holds (held %t, title %q, %d topics), want the previous cached record unchanged", held, record.Title, len(record.Topics))
	}
	known.mu.RLock()
	chunks := known.chunks.Fenced()
	known.mu.RUnlock()
	if chunks != 0 {
		t.Fatalf("the dependency transport failure applied %d chunk answers, want none of its partial dependency batch", chunks)
	}
	if err := known.ReadErr(); err != nil {
		t.Fatalf("ReadErr within the dependency transport failure's stale bound = %v, want nil", err)
	}
	clock.Advance(2*time.Minute + time.Second)
	err = known.ReadErr()
	if !errors.Is(err, kvwatch.ErrUnverified) || !errors.Is(err, nats.ErrConnectionClosed) || !strings.Contains(err.Error(), "read from the stream's leader a key of KV bucket "+kv.Bucket()) || !strings.Contains(err.Error(), "over 1 reads") {
		t.Fatalf("ReadErr past the dependency transport failure's stale bound = %v, want one failed leader read wrapping %v and %v", err, kvwatch.ErrUnverified, nats.ErrConnectionClosed)
	}
}

// The next generation must begin and apply while the old generation is blocked in real
// dependency I/O. A later event on the old consume loop witnesses that its answers were discarded.
func TestAReadReplacedWhileADependencyReadIsHeldDoesNotBlockTheNextGeneration(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_dependency_generation"
	known, other, kv, logs := knownLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the replacement-generation read")
	relay, leaderConn := knownLeaderRelay(t, kv)
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	t.Cleanup(let)
	relay.HoldNext(release)
	relay.PassThenDrop(1, 0)
	clock := clocktest.New(time.Now())
	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	drained := make(chan struct{})
	watch := knownLeaderDrainWatch{KeyValue: window, drained: drained, done: testwait.Context(t).Done()}
	progress := &knownLeaderProgress{knownCache: knownCache{known}, began: make(chan kvwatch.Read, 2)}
	known.openMu.Lock()
	known.watcher = kvwatch.New("known session store",
		bus.NewKeyValue(kv.Legacy(), watch, knownLeaderReadsOn{JetStream: kv.Streams(), conn: leaderConn}),
		progress, kvwatch.WithLogger(slog.New(logs)), kvwatch.WithKeys(sessionID),
		kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithAfterFunc(func(time.Duration, func()) kvwatch.Timer { return heldTimer{} }))
	known.openMu.Unlock()
	known.watch().Start()
	t.Cleanup(window.LetThrough)
	window.Release()
	first := testwait.Receive(t, "generation one's BeginRead to install", progress.began)
	testwait.Receive(t, "generation one's stored barrier before delivery", window.Barrier())
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: "generation one", Topics: kvchunktest.Topics("old_generation", 600)}); err != nil {
		t.Fatalf("store generation one's dependency record: %v", err)
	}
	layout := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	window.PassBarrier()
	testwait.Until(t, "generation one's held chunk request to reach the relay", func() (int, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "generation one's held dependency read")
		sent := relay.Sent()
		return sent, sent == 1+layout.Chunks
	})
	// Keep the old chunks in the bucket: when released, the old request answers valid data,
	// not merely a missing chunk that could make an erroneous old apply invisible.
	value, err := json.Marshal(KnownSession{SessionID: sessionID, Title: "generation two", Topics: []string{"notifications.generation.two"}, LastSeen: clock.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(sessionID, value); err != nil {
		t.Fatalf("store generation two without deleting generation one's chunks: %v", err)
	}
	rewatched := make(chan error, 1)
	ctx := testwait.Context(t)
	go func() { rewatched <- known.watch().Rewatch(ctx, kv.Streams().Conn()) }()
	second := testwait.Receive(t, "generation two's BeginRead to install while generation one's dependency request remains held", progress.began)
	if second.StreamRead <= first.StreamRead {
		t.Fatalf("generation two began with stream read %d after %d, want a new read", second.StreamRead, first.StreamRead)
	}
	if err := testwait.Receive(t, "the replacement Rewatch to return while the old dependency request remains held", rewatched); err != nil {
		t.Fatalf("replace the dependency-blocked generation: %v", err)
	}
	testwait.Until(t, "generation two to apply its record before the old dependency request is released", func() (knownRow, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "generation two's read")
		record, held := known.cached(sessionID)
		return record, held && record.Title == "generation two" && slices.Equal(record.Topics, []string{"notifications.generation.two"})
	})
	waitKnownLeaderRead(t, known, logs)
	clock.Advance(2*time.Minute + time.Second)
	if err := known.ReadErr(); err != nil {
		t.Fatalf("ReadErr after generation two completed with the old request held = %v, want nil", err)
	}
	let()
	testwait.Receive(t, "the old consume loop to process an event after its dependency answers returned", drained)
	if applied := progress.oldApplies.Load(); applied != 0 {
		t.Fatalf("the replaced generation applied %d answers, want none of its held dependency answers", applied)
	}
	if record, held := known.cached(sessionID); !held || record.Title != "generation two" || !slices.Equal(record.Topics, []string{"notifications.generation.two"}) {
		t.Fatalf("the old dependency answers changed generation two to (held %t, title %q, topics %v)", held, record.Title, record.Topics)
	}
	if err := known.ReadErr(); err != nil {
		t.Fatalf("the old dependency answers changed ReadErr to %v, want nil", err)
	}
}

// Only the manifest is listed, leaving more than one bounded batch of chunks missing from the
// copy. The final topics cannot be repaired by a later consumer delivery.
func TestAKnownSessionWithMoreThanOneDependencyBatchIsHeldWholeFromTheLeader(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_known_multiple_dependency_batches"
	known, other, kv, logs := knownLeaderStores(t)
	defer kvwatchtest.RequireNoEviction(t, logs, "the multi-batch known-session read")
	// The watcher's waits are armed on a fake the test never moves: its wait past the held
	// barrier, bounded by the scan idle timeout, cannot end the read while the record is written.
	clock := clocktest.New(time.Now())
	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	known.watchOptions = append(known.watchOptions, kvwatch.WithKeys(sessionID),
		kvwatch.WithNow(clock.Now), kvwatch.WithStreamProbeInterval(0),
		kvwatch.WithAfterFunc(func(d time.Duration, f func()) kvwatch.Timer { return clock.AfterFunc(d, f) }))
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, kv.Streams()))
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the multi-batch read's stored barrier before delivery", window.Barrier())
	topics := kvchunktest.Topics("multiple_batches", 3000)
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Title: "more than one dependency batch", Topics: topics}); err != nil {
		t.Fatalf("store a record spanning dependency batches: %v", err)
	}
	layout := kvchunktest.HeadLayout(t, kv.Legacy(), sessionID)
	if layout.Chunks < 17 {
		t.Fatalf("the valid multi-batch record has %d chunks, want at least 17 missing dependencies", layout.Chunks)
	}
	known.mu.RLock()
	chunks := known.chunks.Fenced()
	known.mu.RUnlock()
	if chunks != 0 {
		t.Fatalf("the multi-batch read already holds %d chunks before verification, want every dependency missing", chunks)
	}
	window.PassBarrier()
	waitKnownLeaderRead(t, known, logs)
	record, held := known.Get(sessionID)
	if !held || record.Title != "more than one dependency batch" || !slices.Equal(record.Topics, topics) {
		t.Fatalf("the multi-batch leader verification holds (held %t, title %q, %d topics), want the complete %d-chunk record with all %d topics while later deliveries remain held", held, record.Title, len(record.Topics), layout.Chunks, len(topics))
	}
	var matched []string
	known.MatchEach(topics[len(topics)-1], func(record KnownSession) { matched = append(matched, record.SessionID) })
	if !slices.Equal(matched, []string{sessionID}) {
		t.Fatalf("the multi-batch leader verification matches %v for the final topic, want %s alone", matched, sessionID)
	}
}

type knownLeaderProgress struct {
	knownCache
	began      chan kvwatch.Read
	oldApplies atomic.Int32
}

func (c *knownLeaderProgress) BeginRead(read kvwatch.Read) {
	c.knownCache.BeginRead(read)
	c.began <- read
}

func (c *knownLeaderProgress) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.knownCache.Apply(entry, read)
	if read.StreamRead == 1 {
		c.oldApplies.Add(1)
	}
}

// Once the real old subscription ends, two unbuffered nil deliveries prove its consume loop
// has returned from verification and processed the first nil. Neither can apply a cache row.
type knownLeaderDrainWatch struct {
	jetstream.KeyValue
	drained chan struct{}
	done    <-chan struct{}
}

func (k knownLeaderDrainWatch) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.WatchFiltered(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	updates := make(chan jetstream.KeyValueEntry)
	go func() {
		defer close(updates)
		for entry := range watcher.Updates() {
			select {
			case updates <- entry:
			case <-k.done:
				return
			}
		}
		for range 2 {
			select {
			case updates <- nil:
			case <-k.done:
				return
			}
		}
		close(k.drained)
	}()
	return knownLeaderDrainedWatcher{KeyWatcher: watcher, updates: updates}, nil
}

type knownLeaderDrainedWatcher struct {
	jetstream.KeyWatcher
	updates <-chan jetstream.KeyValueEntry
}

func (w knownLeaderDrainedWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// A manifest that passes layout validation can still claim far more chunks than the bucket holds,
// here 2^50, with its first chunk missing. The read pulls one batch of needed chunks, at most
// unmarkedReads, finds them missing, and asks for the manifest again; the leader answers the same
// revision, so the manifest is damaged, as kvchunk.Read judges it, and is applied as a delivery of
// it would be: the copy evicts it. The read still completes, with an unrelated record the leader
// answered beside it, and no allocation or read is sized by the claimed count.
func TestADamagedManifestClaimingHugeChunkCountCostsBoundedLeaderReadsAndTheReadCompletes(t *testing.T) {
	t.Parallel()
	const sessionID, validID = "ses_known_huge_manifest", "ses_known_valid_answer"
	generation := strings.Repeat("A", 26)
	known, other, kv, logs := knownLeaderStores(t)
	relay, leaderConn := knownLeaderRelay(t, kv)
	window := kvwatchtest.NewBarrierWindowWatch(kv.WatchHandle())
	known.watchOptions = append(known.watchOptions, kvwatch.WithLogger(slog.New(logs)))
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, knownLeaderReadsOn{JetStream: kv.Streams(), conn: leaderConn}))
	t.Cleanup(window.LetThrough)
	window.Release()
	testwait.Receive(t, "the read's stored barrier before its delivery", window.Barrier())

	manifest, err := json.Marshal(map[string]any{"chunked": kvchunk.Layout{
		Generation: generation, Chunks: 1 << 50, Bytes: 1 << 50, SHA256: strings.Repeat("0", 64),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kvchunk.ReadLayout(manifest); err != nil {
		t.Fatalf("the huge-count manifest must pass layout validation: %v", err)
	}
	if _, err := kv.Put(sessionID, manifest); err != nil {
		t.Fatalf("store the manifest with a huge chunk count: %v", err)
	}
	if err := other.RecordWithin(testwait.Context(t), KnownSession{SessionID: validID, Title: "valid leader answer"}); err != nil {
		t.Fatalf("record an unrelated valid answer: %v", err)
	}
	observer := leaderConn
	requests, err := observer.SubscribeSync(relay.Subject())
	if err != nil {
		t.Fatalf("observe the leader reads: %v", err)
	}
	t.Cleanup(func() { _ = requests.Unsubscribe() })
	if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the leader-read observer: %v", err)
	}
	window.PassBarrier()
	waitKnownLeaderRead(t, known, logs)

	if _, held := known.cached(sessionID); held {
		t.Fatalf("the copy holds %s, whose manifest names chunks the bucket does not hold", sessionID)
	}
	if record, held := known.cached(validID); !held || record.Title != "valid leader answer" {
		t.Fatalf("the completed read holds %s = (held %t, title %q), want the unrelated record the leader answered beside the damaged manifest", validID, held, record.Title)
	}
	manifestReads, chunkReads := 0, 0
	for _, key := range testnats.LeaderReadsBefore(t, observer, requests, kv.Bucket()) {
		switch {
		case key == sessionID:
			manifestReads++
		case strings.HasPrefix(key, kvchunk.Prefix+generation+"."):
			chunkReads++
		}
	}
	const batch = 16 // kvwatch's unmarkedReads: the most needed keys one pull reads at once.
	if manifestReads != 2 || chunkReads < 1 || chunkReads > batch {
		t.Fatalf("the damaged manifest cost %d reads of itself and %d of its chunks, want 2 (the listed read and one read again at the same revision) and 1 to %d", manifestReads, chunkReads, batch)
	}
	if sent := relay.Sent(); sent > 2+batch+1 {
		t.Fatalf("the read sent %d leader reads, want at most %d: the listed manifest and record, one batch of chunks and the manifest's read again", sent, 2+batch+1)
	}
}

func knownLeaderRelay(t *testing.T, kv bus.KeyValue) (*testnats.UnansweredRelay, *nats.Conn) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, kv.Streams().Conn().ConnectedUrl(), "$JS.API.STREAM.MSG.GET.KV_"+kv.Bucket())
	var options []bus.ConnectOption
	if end, bounded := testwait.GiveUpAt(t); bounded {
		options = append(options, bus.WithBucketReadTimeout(time.Until(end)))
	}
	client, err := bus.Connect([]string{relay.URL()}, options...)
	if err != nil {
		t.Fatalf("connect the leader reader through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	return relay, client.Connection()
}

// knownLeaderReadsOn keeps watch and stream operations on the bucket's connection, while the key
// list and leader reads use conn, whose relay can hold a request without holding the consumer.
type knownLeaderReadsOn struct {
	jetstream.JetStream
	conn *nats.Conn
}

func (s knownLeaderReadsOn) Conn() *nats.Conn { return s.conn }

func knownLeaderStores(t *testing.T) (*KnownSessions, *KnownSessions, bus.KeyValue, *logtest.Recorder) {
	t.Helper()
	conn := kvchunktest.SmallPayloadNATS(t)
	logs := &logtest.Recorder{}
	open := func() *KnownSessions {
		s, err := OpenKnownSessions(testwait.Context(t), conn, WithKnownSessionReplicas(1), WithKnownSessionLogger(slog.New(logs)))
		if err != nil {
			t.Fatalf("open the known-session store: %v", err)
		}
		t.Cleanup(s.StopWatch)
		testwait.Until(t, "the known-session store's first read to complete", func() (bool, bool) {
			opened := s.Opened()
			return opened, opened
		})
		return s
	}
	known, other := open(), open()
	known.watch().End(testwait.Context(t))
	return known, other, known.watch().KV(), logs
}

func waitKnownLeaderRead(t *testing.T, known *KnownSessions, logs *logtest.Recorder) {
	t.Helper()
	testwait.Until(t, "the known-session read to complete while post-barrier deliveries remain held", func() (bool, bool) {
		kvwatchtest.RequireNoSettleFailure(t, logs, "the known-session leader read")
		following := known.watch().Following()
		return following, following
	})
}
