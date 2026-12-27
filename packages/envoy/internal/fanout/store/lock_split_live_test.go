//go:build natslive

package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A copy stores while a state batch waits for its answer: the copy writer reads the mailbox fence
// under the owner's fence lock, which no state batch holds. Owner A advances to a source and
// commits it while the proxy holds back the batch's commit; A's copy of the source lands while the
// commit still waits for its answer, and the checkpoint lands once the proxy releases the commit.
func TestACopyStoresWhileAStateBatchWaitsForItsAnswer(t *testing.T) {
	w := startWorld(t)
	const p = 1
	a, _, proxy := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, cw, src.Seq), nil); err != nil {
		t.Fatalf("advance A to %d: %v", src.Seq, err)
	}
	held := proxy.Withhold(stateSubject(listenerwire.CheckpointKey(p)), "Nats-Batch-Commit")
	t.Cleanup(held.Release)
	committed := make(chan error, 1)
	go func() { committed <- a.Checkpoint(context.Background()) }()
	testwait.Receive(t, "the checkpoint's commit, held back", held.Held())
	stored := make(chan error, 1)
	go func() {
		_, err := cw.Store(testnats.Context(t), copyTo(src, sid(p), ctxN(1)), src)
		stored <- err
	}()
	if err := testwait.Receive(t, "the copy of the source", stored); err != nil {
		t.Fatalf("the copy while the commit waited for its answer: %v", err)
	}
	select {
	case err := <-committed:
		t.Fatalf("the commit answered %v before the copy was stored: the copy waited for the state batch", err)
	default:
	}
	held.Release()
	if err := testwait.Receive(t, "the checkpoint's commit after its release", committed); err != nil {
		t.Fatalf("the checkpoint after the release: %v", err)
	}
	w.awaitCheckpoint(t, p, src.Seq)
}

// A copy during a fence write waits until that write lands: a refresh holds the owner's fence lock
// alone from its first write to its last, and the copy writer reads the mailbox fence under it.
// Owner A refreshes its fences while the proxy holds back the store of its new mailbox-fence
// version for half a second, within that store's own 1 s wait, so the store is answered and never
// taken for one whose outcome is unknown; A's copy of a source does not return while the store is
// held, and once the proxy releases it the copy lands under the new version, and A has not stopped.
func TestACopyDuringAFenceWriteWaitsForItToLand(t *testing.T) {
	w := startWorld(t)
	const p = 1
	a, _, proxy := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	before := a.MailboxFence().Seq
	held := proxy.Withhold(native.MailboxFenceSubject(p), "")
	t.Cleanup(held.Release)
	refreshed := make(chan error, 1)
	go func() { refreshed <- a.RefreshFences(context.Background()) }()
	testwait.Receive(t, "the store of the new mailbox-fence version, held back", held.Held())
	type result struct {
		seq uint64
		err error
	}
	stored := make(chan result, 1)
	go func() {
		seq, err := cw.Store(testnats.Context(t), copyTo(src, sid(p), ctxN(1)), src)
		stored <- result{seq, err}
	}()
	if r, returned := testwait.Within(stored, 500*time.Millisecond); returned {
		t.Fatalf("the copy answered %d, %v while the fence write was held: it read the fence without waiting for the write", r.seq, r.err)
	}
	held.Release()
	if err := testwait.Receive(t, "the refresh after its release", refreshed); err != nil {
		t.Fatalf("the refresh: %v", err)
	}
	r := testwait.Receive(t, "the copy after the fence write landed", stored)
	if r.err != nil {
		t.Fatalf("the copy after the fence write landed: %v", r.err)
	}
	after := a.MailboxFence().Seq
	if after <= before {
		t.Fatalf("the mailbox fence is at %d after the refresh, want past %d", after, before)
	}
	msg := w.requireOneMessage(t, copyTo(src, sid(p), ctxN(1)).Mailbox, r.seq)
	if got := msg.Header[native.HeaderNatsExpectedLastSubjectSequence]; len(got) != 1 || got[0] != native.FormatSequence(after) {
		t.Fatalf("the copy names the fence sequence %q, want the new version's %d", got, after)
	}
	if err := a.Err(); err != nil {
		t.Fatalf("A stopped: %v", err)
	}
}

