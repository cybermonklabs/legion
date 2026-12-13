//go:build unix

package held

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seqRig is a held bucket on a NATS of the test's own, read through a bus client as the processor
// reads it, and a peer store that writes it as another processor would: no write of the peer moves
// the epochs of a store under test.
type seqRig struct {
	rig  *intaketest.Rig
	kv   bus.KeyValue
	clk  *clocktest.Fake
	peer *Store
}

func newSeqRig(t *testing.T) *seqRig {
	t.Helper()
	rig := intaketest.NewRig(t)
	client := bustest.HeldClient(t, rig.URL, bus.WithStreamMessageReads(),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	kv, err := bus.OpenKeyValue(t.Context(), client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	peer, err := Open(kv, clk)
	if err != nil {
		t.Fatal(err)
	}
	return &seqRig{rig: rig, kv: kv, clk: clk, peer: peer}
}

// hold writes a held record of route and sender through the peer and answers it as stored.
func (r *seqRig) hold(t *testing.T, route delivery.Route, sender string) storedRecord {
	t.Helper()
	d := intaketest.Delivery(route, sender, nil)
	if written, err := r.peer.Hold(t.Context(), d, ReasonRefused); err != nil || !written {
		t.Fatalf("peer hold of %s: written=%v, %v", sender, written, err)
	}
	stored, err := r.peer.read(t.Context(), Key(intaketest.Identity(t, d.Route, d.SenderID, d.Digest)))
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// move rewrites record's next try through the peer, which stores its key again past every message
// before it, and answers the record as stored.
func (r *seqRig) move(t *testing.T, record storedRecord, nextTry time.Time) storedRecord {
	t.Helper()
	receipt := intaketest.Identity(t, record.Delivery.Route, record.Delivery.SenderID, record.Delivery.Digest)
	if err := r.peer.SetNextTry(t.Context(), receipt, nextTry); err != nil {
		t.Fatal(err)
	}
	moved, err := r.peer.read(t.Context(), record.key)
	if err != nil {
		t.Fatal(err)
	}
	if moved.revision <= record.revision {
		t.Fatalf("the peer's write of %s stayed at revision %d", record.key, moved.revision)
	}
	return moved
}

// open opens a store under test on legacy, a wrapper of the rig's handle.
func (r *seqRig) open(t *testing.T, legacy nats.KeyValue, options ...OpenOption) *Store {
	t.Helper()
	store, err := Open(bus.NewKeyValue(legacy, r.kv.WatchHandle(), r.kv.Streams()), r.clk, options...)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// seqIndexed is store's hint for key, and whether it holds one.
func seqIndexed(store *Store, key string) (indexEntry, bool) {
	id, _ := identify(key)
	store.mu.Lock()
	defer store.mu.Unlock()
	h, ok := store.index.find(id)
	if !ok {
		return indexEntry{}, false
	}
	return *store.index.entry(h), true
}

// requireHint fails the test unless store's hint for r's key is r's revision and next try.
func requireHint(t *testing.T, store *Store, r storedRecord) {
	t.Helper()
	got, ok := seqIndexed(store, r.key)
	if !ok || got.revision != r.revision || got.due != exact(r.NextTry) {
		t.Fatalf("hint of %s: indexed=%v revision=%d due=%v; want revision %d due %v", r.key, ok, got.revision, got.due.time(), r.revision, r.NextTry)
	}
}

// seqBarrier pauses a scan at the points a row arms, each once: after the leader read that answers
// afterKey, and before the first read at or after sequence from. A pause closes its paused channel
// and holds the read until its release channel closes or the read's context ends. A row arms a
// point only while no scan runs.
type seqBarrier struct {
	nats.KeyValue
	kv                        bus.KeyValue
	afterKey                  string
	from                      uint64
	afterPaused, afterRelease chan struct{}
	fromPaused, fromRelease   chan struct{}
	afterOnce, fromOnce       atomic.Bool
}

func newSeqBarrier(kv bus.KeyValue) *seqBarrier {
	return &seqBarrier{KeyValue: kv.Legacy(), kv: kv,
		afterPaused: make(chan struct{}), afterRelease: make(chan struct{}),
		fromPaused: make(chan struct{}), fromRelease: make(chan struct{})}
}

func (b *seqBarrier) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	if b.from != 0 && seq >= b.from && b.fromOnce.CompareAndSwap(false, true) {
		if err := holdRead(ctx, b.fromPaused, b.fromRelease); err != nil {
			return nil, err
		}
	}
	entry, err := b.kv.NextFromLeader(ctx, filter, seq)
	if err == nil && b.afterKey != "" && entry.Key() == b.afterKey && b.afterOnce.CompareAndSwap(false, true) {
		if err := holdRead(ctx, b.afterPaused, b.afterRelease); err != nil {
			return nil, err
		}
	}
	return entry, err
}

func holdRead(ctx context.Context, paused, release chan struct{}) error {
	close(paused)
	select {
	case <-release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// One scan of each route indexes every writer's record the route holds, at the revision and next
// try the leader answers, and nothing else: no delete or purge marker, no put the server stored
// under a held key as its answer to a direct get, no key whose token names no receipt (which it
// logs and leaves) and no hint the store held for a key the bucket no longer holds. It erases
// nothing from KV: each of those messages is still there after the scan.
func TestAScanIndexesEveryLiveRecordOfBothRoutesAndNothingElse(t *testing.T) {
	r := newSeqRig(t)
	var live []storedRecord
	for i := range 20 {
		for _, route := range delivery.Routes() {
			live = append(live, r.hold(t, route, fmt.Sprintf("enumerate-%s-%02d", route, i)))
		}
	}
	gone := []storedRecord{
		r.hold(t, delivery.GitHub, "enumerate-deleted"),
		r.hold(t, delivery.GitHub, "enumerate-purged"),
		r.hold(t, delivery.Slack, "enumerate-slack-deleted"),
	}
	for _, g := range []storedRecord{gone[0], gone[2]} {
		if err := r.kv.DeleteExact(g.key, g.revision); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.kv.Purge(gone[1].key); err != nil {
		t.Fatal(err)
	}
	const invalid = "github.not-a-receipt-token"
	if _, err := r.kv.Put(invalid, []byte("not a record")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.kv.Put(bus.IntakeHeldFenceKey, []byte("fence")); err != nil {
		t.Fatal(err)
	}
	copiedReceipt := intaketest.Identity(t, delivery.GitHub, "enumerate-server-copy", intaketest.Delivery(delivery.GitHub, "enumerate-server-copy", nil).Digest)
	copiedKey := Key(copiedReceipt)
	copied := testnats.ServerCopiesKey(t, r.rig.Conn, bus.IntakeHeldBucket, copiedKey, bus.IntakeHeldBucket, bus.IntakeHeldFenceKey)
	ghost := intaketest.Delivery(delivery.Slack, "enumerate-ghost", nil)
	ghostKey := Key(intaketest.Identity(t, ghost.Route, ghost.SenderID, ghost.Digest))

	logs := new(bytes.Buffer)
	store := r.open(t, r.kv.Legacy(), WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	// Hints a store can hold from before: one for a key the bucket never held, and one for a
	// record a peer has since deleted.
	store.remember(storedRecord{Record: Record{Delivery: ghost, Reason: ReasonRefused, NextTry: r.clk.Now()}, revision: 1, key: ghostKey})
	store.remember(gone[0])
	if err := ProofRefresh(t.Context(), store); err != nil {
		t.Fatal(err)
	}

	for _, record := range live {
		requireHint(t, store, record)
	}
	for _, key := range []string{gone[0].key, gone[1].key, gone[2].key, copiedKey, ghostKey} {
		if _, ok := seqIndexed(store, key); ok {
			t.Errorf("%s is indexed, want no hint for a key that holds no writer's record", key)
		}
	}
	if got := ProofIndexEntries(store); got != len(live) {
		t.Errorf("indexed %d entries, want the %d live records", got, len(live))
	}
	if !strings.Contains(logs.String(), "intake held skipped a key whose token is not a valid 32-byte receipt token for its route") {
		t.Errorf("the scan did not log the key with an invalid token: %s", logs)
	}
	entry, err := r.kv.GetFromLeader(t.Context(), invalid)
	if err != nil || string(entry.Value()) != "not a record" {
		t.Errorf("the key with an invalid token = %v, %v; want it left as written", entry, err)
	}
	if got := testnats.LastSequence(t, r.rig.Conn, bus.IntakeHeldBucket, copiedKey); got != copied {
		t.Errorf("the server-written message of %s is at sequence %d, want it left at %d", copiedKey, got, copied)
	}
	for _, g := range gone {
		if got := testnats.LastSequence(t, r.rig.Conn, bus.IntakeHeldBucket, g.key); got <= g.revision {
			t.Errorf("the marker of %s is at sequence %d, want it left after the record's %d", g.key, got, g.revision)
		}
	}
}

// A peer that rewrites a record while a scan is under way stores the record's key past the last
// sequence the scan began walking to, and the record's old message leaves the stream before the
// walk reaches it; a record a peer writes then is stored past that sequence too. The scan walks the
// sequences written since it began (the tail), so it keeps the rewritten record's hint at its new
// revision and next try and indexes the new record. Control: without the tail the new record has
// no hint after the scan.
func TestARecordAPeerWritesDuringAScanIsIndexedByItsTail(t *testing.T) {
	r := newSeqRig(t)
	a := r.hold(t, delivery.GitHub, "tail-a")
	b := r.hold(t, delivery.GitHub, "tail-b")
	c := r.hold(t, delivery.GitHub, "tail-c")
	barrier := newSeqBarrier(r.kv)
	store := r.open(t, barrier)
	ProofRefreshReads(store, 1)
	route := routeNumber(delivery.GitHub)
	if err := store.refreshRoute(t.Context(), route); err != nil {
		t.Fatal(err)
	}

	barrier.afterKey = a.key
	scanned := make(chan error, 1)
	go func() { scanned <- store.refreshRoute(t.Context(), route) }()
	testwait.Receive(t, "the scan paused after its first read", barrier.afterPaused)
	moved := r.move(t, c, c.NextTry.Add(time.Hour))
	d := r.hold(t, delivery.GitHub, "tail-d")
	close(barrier.afterRelease)
	if err := testwait.Receive(t, "the scan", scanned); err != nil {
		t.Fatal(err)
	}
	for _, record := range []storedRecord{a, b, moved, d} {
		requireHint(t, store, record)
	}
}

// A record a peer rewrites once during the walk and again during the tail, before the tail reaches
// it, is in neither: its message left the walk's range, and then the tail's. The scan reads an
// entry it did not visit from the leader before it erases it, so the record keeps its hint, at its
// newest revision and next try. Control: a scan that erases what it did not visit loses the record's
// hint until the next scan.
func TestARecordMovedPastBothWalksIsReadBeforeItsHintIsErased(t *testing.T) {
	r := newSeqRig(t)
	a := r.hold(t, delivery.GitHub, "twice-a")
	r.hold(t, delivery.GitHub, "twice-b")
	c := r.hold(t, delivery.GitHub, "twice-c")
	barrier := newSeqBarrier(r.kv)
	store := r.open(t, barrier)
	ProofRefreshReads(store, 1)
	route := routeNumber(delivery.GitHub)
	if err := store.refreshRoute(t.Context(), route); err != nil {
		t.Fatal(err)
	}
	state, err := r.kv.ReadStreamState(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	barrier.afterKey = a.key
	barrier.from = state.LastSeq + 1
	scanned := make(chan error, 1)
	go func() { scanned <- store.refreshRoute(t.Context(), route) }()
	testwait.Receive(t, "the scan paused after its first read", barrier.afterPaused)
	once := r.move(t, c, c.NextTry.Add(time.Hour))
	d := r.hold(t, delivery.GitHub, "twice-d")
	close(barrier.afterRelease)
	testwait.Receive(t, "the scan paused before its tail's first read", barrier.fromPaused)
	twice := r.move(t, once, once.NextTry.Add(time.Hour))
	close(barrier.fromRelease)
	if err := testwait.Receive(t, "the scan", scanned); err != nil {
		t.Fatal(err)
	}
	requireHint(t, store, twice)
	requireHint(t, store, d)
}

// A scan whose bucket's stream is deleted and created again while it runs read two streams, and
// verified neither: it fails, discarding the route's hints, and the claim a timer holds survives
// the discard, so a following scan cannot queue that record a second time.
func TestAScanWhoseStreamIsCreatedAgainFailsAndDiscardsItsHints(t *testing.T) {
	r := newSeqRig(t)
	a := r.hold(t, delivery.GitHub, "generation-a")
	r.hold(t, delivery.GitHub, "generation-b")
	barrier := newSeqBarrier(r.kv)
	store := r.open(t, barrier)
	route := routeNumber(delivery.GitHub)
	if err := store.refreshRoute(t.Context(), route); err != nil {
		t.Fatal(err)
	}
	owner, err := store.beginOwner()
	if err != nil {
		t.Fatal(err)
	}
	defer store.endOwner(owner)
	r.clk.Advance(Backoff(0) + time.Nanosecond)
	claimed, ok := store.claimNext(owner, route, r.clk.Now())
	if !ok {
		t.Fatal("no due hint to claim")
	}

	barrier.afterKey = a.key
	scanned := make(chan error, 1)
	go func() { scanned <- store.refreshRoute(t.Context(), route) }()
	testwait.Receive(t, "the scan paused after its first read", barrier.afterPaused)
	if err := r.rig.JS.DeleteKeyValue(bus.IntakeHeldBucket); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rig.JS.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.IntakeHeldBucket, History: 1, Storage: nats.FileStorage}); err != nil {
		t.Fatal(err)
	}
	close(barrier.afterRelease)
	err = testwait.Receive(t, "the scan", scanned)
	if err == nil || !strings.Contains(err.Error(), "created again") {
		t.Fatalf("a scan across two streams = %v, want it to fail naming the stream created again", err)
	}
	if got := ProofIndexEntries(store); got != 0 {
		t.Fatalf("the failed scan left %d hints, want the route's hints discarded", got)
	}
	store.mu.Lock()
	kept := false
	for _, c := range store.claims[route-1] {
		kept = kept || sameClaim(c, claimed)
	}
	store.mu.Unlock()
	if !kept {
		t.Fatal("the discard dropped the timer's claim")
	}
	store.releaseClaim(claimed)
}

// A writer's put that does not validate fails the scan, which logs it at ERROR, discards the
// route's hints and leaves the record in KV as it was: no reader may treat a corrupt record as
// absent, and none may delete it.
func TestACorruptHeldRecordFailsTheScanAndStaysInKV(t *testing.T) {
	r := newSeqRig(t)
	valid := r.hold(t, delivery.GitHub, "corrupt-valid")
	corrupt := intaketest.Delivery(delivery.GitHub, "corrupt-record", nil)
	corruptKey := Key(intaketest.Identity(t, corrupt.Route, corrupt.SenderID, corrupt.Digest))
	revision, err := r.kv.Put(corruptKey, []byte("not a gob record"))
	if err != nil {
		t.Fatal(err)
	}
	logs := new(bytes.Buffer)
	store := r.open(t, r.kv.Legacy(), WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	store.remember(valid)
	err = store.refreshRoute(t.Context(), routeNumber(delivery.GitHub))
	if err == nil || errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a scan over a corrupt record = %v, want it to fail and not as an absence", err)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"intake held record invalid"`) {
		t.Errorf("the scan did not log the corrupt record at ERROR: %s", logs)
	}
	if got := ProofIndexEntries(store); got != 0 {
		t.Errorf("the failed scan left %d hints, want the route's hints discarded", got)
	}
	after, err := r.kv.GetFromLeader(t.Context(), corruptKey)
	if err != nil || after.Revision() != revision || string(after.Value()) != "not a gob record" {
		t.Fatalf("the corrupt record after the scan = %v, %v; want it unchanged at revision %d", after, err, revision)
	}
	if _, err := r.peer.read(t.Context(), valid.key); err != nil {
		t.Fatalf("the valid record after the scan: %v", err)
	}
}

// seqHold holds every leader read of a scan but its first until the read's context ends, counting
// those in flight: full closes once want of them are.
type seqHold struct {
	nats.KeyValue
	kv      bus.KeyValue
	want    int64
	holding atomic.Bool
	located atomic.Bool
	active  atomic.Int64
	once    sync.Once
	full    chan struct{}
}

func (h *seqHold) NextFromLeader(ctx context.Context, filter string, seq uint64) (nats.KeyValueEntry, error) {
	entry, err := h.kv.NextFromLeader(ctx, filter, seq)
	if !h.holding.Load() || h.located.CompareAndSwap(false, true) || err != nil {
		return entry, err
	}
	if h.active.Add(1) >= h.want {
		h.once.Do(func() { close(h.full) })
	}
	defer h.active.Add(-1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// A scan cancelled with every worker's read in flight returns the cancellation only once every
// worker has returned, discards the route's hints, which it could not verify, and leaves every
// record in KV; the claim a timer holds survives the discard.
func TestACancelledScanJoinsItsWorkersAndDiscardsItsHints(t *testing.T) {
	r := newSeqRig(t)
	const records = 4 * RefreshReadsPerRoute
	for i := range records {
		r.hold(t, delivery.GitHub, fmt.Sprintf("cancel-%03d", i))
	}
	hold := &seqHold{KeyValue: r.kv.Legacy(), kv: r.kv, want: RefreshReadsPerRoute, full: make(chan struct{})}
	store := r.open(t, hold)
	route := routeNumber(delivery.GitHub)
	if err := store.refreshRoute(t.Context(), route); err != nil {
		t.Fatal(err)
	}
	if got := ProofIndexEntries(store); got != records {
		t.Fatalf("the first scan indexed %d records, want %d", got, records)
	}
	owner, err := store.beginOwner()
	if err != nil {
		t.Fatal(err)
	}
	defer store.endOwner(owner)
	r.clk.Advance(Backoff(0) + time.Nanosecond)
	claimed, ok := store.claimNext(owner, route, r.clk.Now())
	if !ok {
		t.Fatal("no due hint to claim")
	}

	hold.holding.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scanned := make(chan error, 1)
	go func() { scanned <- store.refreshRoute(ctx, route) }()
	testwait.Receive(t, "every worker's read in flight", hold.full)
	cancel()
	if err := testwait.Receive(t, "the cancelled scan", scanned); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled scan = %v, want context.Canceled", err)
	}
	if got := hold.active.Load(); got != 0 {
		t.Fatalf("%d reads were still in flight when the cancelled scan returned", got)
	}
	if got := ProofIndexEntries(store); got != 0 {
		t.Fatalf("the cancelled scan left %d hints, want the route's hints discarded", got)
	}
	store.mu.Lock()
	kept := false
	for _, c := range store.claims[route-1] {
		kept = kept || sameClaim(c, claimed)
	}
	store.mu.Unlock()
	if !kept {
		t.Fatal("the discard dropped the timer's claim")
	}
	store.releaseClaim(claimed)
	listed, err := store.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != records {
		t.Fatalf("KV holds %d records after the cancelled scan, want all %d", len(listed), records)
	}
}
