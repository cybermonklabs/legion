//go:build natslive

package service_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	alpha   = "notifications.team.alpha"
	bravo   = "notifications.team.bravo"
	charlie = "notifications.team.charlie"
)

const registration = native.MarkerRegistration

// A context whose registration the owner cannot resolve, a head whose followed topic's text its
// stream lists and does not hand over, holds its session alone: the owner goes on deciding and
// copying every other session's sources of the partition, and its checkpoint passes the held
// source once the batch that records the hold position in the held context's value is stored,
// the registration's own position, with when the hold began and no cut, since the owner put no
// head of it in force. The held session's mailbox holds nothing meanwhile.
func TestAnUnavailableContextHoldsOnlyItsSession(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held, other := w.sessionIn(t, "ses_held", 0), w.sessionIn(t, "ses_other", 0)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, other, ctxN(1), alpha)
	w.awaitItems(t, "the other session's registration", other, ctxN(1), registration)

	missing := w.unavailable(t, r, held, ctxN(1), alpha)
	cut := w.register(t, held, ctxN(1), alpha)
	topic := w.topic(t, alpha)
	w.directMail(t, held)
	direct := w.directMail(t, other)
	w.awaitItems(t, "the other session's copies while the held one is held", other, ctxN(1), registration, copyOf(topic), copyOf(direct))
	w.awaitCheckpoint(t, 0, direct)
	value := w.awaitHeldValue(t, held, ctxN(1))
	if *value.HoldSeq != cut || value.HoldStreamID != w.notifications || value.HoldAt.IsZero() || value.Cut != nil {
		t.Fatalf("the held context's value is %+v; want its hold at the registration's %d of %s, its start, and no cut", value, cut, w.notifications)
	}
	w.requireItems(t, "while its context is unavailable", held, ctxN(1))
	missing.Release()
}

func TestAHeadTheResolverCannotReadHoldsOnlyItsSession(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held := w.sessionIn(t, "ses_held", 0)
	confirmed := w.sessionIn(t, "ses_confirmed", 0)
	other := w.sessionIn(t, "ses_other", 0)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, other, ctxN(1), alpha)
	w.awaitItems(t, "the other session's registration", other, ctxN(1), registration)

	unreadable := w.unresolvable(t, r, held, ctxN(1))
	confirmedUnreadable := w.unresolvable(t, r, confirmed, ctxN(1))
	headContext := w.headsOf(t, held, ctxN(1))
	cut := headContext.CommitRegistration(alpha)
	head := headContext.Head()
	fanouttest.RequireReplaced(t, "the resolver's read of the held commit", unreadable)
	confirmedCut := w.register(t, confirmed, ctxN(1), alpha)
	s1, d1, o1 := w.topic(t, alpha), w.directMail(t, held), w.directMail(t, other)

	w.awaitItems(t, "the other session's copies while the resolver cannot read the held commit", other, ctxN(1), registration, copyOf(s1), copyOf(o1))
	w.awaitCheckpoint(t, 0, o1)
	value := w.awaitHeldValue(t, held, ctxN(1))
	source, err := w.ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, cut)
	if err != nil {
		t.Fatalf("read the held registration at %d: %v", cut, err)
	}
	digest, err := native.TopicDigest(alpha)
	if err != nil {
		t.Fatal(err)
	}
	want := listenerwire.FanoutContextState{
		Status:       listenerwire.FanoutContextStatusRegistered,
		Change:       head.Change.ID,
		Revision:     new(fanouttest.SourcedRevision(t, source.Header)),
		Epoch:        new(uint64(1)),
		Parts:        new(head.Parts),
		Accepted:     []string{digest},
		Follows:      []string{digest},
		HoldStreamID: w.notifications,
		HoldSeq:      new(cut),
		HoldAt:       value.HoldAt,
	}
	if value.HoldAt.IsZero() || !reflect.DeepEqual(value, want) {
		t.Fatalf("the held value is %+v; want the read record without a cut and with its hold position: %+v", value, want)
	}
	w.requireItems(t, "while the resolver cannot read its commit", held, ctxN(1))

	fanouttest.RequireReplaced(t, "the resolver's read of the later-confirmed commit", confirmedUnreadable)
	w.awaitItems(t, "the confirmed registration's drain", confirmed, ctxN(1), registration, copyOf(s1))
	if got := w.registrationAt(t, confirmed, ctxN(1)); got != confirmedCut {
		t.Fatalf("the confirmed registration's marker names %d, want its resolved cut %d, not the confirmation's later sequence", got, confirmedCut)
	}
	w.awaitUnheldValue(t, confirmed, ctxN(1))
	if got := w.heldValue(t, confirmed, ctxN(1)); *got.Cut != confirmedCut {
		t.Fatalf("the drained confirmation's cut is %d, want its resolved pair %d", *got.Cut, confirmedCut)
	}

	unreadable.Release()
	w.awaitItems(t, "once the resolver can read the held commit", held, ctxN(1), registration, copyOf(s1), copyOf(d1))
	if got := w.registrationAt(t, held, ctxN(1)); got != cut {
		t.Fatalf("the released registration's marker names %d, want its cut %d", got, cut)
	}
	w.awaitUnheldValue(t, held, ctxN(1))
	if got := w.heldValue(t, held, ctxN(1)); *got.Cut != cut {
		t.Fatalf("the released registration's cut is %d, want %d", *got.Cut, cut)
	}
	confirmedUnreadable.Release()
}

func TestAHeldThirdRowRegistrationStoresItsWitnessBeforeDraining(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held := w.sessionIn(t, "ses_witness", 0)
	other := w.sessionIn(t, "ses_other", 0)
	first := w.headsOf(t, held, ctxN(1))
	cut := first.Register(alpha)
	w.register(t, other, ctxN(1), alpha)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.awaitItems(t, "the first registration", held, ctxN(1), registration)
	w.awaitItems(t, "the other registration", other, ctxN(1), registration)

	unreadable := w.unresolvable(t, r, held, ctxN(1))
	head := first.Head()
	foreignStream, err := native.RegistrationStream("notifications-elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	foreign := native.ContextRetirementPair{Seq: cut, Stream: foreignStream}
	head.Registration.ContextRetirementPair = &foreign
	first.Write(head)
	fanouttest.RequireReplaced(t, "the resolver's read of the confirmed registration", unreadable)
	source, direct := w.topic(t, alpha), w.directMail(t, other)
	w.awaitItems(t, "the other session's copies while the registration cannot resolve", other, ctxN(1), registration, copyOf(source), copyOf(direct))
	w.awaitCheckpoint(t, 0, direct)
	w.awaitHeldValue(t, held, ctxN(1))
	w.requireItems(t, "while the confirmed registration cannot resolve", held, ctxN(1), registration)

	key, err := native.ContextHeadKey(held, contextOf(t, held, ctxN(1)))
	if err != nil {
		t.Fatal(err)
	}
	subject, err := native.ContextHeadKeySubject(held, contextOf(t, held, ctxN(1)))
	if err != nil {
		t.Fatal(err)
	}
	publishes := r.proxy.RecordPublishes(mailboxOf(t, held, ctxN(1)))
	type witnessWrite struct {
		answer testnats.Answer
		before []testnats.Publish
	}
	written := make(chan witnessWrite, 1)
	var once sync.Once
	witness := r.proxy.RewriteAnswers(subject, `"witness":`, func(answer testnats.Answer) testnats.Answer {
		once.Do(func() { written <- witnessWrite{answer: answer, before: publishes.Publishes()} })
		return answer
	})
	defer witness.Release()
	unreadable.Release()
	w.awaitItems(t, "the held registration's drain", held, ctxN(1), registration, copyOf(source))
	entry, err := w.contexts.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	witnessed, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](entry.Value())
	if err != nil {
		t.Fatal(err)
	}
	ownStream, err := native.RegistrationStream(w.notifications)
	if err != nil {
		t.Fatal(err)
	}
	want := native.ContextRetirementPair{Seq: cut, Stream: ownStream}
	if witnessed.Registration.Witness == nil || witnessed.Registration.Witness.ContextRetirementPair != want {
		t.Fatalf("the stored witness is %+v, want the registration's own record %+v", witnessed.Registration.Witness, want)
	}
	if witnessed.Registration.ContextRetirementPair == nil || *witnessed.Registration.ContextRetirementPair != foreign ||
		witnessed.Registration.ID != head.Registration.ID || !slices.Equal(witnessed.Follows, head.Follows) {
		t.Fatalf("the witness record changed the registration: %+v; want birth pair %+v, id %s and follows %v", witnessed, foreign, head.Registration.ID, head.Follows)
	}
	stored := testwait.Receive(t, "the witness write before the drain's first mailbox write", written)
	var ack jetstream.PubAck
	if err := json.Unmarshal(stored.answer.Data, &ack); err != nil || ack.Stream != store.ContextRecordsStream || ack.Sequence == 0 {
		t.Fatalf("the witness write answered %s, %v; want a stored record in %s", stored.answer.Data, err, store.ContextRecordsStream)
	}
	if len(stored.before) != 0 {
		t.Fatalf("the held session published %+v before its witness write was acknowledged; want no mailbox write", stored.before)
	}
	w.awaitUnheldValue(t, held, ctxN(1))
}

