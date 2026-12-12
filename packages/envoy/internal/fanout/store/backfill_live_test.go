//go:build natslive

// The executor of a moved session's activation backfill: the reads the protocol core holds a
// registration with transfer fields for, each at ENVOY_NOTIFICATIONS' leader, and the copies and
// markers it then owes, stored through the owner's copy writer before any later copy.

package store_test

import (
	"errors"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The topics of the backfill's tests: the moved session follows backfillTopic, and nothing
// follows otherTopic.
const (
	backfillTopic = "notifications.team.alpha"
	otherTopic    = "notifications.team.beta"
)

// transferRegistration is a registration of the tests' scope that follows backfillTopic and
// activates transfer.
func transferRegistration(transfer native.TransferRegistration) protocol.ContextRecord {
	rec := registrationOf(backfillTopic)
	rec.Transfer = &transfer
	return rec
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

// backfill has core take registration, which must hold it for a backfill read, and runs owner's
// backfill executor to its end: its reads, the core's resumption, and the stores of every copy and
// marker it owes through cw.
func backfill(t *testing.T, owner *store.Owner, core *protocol.Partition, cw *store.CopyWriter, registration protocol.Source) {
	t.Helper()
	held, err := core.Step(registration)
	if err != nil || held.Pending == nil || held.Pending.Kind != protocol.PendingBackfill {
		t.Fatalf("Step(the registration at %d) = %+v, %v; want it held for a backfill read", registration.Seq, held, err)
	}
	b, err := owner.Backfill(core)
	if err != nil {
		t.Fatalf("the backfill executor: %v", err)
	}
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
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(native.TransferRegistration{
		TransferID: "transfer-1", Start: start, Followed: []native.FollowedSubject{{Subject: backfillTopic, After: start}},
	}))
	s6 := w.storedSource(t, w.publish(t, backfillTopic, bus.Stream))

	core := coreOf(t)
	backfill(t, owner, core, cw, registration)
	later(t, core, cw, s6)
	w.requireBackfillLog(t, mailboxOf(t, sid(0), ctx),
		copyAt(notifications, s2), copyAt(notifications, s4), native.MarkerRegistration, copyAt(notifications, s6.Seq))
}

// Under floor_unknown the backfill's start is the stream's first sequence minus one, so the source
// at the stream's first sequence, the first retained one, is copied, and the one after it.
func TestUnderFloorUnknownTheFirstRetainedSourceIsCopied(t *testing.T) {
	w := startWorld(t)
	notifications := w.streamID(t, bus.Stream)
	w.publish(t, backfillTopic, bus.Stream)
	first := w.publish(t, backfillTopic, bus.Stream)
	second := w.publish(t, backfillTopic, bus.Stream)
	// Retention passed every source before first: the stream's first sequence is first's.
	s, err := w.operator.Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if err := s.Purge(testnats.Context(t), jetstream.WithPurgeSequence(first)); err != nil {
		t.Fatalf("purge %s below %d: %v", bus.Stream, first, err)
	}
	owner, _, _ := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, owner, 0)
	ctx := ctxN(1)
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(native.TransferRegistration{
		TransferID: "transfer-1", FloorUnknown: true, Followed: []native.FollowedSubject{{Subject: backfillTopic}},
	}))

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
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(native.TransferRegistration{
		TransferID: "transfer-1", Start: start, Followed: []native.FollowedSubject{{Subject: backfillTopic, After: start}},
	}))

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
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(native.TransferRegistration{
		TransferID: "transfer-1", Start: start, Followed: []native.FollowedSubject{{Subject: backfillTopic, After: start}},
	}))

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
	registration := w.contextRecord(t, sid(0), ctx, transferRegistration(native.TransferRegistration{
		TransferID: "transfer-1", Start: start, Followed: []native.FollowedSubject{{Subject: backfillTopic, After: start}},
	}))

	backfill(t, owner, coreWithCut(t, &protocol.Position{StreamID: notifications, Seq: atCut}), cw, registration)
	w.requireBackfillLog(t, mailboxOf(t, sid(0), ctx),
		copyAt(notifications, f1), copyAt(notifications, s2), copyAt(notifications, f2), native.MarkerRegistration)
}
