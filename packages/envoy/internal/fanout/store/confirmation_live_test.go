//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The catch-up writer stops after committing a first registration. Hold the owner's mailbox
// publish before the server receives it: the head must already name the commit's position then,
// as its birth pair and its witness, not a position filled in after the marker is visible to a
// reader, and, as a rewrite of the commit, name the commit's revision in its registration's
// identity and its change's and as the revision its write expected, which catch-up's scan compares
// with the head before it.
func TestTheOwnerConfirmsARegistrationBeforeItAppliesIt(t *testing.T) {
	const partition, partitions = uint32(1), uint32(2)
	w := startWorld(t, scan.Durable(partition))
	heads := fanouttest.ContextHeads(t, w.ops)
	if _, err := w.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, scan.ConsumerConfig(partition)); err != nil {
		t.Fatalf("create the owner's scan durable: %v", err)
	}
	conn, proxy := w.rig.ConnectFanout(t, 0)
	owner, err := scan.Activate(testnats.Context(t), conn, scan.Config{
		Partitions: partitions, Holder: holderA,
		ContextCap: contextCap, ScopePermits: native.ScopePermits, Visibility: privateProjects{},
		Pinned: w.rig.KeepPinned(t, proxy.URL()),
	}, partition)
	if err != nil {
		t.Fatalf("activate the scan owner: %v", err)
	}
	t.Cleanup(owner.Close)

	// Partition 1 needs no repository-authority writer; this case concerns only a context head.
	var session string
	for n := range uint32(10000) {
		if candidate := sid(n); native.FanoutPartition(candidate, partitions) == partition {
			session = candidate
			break
		}
	}
	if session == "" {
		t.Fatal("no fixture session belongs to the owner's partition")
	}
	registered := heads.Context(session, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
	activation, revision := commitUnconfirmedRegistration(t, w, registered, backfillTopic)
	headSubject, err := native.ContextHeadKeySubject(registered.SID, registered.Ctx)
	if err != nil {
		t.Fatalf("build the registration's head-key subject: %v", err)
	}
	stream, err := native.RegistrationStream(activation.StreamID)
	if err != nil {
		t.Fatalf("build the registration's stream: %v", err)
	}
	committed, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](activation.Data)
	if err != nil || committed.Registration.ContextRetirementPair != nil {
		t.Fatalf("the fixture did not leave an unconfirmed registration: %+v, %v", committed.Registration, err)
	}

	mailbox := mailboxOf(t, registered.SID, registered.Ctx)
	marker := proxy.Withhold(mailbox, "")
	ctx, cancel := context.WithCancel(testnats.Context(t))
	finished := make(chan struct{})
	var processErr error
	go func() {
		processErr = owner.Process(ctx, activation)
		close(finished)
	}()
	t.Cleanup(func() {
		cancel()
		marker.Release()
		testwait.Receive(t, "the owner's registration processing to end", finished)
	})
	testwait.Until(t, "the owner to reach the registration's mailbox write", func() (bool, bool) {
		select {
		case <-finished:
			t.Fatalf("the owner ended registration processing without reaching its marker: %v", processErr)
		default:
		}
		select {
		case <-marker.Held():
			return true, true
		default:
			return false, false
		}
	})

	stored, err := w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, headSubject)
	if err != nil {
		t.Fatalf("read the head before the registration marker can store: %v", err)
	}
	confirmed, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](stored.Data)
	if err != nil {
		t.Fatalf("decode the head before the registration marker can store: %v", err)
	}
	if pair := confirmed.Registration.ContextRetirementPair; pair == nil || pair.Seq != activation.Seq || pair.Stream != stream {
		t.Fatalf("the owner reached the registration marker with an unconfirmed or different head position: registration_seq and registration_stream %+v; want %d and %q before the marker stores",
			pair, activation.Seq, stream)
	}
	if confirmed.ExpectedRevision != revision {
		t.Fatalf("the confirmation names expected_revision %d; want %d, the commit's revision it was written conditional on", confirmed.ExpectedRevision, revision)
	}
	expected := committed
	expected.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: activation.Seq, Stream: stream}
	expected.Registration.Identity.Revision, expected.Change.Identity.Revision = &revision, &revision
	expected.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: expected.Registration.Identity, ContextRetirementPair: *expected.Registration.ContextRetirementPair}
	expected.ExpectedRevision = revision
	value, err := listenerwire.EncodeCatchup(expected)
	if err != nil {
		t.Fatalf("encode the expected confirmation: %v", err)
	}
	if stored.Sequence != revision+1 || !bytes.Equal(stored.Data, value) {
		t.Fatalf("the confirmation at head revision %d differs from the same head with its position at revision %d: %s", stored.Sequence, revision+1, stored.Data)
	}

	marker.Release()
	testwait.Receive(t, "the owner to store the registration marker", finished)
	if processErr != nil {
		t.Fatalf("process the sourced registration through the scan owner: %v", processErr)
	}
	if err := owner.CommitStep(testnats.Context(t)); err != nil {
		t.Fatalf("commit the applied registration: %v", err)
	}
	checkpoint, ok := w.checkpoint(t, partition)
	if !ok || checkpoint.SourceSeq != activation.Seq {
		t.Fatalf("the owner's checkpoint is %+v, present=%t; want the registration at %d", checkpoint, ok, activation.Seq)
	}
	messages := w.mailboxItems(t, mailbox)
	if len(messages) != 1 {
		t.Fatalf("the mailbox holds %d records, want the registration marker alone", len(messages))
	}
	header := natsgo.Header(messages[0].Header)
	if header.Get(native.HeaderMarker) != native.MarkerRegistration || header.Get(native.HeaderSourceSeq) != native.FormatSequence(activation.Seq) || header.Get(native.HeaderSourceStreamID) != activation.StreamID {
		t.Fatalf("the registration marker names a different position than the confirmed head and checkpoint: %v", header)
	}
	testwait.Until(t, "the confirmation's sourced head to land", func() (uint64, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, activation.Subject)
		if err != nil {
			t.Fatalf("read the confirmation's sourced head: %v", err)
		}
		return msg.Sequence, bytes.Equal(msg.Data, value)
	})
	if got := w.messagesOn(t, bus.Stream, activation.Subject); len(got) != 3 {
		t.Fatalf("the head subject holds %d records, want its creation, registration commit and one confirmation", len(got))
	}
	if got := w.messagesOn(t, bus.Stream, native.ContextSyncSubject); len(got) != 0 {
		t.Fatalf("confirming the registration wrote %d sync records, want none", len(got))
	}
}