func TestAHeldSessionWaitsForItsWitnessWrite(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held, other := w.sessionIn(t, "ses_witness", 0), w.sessionIn(t, "ses_other", 0)
	first := w.headsOf(t, held, ctxN(1))
	cut := first.Register(alpha)
	w.register(t, other, ctxN(1), alpha)
	opts := w.options("replica-a")
	opts.CheckpointEvery = 100 * time.Millisecond
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.awaitItems(t, "the first registration", held, ctxN(1), registration)
	w.awaitItems(t, "the other registration", other, ctxN(1), registration)
	unreadable := w.unresolvable(t, r, held, ctxN(1))
	head := first.Head()
	foreign, err := native.RegistrationStream("notifications-elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	head.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: foreign}
	first.Write(head)
	fanouttest.RequireReplaced(t, "the resolver's read before the refused witness", unreadable)
	w.awaitHeldValue(t, held, ctxN(1))
	writes := w.watchWitnessWrites(t, r, held, ctxN(1))
	raise := sync.OnceFunc(fanouttest.FillContextRecords(t, w.ops))
	t.Cleanup(raise)
	source, direct := w.topic(t, alpha), w.directMail(t, other)
	unreadable.Release()
	testwait.Until(t, "the held witness write to be refused", func() (int, bool) {
		n, _ := writes.refusals(t)
		return n, n > 0
	})
	later := w.directMail(t, other)
	w.awaitItems(t, "the other session's copies while the held witness write is refused", other, ctxN(1), registration, copyOf(source), copyOf(direct), copyOf(later))
	testwait.Until(t, "the held witness write to be retried or the session to drain", func() (int, bool) {
		n, span := writes.refusals(t)
		return n, !slices.Equal(w.items(t, held, ctxN(1)), []string{registration}) || n >= 3 && span >= 2*opts.CheckpointEvery
	})
	if got := w.items(t, held, ctxN(1)); !slices.Equal(got, []string{registration}) {
		t.Fatalf("a held session drained before its witness was stored: items %v", got)
	}
	raise()
	w.awaitItems(t, "the drain after the witness write succeeds", held, ctxN(1), registration, copyOf(source))
	w.requireStoredWitness(t, writes, held, ctxN(1), cut)
	w.awaitUnheldValue(t, held, ctxN(1))
}

func TestAHeldSessionWaitsForItsConfirmationWrite(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held, other := w.sessionIn(t, "ses_confirmation", 0), w.sessionIn(t, "ses_other", 0)
	first := w.headsOf(t, held, ctxN(1))
	first.Register(alpha)
	w.register(t, other, ctxN(1), alpha)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.awaitItems(t, "the first registration", held, ctxN(1), registration)
	w.awaitItems(t, "the other registration", other, ctxN(1), registration)
	unreadable := w.unresolvable(t, r, held, ctxN(1))
	cut := w.replace(t, first, alpha)
	fanouttest.RequireReplaced(t, "the resolver's read before the refused confirmation", unreadable)
	w.awaitHeldValue(t, held, ctxN(1))
	writes := w.watchWitnessWrites(t, r, held, ctxN(1))
	raise := sync.OnceFunc(fanouttest.FillContextRecords(t, w.ops))
	t.Cleanup(raise)
	source, direct := w.topic(t, alpha), w.directMail(t, other)
	unreadable.Release()
	testwait.Until(t, "the held confirmation write to be refused", func() (int, bool) {
		n, _ := writes.refusals(t)
		return n, n > 0
	})
	later := w.directMail(t, other)
	w.awaitItems(t, "the other session's copies while the held confirmation write is refused", other, ctxN(1), registration, copyOf(source), copyOf(direct), copyOf(later))
	testwait.Until(t, "the held confirmation write to be retried or the session to drain", func() (int, bool) {
		n, span := writes.refusals(t)
		return n, !slices.Equal(w.items(t, held, ctxN(1)), []string{registration}) || n >= 3 && span >= 2*scan.DefaultRetryEvery
	})
	if got := w.items(t, held, ctxN(1)); !slices.Equal(got, []string{registration}) {
		t.Fatalf("a held session drained before its confirmation was stored: items %v", got)
	}
	if n, span := writes.refusals(t); n < 3 || span < 2*scan.DefaultRetryEvery {
		t.Fatalf("the held confirmation was refused %d times across %s, want at least 3 across two retry intervals", n, span)
	}
	raise()
	w.awaitItems(t, "the drain after the confirmation write succeeds", held, ctxN(1), registration, registration, copyOf(source))
	w.requireStoredWitness(t, writes, held, ctxN(1), cut)
	key, err := native.ContextHeadKey(held, contextOf(t, held, ctxN(1)))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := w.contexts.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	confirmed, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](entry.Value())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := native.RegistrationStream(w.notifications)
	if err != nil {
		t.Fatal(err)
	}
	want := native.ContextRetirementPair{Seq: cut, Stream: stream}
	if confirmed.Registration.ContextRetirementPair == nil || *confirmed.Registration.ContextRetirementPair != want ||
		confirmed.Registration.ID != first.Head().Registration.ID || confirmed.Registration.Identity.Revision == nil {
		t.Fatalf("the stored confirmation is %+v, want registration %s at %+v with its identity revision", confirmed.Registration, first.Head().Registration.ID, want)
	}
	w.awaitUnheldValue(t, held, ctxN(1))
}

func TestAnUnstoredWitnessHoldsTheWholePartition(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held, other := w.sessionIn(t, "ses_witness", 0), w.sessionIn(t, "ses_other", 0)
	first := w.headsOf(t, held, ctxN(1))
	cut := first.Register(alpha)
	w.register(t, other, ctxN(1), alpha)
	blocked, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var park atomic.Bool
	opts := w.options("replica-a")
	opts.CheckpointEvery = 100 * time.Millisecond
	opts.HoldHooks.Turn = func(ctx context.Context, _ uint32, _ *scan.Partition) {
		if park.CompareAndSwap(true, false) {
			close(blocked)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.awaitItems(t, "the first registration", held, ctxN(1), registration)
	w.awaitItems(t, "the other registration", other, ctxN(1), registration)
	park.Store(true)
	testwait.Receive(t, "the owner to wait before deciding the witness-requiring head", blocked)
	head := first.Head()
	foreign, err := native.RegistrationStream("notifications-elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	head.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: cut, Stream: foreign}
	at := first.Write(head)
	writes := w.watchWitnessWrites(t, r, held, ctxN(1))
	raise := sync.OnceFunc(fanouttest.FillContextRecords(t, w.ops))
	t.Cleanup(raise)
	source, direct := w.topic(t, alpha), w.directMail(t, other)
	letGo()
	testwait.Until(t, "the undecided witness write to be retried or the partition to copy past it", func() (int, bool) {
		n, span := writes.refusals(t)
		copied := !slices.Equal(w.items(t, held, ctxN(1)), []string{registration}) ||
			!slices.Equal(w.items(t, other, ctxN(1)), []string{registration})
		return n, copied || n >= 3 && span >= 2*opts.CheckpointEvery
	})
	if own, elsewhere := w.items(t, held, ctxN(1)), w.items(t, other, ctxN(1)); !slices.Equal(own, []string{registration}) || !slices.Equal(elsewhere, []string{registration}) {
		t.Fatalf("the partition copied past an unstored witness: head session %v, other session %v", own, elsewhere)
	}
	if checkpoint := w.checkpoint(t, 0); checkpoint >= at {
		t.Fatalf("the partition checkpoint passed an unstored witness: at %d, want below %d", checkpoint, at)
	}
	raise()
	w.awaitItems(t, "the head session's copy after the witness write succeeds", held, ctxN(1), registration, copyOf(source))
	w.awaitItems(t, "the other session's copies after the witness write succeeds", other, ctxN(1), registration, copyOf(source), copyOf(direct))
	w.requireStoredWitness(t, writes, held, ctxN(1), cut)
}

func TestAHeldHeadSourceIsCountedOnce(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held := w.sessionIn(t, "ses_counted", 0)
	other := w.sessionIn(t, "ses_other", 0)
	w.register(t, other, ctxN(1), alpha)
	caller := newTurnCaller()
	opts := w.options("replica-a")
	opts.AuthorityPassEvery, opts.AuthorityRewriteEvery = 1000*time.Hour, 1000*time.Hour
	opts.HoldHooks.Turn = caller.turn
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.awaitItems(t, "the other registration", other, ctxN(1), registration)
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	var before, at uint64
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		before, at = p.Counts().Stored, p.State().Applied.Seq
	})

	unreadable := w.unresolvable(t, r, held, ctxN(1))
	first := w.headsOf(t, held, ctxN(1))
	first.CommitRegistration(alpha)
	fanouttest.RequireReplaced(t, "the resolver's read of the counted head", unreadable)
	w.register(t, held, ctxN(2), bravo)
	direct := w.directMail(t, other)
	w.awaitItems(t, "the other session's copy while head sources are counted", other, ctxN(1), registration, copyOf(direct))
	w.awaitCheckpoint(t, 0, direct)
	requireCounted := func() {
		t.Helper()
		var counted, through uint64
		caller.call(t, func(_ context.Context, p *scan.Partition) {
			counted, through = p.Counts().Stored, p.State().Applied.Seq
		})
		if want := before + through - at; counted != want {
			t.Fatalf("the stored count is %d through %d, want %d: each source since %d counted once, including held heads", counted, through, want, at)
		}
	}
	requireCounted()
	unreadable.Release()
	w.awaitItems(t, "the first held context's drain", held, ctxN(1), registration)
	w.awaitItems(t, "the second held context's drain", held, ctxN(2), registration)
	w.awaitUnheldValue(t, held, ctxN(1))
	subject, err := native.ContextSubject(held, contextOf(t, held, ctxN(1)))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the released registration's confirmation to land", func() (bool, bool) {
		for _, msg := range w.messagesOn(t, bus.Stream, subject) {
			head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
			if err == nil && head.Registration.Witness != nil {
				return true, true
			}
		}
		return false, false
	})
	w.awaitCheckpoint(t, 0, w.directMail(t, other))
	requireCounted()
}

// Once the held context's registration resolves, the session's held copies and markers are
// written in order from the hold position, in every context of the session: the registration's
// marker and the copies the held context takes, and the copies of the session's other context,
// held too though its own registration resolved, each once and in source order; later sources
// follow them, and the hold position leaves both contexts' values.
func TestAHeldSessionResumesInOrderWhenItsContextResolves(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held := w.sessionIn(t, "ses_held", 0)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, held, ctxN(2), bravo)
	w.awaitItems(t, "the second context's registration", held, ctxN(2), registration)

	missing := w.unavailable(t, r, held, ctxN(1), alpha)
	w.register(t, held, ctxN(1), alpha)
	s1, s2, s3, s4 := w.topic(t, alpha), w.directMail(t, held), w.topic(t, bravo), w.directMail(t, held)
	w.awaitCheckpoint(t, 0, s4)
	w.awaitHeldValue(t, held, ctxN(1))
	w.requireItems(t, "while held", held, ctxN(1))
	w.requireItems(t, "while held", held, ctxN(2), registration)

	missing.Release()
	w.awaitItems(t, "once the held context resolves", held, ctxN(1), registration, copyOf(s1), copyOf(s2), copyOf(s4))
	w.awaitItems(t, "once the held context resolves", held, ctxN(2), registration, copyOf(s2), copyOf(s3), copyOf(s4))
	s5 := w.directMail(t, held)
	w.awaitItems(t, "after the hold", held, ctxN(1), registration, copyOf(s1), copyOf(s2), copyOf(s4), copyOf(s5))
	w.awaitItems(t, "after the hold", held, ctxN(2), registration, copyOf(s2), copyOf(s3), copyOf(s4), copyOf(s5))
	w.awaitUnheldValue(t, held, ctxN(1))
}

// A registration that replaces the held context ends its hold though the held registration still
// cannot resolve: the context takes copies from the replacing registration's cut, behind its
// marker, and none of the sources held before it, while the session's other context takes every
// held copy in order.
func TestAReplacingRegistrationEndsTheHoldFromItsCut(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held := w.sessionIn(t, "ses_replaced", 0)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, held, ctxN(2), bravo)
	w.awaitItems(t, "the second context's registration", held, ctxN(2), registration)

	w.unavailable(t, r, held, ctxN(1), alpha)
	first := w.headsOf(t, held, ctxN(1))
	first.Register(alpha)
	s1, s2 := w.topic(t, alpha), w.directMail(t, held)
	w.awaitHeldValue(t, held, ctxN(1))
	cut := w.replace(t, first, bravo)
	s3, s4 := w.topic(t, bravo), w.topic(t, alpha)
	w.awaitItems(t, "once the replacing registration ends the hold", held, ctxN(1), registration, copyOf(s3))
	w.awaitItems(t, "once the replacing registration ends the hold", held, ctxN(2), registration, copyOf(s2), copyOf(s3))
	if got := w.registrationAt(t, held, ctxN(1)); got != cut {
		t.Fatalf("the held context's registration marker names the source %d, want the replacing registration's cut %d", got, cut)
	}
	t.Logf("the held context took nothing of %d, %d and %d", s1, s2, s4)
}

