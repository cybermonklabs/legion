//go:build natslive

package service_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type heldEndRig struct {
	w               *holdWorld
	owner           *holdReplica
	held, free      string
	registration    uint64
	first, second   uint64
	boundary, later uint64
	head            *fanouttest.HeadContext
	missing         *testnats.ReplacedAnswers
}

func startHeldEndRig(t *testing.T) *heldEndRig {
	t.Helper()
	w := startHoldWorld(t, 1, fanouttest.Options{FileStore: fanouttest.FileStoreSnapshot})
	held, free := w.sessionIn(t, "ses_held_end", 0), w.sessionIn(t, "ses_free_end", 0)
	firstOwner := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, firstOwner.Service, "the first owner to run partition 0")
	head := w.headsOf(t, held, ctxN(1))
	registered := head.Register(alpha)
	w.register(t, free, ctxN(1), alpha)
	w.awaitItems(t, "the held session's registration", held, ctxN(1), registration)
	w.awaitItems(t, "the free session's registration", free, ctxN(1), registration)
	first := w.topic(t, alpha)
	w.awaitItems(t, "before the hold", held, ctxN(1), registration, copyOf(first))
	w.awaitItems(t, "before the hold", free, ctxN(1), registration, copyOf(first))
	w.awaitCheckpoint(t, 0, first)
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	w.unavailable(t, firstOwner, held, ctxN(1), charlie)
	head.Follow(charlie)
	second := w.topic(t, alpha)
	w.awaitCheckpoint(t, 0, second)
	stored := w.awaitHeldValue(t, held, ctxN(1))
	if stored.Cut == nil || *stored.Cut != registered {
		t.Fatalf("the held context's registration is %+v, want its resolved registration at %d", stored, registered)
	}
	w.requireItems(t, "before the restore", held, ctxN(1), registration, copyOf(first))
	firstOwner.drain(t)
	fanouttest.RestoreMailbox(t, w.ops, snapshot, "held-end-mailboxes-restored")
	r := &heldEndRig{w: w, held: held, free: free, registration: registered, first: first, second: second, head: head}
	r.owner = w.run(t, 1, w.options("replica-b"), func(proxy *testnats.Proxy) {
		r.missing = fanouttest.NoMessageForKey(t, proxy, fanouttest.TopicKey(t, held, contextOf(t, held, ctxN(1)), charlie), testnats.UntilReleased)
	})
	w.awaitOwned(t, r.owner.Service, "the new owner to finish the mailbox rebuild")
	w.awaitItems(t, "the free session's end phase", free, ctxN(1),
		registration, copyOf(first), "gap "+native.GapKindStreamReplaced,
		copyOf(second), registration, native.MarkerRebuildComplete)
	owed := testwait.Until(t, "the held session's stored owed end phase", func() (listenerwire.FanoutContextState, bool) {
		value, ok := w.contextValue(t, held, ctxN(1))
		return value, ok && value.RebuildEndSeq != nil
	})
	r.boundary = *owed.RebuildEndSeq
	r.later = w.topic(t, alpha)
	if r.later <= r.boundary {
		t.Fatalf("the later source is %d, want it above the boundary %d", r.later, r.boundary)
	}
	w.awaitCheckpoint(t, 0, r.later)
	w.awaitItems(t, "the free session's later copy", free, ctxN(1),
		registration, copyOf(first), "gap "+native.GapKindStreamReplaced,
		copyOf(second), registration, native.MarkerRebuildComplete, copyOf(r.later))
	w.requireItems(t, "while the held registration is unavailable", held, ctxN(1),
		registration, copyOf(first), "gap "+native.GapKindStreamReplaced)
	return r
}

// A kept registration that is unavailable at the restore boundary receives its end-phase marker
// when it resolves to the same pair. The mailbox restore uses a real snapshot, and the marker
// follows the held copies up to the boundary and precedes rebuild_complete and later copies.
func TestAHeldRegistrationThatResolvesToItsKeptPairGetsItsEndPhaseMarker(t *testing.T) {
	r := startHeldEndRig(t)
	r.missing.Release()
	r.w.awaitItems(t, "the held session's released end phase", r.held, ctxN(1),
		registration, copyOf(r.first), "gap "+native.GapKindStreamReplaced,
		copyOf(r.second), registration, native.MarkerRebuildComplete, copyOf(r.later))
	r.requireRegistrationOrder(t, r.registration, r.registration)
	r.w.awaitUnheldValue(t, r.held, ctxN(1))
}