// After a lost term, a copy during a pending checkpoint is refused and the owner stops: the copy
// waits for no state batch, so it meets the new term's mailbox fence at once. Owner A advances to a
// source and commits it while the proxy holds back the batch's commit; contender B takes the owner
// key and installs its fences; A's copy of the source is refused, and once the proxy releases the
// commit, its failure reads the owner key moved and A stops (store.ErrStateWriteRefused).
func TestAfterALostTermACopyDuringAPendingCheckpointIsRefusedAndTheOwnerStops(t *testing.T) {
	w := startWorld(t)
	const p = 1
	a, _, proxy := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, cw, src.Seq), nil); err != nil {
		t.Fatalf("advance A to %d: %v", src.Seq, err)
	}
	held := proxy.Withhold(stateSubject(listenerwire.CheckpointKey(p)), "Nats-Batch-Commit")
	t.Cleanup(held.Release)
	committed := make(chan error, 1)
	go func() { committed <- a.Checkpoint(context.Background()) }()
	testwait.Receive(t, "the checkpoint's commit, held back", held.Held())
	b, _, _ := w.contender(t, 1, config(p, holderB))
	defer b.Close()
	takeKey(t, b)
	installBoth(t, b)
	stored := make(chan error, 1)
	go func() {
		_, err := cw.Store(testnats.Context(t), copyTo(src, sid(p), ctxN(1)), src)
		stored <- err
	}()
	if err := testwait.Receive(t, "A's copy under the lost term", stored); err == nil {
		t.Fatal("A's copy under its mailbox fence was stored after B installed its own")
	}
	select {
	case err := <-committed:
		t.Fatalf("the commit answered %v before the copy: the copy waited for the state batch", err)
	default:
	}
	held.Release()
	requireStop(t, "A's checkpoint after B took the owner key", testwait.Receive(t, "A's checkpoint to answer", committed), store.ErrStateWriteRefused)
	requireStop(t, "A", a.Err(), store.ErrStateWriteRefused)
}

// A new nonce key waits while the write under another nonce the owner recorded is unconfirmed, and
// writes that need no nonce go on. Owner A's copies of two sources each meet a foreign duplicate. The
// first records its nonce and its nonced republish, which the proxy holds back, has no answer: A
// creates no nonce key for the second and answers store.ErrUndecided, and stores a copy of a third
// source that needs none. Once the first's republish is confirmed, the second records its nonce and
// lands.
func TestANewNonceKeyWaitsWhileAnotherNoncedWriteIsUnconfirmed(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, proxy := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	first := w.storedSource(t, w.source(t, p))
	second := w.storedSource(t, w.source(t, p))
	third := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, cw, first.Seq-1)
	writeA, writeB, writeC := copyTo(first, sid(p), ctxN(1)), copyTo(second, sid(p), ctxN(2)), copyTo(third, sid(p), ctxN(3))
	idA := copyIDOf(t, digestOf(t, "", native.PositionPublicationID(first.StreamID, first.Seq), first.Subject), writeA.Mailbox)
	idB := copyIDOf(t, digestOf(t, "", native.PositionPublicationID(second.StreamID, second.Seq), second.Subject), writeB.Mailbox)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+idA)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+idB)
	held := proxy.Withhold(writeA.Mailbox, native.FanoutMsgIDPrefix+idA+":")
	t.Cleanup(held.Release)

	ctx, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
	_, err := cw.Store(ctx, writeA, first)
	cancel()
	if err == nil {
		t.Fatal("the first copy's held republish answered")
	}
	if keys := w.nonceKeys(t, p); len(keys) != 1 || keys[idA].Nonce == "" {
		t.Fatalf("after the first copy's republish the nonce keys are %+v, want %s's alone", keys, idA)
	}
	if _, err := cw.Store(testnats.Context(t), writeB, second); !errors.Is(err, store.ErrUndecided) {
		t.Fatalf("the second copy answered %v while the first's nonced write was unconfirmed, want store.ErrUndecided", err)
	}
	if keys := w.nonceKeys(t, p); len(keys) != 1 {
		t.Fatalf("while the first copy's nonced write was unconfirmed the nonce keys are %+v, want %s's alone", keys, idA)
	}
	storeOne(t, cw, writeC, third)

	held.Release()
	// The released republish is still being stored when a send under its id arrives, which the
	// stream refuses as in process (JetStream 10158); the partition sends a refused copy again at
	// its retry interval, and so does the test.
	const duplicateInProcess = 10158
	landed := testwait.Until(t, "the first copy to land once its republish was released", func() (error, bool) {
		_, err := cw.Store(testnats.Context(t), writeA, first)
		var answer *jetstream.APIError
		return err, !errors.As(err, &answer) || answer.ErrorCode != duplicateInProcess
	})
	if landed != nil {
		t.Fatalf("the first copy answered %v once its republish was released", landed)
	}
	storeOne(t, cw, writeB, second)
	if keys := w.nonceKeys(t, p); len(keys) != 2 || keys[idB].Nonce == "" {
		t.Fatalf("after the first copy was confirmed the nonce keys are %+v, want %s's and %s's", keys, idA, idB)
	}
}