// A hold that ends with no later source rewrites the checkpoint's held pair in the batch that ends
// it. While session held's context is held, partition 0's checkpoint names its hold position as
// the lowest held source. The hold then ends with nothing published after: by the held copies its
// resolution releases, by a registration that replaces the held one, and by a head of the held
// context that resolves unknown, whose context_unknown markers end it. The batch that drops the
// hold position from the context's value carries no held pair, so a read of the checkpoint never
// waits on a hold that has ended.
func TestAHoldThatEndsOnAQuietStreamRewritesTheCheckpointsHeldPair(t *testing.T) {
	for _, row := range []struct {
		name string
		end  func(t *testing.T, w *holdWorld, c *fanouttest.HeadContext, missing *testnats.ReplacedAnswers)
	}{
		{name: "released copies", end: func(t *testing.T, w *holdWorld, c *fanouttest.HeadContext, missing *testnats.ReplacedAnswers) {
			missing.Release()
		}},
		{name: "a replacing registration", end: func(t *testing.T, w *holdWorld, c *fanouttest.HeadContext, missing *testnats.ReplacedAnswers) {
			w.replace(t, c, bravo)
		}},
		{name: "unknown", end: func(t *testing.T, w *holdWorld, c *fanouttest.HeadContext, missing *testnats.ReplacedAnswers) {
			head := c.Head()
			never := uint64(1) << 40
			elsewhere, err := native.RegistrationStream("notifications-elsewhere")
			if err != nil {
				t.Fatal(err)
			}
			pair := native.ContextRetirementPair{Seq: 5, Stream: elsewhere}
			head.Registration.Identity.Revision = &never
			head.Registration.ContextRetirementPair = &pair
			head.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: head.Registration.Identity, ContextRetirementPair: pair}
			c.Write(head)
			missing.Release()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startHoldWorld(t, 1, fanouttest.Options{})
			held := w.sessionIn(t, "ses_quiet", 0)
			caller := newTurnCaller()
			opts := w.options("replica-a")
			opts.AuthorityPassEvery, opts.AuthorityRewriteEvery = 1000*time.Hour, 1000*time.Hour
			opts.HoldHooks.Turn = caller.turn
			r := w.run(t, 0, opts, nil)
			w.awaitOwned(t, r.Service, "the replica to run partition 0")
			missing := w.unavailable(t, r, held, ctxN(1), alpha)
			c := w.headsOf(t, held, ctxN(1))
			cut := c.Register(alpha)
			w.awaitCheckpoint(t, 0, w.directMail(t, held))
			value := w.awaitHeldValue(t, held, ctxN(1))
			checkpoint := w.checkpointValue(t, 0)
			if checkpoint.LowestHeldSeq == nil || *checkpoint.LowestHeldSeq != *value.HoldSeq || checkpoint.LowestHeldStreamID != value.HoldStreamID {
				t.Fatalf("while %s is held at %d of %s the checkpoint names the held pair %q, %v; want that hold position", held, cut, w.notifications, checkpoint.LowestHeldStreamID, checkpoint.LowestHeldSeq)
			}

			endings := w.watchHoldEnd(t, held, ctxN(1))
			var quietAt uint64
			caller.call(t, func(ctx context.Context, _ *scan.Partition) {
				row.end(t, w, c, missing)
				body := []byte(`{"pause_until":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano) + `"}`)
				msg, err := w.ops.Leader(store.ContextRecordsStream).Conn.RequestWithContext(ctx,
					"$JS.API.CONSUMER.PAUSE."+store.ContextRecordsStream+"."+store.ContextHeadsConsumer(1), body)
				if err != nil {
					t.Errorf("pause the head source before the hold's release: %v", err)
					return
				}
				if strings.Contains(string(msg.Data), `"error"`) {
					t.Errorf("pause the head source before the hold's release: %s", msg.Data)
					return
				}
				quietAt = w.lastSeq(t)
			})
			if quietAt == 0 {
				t.Fatal("the head source was not paused")
			}
			checkpoint = endings.checkpoint(t)
			if got := w.lastSeq(t); got != quietAt {
				t.Fatalf("a later source could repair the held pair: tail moved from %d to %d", quietAt, got)
			}
			if checkpoint.LowestHeldStreamID != "" || checkpoint.LowestHeldSeq != nil {
				t.Fatalf("the batch that ended the hold carries the held pair %q, %v in its checkpoint at %d", checkpoint.LowestHeldStreamID, checkpoint.LowestHeldSeq, checkpoint.SourceSeq)
			}
		})
	}
}

// Two contexts of one session unavailable hold it with two causes: the first one's resolution
// writes nothing and leaves both hold positions and their starts as they were stored, and the
// second one's ends the hold, every held copy and marker then written in order.
func TestASessionHoldEndsOnlyWhenItsLastCauseEnds(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held, other := w.sessionIn(t, "ses_held", 0), w.sessionIn(t, "ses_other", 0)
	var logs logtest.Recorder
	opts := w.options("replica-a")
	opts.Logger = slog.New(&logs)
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, other, ctxN(1), charlie)
	first, second := w.unavailable(t, r, held, ctxN(1), alpha), w.unavailable(t, r, held, ctxN(2), bravo)
	w.register(t, held, ctxN(1), alpha)
	w.register(t, held, ctxN(2), bravo)
	d1, t1, t2 := w.directMail(t, held), w.topic(t, alpha), w.topic(t, bravo)
	w.awaitCheckpoint(t, 0, t2)
	v1, v2 := w.awaitHeldValue(t, held, ctxN(1)), w.awaitHeldValue(t, held, ctxN(2))

	first.Release()
	testwait.Until(t, "the first context's cause to end", func() (int, bool) {
		n := causesEnded(logs.Records(), contextOf(t, held, ctxN(1)))
		return n, n > 0
	})
	w.awaitCheckpoint(t, 0, w.topic(t, charlie))
	w.requireItems(t, "after the first context resolved", held, ctxN(1))
	w.requireItems(t, "after the first context resolved", held, ctxN(2))
	if got := w.heldValue(t, held, ctxN(1)); !sameHold(got, v1) {
		t.Fatalf("after the first context resolved its value is %+v, want the hold it stored, %+v", got, v1)
	}
	if got := w.heldValue(t, held, ctxN(2)); !sameHold(got, v2) {
		t.Fatalf("after the first context resolved the second's value is %+v, want the hold it stored, %+v", got, v2)
	}

	second.Release()
	w.awaitItems(t, "once the last cause ends", held, ctxN(1), registration, copyOf(d1), copyOf(t1))
	w.awaitItems(t, "once the last cause ends", held, ctxN(2), registration, copyOf(d1), copyOf(t2))
}

// Once retention passes a held source, the drain writes the retention marker of the gap in each
// registered mailbox of the session, as its state stood at the hold position, and the hold
// position becomes the stream's first retained source: the stored hold position names a source
// past the one that left, while the drain has not caught up. The session's later copies follow
// the marker.
func TestRetentionPastAHeldSourceMovesTheHoldToTheFirstRetainedSource(t *testing.T) {
	const partition = 1
	w := startHoldWorld(t, 2, fanouttest.Options{NotificationsAge: 6 * time.Second})
	held := w.sessionIn(t, "ses_retained", partition)
	block := make(chan struct{})
	var from atomic.Uint64
	opts := w.options("replica-a")
	positions := make(chan protocol.Position, 1)
	opts.HoldHooks = scan.HoldHooks{
		BeforeHeldRead: func(ctx context.Context, p uint32, seq uint64) error {
			if start := from.Load(); p == partition && start != 0 && seq > start {
				select {
				case <-block:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		},
		Turn: func(_ context.Context, p uint32, owner *scan.Partition) {
			if p != partition {
				return
			}
			if pos, ok := owner.HoldPosition(held); ok {
				select {
				case positions <- pos:
				default:
				}
			}
		},
	}
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run both partitions")
	w.register(t, held, ctxN(2), bravo)
	one := w.headsOf(t, held, ctxN(1))
	one.Register(alpha)
	w.awaitItems(t, "the first context's registration", held, ctxN(1), registration)
	w.awaitItems(t, "the second context's registration", held, ctxN(2), registration)

	missing := w.unavailable(t, r, held, ctxN(1), charlie)
	follow := one.Follow(charlie)
	expired := w.directMail(t, held)
	w.awaitHeldValue(t, held, ctxN(1))
	w.awaitRetentionPast(t, expired)
	from.Store(follow)
	missing.Release()
	value := testwait.Until(t, "the stored hold position to move past the expired source", func() (listenerwire.FanoutContextState, bool) {
		v, _ := w.contextValue(t, held, ctxN(1))
		return v, v.HoldSeq != nil && *v.HoldSeq > expired
	})
	if got := testwait.Receive(t, "the owner's hold position on its goroutine", drainPositions(positions)); got.Seq <= expired {
		t.Fatalf("HoldPosition answers %d after the retention gap, want a source past the expired %d", got.Seq, expired)
	}
	close(block)
	later := w.directMail(t, held)
	for _, n := range []string{ctxN(1), ctxN(2)} {
		testwait.Until(t, fmt.Sprintf("after the retention gap: %s's mailbox in its context %s to hold its registration, the retention markers and the later copy", held, n), func() ([]string, bool) {
			got := w.items(t, held, n)
			return got, slices.Equal(slices.Compact(slices.Clone(got)), []string{registration, "gap " + native.GapKindRetention, copyOf(later)})
		})
	}
	t.Logf("the hold moved from %d to the first retained source %d", follow, *value.HoldSeq)
}

// A hold, its position and its start, survive a restart of the owner and a takeover by another
// replica: each new owner holds the session from the stored position, whose context still cannot
// resolve, with the start stored before, and once it resolves writes the held copies in order.
func TestTheHoldSurvivesARestartAndATakeover(t *testing.T) {
	options := fanouttest.Options{LivenessAge: 3 * time.Second}
	w := startHoldWorld(t, 1, options)
	held := w.sessionIn(t, "ses_survives", 0)
	key := fanouttest.TopicKey(t, held, contextOf(t, held, ctxN(1)), alpha)
	faults := func(proxy *testnats.Proxy) { fanouttest.NoMessageForKey(t, proxy, key, testnats.UntilReleased) }
	opts := w.options("replica-a")
	opts.LivenessEvery = options.LivenessEvery()
	first := w.run(t, 0, opts, faults)
	w.awaitOwned(t, first.Service, "the first replica to run partition 0")
	began := time.Now()
	w.register(t, held, ctxN(1), alpha)
	d1 := w.directMail(t, held)
	w.awaitCheckpoint(t, 0, d1)
	stored := w.awaitHeldValue(t, held, ctxN(1))
	if stored.HoldAt.Before(began) || stored.HoldAt.After(time.Now()) {
		t.Fatalf("the held context's hold_at is %v, want the hold's start, after %v and before now", stored.HoldAt, began)
	}

	first.drain(t)
	restarted := w.run(t, 0, opts, faults)
	w.awaitOwned(t, restarted.Service, "the restarted replica to run partition 0")
	d2 := w.directMail(t, held)
	w.awaitCheckpoint(t, 0, d2)
	if got := w.heldValue(t, held, ctxN(1)); !sameHold(got, stored) {
		t.Fatalf("after the restart the held context's value is %+v, want the hold stored before, %+v", got, stored)
	}
	w.requireItems(t, "after the restart", held, ctxN(1))

	restarted.crash(t)
	takeover := w.options("replica-b")
	takeover.LivenessEvery = options.LivenessEvery()
	var released *testnats.ReplacedAnswers
	second := w.run(t, 1, takeover, func(proxy *testnats.Proxy) {
		released = fanouttest.NoMessageForKey(t, proxy, key, testnats.UntilReleased)
	})
	w.awaitOwned(t, second.Service, "the second replica to take partition 0 over")
	d3 := w.directMail(t, held)
	w.awaitCheckpoint(t, 0, d3)
	if got := w.heldValue(t, held, ctxN(1)); !sameHold(got, stored) {
		t.Fatalf("after the takeover the held context's value is %+v, want the hold stored before, %+v", got, stored)
	}
	w.requireItems(t, "after the takeover", held, ctxN(1))
	released.Release()
	w.awaitItems(t, "once the context resolves after the takeover", held, ctxN(1), registration, copyOf(d1), copyOf(d2), copyOf(d3))
}

// The causes of a hold are derived again at each activation from the stored hold positions.
func TestHoldCausesAreReDerivedAtActivation(t *testing.T) {
	t.Run("a context that resolves at a restart ends its hold", rederivedHoldResolves)
	t.Run("two contexts that still cannot resolve stay two holds", rederivedHoldsStayTwo)
	t.Run("a resolution whose read fails leaves the hold and retries the activation", rederiveReadFails)
}

func rederivedHoldResolves(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held := w.sessionIn(t, "ses_resolves", 0)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.unavailable(t, r, held, ctxN(1), alpha)
	w.register(t, held, ctxN(1), alpha)
	d1, t1 := w.directMail(t, held), w.topic(t, alpha)
	w.awaitCheckpoint(t, 0, t1)
	w.awaitHeldValue(t, held, ctxN(1))
	r.drain(t)

	restarted := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, restarted.Service, "the restarted replica to run partition 0")
	w.awaitItems(t, "after a restart where the context resolves", held, ctxN(1), registration, copyOf(d1), copyOf(t1))
	w.awaitUnheldValue(t, held, ctxN(1))
}

func rederivedHoldsStayTwo(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held, other := w.sessionIn(t, "ses_two", 0), w.sessionIn(t, "ses_other", 0)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, other, ctxN(1), charlie)
	w.unavailable(t, r, held, ctxN(1), alpha)
	w.unavailable(t, r, held, ctxN(2), bravo)
	w.register(t, held, ctxN(1), alpha)
	w.register(t, held, ctxN(2), bravo)
	d1 := w.directMail(t, held)
	w.awaitCheckpoint(t, 0, d1)
	w.awaitHeldValue(t, held, ctxN(1))
	w.awaitHeldValue(t, held, ctxN(2))
	r.drain(t)

	var logs logtest.Recorder
	opts := w.options("replica-a")
	opts.Logger = slog.New(&logs)
	var first, second *testnats.ReplacedAnswers
	restarted := w.run(t, 0, opts, func(proxy *testnats.Proxy) {
		first = fanouttest.NoMessageForKey(t, proxy, fanouttest.TopicKey(t, held, contextOf(t, held, ctxN(1)), alpha), testnats.UntilReleased)
		second = fanouttest.NoMessageForKey(t, proxy, fanouttest.TopicKey(t, held, contextOf(t, held, ctxN(2)), bravo), testnats.UntilReleased)
	})
	w.awaitOwned(t, restarted.Service, "the restarted replica to run partition 0")
	first.Release()
	testwait.Until(t, "the first context's cause to end after the restart", func() (int, bool) {
		n := causesEnded(logs.Records(), contextOf(t, held, ctxN(1)))
		return n, n > 0
	})
	w.awaitCheckpoint(t, 0, w.topic(t, charlie))
	w.requireItems(t, "after the first context resolved past the restart", held, ctxN(1))
	w.requireItems(t, "after the first context resolved past the restart", held, ctxN(2))
	second.Release()
	w.awaitItems(t, "once the second context resolves", held, ctxN(1), registration, copyOf(d1))
	w.awaitItems(t, "once the second context resolves", held, ctxN(2), registration, copyOf(d1))
}

