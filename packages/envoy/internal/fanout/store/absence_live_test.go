//go:build natslive

package store_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A fence refresh's read of partition 0's control fence before its stores takes the fence as
// holding no version only where ENVOY_CONTROL's leader lists none on its subject. While the rig's
// proxy answers each read of the fence's newest version "no message", as a leader that cannot load
// it does, the leader's index still lists the subject: the read is an unreadable subject
// (bus.ErrUnreadableSubject), counted once under writer fanout in ENVOY_CONTROL's series, and the
// refresh stops the owner as at any failed read (store.ErrFenceWriteFailed), never as an owner
// whose fence a restore took back (store.ErrRestored).
func TestARefreshWhoseControlFenceReadMissesWhileListedTakesNoRestore(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	cfg, registry := guarded(0, holderA)
	conn, _, proxy := w.fanout(t, 0)
	owner, err := store.Acquire(ctx, conn, cfg)
	if err != nil {
		t.Fatalf("acquire partition 0: %v", err)
	}
	unread := proxy.NoMessageAnswers(t, fanouttest.MessageGet(topology.ControlStream), lastBySubject(store.ControlFenceSubject), testnats.UntilReleased)
	defer unread.Release()
	err = owner.RefreshFences(ctx)
	if !errors.Is(err, store.ErrFenceWriteFailed) || !errors.Is(err, store.ErrKeyUnavailable) || !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, store.ErrRestored) {
		t.Fatalf("the refresh whose control fence read answered no message while listed = %v, want store.ErrFenceWriteFailed over store.ErrKeyUnavailable and bus.ErrUnreadableSubject, not store.ErrRestored", err)
	}
	if count, _ := guardSeries(t, registry, topology.ControlStream); count != 1 {
		t.Fatalf("the unreadable series of %s under writer %s is %d, want 1", topology.ControlStream, guardWriter, count)
	}
}

// A takeover's proof takes ENVOY_NOTIFICATIONS as holding no authority index, or no pass record to
// read its projects' lines from, only where the stream's leader lists none on the subject. Owner A's
// pass stores an index listing acme.pub and a pass record; B takes partition 0 over, and once its
// takeover is stored the rig's proxy answers B's first two reads of the subject's newest message "no
// message", as a leader that cannot load it does, while the subject stays listed: B's pass is
// discarded over an unreadable subject (bus.ErrUnreadableSubject), counted once under writer fanout
// in ENVOY_NOTIFICATIONS' series, with B running, where a proof that took the subject as empty
// would go on with no listed key or no written line.
func TestAProofWhoseNewestReadMissesWhileListedIsDiscarded(t *testing.T) {
	for _, row := range []struct{ name, subject string }{
		{"the newest authority index", native.AuthorityIndexSubject},
		{"the newest pass record, for the projects' lines", native.AuthorityPassSubject},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			ctx := testnats.Context(t)
			a, _, _ := w.acquire(t, 0, config(0, holderA))
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			pass(t, authorityWriter(t, a, cipher, store.AuthorityConfig{}, "P01"))

			cfg, registry := guarded(0, holderB)
			conn, _, proxy := w.fanout(t, 1)
			b, err := store.Acquire(ctx, conn, cfg)
			if err != nil {
				t.Fatalf("acquire partition 0 as %s: %v", holderB, err)
			}
			writer := authorityWriter(t, b, cipher, store.AuthorityConfig{}, "P01")
			if err := writer.TakeOver(ctx); err != nil {
				t.Fatalf("B's takeover of the lead: %v", err)
			}
			unread := proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), lastBySubject(row.subject), 2)
			defer unread.Release()
			err = writer.Pass(ctx)
			if !errors.Is(err, bus.ErrUnreadableSubject) || b.Err() != nil {
				t.Fatalf("B's pass whose read of %s answered no message twice while listed = %v, owner's stop %v; want bus.ErrUnreadableSubject and no stop", row.subject, err, b.Err())
			}
			if count, _ := guardSeries(t, registry, bus.Stream); count != 1 {
				t.Fatalf("the unreadable series of %s under writer %s is %d, want 1", bus.Stream, guardWriter, count)
			}
		})
	}
}