// commitUnconfirmedRegistration uses the sourced-head rig's authority parts and the copy tests'
// registration body, but stops before Heads.Register's confirmation. The returned source was
// stored by the bucket's real source; no protocol.ContextRecord is injected into the owner.
func commitUnconfirmedRegistration(t *testing.T, w *world, c *fanouttest.HeadContext, topics ...string) (protocol.Source, uint64) {
	t.Helper()
	bucket := w.bucket(t, native.ContextRecordsBucket)
	for _, topic := range topics {
		key, err := native.ContextTopicKey(c.SID, c.Ctx, topicDigest(topic))
		if err != nil {
			t.Fatalf("build the topic-text key: %v", err)
		}
		value, err := listenerwire.EncodeCatchupTopicText(topic)
		if err != nil {
			t.Fatalf("encode the topic text: %v", err)
		}
		if _, err := bucket.Put(testnats.Context(t), key, value); err != nil {
			t.Fatalf("store the topic text: %v", err)
		}
	}
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("build the head key: %v", err)
	}
	creation, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		t.Fatalf("encode the creation record: %v", err)
	}
	revision, err := bucket.Create(testnats.Context(t), key, creation)
	if err != nil {
		t.Fatalf("create the head key: %v", err)
	}
	subject, err := native.ContextSubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("build the sourced-head subject: %v", err)
	}
	landed := func(what string, value []byte) uint64 {
		return testwait.Until(t, what+"'s sourced head to land", func() (uint64, bool) {
			msg, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, subject)
			if errors.Is(err, bus.ErrNoMessage) {
				return 0, false
			}
			if err != nil {
				t.Fatalf("read %s's sourced head: %v", what, err)
			}
			return msg.Sequence, bytes.Equal(msg.Data, value)
		})
	}
	// The bucket keeps one value of each key, so the source never stores a creation record that
	// the commit replaces before the source has read it.
	landed("the creation record", creation)
	value, err := listenerwire.EncodeCatchup(*registrationOf(topics...).Head)
	if err != nil {
		t.Fatalf("encode the unconfirmed registration: %v", err)
	}
	revision, err = bucket.Update(testnats.Context(t), key, value, revision)
	if err != nil {
		t.Fatalf("commit the unconfirmed registration: %v", err)
	}
	seq := landed("the unconfirmed registration", value)
	return w.storedSource(t, seq), revision
}