func rederiveReadFails(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held := w.sessionIn(t, "ses_read_fails", 0)
	r := w.run(t, 0, w.options("replica-a"), nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.unavailable(t, r, held, ctxN(1), alpha)
	w.register(t, held, ctxN(1), alpha)
	d1 := w.directMail(t, held)
	w.awaitCheckpoint(t, 0, d1)
	w.awaitHeldValue(t, held, ctxN(1))
	r.drain(t)

	var failing atomic.Bool
	var reads atomic.Int64
	failing.Store(true)
	opts := w.options("replica-a")
	opts.HoldHooks.BeforeRederive = func(context.Context, uint32, string, string) error {
		reads.Add(1)
		if failing.Load() {
			return errors.New("the test fails the resolution's read")
		}
		return nil
	}
	restarted := w.run(t, 0, opts, nil)
	testwait.Until(t, "the activation to read the held head again after a failed read", func() (int64, bool) {
		n := reads.Load()
		return n, n >= 3
	})
	if owned := restarted.Owned(); len(owned) != 0 {
		t.Fatalf("the replica runs %v while the held head's read fails, want its activation retried", owned)
	}
	w.requireItems(t, "while the held head's read fails", held, ctxN(1))
	if got := w.heldValue(t, held, ctxN(1)); got.HoldSeq == nil {
		t.Fatalf("while the held head's read fails the context's value is %+v, want its hold standing", got)
	}
	failing.Store(false)
	w.awaitOwned(t, restarted.Service, "the restarted replica to run partition 0 once the read answers")
	w.awaitItems(t, "once the read answers", held, ctxN(1), registration, copyOf(d1))
}

// A hold that begins while two of its session's writes wait in the queue, a full ENVOY_MAILBOXES
// refusing them, takes both: once room returns neither is stored while the cause stands, and once
// it ends both are written in order. A crash after they left the queue and before the checkpoint
// batch that records the hold position leaves their sources unacknowledged, so the next
// activation reads and copies them again.
func TestQueuedWritesEnterTheHoldWhenItsCauseBegins(t *testing.T) {
	t.Run("the queued writes are held and then written in order", queuedWritesHeld)
	t.Run("a crash before the hold's batch leaves their sources unacknowledged", queuedWritesCrash)
}

func queuedWritesHeld(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{MailboxesMaxBytes: 1 << 20})
	held := w.sessionIn(t, "ses_queued", 0)
	hold := newHoldCaller(held, contextOf(t, held, ctxN(1)))
	opts := w.options("replica-a")
	opts.HoldHooks.Turn = hold.turn
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, held, ctxN(1), alpha)
	w.awaitItems(t, "the registration", held, ctxN(1), registration)

	w.fillMailboxes(t)
	s1, s2 := w.directMail(t, held), w.directMail(t, held)
	hold.begin(s2)
	testwait.Receive(t, "the hold to take the queued writes", hold.held)
	w.purgeFiller(t)
	s3 := w.directMail(t, held)
	w.awaitCheckpoint(t, 0, s3)
	w.requireItems(t, "while the cause stands, room returned", held, ctxN(1), registration)
	hold.end()
	w.awaitItems(t, "once the cause ends", held, ctxN(1), registration, copyOf(s1), copyOf(s2), copyOf(s3))
}

func queuedWritesCrash(t *testing.T) {
	options := fanouttest.Options{MailboxesMaxBytes: 1 << 20, LivenessAge: 3 * time.Second}
	w := startHoldWorld(t, 1, options)
	held := w.sessionIn(t, "ses_queued_crash", 0)
	hold := newHoldCaller(held, contextOf(t, held, ctxN(1)))
	opts := w.options("replica-a")
	opts.LivenessEvery = options.LivenessEvery()
	opts.HoldHooks.Turn = hold.turn
	r := w.run(t, 0, opts, nil)
	hold.crash = func() { r.conn.Close() }
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, held, ctxN(1), alpha)
	w.awaitItems(t, "the registration", held, ctxN(1), registration)

	w.fillMailboxes(t)
	before := w.checkpoint(t, 0)
	s1, s2 := w.directMail(t, held), w.directMail(t, held)
	hold.begin(s2)
	testwait.Receive(t, "the hold to take the queued writes, then the crash", hold.held)
	r.crash(t)
	if got := w.checkpoint(t, 0); got >= s1 {
		t.Fatalf("after the crash partition 0's checkpoint is at %d, want it below the queued source %d as at %d", got, s1, before)
	}
	w.purgeFiller(t)
	next := w.options("replica-b")
	next.LivenessEvery = options.LivenessEvery()
	second := w.run(t, 1, next, nil)
	w.awaitOwned(t, second.Service, "the second replica to take partition 0 over")
	w.awaitItems(t, "after the crash", held, ctxN(1), registration, copyOf(s1), copyOf(s2))
}

// HoldPosition answers a held session's lowest held source, read on the partition's goroutine:
// the lower hold of two contexts' where the higher is stored on the context the owner walks first
// and the lower is live and not stored yet on the other; a live, unstored hold alone; false for a
// session with no hold; and the stored position while the drain runs after the last cause ended,
// until the batch that drops it. After a restart and after a takeover, before the owner's first
// decision, it answers the session's lowest stored hold position, both contexts still unavailable.
func TestHoldPositionAnswersTheSessionsLowestHeldSource(t *testing.T) {
	t.Run("live and stored holds, and the drain", holdPositionLive)
	t.Run("after a restart and a takeover", holdPositionAfterActivation)
}

func holdPositionLive(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	held, alone, none := w.sessionIn(t, "ses_lowest", 0), w.sessionIn(t, "ses_alone", 0), w.sessionIn(t, "ses_none", 0)
	first, second := ctxN(1), ctxN(2)
	if contextOf(t, held, second) < contextOf(t, held, first) {
		first, second = second, first
	}
	var blocking atomic.Bool
	unblock := make(chan struct{})
	caller := newTurnCaller()
	opts := w.options("replica-a")
	opts.HoldHooks = scan.HoldHooks{Turn: caller.turn, BeforeHeldRead: func(ctx context.Context, _ uint32, _ uint64) error {
		if blocking.Load() {
			select {
			case <-unblock:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}}
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, held, first, alpha)
	w.register(t, held, second, bravo)
	w.register(t, alone, ctxN(1), alpha)
	low, high := w.directMail(t, held), w.directMail(t, held)
	w.awaitItems(t, "before any hold", held, first, registration, copyOf(low), copyOf(high))

	at := time.Now()
	position := func(seq uint64) protocol.Position { return protocol.Position{StreamID: w.notifications, Seq: seq} }
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.HoldSession(held, protocol.HoldUnavailable, contextOf(t, held, first), position(high), at)
	})
	w.awaitHeldValue(t, held, first)
	var lowest, onlyLive protocol.Position
	var lowestOK, onlyLiveOK, noneOK bool
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.HoldSession(held, protocol.HoldUnavailable, contextOf(t, held, second), position(low), at)
		lowest, lowestOK = p.HoldPosition(held)
		p.HoldSession(alone, protocol.HoldUnavailable, contextOf(t, alone, ctxN(1)), position(high), at)
		onlyLive, onlyLiveOK = p.HoldPosition(alone)
		_, noneOK = p.HoldPosition(none)
	})
	if !lowestOK || lowest.Seq != low {
		t.Fatalf("HoldPosition answers %+v, %t for the session held at %d stored and %d live, want the lower, live one", lowest, lowestOK, high, low)
	}
	if !onlyLiveOK || onlyLive.Seq != high {
		t.Fatalf("HoldPosition answers %+v, %t for a session whose only hold at %d is live, want that hold", onlyLive, onlyLiveOK, high)
	}
	if noneOK {
		t.Fatalf("HoldPosition answers a position for a session with no hold, want false")
	}

	w.awaitHeldValue(t, held, second)
	blocking.Store(true)
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.EndHoldCause(held, protocol.HoldUnavailable, contextOf(t, held, first))
		p.EndHoldCause(held, protocol.HoldUnavailable, contextOf(t, held, second))
	})
	w.awaitCheckpoint(t, 0, w.directMail(t, none))
	var draining protocol.Position
	var drainingOK bool
	caller.call(t, func(_ context.Context, p *scan.Partition) { draining, drainingOK = p.HoldPosition(held) })
	if !drainingOK || draining.Seq != low {
		t.Fatalf("HoldPosition answers %+v, %t while the drain runs after the last cause ended, want the stored %d", draining, drainingOK, low)
	}
	blocking.Store(false)
	close(unblock)
	w.awaitUnheldValue(t, held, second)
	testwait.Until(t, "HoldPosition to answer false once the batch drops the hold", func() (bool, bool) {
		var ok bool
		caller.call(t, func(_ context.Context, p *scan.Partition) { _, ok = p.HoldPosition(held) })
		return ok, !ok
	})
}

