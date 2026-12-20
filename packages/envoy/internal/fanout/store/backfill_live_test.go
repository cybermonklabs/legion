//go:build natslive

// The executor of a moved session's activation backfill: the reads the protocol core holds a
// registration with transfer fields for, each at ENVOY_NOTIFICATIONS' leader, and the copies and
// markers it then owes, stored through the owner's copy writer before any later copy.

package store_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The topics of the backfill's tests: the moved session follows backfillTopic, and nothing
// follows otherTopic.
const (
	backfillTopic = "notifications.team.alpha"
	otherTopic    = "notifications.team.beta"
)

// transferRegistration is a registration of the tests' scope accepting backfillTopic that
// activates the transfer of start, under floor_unknown where floorUnknown: the transfer its head
// names.
func transferRegistration(start uint64, floorUnknown bool) protocol.ContextRecord {
	return registrationWith(&listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: start, FloorUnknown: floorUnknown}, backfillTopic)
}

// coreWithCut is a protocol core of one partition, as coreOf, with the agent-input cut cut, nil
// for none.
func coreWithCut(t *testing.T, cut *protocol.Position) *protocol.Partition {
	t.Helper()
	p, err := protocol.New(protocol.Config{
		Partition: 0, Partitions: 1, AgentInputAfter: cut, ScopePermits: native.ScopePermits, Visibility: privateProjects{},
	}, protocol.State{})
	if err != nil {
		t.Fatalf("protocol.New: %v", err)
	}
	return p
}

// heldBackfill has core take registration, which must hold it for a backfill read, and answers
// owner's backfill executor of it, which has read nothing yet.
func heldBackfill(t *testing.T, owner *store.Owner, core *protocol.Partition, registration protocol.Source) *store.Backfill {
	t.Helper()
	held, err := core.Step(registration)
	if err != nil || held.Pending == nil || held.Pending.Kind != protocol.PendingBackfill {
		t.Fatalf("Step(the registration at %d) = %+v, %v; want it held for a backfill read", registration.Seq, held, err)
	}
	b, err := owner.Backfill(core)
	if err != nil {
		t.Fatalf("the backfill executor: %v", err)
	}
	return b
}

// backfill has core take registration, which must hold it for a backfill read, and runs owner's
// backfill executor to its end: its reads, the core's resumption, and the stores of every copy and
// marker it owes through cw.
func backfill(t *testing.T, owner *store.Owner, core *protocol.Partition, cw *store.CopyWriter, registration protocol.Source) {
	t.Helper()
	b := heldBackfill(t, owner, core, registration)
	result, err := b.Resume(testnats.Context(t))
	if err != nil || result.Pending != nil {
		t.Fatalf("the backfill's resumption = %+v, %v; want the writes it owes", result, err)
	}
	if _, err := b.Store(testnats.Context(t), cw); err != nil {
		t.Fatalf("the backfill's stores: %v", err)
	}
}

// later has core take src, a source after the registration, and stores its copies and markers
// through cw.
func later(t *testing.T, core *protocol.Partition, cw *store.CopyWriter, src protocol.Source) {
	t.Helper()
	storeAll(t, cw, src, mailboxWrites(t, core, src))
}

// requireBackfillLog fails the test unless mailbox holds, in order, what want names (mailboxLog's
// lines).
func (w *world) requireBackfillLog(t *testing.T, mailbox string, want ...string) {
	t.Helper()
	(&restoreRig{world: w}).requireLog(t, mailbox, want...)
}

// A committed transfer's backfill, from the start and followed subject catch-up's registration
// record copied, arrives in the registering context's mailbox in stored order: each retained source
// of the followed subject after the exclusive start and before the registration, and none of
// another subject, then the registration's marker, and only then the copy of a later source.
func TestACommittedTransfersBackfillArrivesInOrderBeforeLaterCopies(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	notifications := w.streamID(t, bus.Stream)
	start := w.publish(t, backfillTopic, bus.Stream)
	s2 := w.publish(t, backfillTopic, bus.Stream)
	w.publish(t, otherTopic, bus.Stream)
	s4 := w.publish(t, backfillTopic, bus.Stream)
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(start, false))
	s6 := w.storedSource(t, w.publish(t, backfillTopic, bus.Stream))

	core := coreOf(t)
	backfill(t, owner, core, cw, registration)
	later(t, core, cw, s6)
	w.requireBackfillLog(t, mailboxOf(t, sid(0), ctx),
		copyAt(notifications, s2), copyAt(notifications, s4), native.MarkerRegistration, copyAt(notifications, s6.Seq))
}