// A pass's store of a project's visibility floor builds on the authority state envoy_fanout holds
// for the project, and takes the key as holding none only where envoy_fanout's leader lists none.
// Pass 1 stores K1's floor, private at 5; Dispatch raises K1 to 9, and the rig's proxy answers pass
// 2's first two reads of K1's authority state "no message", as a leader that cannot load it does,
// while the key stays listed: pass 2 is discarded over an unreadable subject
// (bus.ErrUnreadableSubject) with the owner running, and the key keeps its value, where a floor
// built over a state taken as absent would store a state that lost the rest of K1's.
func TestAFloorStoreWhoseStateReadMissesWhileListedStoresNothing(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "K1")
	cipher.dispatch.answer("K1", "acme/k1")
	m := startMembership(t)
	m.set("K1", "private", false, 5)
	a := m.writer(t, owner, cipher, store.AuthorityConfig{}, "K1")
	_, lines := w.visibilityPass(t, "pass 1", a)
	requireVisibility(t, "pass 1", lines, "K1", "private at 5")
	key := fanouttest.StateSubject(store.AuthorityKey(0, "K1"))
	before := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream, key)
	m.set("K1", "private", false, 9)
	unread := proxy.NoMessageAnswers(t, fanouttest.MessageGet(fanouttest.StateStream), lastBySubject(key), 2)
	defer unread.Release()
	if err := a.Pass(ctx); !errors.Is(err, bus.ErrUnreadableSubject) || owner.Err() != nil {
		t.Fatalf("pass 2 whose read of K1's authority state answered no message twice while listed = %v, owner's stop %v; want bus.ErrUnreadableSubject and no stop", err, owner.Err())
	}
	if after := fanouttest.LastOn(t, w.ops.Leader(fanouttest.StateStream), fanouttest.StateStream, key); after.Sequence != before.Sequence {
		t.Fatalf("K1's authority state moved from %d to %d over a read its leader could not answer, want it kept", before.Sequence, after.Sequence)
	}
}

// A head value lands where the newest record of notifications.envoy.context.> of a counted epoch
// names its revision or a later one, and the owner takes that subject as holding no such record
// only where ENVOY_NOTIFICATIONS' leader lists none under it. While the rig's proxy answers each
// read of the newest record there "no message", as a leader that cannot load it does, a counted
// record of the value's revision stays listed: the landing answers an unreadable subject
// (bus.ErrUnreadableSubject) and puts no sync record, where taking the subject as empty would put
// one.
func TestAHeadLandingWhoseRecordReadMissesWhileListedPutsNoSync(t *testing.T) {
	l := newHeadLanding(t)
	syncs := l.proxy.RecordPublishes(native.ContextSyncKeySubject)
	revision := l.create(t, "ses_landing_a", ctxN(1))
	l.sourced(t, revision)
	unread := l.proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), `"last_by_subj":"`+native.ContextPrefix+`\u003e"`, testnats.UntilReleased)
	defer unread.Release()
	if err := testwait.Receive(t, "the landing whose record read answers no message", l.await(t, []store.HeadKey{{Session: "ses_landing_a", Context: ctxN(1), Revision: revision}})); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the landing whose read of the newest context record answered no message while listed = %v, want bus.ErrUnreadableSubject", err)
	}
	if n := len(syncs.Publishes()); n != 0 {
		t.Fatalf("the owner put %d sync records over a record its leader could not answer; want none", n)
	}
}

// A broken lead's hold reads both pass subjects again (store.DamageCleared), and takes either as
// holding nothing only where its leader lists nothing there: a read that answers "no message"
// while the leader lists the subject, as a leader that cannot load it answers, is an unreadable
// subject (bus.ErrUnreadableSubject), counted once under writer fanout, and releases nothing,
// where taking ENVOY_CONTROL's pass subject as empty would answer the lead cleared.
func TestADamagedLeadReadThatMissesWhileListedReleasesNothing(t *testing.T) {
	for _, row := range []struct {
		name, stream, subject string
	}{
		{"ENVOY_CONTROL's pass subject", topology.ControlStream, store.ControlPassSubject},
		{"ENVOY_NOTIFICATIONS' pass subject", bus.Stream, native.AuthorityPassSubject},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			cipher := startCipher(t, "P01")
			cipher.dispatch.answer("P01", "acme/pub")
			owner, _, _ := w.acquire(t, 0, config(0, holderA))
			pass(t, authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01"))
			w.plantCopies(t, 2)
			b, _, _ := w.acquire(t, 1, config(0, holderB))
			err := authorityWriter(t, b, cipher, store.AuthorityConfig{}, "P01").TakeOver(testnats.Context(t))
			var damaged *store.DamagedError
			if !errors.As(err, &damaged) || damaged.Kind != store.DamageLead {
				t.Fatalf("the takeover over two planted copies = %v; want the damage stop of a broken lead", err)
			}
			cfg, registry := guarded(0, holderB)
			conn, _, proxy := w.fanout(t, 2)
			unread := proxy.NoMessageAnswers(t, fanouttest.MessageGet(row.stream), lastBySubject(row.subject), testnats.UntilReleased)
			defer unread.Release()
			cleared, err := store.DamageCleared(testnats.Context(t), conn, cfg.Unreadable, damaged)
			if cleared || !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("DamageCleared whose read of %s answered no message while listed = %t, %v; want not cleared, over bus.ErrUnreadableSubject", row.subject, cleared, err)
			}
			if count, _ := guardSeries(t, registry, row.stream); count != 1 {
				t.Fatalf("the unreadable series of %s under writer %s is %d, want 1", row.stream, guardWriter, count)
			}
		})
	}
}