func holdPositionAfterActivation(t *testing.T) {
	options := fanouttest.Options{LivenessAge: 3 * time.Second}
	w := startHoldWorld(t, 1, options)
	held := w.sessionIn(t, "ses_activation", 0)
	keys := []string{
		fanouttest.TopicKey(t, held, contextOf(t, held, ctxN(1)), alpha),
		fanouttest.TopicKey(t, held, contextOf(t, held, ctxN(2)), bravo),
	}
	faults := func(proxy *testnats.Proxy) {
		for _, key := range keys {
			fanouttest.NoMessageForKey(t, proxy, key, testnats.UntilReleased)
		}
	}
	opts := w.options("replica-a")
	opts.LivenessEvery = options.LivenessEvery()
	r := w.run(t, 0, opts, faults)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	cut := w.register(t, held, ctxN(1), alpha)
	w.register(t, held, ctxN(2), bravo)
	d1 := w.directMail(t, held)
	w.awaitCheckpoint(t, 0, d1)
	w.awaitHeldValue(t, held, ctxN(1))
	w.awaitHeldValue(t, held, ctxN(2))

	firstAnswer := func(holder string) (*holdReplica, <-chan protocol.Position) {
		answers := make(chan protocol.Position, 1)
		var once sync.Once
		next := w.options(holder)
		next.LivenessEvery = options.LivenessEvery()
		next.HoldHooks.Turn = func(_ context.Context, _ uint32, p *scan.Partition) {
			once.Do(func() {
				pos, _ := p.HoldPosition(held)
				answers <- pos
			})
		}
		return w.run(t, 0, next, faults), answers
	}
	r.drain(t)
	restarted, answer := firstAnswer("replica-a")
	if got := testwait.Receive(t, "the restarted owner's first HoldPosition", answer); got.Seq != cut {
		t.Fatalf("after a restart HoldPosition answers %+v before the first decision, want the lowest stored hold %d", got, cut)
	}
	restarted.crash(t)
	_, answer = firstAnswer("replica-b")
	if got := testwait.Receive(t, "the second replica's first HoldPosition", answer); got.Seq != cut {
		t.Fatalf("after a takeover HoldPosition answers %+v before the first decision, want the lowest stored hold %d", got, cut)
	}
}

// A takeover of a partition where one session's hold began many sources before the checkpoint,
// with each read below the activation's checkpoint held back far past 15 seconds, delays no other
// session's copies: with Batch at 4, another session's six new sources are each copied within 15
// seconds of the replica's loss or of the source's store, whichever is later, and the checkpoint
// passes them, while the held range waits to be read.
func TestALongHoldDelaysNoOtherSessionsCopiesAfterATakeover(t *testing.T) {
	options := fanouttest.Options{LivenessAge: 3 * time.Second}
	w := startHoldWorld(t, 1, options)
	held, other := w.sessionIn(t, "ses_long", 0), w.sessionIn(t, "ses_quick", 0)
	caller := newTurnCaller()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var checkpoint atomic.Uint64
	checkpoint.Store(^uint64(0))
	blocked := func(ctx context.Context, _ uint32, seq uint64) error {
		if seq <= checkpoint.Load() {
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	opts := w.options("replica-a")
	opts.Settings.Batch = 4
	opts.LivenessEvery = options.LivenessEvery()
	opts.HoldHooks = scan.HoldHooks{Turn: caller.turn, BeforeHeldRead: blocked}
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, held, ctxN(1), alpha)
	w.register(t, other, ctxN(1), bravo)
	w.awaitItems(t, "the other session's registration", other, ctxN(1), registration)
	start := w.directMail(t, held)
	w.awaitItems(t, "before the hold", held, ctxN(1), registration, copyOf(start))
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.HoldSession(held, protocol.HoldUnavailable, contextOf(t, held, ctxN(1)), protocol.Position{StreamID: w.notifications, Seq: start + 1}, time.Now())
	})
	var last uint64
	for range 12 {
		last = w.directMail(t, held)
	}
	w.awaitCheckpoint(t, 0, last)
	w.awaitHeldValue(t, held, ctxN(1))
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.EndHoldCause(held, protocol.HoldUnavailable, contextOf(t, held, ctxN(1)))
	})

	r.crash(t)
	lost := time.Now()
	checkpoint.Store(w.checkpoint(t, 0))
	next := w.options("replica-b")
	next.Settings.Batch = 4
	next.LivenessEvery = options.LivenessEvery()
	next.HoldHooks.BeforeHeldRead = blocked
	w.run(t, 1, next, nil)
	var sources []uint64
	for range 6 {
		sources = append(sources, w.directMail(t, other))
	}
	want := []string{registration}
	for _, seq := range sources {
		want = append(want, copyOf(seq))
	}
	w.awaitItems(t, "the other session's copies after the takeover", other, ctxN(1), want...)
	copies := map[uint64]time.Time{}
	for _, msg := range w.messagesOn(t, native.MailboxStream, mailboxOf(t, other, ctxN(1))) {
		if seq, err := strconv.ParseUint(natsgo.Header(msg.Header).Get(native.HeaderSourceSeq), 10, 64); err == nil {
			copies[seq] = msg.Time
		}
	}
	for _, seq := range sources {
		src, err := w.ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, seq)
		if err != nil {
			t.Fatalf("read the source at %d: %v", seq, err)
		}
		from := lost
		if src.Time.After(from) {
			from = src.Time
		}
		if took := copies[seq].Sub(from); took > 15*time.Second {
			t.Fatalf("the copy of %d was stored %v after the later of the replica's loss and its source's store, want within 15 s", seq, took)
		}
	}
	w.awaitCheckpoint(t, 0, sources[len(sources)-1])
	w.requireItems(t, "while the held range waits to be read", held, ctxN(1), registration, copyOf(start))
}

// A session's hold ends while the partition goes on deciding its sources: the drain reads on from
// the hold position past where it started, the session's sources decided meanwhile join it in
// order, and every copy is stored once and in source order, the session leaving the hold only once
// the drain has caught up. A crash after the drain's last copy and before the batch that drops the
// hold position leaves the position, from which the next activation drains again, storing no copy
// twice, and drops it then. A drained copy that a full ENVOY_MAILBOXES refuses keeps the stored
// hold position, which HoldPosition answers, across later batches, and a crash before room returns
// drains again from it, storing the copy once.
func TestADrainCatchesUpBeforeItsSessionLeavesTheHold(t *testing.T) {
	t.Run("the drain catches up with sources decided meanwhile", drainCatchesUp)
	t.Run("a drained copy a full stream refuses keeps the hold", drainWaitsOnAFullStream)
}

func drainCatchesUp(t *testing.T) {
	options := fanouttest.Options{LivenessAge: 3 * time.Second}
	w := startHoldWorld(t, 1, options)
	held := w.sessionIn(t, "ses_drain", 0)
	var delay atomic.Int64
	caller := newTurnCaller()
	opts := w.options("replica-a")
	opts.LivenessEvery = options.LivenessEvery()
	opts.HoldHooks = scan.HoldHooks{Turn: caller.turn, BeforeHeldRead: func(ctx context.Context, _ uint32, _ uint64) error {
		select {
		case <-time.After(time.Duration(delay.Load())):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, held, ctxN(1), alpha)
	start := w.directMail(t, held)
	w.awaitItems(t, "before the hold", held, ctxN(1), registration, copyOf(start))
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.HoldSession(held, protocol.HoldUnavailable, contextOf(t, held, ctxN(1)), protocol.Position{StreamID: w.notifications, Seq: start + 1}, time.Now())
	})
	want := []string{registration, copyOf(start)}
	for range 4 {
		want = append(want, copyOf(w.directMail(t, held)))
	}
	w.awaitHeldValue(t, held, ctxN(1))
	// While the drain runs only the batch that drops the hold position writes the context's value,
	// so withholding the value keeps that batch from landing and lets the batches before it commit;
	// a withheld checkpoint would hold the partition's goroutine in each commit for five batches'
	// request timeouts.
	withheld := r.proxy.Withhold("$KV."+topology.FanoutStateBucket+"."+store.ContextPrefix(0)+held+"."+contextOf(t, held, ctxN(1)), "")
	delay.Store(int64(300 * time.Millisecond))
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.EndHoldCause(held, protocol.HoldUnavailable, contextOf(t, held, ctxN(1)))
	})
	for range 6 {
		want = append(want, copyOf(w.directMail(t, held)))
	}
	w.awaitItems(t, "once the drain has caught up", held, ctxN(1), want...)
	r.crash(t)
	withheld.Drop()
	if got := w.heldValue(t, held, ctxN(1)); got.HoldSeq == nil || *got.HoldSeq != start+1 {
		t.Fatalf("after a crash before the hold's last batch the value is %+v, want its hold at %d", got, start+1)
	}
	next := w.options("replica-b")
	next.LivenessEvery = options.LivenessEvery()
	second := w.run(t, 1, next, nil)
	w.awaitOwned(t, second.Service, "the second replica to take partition 0 over")
	w.awaitUnheldValue(t, held, ctxN(1))
	w.requireItems(t, "after the drain again", held, ctxN(1), want...)
}

func drainWaitsOnAFullStream(t *testing.T) {
	options := fanouttest.Options{MailboxesMaxBytes: 1 << 20, LivenessAge: 3 * time.Second}
	w := startHoldWorld(t, 1, options)
	held := w.sessionIn(t, "ses_drain_full", 0)
	var logs logtest.Recorder
	caller := newTurnCaller()
	opts := w.options("replica-a")
	opts.Logger = slog.New(&logs)
	opts.LivenessEvery = options.LivenessEvery()
	opts.HoldHooks.Turn = caller.turn
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, held, ctxN(1), alpha)
	start := w.directMail(t, held)
	w.awaitItems(t, "before the hold", held, ctxN(1), registration, copyOf(start))
	position := protocol.Position{StreamID: w.notifications, Seq: start + 1}
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.HoldSession(held, protocol.HoldUnavailable, contextOf(t, held, ctxN(1)), position, time.Now())
	})
	h1, h2 := w.directMail(t, held), w.directMail(t, held)
	w.awaitHeldValue(t, held, ctxN(1))
	w.fillMailboxes(t)
	refused := fanouttest.RefusedWrites(logs.Records())
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.EndHoldCause(held, protocol.HoldUnavailable, contextOf(t, held, ctxN(1)))
	})
	testwait.Until(t, "the full stream to refuse the drain's copy", func() (int, bool) {
		n := fanouttest.RefusedWrites(logs.Records())
		return n, n > refused
	})
	w.awaitCheckpoint(t, 0, w.topic(t, "notifications.team.nobody"))
	if got := w.heldValue(t, held, ctxN(1)); got.HoldSeq == nil || *got.HoldSeq != position.Seq {
		t.Fatalf("while the drain's copy waits on the full stream the value is %+v, want its hold at %d", got, position.Seq)
	}
	var answer protocol.Position
	var ok bool
	caller.call(t, func(_ context.Context, p *scan.Partition) { answer, ok = p.HoldPosition(held) })
	if !ok || answer.Seq != position.Seq {
		t.Fatalf("while the drain's copy waits on the full stream HoldPosition answers %+v, %t, want %d", answer, ok, position.Seq)
	}
	r.crash(t)
	w.purgeFiller(t)
	next := w.options("replica-b")
	next.LivenessEvery = options.LivenessEvery()
	second := w.run(t, 1, next, nil)
	w.awaitOwned(t, second.Service, "the second replica to take partition 0 over")
	w.awaitItems(t, "once room returns after the crash", held, ctxN(1), registration, copyOf(start), copyOf(h1), copyOf(h2))
	w.awaitUnheldValue(t, held, ctxN(1))
}