// Under floor_unknown the backfill's start is the stream's first sequence minus one, even when
// the transfer's start equals that first retained sequence. Unlike a normal exclusive start,
// this copies the first retained source as well as the one after it.
func TestUnderFloorUnknownTheFirstRetainedSourceIsCopied(t *testing.T) {
	w := startWorld(t)
	notifications := w.streamID(t, bus.Stream)
	w.publish(t, backfillTopic, bus.Stream)
	first := w.publish(t, backfillTopic, bus.Stream)
	second := w.publish(t, backfillTopic, bus.Stream)
	// Retention passed every source before first: the stream's first sequence is first's.
	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if err := s.Purge(testnats.Context(t), jetstream.WithPurgeSequence(first)); err != nil {
		t.Fatalf("purge %s below %d: %v", bus.Stream, first, err)
	}
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(first, true))

	backfill(t, owner, coreOf(t), cw, registration)
	w.requireBackfillLog(t, mailboxOf(t, sid(0), ctx),
		copyAt(notifications, first), copyAt(notifications, second), native.MarkerRegistration)
}

// The backfill takes its start from catch-up's registration record alone, never from a start the
// client sends: the moved client's legacy position names a source past the transfer's start, as if
// it had read that far, and the backfill still copies every source of the followed subject after
// the record's start.
func TestTheBackfillTakesNoStartFromTheClient(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	notifications := w.streamID(t, bus.Stream)
	start := w.publish(t, backfillTopic, bus.Stream)
	s2 := w.publish(t, backfillTopic, bus.Stream)
	s3 := w.publish(t, backfillTopic, bus.Stream)
	s4 := w.publish(t, backfillTopic, bus.Stream)
	key, err := native.LegacyPositionKey(sid(0))
	if err != nil {
		t.Fatalf("the legacy position key: %v", err)
	}
	claimed, err := native.EncodeLegacyPosition(native.LegacyPosition{SourceStreamID: notifications, SourceSeq: s3})
	if err != nil {
		t.Fatalf("encode the client's legacy position: %v", err)
	}
	if _, err := w.bucket(t, native.PositionsBucket).Put(testnats.Context(t), key, claimed); err != nil {
		t.Fatalf("store the client's legacy position: %v", err)
	}
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(start, false))

	backfill(t, owner, coreOf(t), cw, registration)
	w.requireBackfillLog(t, mailboxOf(t, sid(0), ctx),
		copyAt(notifications, s2), copyAt(notifications, s3), copyAt(notifications, s4), native.MarkerRegistration)
}

// The backfill reads no transfer record: it runs as fan-out's storage user, whose permissions
// grant no read of envoy_transfers, and its connection's error handler records no permissions
// violation, nor does the connection hold one, while the backfill copies what the registration
// record names.
func TestTheBackfillReadsNoTransferKey(t *testing.T) {
	w := startWorld(t)
	var mu sync.Mutex
	var violations []error
	conn, _ := w.rig.ConnectFanout(t, 0, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		if errors.Is(err, natsgo.ErrPermissionViolation) {
			mu.Lock()
			violations = append(violations, err)
			mu.Unlock()
		}
	}))
	owner, err := store.Acquire(testnats.Context(t), conn, admitted(t, jetStream(t, conn), config(0, holderA)))
	if err != nil {
		t.Fatalf("acquire partition 0: %v", err)
	}
	cw := writerOf(t, owner, 0)
	notifications := w.streamID(t, bus.Stream)
	start := w.publish(t, backfillTopic, bus.Stream)
	s2 := w.publish(t, backfillTopic, bus.Stream)
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(start, false))

	backfill(t, owner, coreOf(t), cw, registration)
	w.requireBackfillLog(t, mailboxOf(t, sid(0), ctx), copyAt(notifications, s2), native.MarkerRegistration)
	// The server answers a publish the user may not make with its -ERR before the PONG of a PING
	// sent after it, and the connection records it as its last error as it reads it.
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the connection: %v", err)
	}
	if err := conn.LastError(); errors.Is(err, natsgo.ErrPermissionViolation) {
		t.Errorf("the backfill's connection holds a permissions violation: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, err := range violations {
		t.Errorf("the backfill's connection reported a permissions violation: %v", err)
	}
}

// A moved session's activation backfill copies every retained agent-input family message of the
// session above the cut, whatever the transfer's start, in stored order with the transfer's
// sources: a family message before the start is copied, one at the cut is not.
func TestTheActivationBackfillCopiesAFamilyMessageBeforeTheTransferStart(t *testing.T) {
	w := startWorld(t)
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	notifications := w.streamID(t, bus.Stream)
	family := familySubject(t)
	atCut := w.publish(t, family, bus.Stream)
	f1 := w.publish(t, family, bus.Stream)
	start := w.publish(t, backfillTopic, bus.Stream)
	s2 := w.publish(t, backfillTopic, bus.Stream)
	f2 := w.publish(t, family, bus.Stream)
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(start, false))

	backfill(t, owner, coreWithCut(t, &protocol.Position{StreamID: notifications, Seq: atCut}), cw, registration)
	w.requireBackfillLog(t, mailboxOf(t, sid(0), ctx),
		copyAt(notifications, f1), copyAt(notifications, s2), copyAt(notifications, f2), native.MarkerRegistration)
}