// A writer's lane source has no block only where ENVOY_NOTIFICATIONS no longer holds it: below the
// stream's first sequence or on its deleted list. While the rig's proxy answers the read of a wake's
// header block by its sequence "no message", the stream still holds the wake, so the core's
// decision of it decides nothing (store.ErrUndecided), where taking the wake as gone would copy it
// nowhere; once the read is answered, the wake is copied once.
func TestALaneBlockReadThatMissesBelowTheStreamsEndDecidesNothing(t *testing.T) {
	w, core, blocks, proxy := laneBlockWorld(t)
	ctx := testnats.Context(t)
	brokerWake, err := native.BrokerWakeSubject(laneBlockSession)
	if err != nil {
		t.Fatal(err)
	}
	seq := w.laneBlockWake(t, brokerWake, 600)
	src := w.storedSource(t, seq)
	unread := proxy.NoMessageAnswers(t, notificationsGet, fmt.Sprintf(`{"seq":%d}`, seq), testnats.UntilReleased)
	if result, err := store.DecideLaneSource(ctx, blocks, core, src); !errors.Is(err, store.ErrUndecided) {
		t.Fatalf("the decision of the wake at %d whose block read answered no message = %+v, %v; want it undecided", seq, result, err)
	}
	unread.Release()
	result, err := store.DecideLaneSource(ctx, blocks, core, src)
	if err != nil || laneBlockCopies(result) != 1 {
		t.Fatalf("the decision of the wake at %d once its block is read = %+v, %v; want one copy", seq, result, err)
	}
}

func TestAnUnreadableFenceKeepsTheUnavailableKeyContractDuringTakeoverAndRecovery(t *testing.T) {
	t.Run("the takeover's initial fence read", func(t *testing.T) {
		w := startWorld(t)
		const partition = 1
		a, _, _ := w.acquire(t, 0, config(partition, holderA))
		cfg, registry := guarded(partition, holderB)
		b, _, proxy := w.contender(t, 1, cfg)
		defer b.Close()
		fence := a.CopyFence()
		unread := proxy.NoMessageAnswers(t, fanouttest.MessageGet(fence.Stream), lastBySubject(fence.Subject), testnats.UntilReleased)
		defer unread.Release()
		proxy.TakeSubjects(t)

		err := b.TakeOwnerKey(testnats.Context(t))
		requireUnavailable(t, "the takeover's initial fence read", err, registry, fence.Stream, 1, proxy, stateSubject(store.OwnerKey(partition)), fence.Subject)

		unread.Release()
		takeKey(t, b)
	})

	t.Run("the recovery's fence check", func(t *testing.T) {
		w := startWorld(t)
		const partition = 1
		cfg, registry := guarded(partition, holderA)
		a, _, proxy := w.acquire(t, 0, cfg)
		writer := writerOf(t, a, 0)
		fence := a.CopyFence()
		reached := protocol.Position{StreamID: w.streamID(t, bus.Stream)}
		unread := proxy.NoMessageAnswers(t, fanouttest.MessageGet(fence.Stream), lastBySubject(fence.Subject), testnats.UntilReleased)
		defer unread.Release()
		proxy.TakeSubjects(t)

		_, err := writer.RecoverInPlace(testnats.Context(t), reached)
		requireUnavailable(t, "the recovery's fence check", err, registry, fence.Stream, 1, proxy, stateSubject(store.OwnerKey(partition)), fence.Subject)
		if err := a.Err(); err != nil {
			t.Fatalf("the recovery stopped its owner at an unreadable fence: %v", err)
		}

		unread.Release()
		if _, err := writer.RecoverInPlace(testnats.Context(t), reached); err != nil {
			t.Fatalf("recover once the fence reads again: %v", err)
		}
	})
}