// A pending session's absence retirements wait while it is pending, not its retire step's: with
// Batch at 4, the checkpoint stays below the mark's source while fewer than four sources sit above
// it, and a copy for the session is stored meanwhile; at the batch bound the checkpoint passes the
// mark while the session stays pending and its absence retirements still wait, and the replica's
// batch-bound hook (RegisterBatchBoundReached) is called with the session once, never before;
// EndPending publishes them. A restart while the session is pending again below the bound brings
// it back not pending, its absence retirement published again, until SetPending makes it pending
// with the same effects; a SetPending at a source the checkpoint has passed, or at a source of
// another identity of the stream, holds no checkpoint. Its retire step publishes its retirement
// requests while it is pending, and once the heads view holds them calls the retire-end hook: a
// hook that answers not done leaves retire not done, and one that calls EndPending and answers
// done makes retire done and ends the pending view below the bound, with no call of the
// batch-bound hook.
func TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_pending", 0)
	fake := clocktest.New(time.Now())
	ticking := make(chan struct{})
	t.Cleanup(func() { close(ticking) })
	go func() {
		for {
			select {
			case <-ticking:
				return
			case <-time.After(5 * time.Millisecond):
				fake.Advance(50 * time.Millisecond)
			}
		}
	}()
	caller := newTurnCaller()
	var mu sync.Mutex
	var ends int
	var answer func(context.Context, string) (bool, error)
	var reached []string
	atBound := func(s string) {
		mu.Lock()
		reached = append(reached, s)
		mu.Unlock()
	}
	boundCalls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reached)
	}
	opts := w.options("replica-a")
	opts.Clock = fake
	opts.CheckpointEvery = 100 * time.Millisecond
	opts.AuthorityPassEvery, opts.AuthorityRewriteEvery, opts.FenceRefreshEvery = 1000*time.Hour, 1000*time.Hour, 1000*time.Hour
	opts.ReadinessEvery = 1000 * time.Hour
	opts.Settings.Batch = 4
	opts.HoldHooks.Turn = caller.turn
	end := func(ctx context.Context, s string) (bool, error) {
		mu.Lock()
		ends++
		f := answer
		mu.Unlock()
		if f == nil {
			return true, nil
		}
		return f(ctx, s)
	}
	r := w.run(t, 0, opts, nil)
	if err := r.RegisterRetireEnd(end); err != nil {
		t.Fatalf("register the test's retire-end hook: %v", err)
	}
	if err := r.RegisterBatchBoundReached(atBound); err != nil {
		t.Fatalf("register the test's batch-bound hook: %v", err)
	}
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	context1 := w.headsOf(t, sid, ctxN(1))
	context1.Register(alpha)
	w.awaitItems(t, "the registration", sid, ctxN(1), registration)
	requests := func() int { return len(w.requestsOf(t, sid)) }

	// The batch bound counts every source above the checkpoint, so the sources before the mark are
	// committed first, or a lagging checkpoint lets the bound pass the mark.
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	mark := w.lastSeq(t) + 1
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.SetPending(sid, protocol.Position{StreamID: w.notifications, Seq: mark})
	})
	if got := w.directMail(t, sid); got != mark {
		t.Fatalf("the mark's source was stored at %d, want %d", got, mark)
	}
	w.awaitItems(t, "a copy made while pending", sid, ctxN(1), registration, copyOf(mark))
	for range 76 {
		fake.Advance(time.Hour)
		caller.call(t, func(context.Context, *scan.Partition) {})
	}
	if n := requests(); n != 0 {
		t.Fatalf("the owner requested %d retirements of the pending session's absent context, want none", n)
	}
	if got := w.checkpoint(t, 0); got >= mark {
		t.Fatalf("partition 0's checkpoint is at %d while the session is pending below the bound, want below the mark %d", got, mark)
	}
	if got := boundCalls(); len(got) != 0 {
		t.Fatalf("below the bound the batch-bound hook was called with %v, want no call", got)
	}

	var bound uint64
	for range 4 {
		bound = w.topic(t, charlie)
	}
	w.awaitCheckpoint(t, 0, bound)
	if got := boundCalls(); !slices.Equal(got, []string{sid}) {
		t.Fatalf("once the bound let the checkpoint pass the mark the batch-bound hook was called with %v, want [%s]", got, sid)
	}
	for range 2 {
		fake.Advance(time.Hour)
		caller.call(t, func(context.Context, *scan.Partition) {})
	}
	if n := requests(); n != 0 {
		t.Fatalf("past the bound the owner requested %d retirements of the session that stays pending, want none", n)
	}
	caller.call(t, func(_ context.Context, p *scan.Partition) { p.EndPending(sid) })
	testwait.Until(t, "the absence retirement once the pending view ends", func() (int, bool) {
		fake.Advance(time.Minute)
		n := requests()
		return n, n > 0
	})

	undecided := w.lastSeq(t) + 1
	caller.call(t, func(_ context.Context, p *scan.Partition) {
		p.SetPending(sid, protocol.Position{StreamID: w.notifications, Seq: undecided})
	})
	before := requests()
	r.drain(t)
	restartCaller := newTurnCaller()
	opts.HoldHooks.Turn = restartCaller.turn
	restarted := w.run(t, 0, opts, nil)
	if err := restarted.RegisterRetireEnd(end); err != nil {
		t.Fatalf("register the test's retire-end hook again: %v", err)
	}
	if err := restarted.RegisterBatchBoundReached(atBound); err != nil {
		t.Fatalf("register the test's batch-bound hook again: %v", err)
	}
	w.awaitOwned(t, restarted.Service, "the restarted replica to run partition 0")
	testwait.Until(t, "the restarted owner to request the absent context's retirement, the session not pending", func() (int, bool) {
		fake.Advance(time.Minute)
		n := requests()
		return n, n > before
	})
	passed := func(pos protocol.Position) {
		t.Helper()
		restartCaller.call(t, func(_ context.Context, p *scan.Partition) { p.SetPending(sid, pos) })
		w.awaitCheckpoint(t, 0, w.topic(t, charlie))
	}
	passed(protocol.Position{StreamID: w.notifications, Seq: mark})
	passed(protocol.Position{StreamID: "an-earlier-identity", Seq: w.lastSeq(t) + 1})
	again := w.lastSeq(t) + 1
	restartCaller.call(t, func(_ context.Context, p *scan.Partition) {
		p.SetPending(sid, protocol.Position{StreamID: w.notifications, Seq: again})
	})
	w.topic(t, charlie)
	testwait.Until(t, "the owner to pass the sources below the mark", func() (uint64, bool) {
		got := w.checkpoint(t, 0)
		return got, got == again-1
	})

	retiring := requests()
	mu.Lock()
	answer = func(context.Context, string) (bool, error) { return false, nil }
	mu.Unlock()
	retire := func() bool {
		var done bool
		var err error
		restartCaller.call(t, func(ctx context.Context, p *scan.Partition) { done, err = p.Retire(ctx, sid) })
		if err != nil {
			t.Fatalf("the retire step: %v", err)
		}
		return done
	}
	if retire() {
		t.Fatalf("the retire step answered done before the heads view holds the retirement")
	}
	if n := requests(); n <= retiring {
		t.Fatalf("the retire step of the pending session published no retirement request")
	}
	context1.Retire()
	// A retire step taken before the owner decides the retiring head publishes one more request,
	// which can fill the window to the batch bound while the pending view stands.
	testwait.Until(t, "the heads view to hold the retirement", func() (listenerwire.FanoutContextStatus, bool) {
		var st protocol.ContextState
		var held bool
		restartCaller.call(t, func(_ context.Context, p *scan.Partition) {
			st, held = p.State().Contexts[protocol.ContextKey{Session: context1.SID, Context: context1.Ctx}]
		})
		return st.Status, held && st.Status != listenerwire.FanoutContextStatusRegistered
	})
	testwait.Until(t, "the retire-end hook to be called once the heads view holds the retirement", func() (int, bool) {
		done := retire()
		mu.Lock()
		n := ends
		mu.Unlock()
		if done {
			t.Fatalf("the retire step answered done while the retire-end hook answers not done")
		}
		return n, n > 0
	})
	mu.Lock()
	answer = func(context.Context, string) (bool, error) {
		restartCaller.current().EndPending(sid)
		return true, nil
	}
	mu.Unlock()
	if !retire() {
		t.Fatalf("the retire step answered not done once the retire-end hook ends the view and answers done")
	}
	w.awaitCheckpoint(t, 0, again)
	if got := boundCalls(); !slices.Equal(got, []string{sid}) {
		t.Fatalf("the batch-bound hook was called with %v, want only the first view's [%s]", got, sid)
	}
}

// A hook registered a second time fails the service's start with ErrHookRegistered, and one
// registered after the replica's first partition activated stops the service with it, for each of
// the four hooks, never replacing the hook the partitions run with; a service that registers each
// once starts and runs its partitions with them.
func TestAHookRegisteredTwiceFailsTheServicesStart(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	called := make(map[string]*atomic.Int64)
	hooks := map[string]func(s *service.Service, name string) error{
		"RegisterStandingMark": func(s *service.Service, name string) error {
			return s.RegisterStandingMark(func() ([]service.StandingMark, error) { called[name].Add(1); return nil, nil })
		},
		"RegisterMoveBack": func(s *service.Service, name string) error {
			return s.RegisterMoveBack(func(context.Context, []byte, service.MoveOps) ([]byte, error) { called[name].Add(1); return nil, nil })
		},
		"RegisterRetireEnd": func(s *service.Service, name string) error {
			return s.RegisterRetireEnd(func(context.Context, string) (bool, error) { called[name].Add(1); return true, nil })
		},
		"RegisterBatchBoundReached": func(s *service.Service, name string) error {
			return s.RegisterBatchBoundReached(func(string) { called[name].Add(1) })
		},
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range hooks {
			if !yield(name) {
				return
			}
		}
	})
	for _, name := range names {
		called[name] = &atomic.Int64{}
	}
	stopped := func(r *holdReplica, what string) {
		testwait.Receive(t, what, r.Done())
		if err := r.Err(); !errors.Is(err, service.ErrHookRegistered) {
			t.Fatalf("%s: the service stopped with %v, want ErrHookRegistered", what, err)
		}
	}
	for _, name := range names {
		r := w.run(t, 0, w.options("replica-a"), nil)
		if err := hooks[name](r.Service, name); err != nil {
			t.Fatalf("the first %s: %v", name, err)
		}
		if err := hooks[name](r.Service, name); !errors.Is(err, service.ErrHookRegistered) {
			t.Fatalf("a second %s answered %v, want ErrHookRegistered", name, err)
		}
		stopped(r, "a service whose "+name+" was registered twice")
		if owned := r.Owned(); len(owned) != 0 {
			t.Fatalf("a service whose %s was registered twice runs %v, want no partition", name, owned)
		}
		r.drain(t)
	}
	sid := w.sessionIn(t, "ses_hooks", 0)
	head := w.headsOf(t, sid, ctxN(1))
	head.Register(alpha)
	for _, name := range names {
		r := w.run(t, 0, w.options("replica-a"), nil)
		w.awaitOwned(t, r.Service, "the replica to run partition 0 before the late "+name)
		if err := hooks[name](r.Service, name); !errors.Is(err, service.ErrHookRegistered) {
			t.Fatalf("a %s after the first activation answered %v, want ErrHookRegistered", name, err)
		}
		stopped(r, "a service whose "+name+" came after its first activation")
		r.drain(t)
	}
	for _, name := range names {
		if n := called[name].Load(); n != 0 {
			t.Fatalf("the %s that failed was called %d times, want never", name, n)
		}
	}
	caller := newTurnCaller()
	opts := w.options("replica-a")
	opts.HoldHooks.Turn = caller.turn
	r := w.run(t, 0, opts, nil)
	for _, name := range names {
		if err := hooks[name](r.Service, name); err != nil {
			t.Fatalf("%s once: %v", name, err)
		}
	}
	w.awaitOwned(t, r.Service, "the replica that registered each hook once to run partition 0")
	w.awaitItems(t, "the registration", sid, ctxN(1), registration)
	head.Retire()
	testwait.Until(t, "the registered retire-end hook to be called by the retire step", func() (int64, bool) {
		caller.call(t, func(ctx context.Context, p *scan.Partition) {
			if _, err := p.Retire(ctx, sid); err != nil {
				t.Fatalf("the retire step: %v", err)
			}
		})
		n := called["RegisterRetireEnd"].Load()
		return n, n > 0
	})
	if err := r.Err(); err != nil {
		t.Fatalf("the service that registered each hook once stopped: %v", err)
	}
}