// Progress over more keys than one batch takes lands in order, the checkpoint only in the last
// batch: no checkpoint lands ahead of the state it covers. Owner A advances to one source with 900
// state keys and to a later one with 900 others, then commits: every key of the first advance is
// stored before every key of the second, and the checkpoint, which names the later source, after
// all of them.
func TestProgressOverManyKeysLandsInOrderWithTheCheckpointLast(t *testing.T) {
	w := startWorld(t)
	const p = 1
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	s1, s2 := w.source(t, p), w.source(t, p)
	keys := func(from int) map[string][]byte {
		state := map[string][]byte{}
		for i := from; i < from+900; i++ {
			state[fmt.Sprintf("%sses_many.%064x", store.ContextPrefix(p), i)] = stateValue(t, uint64(i+1))
		}
		return state
	}
	first, second := keys(0), keys(900)
	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s1), first); err != nil {
		t.Fatalf("advance A to %d with 900 keys: %v", s1, err)
	}
	if err := a.Advance(testnats.Context(t), w.checkpointAt(t, a, nil, s2), second); err != nil {
		t.Fatalf("advance A to %d with 900 more keys: %v", s2, err)
	}
	if err := a.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatalf("commit A's progress: %v", err)
	}
	checkpoint, ok := w.checkpoint(t, p)
	if !ok || checkpoint.SourceSeq != s2 {
		t.Fatalf("the checkpoint is %+v, want the one at %d", checkpoint, s2)
	}
	_, at, _ := w.stateAt(t, listenerwire.CheckpointKey(p))
	lastFirst, firstSecond := uint64(0), uint64(0)
	for key := range first {
		_, seq, ok := w.stateAt(t, key)
		if !ok {
			t.Fatalf("%s of the first advance was not stored", key)
		}
		lastFirst = max(lastFirst, seq)
	}
	for key := range second {
		_, seq, ok := w.stateAt(t, key)
		if !ok {
			t.Fatalf("%s of the second advance was not stored", key)
		}
		if seq > at {
			t.Fatalf("%s is stored at %d, after the checkpoint at %d that covers it", key, seq, at)
		}
		if firstSecond == 0 || seq < firstSecond {
			firstSecond = seq
		}
	}
	if lastFirst > firstSecond {
		t.Fatalf("a key of the first advance is stored at %d, after a key of the second at %d", lastFirst, firstSecond)
	}
}