// A settle whose read of the head key answers no message confirms that absence through the guard's
// reads before it acts: a catch-up reader's confirmation of the registration lands first, the
// owner's own confirmation is refused, and the rig's proxy answers "no message" to the settle's
// first read of the head key. The guard's filtered STREAM.INFO lists the key and its get answers
// the reader's confirmation, so the owner applies the registration once at its stored position, as
// that head names it, and not as a head key the registration's normal end removed.
func TestASettleThatReadsNoMessageConfirmsAbsenceThroughTheGuard(t *testing.T) {
	r := newConfirmingOwner(t)
	w := r.w
	src, revision := commitUnconfirmedRegistration(t, w, r.c, backfillTopic)
	stream, err := native.RegistrationStream(src.StreamID)
	if err != nil {
		t.Fatalf("build the registration's stream: %v", err)
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](src.Data)
	if err != nil {
		t.Fatalf("decode the unconfirmed registration: %v", err)
	}
	head.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: src.Seq, Stream: stream}
	confirmed, err := listenerwire.EncodeCatchup(head)
	if err != nil {
		t.Fatalf("encode the catch-up reader's confirmation: %v", err)
	}

	held := r.proxy.Withhold(r.subject, "")
	ctx, cancel := context.WithCancel(testnats.Context(t))
	finished := make(chan struct{})
	var processErr error
	go func() {
		processErr = r.owner.Process(ctx, src)
		close(finished)
	}()
	t.Cleanup(func() {
		cancel()
		held.Release()
		testwait.Receive(t, "the owner's registration processing to end", finished)
	})
	testwait.Receive(t, "the owner's confirmation to reach the hold on its write path", held.Held())
	if _, err := w.bucket(t, native.ContextRecordsBucket).Update(testnats.Context(t), r.key, confirmed, revision); err != nil {
		t.Fatalf("the catch-up reader's confirmation on the registration's revision %d: %v", revision, err)
	}
	missing := r.proxy.NoMessageAnswers(t, fanouttest.MessageGet(store.ContextRecordsStream), fanouttest.LastRead(r.subject), 1)
	index := r.proxy.RecordAnswers(fanouttest.StreamInfo(store.ContextRecordsStream), filterOf(r.subject))
	held.Release()
	testwait.Receive(t, "the owner to apply the registration after its refused confirmation", finished)
	if processErr != nil {
		t.Fatalf("the owner's settle after a read that answered no message: %v", processErr)
	}
	fanouttest.RequireReplaced(t, "the settle's first read of the head key", missing)
	if n := len(index.Answers()); n == 0 {
		t.Fatal("the settle sent no read of the head key in its stream's index after its read answered no message")
	}
	if st, ok := r.state(); !ok || st.Status != listenerwire.FanoutContextStatusRegistered || st.Cut != src.Seq {
		t.Fatalf("the context is %+v, present=%t; want it registered at the stored position %d", st, ok, src.Seq)
	}
	if got := r.markers(t); len(got) != 1 || got[0] != native.FormatSequence(src.Seq) {
		t.Fatalf("the mailbox holds registration markers at %v; want one, at the stored position %d", got, src.Seq)
	}
}