type turnCaller struct {
	calls chan func(context.Context, *scan.Partition)
	mu    sync.Mutex
	last  *scan.Partition
}

func newTurnCaller() *turnCaller {
	return &turnCaller{calls: make(chan func(context.Context, *scan.Partition))}
}

func (c *turnCaller) turn(ctx context.Context, _ uint32, p *scan.Partition) {
	c.mu.Lock()
	c.last = p
	c.mu.Unlock()
	for {
		select {
		case call := <-c.calls:
			call(ctx, p)
		default:
			return
		}
	}
}

func (c *turnCaller) current() *scan.Partition {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

func (c *turnCaller) call(t *testing.T, f func(context.Context, *scan.Partition)) {
	t.Helper()
	done := make(chan struct{})
	call := func(ctx context.Context, p *scan.Partition) {
		defer close(done)
		f(ctx, p)
	}
	select {
	case c.calls <- call:
	case <-testwait.Context(t).Done():
		t.Fatalf("no turn of the partition took the test's call")
	}
	testwait.Receive(t, "the partition's goroutine to take the test's call", done)
}

func (w *holdWorld) lastSeq(t *testing.T) uint64 {
	t.Helper()
	status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s at the leader: %v", bus.Stream, err)
	}
	return status.LastSequence
}

func (w *holdWorld) requestsOf(t *testing.T, sid string) []listenerwire.CatchupOwnerRetirementRequest {
	t.Helper()
	var out []listenerwire.CatchupOwnerRetirementRequest
	for _, msg := range w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(uint64(native.FanoutPartition(sid, w.partitions)))) {
		request, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("decode a retirement request: %v", err)
		}
		if request.SessionID == sid {
			out = append(out, request)
		}
	}
	return out
}

type holdCaller struct {
	sid, ctx string
	mu       sync.Mutex
	after    uint64
	ending   bool
	held     chan struct{}
	crash    func()
}

func newHoldCaller(sid, ctx string) *holdCaller {
	return &holdCaller{sid: sid, ctx: ctx, held: make(chan struct{})}
}

func (h *holdCaller) begin(after uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.after = after
}

func (h *holdCaller) end() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ending = true
}

func (h *holdCaller) turn(_ context.Context, _ uint32, p *scan.Partition) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.after != 0 && p.Seen() >= h.after:
		p.HoldSession(h.sid, protocol.HoldUnavailable, h.ctx, protocol.Position{StreamID: p.Identity(), Seq: h.after}, time.Now())
		h.after = 0
		if h.crash != nil {
			h.crash()
		}
		close(h.held)
	case h.ending:
		p.EndHoldCause(h.sid, protocol.HoldUnavailable, h.ctx)
		h.ending = false
	}
}

type holdWorld struct {
	*world
	writer        jetstream.JetStream
	notifications string
	contexts      jetstream.KeyValue
}

func startHoldWorld(t *testing.T, partitions uint32, options fanouttest.Options) *holdWorld {
	t.Helper()
	return startHoldWorldOf(t, fanouttest.RigConfig{}, partitions, options)
}

func startHoldWorldOf(t *testing.T, config fanouttest.RigConfig, partitions uint32, options fanouttest.Options) *holdWorld {
	t.Helper()
	w := &holdWorld{world: startWorldOf(t, config, partitions, options)}
	conn := w.rig.Connect(t, 2, w.rig.Writer)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open the writer's JetStream: %v", err)
	}
	w.writer = js
	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	w.notifications = s.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	if w.contexts, err = w.ops.JetStream(store.ContextRecordsStream).KeyValue(testnats.Context(t), native.ContextRecordsBucket); err != nil {
		t.Fatalf("open %s: %v", native.ContextRecordsBucket, err)
	}
	return w
}

type holdReplica struct {
	*service.Service
	holder string
	conn   *natsgo.Conn
	proxy  *testnats.Proxy
	once   sync.Once
}

func (w *holdWorld) run(t *testing.T, member int, opts service.Options, faults func(*testnats.Proxy)) *holdReplica {
	t.Helper()
	conn, proxy := w.rig.DialStorage(t, member)
	if faults != nil {
		faults(proxy)
	}
	opts.Pinned = w.rig.KeepPinned(t, proxy.URL())
	s, err := service.Run(conn, opts)
	if err != nil {
		t.Fatalf("run the service of %s: %v", opts.Settings.Holder, err)
	}
	r := &holdReplica{Service: s, holder: opts.Settings.Holder, conn: conn, proxy: proxy}
	t.Cleanup(func() { r.drain(t) })
	return r
}

func (r *holdReplica) drain(t *testing.T) {
	t.Helper()
	r.once.Do(func() {
		r.proxy.Restore()
		if err := r.Drain(testnats.Context(t)); err != nil {
			t.Errorf("drain the service of %s: %v", r.holder, err)
		}
		r.conn.Close()
	})
}

func (r *holdReplica) crash(t *testing.T) {
	t.Helper()
	r.once.Do(func() {
		r.conn.Close()
		_ = r.Drain(context.Background())
	})
}

func (w *holdWorld) awaitOwned(t *testing.T, s *service.Service, what string) {
	t.Helper()
	want := make([]uint32, w.partitions)
	for p := range want {
		want[p] = uint32(p)
	}
	testwait.Until(t, what, func() ([]uint32, bool) {
		owned := s.Owned()
		return owned, slices.Equal(owned, want)
	})
}

func ctxN(n int) string { return strconv.Itoa(n) }

func contextProjects(t *testing.T, n string) []string {
	t.Helper()
	if n == ctxN(1) {
		return []string{project}
	}
	return []string{project, "P" + n}
}

func contextOf(t *testing.T, sid, n string) string {
	t.Helper()
	ctx, err := native.ContextID(sid, native.ProjectScopePerson, false, contextProjects(t, n))
	if err != nil {
		t.Fatalf("the id of %s's context %s: %v", sid, n, err)
	}
	return ctx
}

func mailboxOf(t *testing.T, sid, n string) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(sid, contextOf(t, sid, n))
	if err != nil {
		t.Fatalf("the mailbox subject of %s/%s: %v", sid, n, err)
	}
	return subject
}

func (w *holdWorld) sessionIn(t *testing.T, prefix string, partition uint32) string {
	t.Helper()
	for n := range 10000 {
		sid := prefix + "_" + strconv.Itoa(n)
		if native.FanoutPartition(sid, w.partitions) == partition {
			return sid
		}
	}
	t.Fatalf("no session id of prefix %s falls in partition %d of %d", prefix, partition, w.partitions)
	return ""
}

func (w *holdWorld) headsOf(t *testing.T, sid, n string) *fanouttest.HeadContext {
	t.Helper()
	return w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, n)...)
}

func (w *holdWorld) register(t *testing.T, sid, n string, topics ...string) uint64 {
	t.Helper()
	return w.headsOf(t, sid, n).Register(topics...)
}

func (w *holdWorld) replace(t *testing.T, context *fanouttest.HeadContext, topic string) uint64 {
	t.Helper()
	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatalf("the digest of %s: %v", topic, err)
	}
	text, err := listenerwire.EncodeCatchupTopicText(topic)
	if err != nil {
		t.Fatalf("the text of %s: %v", topic, err)
	}
	if _, err := w.contexts.Put(testnats.Context(t), fanouttest.TopicKey(t, context.SID, context.Ctx, topic), text); err != nil {
		t.Fatalf("put the text of %s: %v", topic, err)
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatalf("draw a change id: %v", err)
	}
	change := hex.EncodeToString(id[:])
	old := context.Head()
	origin := listenerwire.CatchupHeadIdentity{Origin: old.Registration.Identity.Origin}
	head := old
	head.StatusBefore, head.Status = old.Status, listenerwire.CatchupStatusRegistered
	head.Registration = listenerwire.CatchupHeadRegistration{ID: change, Identity: origin, Accepted: []string{digest}, Watermark: old.Registration.Watermark}
	head.Follows = []string{digest}
	head.Change = listenerwire.CatchupHeadChange{ID: change, Identity: origin, Kind: listenerwire.CatchupChangeRegistration,
		Topics: []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: digest, Follows: true}}}}
	head.Collect = nil
	return context.Write(head)
}

func (w *holdWorld) publish(t *testing.T, msg *natsgo.Msg) uint64 {
	t.Helper()
	ack, err := w.writer.PublishMsg(testnats.Context(t), msg)
	if err != nil || ack.Stream != bus.Stream {
		t.Fatalf("store a source on %s: %+v, %v; want it in %s", msg.Subject, ack, err, bus.Stream)
	}
	return ack.Sequence
}

func (w *holdWorld) topic(t *testing.T, subject string) uint64 {
	t.Helper()
	return w.publish(t, &natsgo.Msg{Subject: subject, Data: []byte(`{"test":"topic"}`)})
}

func (w *holdWorld) directMail(t *testing.T, sid string) uint64 {
	t.Helper()
	return w.publish(t, &natsgo.Msg{Subject: contracts.AgentSubject(project, sid), Data: []byte(`{"test":"direct"}`)})
}

type witnessWriteAnswer struct {
	answer testnats.Answer
	at     time.Time
	before []testnats.Publish
}

type witnessWrites struct {
	mu      sync.Mutex
	answers []witnessWriteAnswer
}

func (w *holdWorld) watchWitnessWrites(t *testing.T, r *holdReplica, sid, n string) *witnessWrites {
	t.Helper()
	subject, err := native.ContextHeadKeySubject(sid, contextOf(t, sid, n))
	if err != nil {
		t.Fatal(err)
	}
	publishes := r.proxy.RecordPublishes(mailboxOf(t, sid, n))
	writes := &witnessWrites{}
	watch := r.proxy.RewriteAnswers(subject, `"witness":`, func(answer testnats.Answer) testnats.Answer {
		writes.mu.Lock()
		defer writes.mu.Unlock()
		writes.answers = append(writes.answers, witnessWriteAnswer{answer: answer, at: time.Now(), before: publishes.Publishes()})
		return answer
	})
	t.Cleanup(watch.Release)
	return writes
}

func (w *witnessWrites) refusals(t *testing.T) (int, time.Duration) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var first, last time.Time
	n := 0
	for _, answer := range w.answers {
		var response struct {
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(answer.answer.Data, &response); err != nil {
			t.Fatalf("decode a witness write's answer %s: %v", answer.answer.Data, err)
		}
		if response.Error == nil {
			continue
		}
		if response.Error.Description != "maximum bytes exceeded" {
			t.Fatalf("a witness write was refused with %q, want the bucket's byte limit", response.Error.Description)
		}
		if n == 0 {
			first = answer.at
		}
		last = answer.at
		n++
	}
	return n, last.Sub(first)
}