// widgetTopic is acme/widget's GitHub topic, which the moved session of the GitHub backfill tests
// follows beside backfillTopic.
var widgetTopic = contracts.GithubRepositoryPrefix("acme", "widget") + ".>"

// widgetRegistration is a registration of the tests' scope accepting backfillTopic and widgetTopic
// that activates the transfer of start.
func widgetRegistration(start uint64) protocol.ContextRecord {
	return registrationWith(&listenerwire.CatchupHeadTransfer{ID: fmt.Sprintf("%032x", 1), Start: start}, backfillTopic, widgetTopic)
}

// widgetEvent stores, as the writer, a pull request event of acme/widget on its subject, naming it,
// and returns its sequence.
func (w *world) widgetEvent(t *testing.T) uint64 {
	t.Helper()
	subject := contracts.GithubSubject("acme", "widget", "pr")
	return w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: fanouttest.GitHubEvent(t, subject, fanouttest.RepositoryPayload("acme/widget"))})
}

// underCopyFence stores data on subject in ENVOY_NOTIFICATIONS as partition 0's authority writer
// stores a record: through js, owner's connection, conditional on owner's copy fence. It returns
// the record's sequence.
func underCopyFence(t *testing.T, owner *store.Owner, js jetstream.JetStream, subject string, data []byte) uint64 {
	t.Helper()
	seq, err := (&bus.Client{Conn: js.Conn()}).PublishIfLastSubjectSequence(testnats.Context(t), bus.Stream,
		bus.SubjectWrite{Subject: subject, Data: data}, native.CopyFenceSubject(0), owner.CopyFence().Seq)
	if err != nil {
		t.Fatalf("store a record on %s under the copy fence: %v", subject, err)
	}
	return seq
}

// widgetSet stores partition 0's change record of acme/widget, whose set is projects, and returns
// its sequence.
func widgetSet(t *testing.T, owner *store.Owner, js jetstream.JetStream, projects ...string) uint64 {
	t.Helper()
	subject, err := native.RepositoryAuthoritySubject("acme", "widget")
	if err != nil {
		t.Fatalf("acme/widget's authority subject: %v", err)
	}
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupRepositoryAuthorityRecord{Owner: "acme", Repo: "widget", Projects: projects})
	if err != nil {
		t.Fatalf("encode acme/widget's change record: %v", err)
	}
	return underCopyFence(t, owner, js, subject, data)
}

// passOf stores partition 0's pass record, in which the read of the tests' project succeeded, and
// returns its sequence.
func passOf(t *testing.T, owner *store.Owner, js jetstream.JetStream) uint64 {
	t.Helper()
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{{Project: project, Outcome: listenerwire.CatchupPassSucceeded}}})
	if err != nil {
		t.Fatalf("encode a pass record: %v", err)
	}
	return underCopyFence(t, owner, js, native.AuthorityPassSubject, data)
}

// notificationsGet is the subject of a stream message get of ENVOY_NOTIFICATIONS: each read
// fan-out makes at the stream's leader.
const notificationsGet = "$JS.API.STREAM.MSG.GET." + bus.Stream

// readFrom is the start of the body of fan-out's read of the first message at or after seq
// (bus.Client.NextBySubject), as encoding/json writes it, through filter, the start of the read's
// filter as encoding/json writes it, so a > is \u003e in it. It matches each read from seq whose
// filter begins with filter, whether the read takes one filter or one for each subject.
func readFrom(seq uint64, filter string) string {
	return fmt.Sprintf(`{"seq":%d,"next_by_subj":"%s`, seq, filter)
}

// requireUnanswered fails the test unless each of two resumptions of b is its error, each after a
// read that noMessage answered, and mailbox holds nothing.
func (w *world) requireUnanswered(t *testing.T, b *store.Backfill, noMessage *testnats.ReplacedAnswers, what, mailbox string) {
	t.Helper()
	for range 2 {
		if result, err := b.Resume(testnats.Context(t)); err == nil {
			t.Fatalf("%s: the backfill's resumption answered %+v, want its error, its step to be taken again", what, result)
		}
	}
	if n := noMessage.Requests(); n != 2 {
		t.Fatalf("%s: the no-message answers met %d reads, want one for each resumption", what, n)
	}
	w.requireBackfillLog(t, mailbox)
}

