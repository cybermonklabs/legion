package store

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

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func rawInterests(t *testing.T, conn *natsgo.Conn) natsgo.KeyValue {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	return kv
}

func requireTopics(t *testing.T, what string, item Interest, want []string) {
	t.Helper()
	if !slices.Equal(item.Topics, want) {
		t.Fatalf("%s holds %d topics, want the %d stored (first held %q)", what, len(item.Topics), len(want), firstTopic(item.Topics))
	}
}

func firstTopic(topics []string) string {
	if len(topics) == 0 {
		return ""
	}
	return topics[0]
}

func sortedTopics(sets ...[]string) []string {
	return slices.Compact(slices.Sorted(slices.Values(slices.Concat(sets...))))
}

func TestARecordPastTheMaxPayloadIsStoredInChunksAndReadWhole(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	topics := kvchunktest.Topics("wide", 600)
	want := sortedTopics(topics)

	if _, err := reg.Upsert(Interest{SessionID: "ses_wide", MachineID: "m1", Dir: "/wide"}, topics); err != nil {
		t.Fatalf("store a record of %d topics past the max payload: %v", len(topics), err)
	}
	row, _, err := reg.RefreshAt(t.Context(), "ses_wide")
	if err != nil {
		t.Fatalf("read the record from the bucket: %v", err)
	}
	requireTopics(t, "the bucket's record", row, want)
	if row.MachineID != "m1" || row.Dir != "/wide" {
		t.Fatalf("the bucket's record is on %q in %q, want m1 in /wide", row.MachineID, row.Dir)
	}
	cached, _ := reg.Cached("ses_wide")
	requireTopics(t, "the writer's cache", cached, want)

	other := openRegistry(t, conn)
	waitFor(t, func() bool {
		item, ok := other.Cached("ses_wide")
		return ok && slices.Equal(item.Topics, want)
	})
	if matched := other.Match("m1", topics[len(topics)-1]); len(matched) != 1 || matched[0].SessionID != "ses_wide" {
		t.Fatalf("another listener matches %d sessions for the record's last topic, want ses_wide alone", len(matched))
	}

	kv := rawInterests(t, conn)
	head, err := kv.Get("ses_wide")
	if err != nil {
		t.Fatalf("read the session's key: %v", err)
	}
	if !kvchunk.IsManifest(head.Value()) {
		t.Fatalf("the session's key holds %.60q, want a manifest", head.Value())
	}
	chunks := kvchunktest.LiveChunkKeys(t, kv)
	if len(chunks) < 3 {
		encoded, _ := json.Marshal(row)
		t.Fatalf("the bucket holds %d chunks, want the record's %d bytes in 3 or more", len(chunks), len(encoded))
	}
	for _, key := range chunks {
		chunk, err := kv.Get(key)
		if err != nil {
			t.Fatalf("read chunk %s: %v", key, err)
		}
		if len(chunk.Value()) > kvchunktest.MaxPayload {
			t.Fatalf("chunk %s holds %d bytes, past the server's max payload of %d", key, len(chunk.Value()), kvchunktest.MaxPayload)
		}
		if answer := kvchunktest.LeaderReadAnswer(t, conn, bus.InterestBucket, key); answer > kvchunktest.MaxPayload {
			t.Fatalf("the leader's answer to a read of chunk %s is %d bytes, past the server's max payload of %d, which a leafnode hop refuses", key, answer, kvchunktest.MaxPayload)
		}
	}
	t.Logf("a record of %d topics stored as a manifest of %d bytes and %d chunks", len(want), len(head.Value()), len(chunks))
}

func TestARecordUnderTheMaxPayloadIsStoredWholeAsBefore(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	topics := kvchunktest.Topics("narrow", 10)

	if _, err := reg.Upsert(Interest{SessionID: "ses_narrow", MachineID: "m1"}, topics); err != nil {
		t.Fatalf("store a record of %d topics: %v", len(topics), err)
	}
	kv := rawInterests(t, conn)
	head, err := kv.Get("ses_narrow")
	if err != nil {
		t.Fatalf("read the session's key: %v", err)
	}
	var stored Interest
	if err := json.Unmarshal(head.Value(), &stored); err != nil {
		t.Fatalf("the session's key holds %.60q, want the record whole as JSON: %v", head.Value(), err)
	}
	requireTopics(t, "the record stored whole", stored, sortedTopics(topics))
	if chunks := kvchunktest.LiveChunkKeys(t, kv); len(chunks) != 0 {
		t.Fatalf("the bucket holds chunks %v for a record that fits one message", chunks)
	}
}