func (w *holdWorld) requireStoredWitness(t *testing.T, writes *witnessWrites, sid, n string, cut uint64) {
	t.Helper()
	key, err := native.ContextHeadKey(sid, contextOf(t, sid, n))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := w.contexts.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatal(err)
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](entry.Value())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := native.RegistrationStream(w.notifications)
	if err != nil {
		t.Fatal(err)
	}
	want := native.ContextRetirementPair{Seq: cut, Stream: stream}
	if head.Registration.Witness == nil || head.Registration.Witness.ContextRetirementPair != want {
		t.Fatalf("the recovered witness is %+v, want %+v", head.Registration.Witness, want)
	}
	writes.mu.Lock()
	answers := slices.Clone(writes.answers)
	writes.mu.Unlock()
	for _, answer := range answers {
		var ack jetstream.PubAck
		if json.Unmarshal(answer.answer.Data, &ack) != nil || ack.Stream != store.ContextRecordsStream || ack.Sequence == 0 {
			continue
		}
		if len(answer.before) != 0 {
			t.Fatalf("a mailbox write preceded the successful witness acknowledgement: %+v", answer.before)
		}
		return
	}
	t.Fatal("the witness had no successful write acknowledgement before the copies")
}

func (w *holdWorld) unavailable(t *testing.T, r *holdReplica, sid, n, topic string) *testnats.ReplacedAnswers {
	t.Helper()
	return fanouttest.NoMessageForKey(t, r.proxy, fanouttest.TopicKey(t, sid, contextOf(t, sid, n), topic), testnats.UntilReleased)
}

func (w *holdWorld) unresolvable(t *testing.T, r *holdReplica, sid, n string) *testnats.ReplacedAnswers {
	t.Helper()
	subject, err := native.ContextSubject(sid, contextOf(t, sid, n))
	if err != nil {
		t.Fatal(err)
	}
	return r.proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), `"next_by_subj":"`+subject+`"`, testnats.UntilReleased)
}

func (w *holdWorld) messagesOn(t *testing.T, stream, subject string) []bus.SubjectMessage {
	t.Helper()
	var out []bus.SubjectMessage
	for next := uint64(0); ; {
		msg, err := w.ops.Leader(stream).NextBySubject(testnats.Context(t), stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read %s on %s at the leader: %v", stream, subject, err)
		}
		out = append(out, msg)
		next = msg.Sequence + 1
	}
}

func copyOf(seq uint64) string { return "copy " + strconv.FormatUint(seq, 10) }

func (w *holdWorld) items(t *testing.T, sid, n string) []string {
	t.Helper()
	var out []string
	for _, msg := range fanouttest.ApplicationMailboxItems(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, n))) {
		header := natsgo.Header(msg.Header)
		switch marker := header.Get(native.HeaderMarker); marker {
		case "":
			out = append(out, "copy "+header.Get(native.HeaderSourceSeq))
		case native.MarkerGap:
			out = append(out, "gap "+header.Get(native.HeaderGapKind))
		default:
			out = append(out, marker)
		}
	}
	return out
}

func (w *holdWorld) registrationAt(t *testing.T, sid, n string) uint64 {
	t.Helper()
	for _, msg := range fanouttest.ApplicationMailboxItems(t, w.messagesOn(t, native.MailboxStream, mailboxOf(t, sid, n))) {
		header := natsgo.Header(msg.Header)
		if header.Get(native.HeaderMarker) == registration {
			seq, err := strconv.ParseUint(header.Get(native.HeaderSourceSeq), 10, 64)
			if err != nil {
				t.Fatalf("the registration marker of %s/%s names the source %q: %v", sid, n, header.Get(native.HeaderSourceSeq), err)
			}
			return seq
		}
	}
	t.Fatalf("the mailbox of %s/%s holds no registration marker", sid, n)
	return 0
}

func (w *holdWorld) awaitItems(t *testing.T, what, sid, n string, want ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: %s's mailbox in its context %s to hold %v", what, sid, n, want), func() ([]string, bool) {
		got := w.items(t, sid, n)
		return got, slices.Equal(got, want)
	})
}

func (w *holdWorld) requireItems(t *testing.T, what, sid, n string, want ...string) {
	t.Helper()
	if got := w.items(t, sid, n); !slices.Equal(got, want) {
		t.Fatalf("%s: %s's mailbox in its context %s holds %v, want %v", what, sid, n, got, want)
	}
}

func (w *holdWorld) checkpoint(t *testing.T, partition uint32) uint64 {
	t.Helper()
	return w.checkpointValue(t, partition).SourceSeq
}

// checkpointValue is partition's checkpoint as envoy_fanout's leader holds it, the zero checkpoint
// before the first.
func (w *holdWorld) checkpointValue(t *testing.T, partition uint32) listenerwire.FanoutCheckpoint {
	t.Helper()
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+listenerwire.CheckpointKey(partition)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutCheckpoint{}
	}
	if err != nil {
		t.Fatalf("read partition %d's checkpoint at the leader: %v", partition, err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode partition %d's checkpoint: %v", partition, err)
	}
	return checkpoint
}

// holdEndWatch reads envoy_fanout's stream in stored order, from its start on, on one context's
// value key and its partition's checkpoint key. envoy_fanout keeps one version of each key, so only
// an ordered read sees the batch that ends a hold before a later batch replaces it.
type holdEndWatch struct {
	consumer                    jetstream.Consumer
	valueSubject, checkpointKey string
}

// watchHoldEnd starts the read of session sid's context n's value and its partition's checkpoint.
func (w *holdWorld) watchHoldEnd(t *testing.T, sid, n string) *holdEndWatch {
	t.Helper()
	partition := native.FanoutPartition(sid, w.partitions)
	stream, prefix := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."
	watch := &holdEndWatch{
		valueSubject:  prefix + store.ContextPrefix(partition) + sid + "." + contextOf(t, sid, n),
		checkpointKey: prefix + listenerwire.CheckpointKey(partition),
	}
	js, err := jetstream.New(w.ops.Conn(stream))
	if err != nil {
		t.Fatal(err)
	}
	watch.consumer, err = js.OrderedConsumer(testnats.Context(t), stream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{watch.valueSubject, watch.checkpointKey}, DeliverPolicy: jetstream.DeliverNewPolicy,
	})
	if err != nil {
		t.Fatalf("read %s in order on %s and %s: %v", stream, watch.valueSubject, watch.checkpointKey, err)
	}
	return watch
}

// checkpoint is the checkpoint of the batch that first stores the context's value without a hold
// position: the first checkpoint the read finds after that value, since a batch stores its
// checkpoint after its state keys (store.Owner.Checkpoint).
func (h *holdEndWatch) checkpoint(t *testing.T) listenerwire.FanoutCheckpoint {
	t.Helper()
	dropped := false
	return testwait.Until(t, "the batch that drops the hold position", func() (listenerwire.FanoutCheckpoint, bool) {
		msg, err := h.consumer.Next(jetstream.FetchMaxWait(time.Second))
		if errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
			return listenerwire.FanoutCheckpoint{}, false
		}
		if err != nil {
			t.Fatalf("read the next value or checkpoint: %v", err)
		}
		if len(msg.Data()) == 0 {
			return listenerwire.FanoutCheckpoint{}, false
		}
		switch msg.Subject() {
		case h.valueSubject:
			value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](msg.Data())
			if err != nil {
				t.Fatalf("decode the context's value: %v", err)
			}
			dropped = dropped || value.HoldSeq == nil
		case h.checkpointKey:
			checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data())
			if err != nil {
				t.Fatalf("decode the checkpoint: %v", err)
			}
			return checkpoint, dropped
		}
		return listenerwire.FanoutCheckpoint{}, false
	})
}

func (w *holdWorld) awaitCheckpoint(t *testing.T, partition uint32, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("partition %d's checkpoint to pass %d", partition, seq), func() (uint64, bool) {
		got := w.checkpoint(t, partition)
		return got, got >= seq
	})
}

func (w *holdWorld) contextValue(t *testing.T, sid, n string) (listenerwire.FanoutContextState, bool) {
	t.Helper()
	partition := native.FanoutPartition(sid, w.partitions)
	stream, key := "KV_"+topology.FanoutStateBucket, "$KV."+topology.FanoutStateBucket+"."+store.ContextPrefix(partition)+sid+"."+contextOf(t, sid, n)
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.FanoutContextState{}, false
	}
	if err != nil {
		t.Fatalf("read the value of %s/%s at the leader: %v", sid, n, err)
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](msg.Data)
	if err != nil {
		t.Fatalf("decode the value of %s/%s: %v", sid, n, err)
	}
	return value, true
}

func (w *holdWorld) heldValue(t *testing.T, sid, n string) listenerwire.FanoutContextState {
	t.Helper()
	value, ok := w.contextValue(t, sid, n)
	if !ok {
		t.Fatalf("envoy_fanout holds no value of %s/%s", sid, n)
	}
	return value
}

func (w *holdWorld) awaitHeldValue(t *testing.T, sid, n string) listenerwire.FanoutContextState {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the value of %s/%s to record its hold position", sid, n), func() (listenerwire.FanoutContextState, bool) {
		value, ok := w.contextValue(t, sid, n)
		return value, ok && value.HoldSeq != nil
	})
}

func (w *holdWorld) awaitUnheldValue(t *testing.T, sid, n string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the value of %s/%s to drop its hold position", sid, n), func() (listenerwire.FanoutContextState, bool) {
		value, ok := w.contextValue(t, sid, n)
		return value, ok && value.HoldSeq == nil && value.HoldStreamID == "" && value.HoldAt.IsZero() && value.Cut != nil
	})
}

func sameHold(a, b listenerwire.FanoutContextState) bool {
	return a.HoldSeq != nil && b.HoldSeq != nil && *a.HoldSeq == *b.HoldSeq && a.HoldStreamID == b.HoldStreamID && a.HoldAt.Equal(b.HoldAt)
}

func causesEnded(records []slog.Record, ctx string) int {
	n := 0
	for _, record := range records {
		if record.Message != "a session hold's cause ended" {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "context" && attr.Value.String() == ctx {
				n++
			}
			return true
		})
	}
	return n
}

func (w *holdWorld) awaitRetentionPast(t *testing.T, seq uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the source at %d to leave %s by age", seq, bus.Stream), func() (uint64, bool) {
		status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
		if err != nil {
			t.Fatalf("read %s at the leader: %v", bus.Stream, err)
		}
		return status.FirstSequence, status.FirstSequence > seq
	})
}

func drainPositions(positions <-chan protocol.Position) <-chan protocol.Position {
	for {
		select {
		case <-positions:
		default:
			return positions
		}
	}
}

func fillerSubject(t *testing.T) string {
	t.Helper()
	return mailboxOf(t, "ses_filler", ctxN(1))
}

// fillMailboxes stores filler in ENVOY_MAILBOXES as another writer would, of 1 KiB, then 64 B, then
// 1 B, each until the stream's byte limit refuses one, so no write fits. It does not fill to an
// exact room (fanouttest.FillMailboxesTo): the stream refuses the filler that would take its last
// byte.
func (w *holdWorld) fillMailboxes(t *testing.T) {
	t.Helper()
	subject := fillerSubject(t)
	for _, size := range []int{1 << 10, 64, 1} {
		for {
			ack, err := w.writer.Publish(testnats.Context(t), subject, make([]byte, size))
			if err != nil {
				if !strings.Contains(err.Error(), "maximum bytes exceeded") {
					t.Fatalf("store filler on %s: %v; want it stored or refused at %s's byte limit", subject, err, native.MailboxStream)
				}
				break
			}
			if ack.Stream != native.MailboxStream {
				t.Fatalf("filler on %s was stored in %s, not %s", subject, ack.Stream, native.MailboxStream)
			}
		}
	}
}

func (w *holdWorld) purgeFiller(t *testing.T) {
	t.Helper()
	s, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	for _, msg := range w.messagesOn(t, native.MailboxStream, fillerSubject(t)) {
		if err := s.DeleteMsg(testnats.Context(t), msg.Sequence); err != nil {
			t.Fatalf("delete %s's filler at %d: %v", native.MailboxStream, msg.Sequence, err)
		}
	}
}