// Replacing a registered context above a mailbox restore's boundary does not replace the
// registration marker owed at that boundary. The snapshot keeps R1's marker. An unavailable
// follow holds the session, a sibling session receives a later source, and R2 ends the hold.
// The released mailbox receives R1's end-phase marker and rebuild_complete before R2's marker,
// and no alpha copy held before the replacement.
func TestAReplacingRegistrationAboveTheBoundaryDoesNotReplaceTheHeldEndPhaseMarker(t *testing.T) {
	r := startHeldEndRig(t)
	replacement := r.w.replace(t, r.head, bravo)
	later := r.w.topic(t, bravo)
	r.w.awaitItems(t, "the replacing registration to release the end phase", r.held, ctxN(1),
		registration, copyOf(r.first), "gap "+native.GapKindStreamReplaced,
		registration, native.MarkerRebuildComplete, registration, copyOf(later))
	r.requireRegistrationOrder(t, r.registration, r.registration, replacement)
	r.w.awaitUnheldValue(t, r.held, ctxN(1))
}

// A registration that never resolves owes no marker at a mailbox restore's boundary. The
// snapshot keeps its sibling context's mailbox; a replacement above the boundary ends the
// unresolved registration's hold. Its mailbox receives rebuild_complete before the replacement's
// own marker, and the sibling's held copies retain their order around the same end phase.
func TestAnUnresolvedRegistrationReplacedAboveTheBoundaryGetsRebuildCompleteAlone(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{FileStore: fanouttest.FileStoreSnapshot})
	held, free := w.sessionIn(t, "ses_unresolved_end", 0), w.sessionIn(t, "ses_free_end", 0)
	firstOwner := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, firstOwner.Service, "the first owner to run partition 0")
	w.register(t, held, ctxN(2), bravo)
	w.register(t, free, ctxN(1), bravo)
	w.awaitItems(t, "the held session's sibling registration", held, ctxN(2), registration)
	w.awaitItems(t, "the free session's registration", free, ctxN(1), registration)
	first := w.topic(t, bravo)
	w.awaitItems(t, "the sibling's first copy", held, ctxN(2), registration, copyOf(first))
	w.awaitCheckpoint(t, 0, first)
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	w.unavailable(t, firstOwner, held, ctxN(1), alpha)
	head := w.headsOf(t, held, ctxN(1))
	head.Register(alpha)
	second := w.directMail(t, held)
	w.awaitCheckpoint(t, 0, second)
	w.awaitHeldValue(t, held, ctxN(1))
	firstOwner.drain(t)
	fanouttest.RestoreMailbox(t, w.ops, snapshot, "unresolved-end-mailboxes-restored")
	next := w.run(t, 1, w.options("replica-b"), func(proxy *testnats.Proxy) {
		fanouttest.NoMessageForKey(t, proxy, fanouttest.TopicKey(t, held, contextOf(t, held, ctxN(1)), alpha), testnats.UntilReleased)
	})
	w.awaitOwned(t, next.Service, "the new owner to finish the mailbox rebuild")
	w.awaitItems(t, "the free session's end phase", free, ctxN(1),
		registration, copyOf(first), "gap "+native.GapKindStreamReplaced,
		registration, native.MarkerRebuildComplete)
	owed := testwait.Until(t, "the unresolved registration's owed end phase", func() (listenerwire.FanoutContextState, bool) {
		value, ok := w.contextValue(t, held, ctxN(1))
		return value, ok && value.RebuildEndSeq != nil
	})
	beforeReplacement := w.topic(t, bravo)
	if beforeReplacement <= *owed.RebuildEndSeq {
		t.Fatalf("the later copy is at %d, want it above the boundary %d", beforeReplacement, *owed.RebuildEndSeq)
	}
	replacement := w.replace(t, head, bravo)
	afterReplacement := w.topic(t, bravo)
	w.awaitCheckpoint(t, 0, afterReplacement)
	w.awaitItems(t, "the registration that never resolved to be replaced", held, ctxN(1),
		native.MarkerRebuildComplete, registration, copyOf(afterReplacement))
	w.awaitItems(t, "the sibling's copies around its end phase", held, ctxN(2),
		registration, copyOf(first), "gap "+native.GapKindStreamReplaced,
		copyOf(second), registration, native.MarkerRebuildComplete,
		copyOf(beforeReplacement), copyOf(afterReplacement))
	if got := w.registrationAt(t, held, ctxN(1)); got != replacement {
		t.Fatalf("the replacement's marker names %d, want %d", got, replacement)
	}
	w.awaitUnheldValue(t, held, ctxN(1))
}