func TestARewriteThatShrinksOrGrowsARecordLeavesNoStaleChunk(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	kv := rawInterests(t, conn)
	base := kvchunktest.Topics("base", 400)

	if _, err := reg.Upsert(Interest{SessionID: "ses_shrink", MachineID: "m1"}, base); err != nil {
		t.Fatalf("store the chunked record: %v", err)
	}
	first := kvchunktest.LiveChunkKeys(t, kv)
	if len(first) == 0 {
		t.Fatal("the record past the max payload was stored with no chunk")
	}

	if _, err := reg.removeInterestTopics(t.Context(), "ses_shrink", base[10:], nil); err != nil {
		t.Fatalf("remove all but 10 topics: %v", err)
	}
	if chunks := kvchunktest.LiveChunkKeys(t, kv); len(chunks) != 0 {
		t.Fatalf("after the record shrank to one message the bucket still holds chunks %v", chunks)
	}
	row, _, err := reg.RefreshAt(t.Context(), "ses_shrink")
	if err != nil {
		t.Fatalf("read the shrunk record: %v", err)
	}
	requireTopics(t, "the shrunk record", row, sortedTopics(base[:10]))

	if _, err := reg.Upsert(Interest{SessionID: "ses_shrink", MachineID: "m1"}, base); err != nil {
		t.Fatalf("grow the record again: %v", err)
	}
	grown := kvchunktest.LiveChunkKeys(t, kv)
	if _, err := reg.Upsert(Interest{SessionID: "ses_shrink", MachineID: "m1"}, kvchunktest.Topics("more", 200)); err != nil {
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
}

// A removal that takes every topic of a chunked record, an unsubscribe naming each of them or a
// deregistration, stores the session's row with no topics in one message and deletes every chunk
// the record had, once that row landed over the manifest (putInterestAt).
func TestARemovalThatEmptiesAChunkedRecordStoresTheRowWithNoTopicsAndLeavesNoChunk(t *testing.T) {
	t.Parallel()
	topics := kvchunktest.Topics("emptied", 400)
	for removal, named := range map[string][]string{"an unsubscribe naming every topic": topics, "a deregistration": nil} {
		t.Run(removal, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			reg := openRegistry(t, conn)
			kv := rawInterests(t, conn)
			if _, err := reg.Upsert(Interest{SessionID: "ses_emptied", MachineID: "m1"}, topics); err != nil {
				t.Fatalf("store the chunked record: %v", err)
			}
			if chunks := kvchunktest.LiveChunkKeys(t, kv); len(chunks) == 0 {
				t.Fatal("the record past the max payload was stored with no chunk")
			}
			if _, err := reg.Remove(t.Context(), "ses_emptied", named, RoleReleaseAuthority{}, nil); err != nil {
				t.Fatalf("%s: %v", removal, err)
			}
			if chunks := kvchunktest.LiveChunkKeys(t, kv); len(chunks) != 0 {
				t.Fatalf("after %s the bucket still holds chunks %v", removal, chunks)
			}
			requireRowWithNoTopics(t, kv, "ses_emptied", "m1", removal)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAReaderDuringRewritesGetsOneWholeRecord(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	writer := openRegistry(t, conn)
	other := openRegistry(t, conn)
	bucket := rawInterests(t, conn)
	base, extra := kvchunktest.Topics("base", 400), kvchunktest.Topics("extra", 400)
	small, large := sortedTopics(base), sortedTopics(base, extra)
	if _, err := writer.Upsert(Interest{SessionID: "ses_rewritten", MachineID: "m1"}, base); err != nil {
		t.Fatalf("store the first record: %v", err)
	}
	waitFor(t, func() bool { _, ok := other.Cached("ses_rewritten"); return ok })

	ctx, stop := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	t.Cleanup(func() {
		stop()
		wg.Wait()
	})
	type reading struct {
		small, large int
		failure      string
	}
	readers := map[string]func() (Interest, bool, error){
		"the writer's bucket read": func() (Interest, bool, error) {
			item, _, err := writer.RefreshAt(ctx, "ses_rewritten")
			return item, true, err
		},
		"another listener's bucket read": func() (Interest, bool, error) {
			item, _, err := other.RefreshAt(ctx, "ses_rewritten")
			return item, true, err
		},
		"another listener's cache": func() (Interest, bool, error) {
			progress, err := other.watcher.WaitCaughtUp(ctx, untilGiveUp(t))
			if err != nil {
				return Interest{}, true, err
			}
			if !progress.CaughtUp {
				return Interest{}, true, fmt.Errorf("interest view at revision %d has not caught up through revision %d", progress.Applied, progress.LastSeq)
			}
			item, ok := other.Cached("ses_rewritten")
			return item, ok, nil
		},
	}
	readings := map[string]*reading{}
	var mu sync.Mutex
	for name, read := range readers {
		got := &reading{}
		readings[name] = got
		moved := bucketMoves(t, bucket)
		wg.Go(func() {
			for ctx.Err() == nil {
				item, ok, err := read()
				var failure string
				isSmall, isLarge := false, false
				switch {
				case err != nil:
					failure = err.Error()
				case !ok:
					failure = "the cache lost the record"
				case slices.Equal(item.Topics, small):
					isSmall = true
				case slices.Equal(item.Topics, large):
					isLarge = true
				default:
					failure = fmt.Sprintf("a record of %d topics, neither the small one's %d nor the large one's %d", len(item.Topics), len(small), len(large))
				}
				mu.Lock()
				switch {
				case ctx.Err() != nil:
				case failure != "":
					got.failure = failure
				case isSmall:
					got.small++
				case isLarge:
					got.large++
				}
				mu.Unlock()
				if !nextMove(ctx, moved) {
					return
				}
			}
		})
	}
	counts := func(count func(*reading) int) map[string]int {
		mu.Lock()
		defer mu.Unlock()
		counted := map[string]int{}
		for name, got := range readings {
			counted[name] = count(got)
		}
		return counted
	}
	readAgain := func(what string, before map[string]int, count func(*reading) int) {
		t.Helper()
		testwait.Until(t, "every reader to read "+what, func() (string, bool) {
			mu.Lock()
			defer mu.Unlock()
			var behind []string
			for name, got := range readings {
				if got.failure != "" {
					t.Fatalf("%s read %s", name, got.failure)
				}
				if count(got) <= before[name] {
					behind = append(behind, fmt.Sprintf("%s at %d", name, count(got)))
				}
			}
			return fmt.Sprintf("readers yet to read it again: %v", behind), len(behind) == 0
		})
	}
	smallReads := func(got *reading) int { return got.small }
	largeReads := func(got *reading) int { return got.large }
	for range 12 {
		before := counts(largeReads)
		if _, err := writer.Upsert(Interest{SessionID: "ses_rewritten", MachineID: "m1"}, extra); err != nil {
			t.Fatalf("grow the record: %v", err)
		}
		readAgain("the large record", before, largeReads)
		before = counts(smallReads)
		if _, err := writer.removeInterestTopics(t.Context(), "ses_rewritten", extra, nil); err != nil {
			t.Fatalf("shrink the record: %v", err)
		}
		readAgain("the small record", before, smallReads)
	}
	stop()
	wg.Wait()
	for name, got := range readings {
		t.Logf("%s read the small record %d times and the large one %d times", name, got.small, got.large)
		if got.failure != "" {
			t.Fatalf("%s read %s", name, got.failure)
		}
		if got.small == 0 || got.large == 0 {
			t.Fatalf("%s read the small record %d times and the large one %d times, want both", name, got.small, got.large)
		}
	}
}

func bucketMoves(t *testing.T, bucket natsgo.KeyValue) <-chan natsgo.KeyValueEntry {
	t.Helper()
	watcher, err := bucket.Watch(natsgo.AllKeys, natsgo.UpdatesOnly(), natsgo.MetaOnly())
	if err != nil {
		t.Fatalf("watch the interest bucket: %v", err)
	}
	t.Cleanup(func() { _ = watcher.Stop() })
	return watcher.Updates()
}

func nextMove(ctx context.Context, moved <-chan natsgo.KeyValueEntry) bool {
	for woke := false; ; woke = true {
		if woke && len(moved) == 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case _, open := <-moved:
			if !open {
				return false
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAWriteStoppedAtAnyStepLeavesTheOldRecordServedAndItsChunksCollected(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &manualClock{at: registryClockStart}
	reg := openRegistry(t, conn, WithClock(clock.Now))
	other := openRegistry(t, conn)
	kv := rawInterests(t, conn)
	legacy := reg.watcher.KV().Legacy()
	base := kvchunktest.Topics("base", 400)
	old := sortedTopics(base)
	if _, err := reg.Upsert(Interest{SessionID: "ses_crashed", MachineID: "m1"}, base); err != nil {
		t.Fatalf("store the record: %v", err)
	}
	served := kvchunktest.LiveChunkKeys(t, kv)

	requireOldServed := func(step string) {
		t.Helper()
		row, _, err := reg.RefreshAt(t.Context(), "ses_crashed")
		if err != nil {
			t.Fatalf("after a write stopped %s the record reads %v, want the old one", step, err)
		}
		requireTopics(t, "the bucket's record after a write stopped "+step, row, old)
		waitFor(t, func() bool {
			item, ok := other.Cached("ses_crashed")
			return ok && slices.Equal(item.Topics, old)
		})
	}
	for _, stopped := range []struct {
		step, label string
		kv          natsgo.KeyValue
	}{
		{"between two chunks", "chunks", &kvchunktest.ChunkFailing{KeyValue: legacy, FailAt: 2}},
		{"between its chunks and its manifest", "manifest", &kvchunktest.HeadFailing{KeyValue: legacy, Key: "ses_crashed"}},
		{"after its chunks took past the write's bound", "bound", &kvchunktest.ChunkFailing{KeyValue: legacy, Before: func() {
			clock.Set(clock.Now().Add(kvchunk.WriteBound))
		}}},
	} {
		useKV(t, reg, stopped.kv)
		if _, err := reg.Upsert(Interest{SessionID: "ses_crashed", MachineID: "m1"}, kvchunktest.Topics(stopped.label, 300)); err == nil {
			t.Fatalf("a write stopped %s answered success", stopped.step)
		} else {
			t.Logf("a write stopped %s answered: %v", stopped.step, err)
		}
		requireOldServed(stopped.step)
	}
	useKV(t, reg, legacy)
	left := kvchunktest.LiveChunkKeys(t, kv)
	orphans := slices.DeleteFunc(slices.Clone(left), func(key string) bool { return slices.Contains(served, key) })
	if len(orphans) == 0 {
		t.Fatalf("the stopped writes left no chunk behind, want the chunks they wrote: %v", left)
	}

	clock.Set(registryClockStart.Add(kvchunk.WriteBound))
	if collected, err := reg.collectInterestChunks(t.Context()); err != nil || collected != 0 {
		t.Fatalf("a collection inside the grace collected %d chunks (%v), want none", collected, err)
	}
	clock.Set(registryClockStart.Add(kvchunk.Grace + time.Minute))
	reg.watcher.Disconnected()
	if collected, err := reg.collectInterestChunks(t.Context()); err != nil || collected != 0 {
		t.Fatalf("a collection while the cache does not follow its bucket collected %d chunks (%v), want none", collected, err)
	}
	if err := reg.Rewatch(t.Context(), conn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	waitFor(t, reg.watcher.Following)
	collected, err := reg.collectInterestChunks(t.Context())
	if err != nil {
		t.Fatalf("collect the chunks past the grace: %v", err)
	}
	if collected != len(orphans) {
		t.Fatalf("the collection past the grace collected %d chunks, want the %d no record names", collected, len(orphans))
	}
	if after := kvchunktest.LiveChunkKeys(t, kv); !slices.Equal(after, served) {
		t.Fatalf("after the collection the bucket holds chunks %v, want the served record's %v", after, served)
	}
	requireOldServed("and its chunks were collected")
}

// If this test fails because it is brittle, delete it.
func TestAnInterestChunkCollectionBehindTheBucketSkipsAndWarns(t *testing.T) {
	t.Parallel()
	const id = "ses_interest_chunk_stalled"
	ctx := testwait.Context(t)
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &manualClock{at: registryClockStart}
	logs := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	reg, err := openOnScanClock(t, ctx, conn, WithReplicas(1), WithClock(clock.Now), WithLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	reg.watcher.End(ctx)
	kv := reg.watcher.KV()
	cache := &holdingCache{Cache: interestCache{reg}}
	gate := cache.holdApply(t, id)
	defer gate.open()
	waits := &kvwatchtest.Waits{}
	reg.watcher = kvwatch.New("interest registry", kv, cache, kvwatch.WithLogger(log), kvwatch.WithAfterFunc(waits.After))
	reg.watcher.Start()
	waitFor(t, reg.watcher.Following)

	record, err := json.Marshal(Interest{
		SessionID: id, MachineID: "m1", Topics: kvchunktest.Topics("stalled", 400), UpdatedAt: clock.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var manifest []byte
	written, err := kvchunk.Write(ctx, kv, id, record, nil, kvchunk.Layout{}, func(_ context.Context, _ bus.KeyValue, head []byte) (uint64, error) {
		manifest = head
		return 0, nil
	}, clock.Now, log, interestRecord, nil)
	if err != nil || !written.Layout.Chunked() {
		t.Fatalf("stage a chunked record: %v, %v", written, err)
	}
	waitFor(t, func() bool {
		reg.mu.RLock()
		defer reg.mu.RUnlock()
		_, _, err := reg.chunks.Join(manifest)
		return err == nil
	})
	beforeManifest, err := kv.ReadStreamState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	headSeq, err := kv.Update(id, manifest, 0)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the manifest to reach Apply", gate.reached)
	if !reg.watcher.Following() {
		t.Fatal("the stalled copy no longer reports Following")
	}
	clock.Set(clock.Now().Add(kvchunk.Grace + time.Second))
	type collection struct {
		collected int
		err       error
	}
	collections := make(chan collection, 1)
	go func() {
		collected, err := reg.collectInterestChunks(ctx)
		collections <- collection{collected: collected, err: err}
	}()
	barrier := testwait.Until(t, fmt.Sprintf("the collection's barrier to arm its wait of %s", kvchunk.WriteBound), func() (*kvwatchtest.Wait, bool) {
		wait := waits.Armed()
		return wait, wait != nil && wait.Delay() == kvchunk.WriteBound
	})
	barrier.Fire()
	result := testwait.Receive(t, "the collection to answer once its barrier's bound passed", collections)
	if result.err != nil {
		t.Fatalf("collect chunks: %v", result.err)
	}
	if live := kvchunktest.LiveChunkKeys(t, kv.Legacy()); !slices.Equal(live, written.Layout.Keys()) {
		t.Fatalf("collection deleted chunks the manifest still names: collected %d, live %v, want %v",
			result.collected, live, written.Layout.Keys())
	}
	if result.collected != 0 {
		t.Fatalf("collected %d chunks, want none", result.collected)
	}
	const msg = "interest registry skipped chunk collection: its cache is behind its bucket"
	warning := fmt.Sprintf("level=WARN msg=%q store=%q applied_seq=%d last_seq=%d",
		msg, "interest registry", beforeManifest.LastSeq, headSeq)
	if line := logLine(t, logs, msg); logLines(logs, msg) != 1 || !strings.HasSuffix(line, warning) {
		t.Fatalf("log = %s, want one warning with %s", logs.String(), warning)
	}
}

func TestAChunkedRecordWithAMissingOrChangedChunkIsUnreadableNotPartial(t *testing.T) {
	t.Parallel()
	for _, damage := range []struct {
		what string
		do   func(t *testing.T, kv natsgo.KeyValue, key string)
	}{
		{"a chunk deleted", func(t *testing.T, kv natsgo.KeyValue, key string) {
			if err := kv.Delete(key); err != nil {
				t.Fatalf("delete chunk %s: %v", key, err)
			}
		}},
		{"a chunk rewritten", func(t *testing.T, kv natsgo.KeyValue, key string) {
			entry, err := kv.Get(key)
			if err != nil {
				t.Fatalf("read chunk %s: %v", key, err)
			}
			changed := slices.Clone(entry.Value())
			changed[len(changed)/2] ^= 1
			if _, err := kv.Put(key, changed); err != nil {
				t.Fatalf("rewrite chunk %s: %v", key, err)
			}
		}},
	} {
		t.Run(damage.what, func(t *testing.T) {
			t.Parallel()
			conn := kvchunktest.SmallPayloadNATS(t)
			reg := openRegistry(t, conn)
			if _, err := reg.Upsert(Interest{SessionID: "ses_damaged", MachineID: "m1"}, kvchunktest.Topics("damaged", 400)); err != nil {
				t.Fatalf("store the record: %v", err)
			}
			kv := rawInterests(t, conn)
			chunks := kvchunktest.LiveChunkKeys(t, kv)
			damage.do(t, kv, chunks[len(chunks)/2])

			if row, _, err := reg.RefreshAt(t.Context(), "ses_damaged"); !errors.Is(err, ErrMalformedInterest) {
				t.Fatalf("a bucket read of the record with %s answered %d topics (%v), want ErrMalformedInterest", damage.what, len(row.Topics), err)
			}
			fresh := openRegistry(t, conn)
			if item, ok := fresh.Cached("ses_damaged"); ok {
				t.Fatalf("a listener that read the bucket afresh stored a row of %d topics for the record with %s", len(item.Topics), damage.what)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnInterestWriteForASessionIDInTheChunkKeysIsRefused(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	if _, err := reg.Upsert(Interest{SessionID: "ses_ordinary", MachineID: "m1"}, []string{"notifications.team.a"}); err != nil {
		t.Fatalf("store an ordinary session's record: %v", err)
	}
	_, err := reg.Upsert(Interest{SessionID: kvchunk.Prefix + "ABC.0", MachineID: "m1"}, []string{"notifications.team.a"})
	if !errors.Is(err, bus.ErrRefused) || errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("an interest write for a chunk's key answered %v, want a bus.ErrRefused that is not bus.ErrTooLarge", err)
	}
	if !strings.Contains(err.Error(), kvchunk.Prefix) {
		t.Fatalf("the refusal %q does not name the chunk keys' prefix %q", err, kvchunk.Prefix)
	}
}

type racingHeadKeyValue struct {
	natsgo.KeyValue
	key   string
	race  func()
	raced bool
}

func (kv *racingHeadKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	if key == kv.key && !kv.raced {
		kv.raced = true
		kv.race()
	}
	return kv.KeyValue.Update(key, value, revision)
}

func TestAWriteTheBucketRefusedLeavesNoChunkOfItsOwn(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	other := openRegistry(t, conn)
	kv := rawInterests(t, conn)
	base := kvchunktest.Topics("base", 400)
	if _, err := reg.Upsert(Interest{SessionID: "ses_refused", MachineID: "m1"}, base); err != nil {
		t.Fatalf("store the record: %v", err)
	}
	racing := &racingHeadKeyValue{KeyValue: reg.watcher.KV().Legacy(), key: "ses_refused", race: func() {
		if _, err := other.Upsert(Interest{SessionID: "ses_refused", MachineID: "m2"}, kvchunktest.Topics("other", 10)); err != nil {
			t.Errorf("the write that lands under the refused one: %v", err)
		}
	}}
	useKV(t, reg, racing)
	stored, err := reg.Upsert(Interest{SessionID: "ses_refused", MachineID: "m1"}, kvchunktest.Topics("mine", 10))
	if err != nil {
		t.Fatalf("the write the bucket refused once, then took: %v", err)
	}
	if !racing.raced {
		t.Fatal("the other writer never stored the record under this write, so nothing was refused")
	}
	layout := kvchunktest.HeadLayout(t, kv, "ses_refused")
	if chunks := kvchunktest.LiveChunkKeys(t, kv); !slices.Equal(chunks, slices.Sorted(slices.Values(layout.Keys()))) {
		t.Fatalf("the bucket holds chunks %v, want only the %d its manifest names", chunks, layout.Chunks)
	}
	requireTopics(t, "the record both writes merged into", stored, sortedTopics(base, kvchunktest.Topics("other", 10), kvchunktest.Topics("mine", 10)))
}

func TestTheReapersDeleteOfAChunkedRecordLeavesNoChunk(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	clock := &manualClock{at: registryClockStart}
	reg := openRegistry(t, conn, WithClock(clock.Now))
	kv := rawInterests(t, conn)

	const gone = "ses_reaped"
	staleTopics := kvchunktest.Topics("reaped", 400)
	for i := range staleTopics {
		staleTopics[i] = bus.ExceptionTopicPrefix + staleTopics[i]
	}
	stale := Interest{SessionID: gone, MachineID: "m1", Topics: staleTopics, UpdatedAt: clock.Now().UnixMilli()}
	raw, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	written, _, err := reg.putInterestAt(t.Context(), gone, stale, raw, 0, kvchunk.Layout{}, nil)
	if err != nil || !written.Stored || len(written.Layout.Keys()) == 0 {
		t.Fatalf("store the chunked private record: %+v, %v", written, err)
	}
	if _, _, err := reg.RefreshAt(t.Context(), gone); err != nil {
		t.Fatalf("read the chunked private record into the copy: %v", err)
	}
	clock.Set(clock.Now().Add(InterestReapAllowance(InterestReapGrace) + time.Minute))
	sweep, err := reg.Reap(t.Context(), func(string) (bool, error) { return false, nil }, interestLastWrite(reg), InterestReapGrace)
	if err != nil || sweep != (InterestSweep{Reaped: 1}) {
		t.Fatalf("Reap = %+v, %v; want only the gone session's row deleted", sweep, err)
	}
	for key, op := range kvchunktest.LiveKeys(t, kv) {
		if op == natsgo.KeyValuePut {
			t.Fatalf("after the reaper's delete the bucket still holds %s", key)
		}
	}
}

type laggingCopyKeyValue struct{ natsgo.KeyValue }

func (kv laggingCopyKeyValue) Get(key string) (natsgo.KeyValueEntry, error) {
	if kvchunk.IsChunkKey(key) {
		return nil, natsgo.ErrKeyNotFound
	}
	return kv.KeyValue.Get(key)
}

// If this test fails because it is brittle, delete it.
func TestAChunkedRecordReadsWholeWhereADirectGetOfItsChunksWouldMissThem(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	topics := kvchunktest.Topics("lagging", 400)
	if _, err := reg.Upsert(Interest{SessionID: "ses_lagging", MachineID: "m1"}, topics); err != nil {
		t.Fatalf("store the record: %v", err)
	}
	useKV(t, reg, laggingCopyKeyValue{KeyValue: reg.watcher.KV().Legacy()})
	row, _, err := reg.RefreshAt(t.Context(), "ses_lagging")
	if err != nil {
		t.Fatalf("a read whose direct gets miss the chunks answered %v, want the record", err)
	}
	requireTopics(t, "the record read past a lagging copy", row, sortedTopics(topics))
}

type deleteFailingKeyValue struct {
	natsgo.KeyValue
	key string
}

func (kv deleteFailingKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if key == kv.key {
		return natsgo.ErrTimeout
	}
	return kv.KeyValue.Delete(key, opts...)
}

// If this test fails because it is brittle, delete it.
func TestAReaperPassCollectsChunksWhenItsReapFailed(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	fake := clocktest.New(registryClockStart)
	logs, logger := ownLogs()
	reg := openRegistry(t, conn, WithClock(fake.Now), WithTimerClock(fake), WithLogger(logger))
	kv := rawInterests(t, conn)
	legacy := reg.watcher.KV().Legacy()
	if _, err := reg.Upsert(Interest{SessionID: "ses_dead", MachineID: "m1"}, []string{"notifications.agent.ses_dead"}); err != nil {
		t.Fatalf("store the dead session's record: %v", err)
	}
	useKV(t, reg, &kvchunktest.HeadFailing{KeyValue: legacy, Key: "ses_orphaning"})
	if _, err := reg.Upsert(Interest{SessionID: "ses_orphaning", MachineID: "m1"}, kvchunktest.Topics("orphaned", 400)); err == nil {
		t.Fatal("the write whose manifest failed answered success")
	}
	if len(kvchunktest.LiveChunkKeys(t, kv)) == 0 {
		t.Fatal("the write whose manifest failed left no chunk, so there is nothing to collect")
	}
	useKV(t, reg, deleteFailingKeyValue{KeyValue: legacy, key: "ses_dead"})
	fake.Advance(InterestReapAllowance(InterestReapGrace) + kvchunk.Grace)
	if _, err := reg.Reap(t.Context(), func(string) (bool, error) { return false, nil }, interestLastWrite(reg), InterestReapGrace); err == nil {
		t.Fatal("the reap whose delete fails answered no error, so the pass below is not the failing one")
	}
	ctx, stop := context.WithCancel(t.Context())
	const interval = time.Minute
	first := fake.Now().Add(interval)
	done := reg.StartReaper(ctx, func(string) (bool, error) { return false, nil }, interestLastWrite(reg), interval, InterestReapGrace)
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the reaper loop's end after its context ended", done)
	})
	fake.AwaitArmedAt(t, "the reaper loop's first tick", first)
	fake.Advance(interval)
	fake.AwaitArmedAt(t, "the reaper loop's tick after its first pass, armed once that pass has returned", first.Add(interval))
	if left := kvchunktest.LiveChunkKeys(t, kv); len(left) != 0 {
		t.Fatalf("the bucket holds %d chunks after a reaper pass whose reap failed, want none: the pass collects them whether or not its reap failed. the log is:\n%s", len(left), logs.String())
	}
	if line := logLine(t, logs, "reaper cycle failed"); !strings.Contains(line, "level=ERROR") {
		t.Fatalf("the failed reap of a loop whose context still runs logged %s; want it at ERROR, since only a pass the loop's own end cut short is an ordered shutdown", line)
	}
}

type headRefusingKeyValue struct {
	natsgo.KeyValue
	key     string
	refusal error
}

var (
	errStorageRefused = &natsgo.APIError{Code: 503, ErrorCode: 10047, Description: "insufficient storage resources available"}
	errOutrunRefused  = &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 7"}
)

func (kv headRefusingKeyValue) Create(key string, value []byte) (uint64, error) {
	if key == kv.key {
		return 0, kv.refusal
	}
	return kv.KeyValue.Create(key, value)
}

func (kv headRefusingKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	if key == kv.key {
		return 0, kv.refusal
	}
	return kv.KeyValue.Update(key, value, revision)
}

func TestAWriteWhoseHeadTheBusRefusedLeavesNoChunkOfItsOwn(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	kv := rawInterests(t, conn)
	legacy := reg.watcher.KV().Legacy()
	longID := "ses_" + strings.Repeat("l", 4100)
	for what, write := range map[string]func() error{
		"by the server": func() error {
			useKV(t, reg, headRefusingKeyValue{KeyValue: legacy, key: "ses_head_refused", refusal: errStorageRefused})
			_, err := reg.Upsert(Interest{SessionID: "ses_head_refused", MachineID: "m1"}, kvchunktest.Topics("refused", 400))
			if !errors.Is(err, errStorageRefused) {
				t.Fatalf("the write the server refused answered %v, want its refusal", err)
			}
			return err
		},
		"by this client": func() error {
			useKV(t, reg, legacy)
			_, err := reg.Upsert(Interest{SessionID: longID, MachineID: "m1"}, kvchunktest.Topics("long", 400))
			if !errors.Is(err, bus.ErrRefused) {
				t.Fatalf("the write of a session id of %d bytes answered %v, want a bus.ErrRefused", len(longID), err)
			}
			return err
		},
		"by the guard, whose subject cannot be read": func() error {
			const key = "ses_head_unreadable"
			stream, subject := interestSubject(key)
			useKV(t, reg, legacy)
			reg.interestRequests = &claimGuardFixture{conn: conn, stream: stream, subject: subject, answers: map[string][]string{
				claimStreamInfo: {claimLeaderInfo(t, stream, subject)},
				claimMessageGet: {claimNoMessage},
			}}
			defer func() { reg.interestRequests = nil }()
			_, err := reg.Upsert(Interest{SessionID: key, MachineID: "m1"}, kvchunktest.Topics("unreadable", 400))
			if !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("the write over a subject the leader lists and cannot read answered %v, want ErrUnreadableSubject", err)
			}
			return err
		},
		"as outrun, with no value held after it": func() error {
			useKV(t, reg, headRefusingKeyValue{KeyValue: legacy, key: "ses_head_outrun", refusal: errOutrunRefused})
			_, err := reg.Upsert(Interest{SessionID: "ses_head_outrun", MachineID: "m1"}, kvchunktest.Topics("outrun", 400))
			if !errors.Is(err, bus.ErrWriteUnknown) {
				t.Fatalf("the write the stream refused as outrun, over a subject that holds no value, answered %v, want ErrWriteUnknown", err)
			}
			return err
		},
	} {
		err := write()
		t.Logf("the head refused %s: %v", what, err)
		if chunks := kvchunktest.LiveChunkKeys(t, kv); len(chunks) != 0 {
			t.Fatalf("after its head was refused %s the bucket still holds chunks %v", what, chunks)
		}
	}
}

func TestTheChunkCopysFenceStaysBoundedAcrossRewrites(t *testing.T) {
	t.Parallel()
	conn := kvchunktest.SmallPayloadNATS(t)
	reg := openRegistry(t, conn)
	kv := rawInterests(t, conn)
	const rewrites = 8
	for rewrite := range rewrites {
		label := []string{"even", "odd"}[rewrite%2]
		if _, err := reg.Upsert(Interest{SessionID: "ses_rewritten_often", MachineID: "m1"}, kvchunktest.Topics(label, 400)); err != nil {
			t.Fatalf("rewrite %d: %v", rewrite, err)
		}
		if _, err := reg.removeInterestTopics(t.Context(), "ses_rewritten_often", kvchunktest.Topics(label, 400)[200:], nil); err != nil {
			t.Fatalf("rewrite %d, its shrink: %v", rewrite, err)
		}
	}
	live := len(kvchunktest.LiveChunkKeys(t, kv))
	if live == 0 {
		t.Fatal("the bucket holds no chunk, so the case rewrote no chunked record")
	}
	revision := putInterest(t, kv, Interest{SessionID: "ses_after_the_rewrites", MachineID: "m1", Topics: []string{"notifications.team.after"}}, reg.now)
	awaitInterestApplied(t, reg, "ses_after_the_rewrites", revision)
	reg.mu.RLock()
	fenced := reg.chunks.Fenced()
	reg.mu.RUnlock()
	t.Logf("after %d rewrites the bucket holds %d chunks and the chunk copy's fence %d keys", 2*rewrites, live, fenced)
	if fenced > live {
		t.Fatalf("after %d rewrites the chunk copy's fence holds %d keys, want at most the %d chunks the bucket holds", 2*rewrites, fenced, live)
	}
}

func TestAReaperCycleThatAFailedLookupEndsSaysSoAndTheNextCycleDoesItsWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, session, topic string }{
		{"a stop", "ses_lookup_stop", stoppedTestTopic},
		{"a delete", "ses_lookup_delete", "notifications.agent.ses_lookup_delete"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lookups := testnats.StartFailedLookups(t, testnats.URL(t), "$KV."+bus.InterestBucket+"."+row.session)
			conn := bustest.Fixture(bustest.HeldClient(t, lookups.URL()).Connection())
			fake := clocktest.New(registryClockStart)
			logs, logger := ownLogs()
			reg := openRegistry(t, conn, WithClock(fake.Now), WithTimerClock(fake), WithLogger(logger))
			upsertOrFail(t, reg, row.session, row.topic)
			fake.Advance(InterestReapAllowance(InterestReapGrace) + time.Millisecond)
			ctx, stop := context.WithCancel(t.Context())
			const interval = time.Minute
			first := fake.Now().Add(interval)
			done := reg.StartReaper(ctx, func(string) (bool, error) { return false, nil }, interestLastWrite(reg), interval, InterestReapGrace)
			t.Cleanup(func() {
				stop()
				testwait.Receive(t, "the reaper loop's end after its context ended", done)
			})
			fake.AwaitArmedAt(t, "the reaper loop's first tick", first)

			lookups.Fail()
			fake.Advance(interval)
			fake.AwaitArmedAt(t, "the tick after the cycle whose lookup failed", first.Add(interval))
			lookups.Mend(t)

			if line := logLine(t, logs, "reaper cycle failed"); !strings.Contains(line, "level=ERROR") || !strings.Contains(line, testnats.LookupFailed) {
				t.Fatalf("the cycle whose lookup failed logged %s; want an ERROR naming %q", line, testnats.LookupFailed)
			}
			if kept, _, err := reg.RefreshAt(t.Context(), row.session); err != nil || kept.Stopped {
				t.Fatalf("after the cycle whose lookup failed the bucket holds %+v (%v), want the row as it was", kept, err)
			}

			fake.Advance(interval)
			fake.AwaitArmedAt(t, "the tick after the next cycle", first.Add(2*interval))
			left, _, err := reg.RefreshAt(t.Context(), row.session)
			if row.topic == stoppedTestTopic && (err != nil || !left.Stopped) || row.topic != stoppedTestTopic && !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("after the next cycle the bucket holds %+v (%v), want %s done:\n%s", left, err, row.name, logs.String())
			}
		})
	}
}