// (F16) A "no message" for the read of the stream's first message, which the stream's information
// says holds one, decides nothing: each authority read that meets it is the backfill's error, and
// its step is taken again, with no copy stored. Retention has taken acme/widget's change record
// from before the event; once the read is answered, the first message's stored time shows that
// record gone, and the event is withheld as not retained, with its repository_withheld marker
// between the copy before it and the registration's marker.
func TestNoMessageForTheFirstMessageIsTheBackfillsErrorAndItsStepIsTakenAgain(t *testing.T) {
	w := startWorld(t)
	owner, js, proxy := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	notifications := w.streamID(t, bus.Stream)
	widgetSet(t, owner, js, project)
	first := passOf(t, owner, js)
	start := w.publish(t, backfillTopic, bus.Stream)
	s2 := w.publish(t, backfillTopic, bus.Stream)
	event := w.widgetEvent(t)
	passOf(t, owner, js)
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(0), ctx, widgetRegistration(start))
	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if err := s.Purge(testnats.Context(t), jetstream.WithPurgeSequence(first)); err != nil {
		t.Fatalf("purge %s below %d: %v", bus.Stream, first, err)
	}
	b := heldBackfill(t, owner, coreOf(t), registration)
	mailbox := mailboxOf(t, sid(0), ctx)

	noMessage := proxy.NoMessageAnswers(t, notificationsGet, readFrom(first, `\u003e"`), testnats.UntilReleased)
	w.requireUnanswered(t, b, noMessage, "with the read of the first message answering no message", mailbox)
	noMessage.Release()
	result, err := b.Resume(testnats.Context(t))
	if err != nil || result.Pending != nil {
		t.Fatalf("the backfill's resumption once the first message is read = %+v, %v; want the writes it owes", result, err)
	}
	want := []protocol.Withheld{{Source: protocol.Position{StreamID: notifications, Seq: event}, Session: sid(0), Context: ctx, Reason: protocol.WithheldAuthorityNotRetained}}
	if !slices.Equal(result.Withheld, want) {
		t.Fatalf("the backfill withholds %+v, want %+v", result.Withheld, want)
	}
	if _, err := b.Store(testnats.Context(t), cw); err != nil {
		t.Fatalf("the backfill's stores: %v", err)
	}
	w.requireBackfillLog(t, mailbox, copyAt(notifications, s2), "gap "+native.GapKindRepositoryWithheld, native.MarkerRegistration)
}

// (dl12) The backfill's source and authority range reads end only at an answer at or past their
// bound. While the read of the message after s2 answers no message, as a deposed leader or a failed
// load answers it, each resumption is the backfill's error and no copy is stored; so too while the
// authority read after the pass record before the event answers no message, where the next record
// is the change that puts the context's project in acme/widget's set. Once each read is answered,
// the reads reach the registration and the first pass record after the event, and the backfill
// copies s2, the event and s4, in order, before the registration's marker.
func TestTheBackfillCopiesNothingPastANoMessageAnswerBeforeItsBound(t *testing.T) {
	w := startWorld(t)
	owner, js, proxy := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	notifications := w.streamID(t, bus.Stream)
	widgetSet(t, owner, js, "OTHER")
	fresh := passOf(t, owner, js)
	widgetSet(t, owner, js, project)
	start := w.publish(t, backfillTopic, bus.Stream)
	s2 := w.publish(t, backfillTopic, bus.Stream)
	event := w.widgetEvent(t)
	s4 := w.publish(t, backfillTopic, bus.Stream)
	passOf(t, owner, js)
	ctx := ctxN(1)
	b := heldBackfill(t, owner, coreOf(t), w.contextRecord(t, sid(0), ctx, widgetRegistration(start)))
	mailbox := mailboxOf(t, sid(0), ctx)

	sources := proxy.NoMessageAnswers(t, notificationsGet, readFrom(s2+1, ""), testnats.UntilReleased)
	w.requireUnanswered(t, b, sources, "with the read of the message after s2 answering no message", mailbox)
	sources.Release()
	authority := proxy.NoMessageAnswers(t, notificationsGet, readFrom(fresh+1, "notifications.envoy.authority."), testnats.UntilReleased)
	w.requireUnanswered(t, b, authority, "with the authority read after the pass record before the event answering no message", mailbox)
	authority.Release()
	if result, err := b.Resume(testnats.Context(t)); err != nil || result.Pending != nil {
		t.Fatalf("the backfill's resumption once every read is answered = %+v, %v; want the writes it owes", result, err)
	}
	if _, err := b.Store(testnats.Context(t), cw); err != nil {
		t.Fatalf("the backfill's stores: %v", err)
	}
	w.requireBackfillLog(t, mailbox, copyAt(notifications, s2), copyAt(notifications, event), copyAt(notifications, s4), native.MarkerRegistration)
}