// TestAStoredOlderRegistrationIsNotTheMarkerOfAnUnresolvedBoundaryRegistration uses a mailbox
// snapshot that keeps R0. R1 cannot be read while its session is held; R2 replaces it after the
// restore boundary. The end phase receives no marker of R0 in place of R1.
func TestAStoredOlderRegistrationIsNotTheMarkerOfAnUnresolvedBoundaryRegistration(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{FileStore: fanouttest.FileStoreSnapshot})
	held, free := w.sessionIn(t, "ses_prior_end", 0), w.sessionIn(t, "ses_free_end", 0)
	firstOwner := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, firstOwner.Service, "the first owner to run partition 0")
	head := w.headsOf(t, held, ctxN(1))
	older := head.Register(bravo)
	w.register(t, free, ctxN(1), bravo)
	w.awaitItems(t, "the older registration", held, ctxN(1), registration)
	w.awaitItems(t, "the free registration", free, ctxN(1), registration)
	first := w.topic(t, bravo)
	w.awaitItems(t, "the older registration's copy", held, ctxN(1), registration, copyOf(first))
	w.awaitCheckpoint(t, 0, first)
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), w.ops.Conn(native.MailboxStream), native.MailboxStream)
	if err != nil {
		t.Fatal(err)
	}
	w.unavailable(t, firstOwner, held, ctxN(1), alpha)
	unresolved := head.Register(alpha)
	second := w.topic(t, bravo)
	w.awaitCheckpoint(t, 0, second)
	value := w.awaitHeldValue(t, held, ctxN(1))
	if value.Cut == nil || *value.Cut != older {
		t.Fatalf("the stored state before R1's resolution is %+v, want R0's cut at %d", value, older)
	}
	firstOwner.drain(t)
	fanouttest.RestoreMailbox(t, w.ops, snapshot, "older-registration-mailboxes-restored")
	var allowDrain atomic.Bool
	opts := w.options("replica-b")
	opts.HoldHooks.BeforeHeldRead = func(context.Context, uint32, uint64) error {
		if !allowDrain.Load() {
			return errors.New("the test holds the drain until the replacement is checkpointed")
		}
		return nil
	}
	next := w.run(t, 1, opts, func(proxy *testnats.Proxy) {
		fanouttest.NoMessageForKey(t, proxy, fanouttest.TopicKey(t, held, contextOf(t, held, ctxN(1)), alpha), testnats.UntilReleased)
	})
	w.awaitOwned(t, next.Service, "the new owner to finish the mailbox rebuild")
	owed := testwait.Until(t, "R1's owed end phase", func() (listenerwire.FanoutContextState, bool) {
		value, ok := w.contextValue(t, held, ctxN(1))
		return value, ok && value.RebuildEndSeq != nil
	})
	if unresolved > *owed.RebuildEndSeq {
		t.Fatalf("R1 at %d lies above boundary %d", unresolved, *owed.RebuildEndSeq)
	}
	w.awaitItems(t, "the free end phase", free, ctxN(1),
		registration, copyOf(first), "gap "+native.GapKindStreamReplaced,
		copyOf(second), registration, native.MarkerRebuildComplete)
	replacement := w.replace(t, head, bravo)
	later := w.topic(t, bravo)
	w.awaitCheckpoint(t, 0, later)
	allowDrain.Store(true)
	w.awaitUnheldValue(t, held, ctxN(1))
	w.requireItems(t, "R1 to end without taking R0's marker", held, ctxN(1),
		registration, copyOf(first), "gap "+native.GapKindStreamReplaced,
		native.MarkerRebuildComplete, registration, copyOf(later))
	r := &heldEndRig{w: w, held: held}
	r.requireRegistrationOrder(t, older, replacement)
}

func (r *heldEndRig) requireRegistrationOrder(t *testing.T, sequences ...uint64) {
	t.Helper()
	var got []string
	for _, message := range r.w.messagesOn(t, native.MailboxStream, mailboxOf(t, r.held, ctxN(1))) {
		header := natsgo.Header(message.Header)
		if header.Get(native.HeaderMarker) == registration {
			got = append(got, header.Get(native.HeaderSourceSeq))
		}
	}
	want := make([]string, len(sequences))
	for i, sequence := range sequences {
		want[i] = fmt.Sprint(sequence)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the held context's registration markers name %q, want %q in order", got, want)
	}
}
