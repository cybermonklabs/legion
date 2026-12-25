//go:build odatrace

package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/lastseqfault/asks"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The rows of INFRA-7055's expect-zero inventory that fan-out writes, each a create of a mark key
// at expectation 0 run through nats-server 2.15.4's LoadLastSeq fault (internal/lastseqfault).
//
// A case's two contenders are partition 0's owners across a takeover, each with its owner and its
// marks store adapter on connections of its own. A, deposed, writes the key first; B takes the
// partition over inside the first contender's write, once A's write is acknowledged, so every
// fault lands on B's write and none on the takeover's reads of envoy_fanout, which shares its block
// with each owner key. B's write is the store call the key's writer in scan makes, at expectation 0
// through bus.CreateIfAbsent's guard, whose reads come after A's record landed (AfterLanding). The
// two owners write values that differ, so the run tells whose value stands, except in C25, whose
// held.<sid> every writer writes as the same empty marker (faultRowC25).
//
// No mark key is a claim its writer acts on as a holder, so no contender has a Gate, and each case
// plants its own change for the transient fault's control: B's write sent at expectation 0 with no
// read of the guard's (faultUnguardedOwnKey, faultUnguardedPut), as a writer that took the key's
// absence from a read of its own would send it.

// faultInventory is the inventory whose rows the cases run.
const faultInventory = "dispatch://INFRA-7055/artifact/expect-zero-inventory-2026-12-20-md@v22"

// faultSession is the session whose mark keys the cases write, and faultMarkOwner the owner its
// marks name.
const (
	faultSession   = "ses_lastseq_fault"
	faultMarkOwner = "legion"
)

// The holders of partition 0 in a case, each the name of its owner's storage connection, and,
// with "-pinned" (DialPinned), of its pinned connection.
const (
	faultHolderA = "lastseqfault-owner-a"
	faultHolderB = "lastseqfault-owner-b"
)

// faultAt is the time the values of A's writes carry; B's carry an hour later.
var faultAt = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

// faultRow is one row's case: the key its write stores, the values each owner's write stores, and
// the writes.
type faultRow struct {
	row, record, outcome string
	// key is a key of envoy_session_marks where marks, written on the pinned connection, and
	// otherwise a key of envoy_fanout, written on the owner's.
	key   string
	marks bool
	// values sets what each owner's write stores (faultWorld.first, second), under A's term and
	// B's, the term above it that B's takeover takes.
	values func(t *testing.T, w *faultWorld, aTerm, bTerm native.MarkTerm)
	// first is A's write, which must land. second is B's, with its planted change where plant.
	first  func(ctx context.Context, w *faultWorld) error
	second func(ctx context.Context, w *faultWorld, plant bool) error
	// plantsSuccess is whether the row plants its change in the lasting faults' control too, beside
	// the harness's reading of B's answer as success.
	plantsSuccess bool
	expect        map[lastseqfault.Trial]lastseqfault.Expectation
}

// faultWorld is one trial's: the identities of the stores it made, partition 0's two owners, and
// the values each owner's write stores, every value a contender owns.
type faultWorld struct {
	marksID, endsID, fanoutID string
	a, b                      *faultOwner
	first, second             [][]byte
}

// faultCase is r's case.
func faultCase(r faultRow) lastseqfault.Case {
	stream, bucket := stateStream, topology.FanoutStateBucket
	if r.marks {
		stream, bucket = marksStream, native.MarksBucket
	}
	writer := func(holder string) string {
		if r.marks {
			return holder + "-pinned"
		}
		return holder
	}
	var w *faultWorld
	return lastseqfault.Case{
		Row:                r.row,
		Writer:             asks.WriterFanOut,
		Record:             r.record,
		Owner:              "INFRA-9512",
		NamedOutcome:       r.outcome,
		NamedOutcomeSource: faultInventory + ", row " + r.row,
		Account:            "$G",
		Stream:             stream,
		Subject:            "$KV." + bucket + "." + r.key,
		Shape:              lastseqfault.AfterLanding,
		Provision: func(t *testing.T, rig *lastseqfault.Rig) {
			w = provisionFaultStores(t, rig)
		},
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			w.a = dialFaultOwner(t, rig, 1, faultHolderA, faultAt)
			w.b = dialFaultOwner(t, rig, 2, faultHolderB, faultAt.Add(time.Hour))
			if err := w.a.acquire(t, testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			aTerm := native.MarkTerm{Counter: w.a.owner.Term(), StreamID: w.fanoutID}
			bTerm := native.MarkTerm{Counter: aTerm.Counter + 1, StreamID: w.fanoutID}
			r.values(t, w, aTerm, bTerm)
			plant := trial.Variant == lastseqfault.PlantedNoGate || (r.plantsSuccess && trial.Variant == lastseqfault.PlantedSuccess)
			first := &lastseqfault.Contender{
				Name: writer(faultHolderA),
				Write: func(ctx context.Context) error {
					if err := r.first(ctx, w); err != nil {
						return err
					}
					if err := w.b.acquire(t, ctx); err != nil {
						return err
					}
					if got := w.b.owner.Term(); got != bTerm.Counter {
						return fmt.Errorf("%s took partition 0 at term %d, not %d", faultHolderB, got, bTerm.Counter)
					}
					return nil
				},
				Owns: faultOwns(&w.first),
			}
			second := &lastseqfault.Contender{
				Name:  writer(faultHolderB),
				Write: func(ctx context.Context) error { return r.second(ctx, w, plant) },
				Owns:  faultOwns(&w.second),
			}
			return first, second
		},
		Read: func(ctx context.Context, first, second *lastseqfault.Contender) []lastseqfault.Reading {
			var readings []lastseqfault.Reading
			for _, o := range []*faultOwner{w.a, w.b} {
				readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				value, found, err := faultRead(readCtx, o, r.key, r.marks)
				cancel()
				holder := ""
				switch {
				case err != nil:
					holder = "error: " + err.Error()
				case found:
					holder = faultHolder(value, first, second)
				}
				readings = append(readings, lastseqfault.Reading{Reader: o.holder + "'s read", Holder: holder})
			}
			return readings
		},
		Expect: r.expect,
	}
}

// faultOwns reports whether data is one of the values values holds once the trial's writes ran.
func faultOwns(values *[][]byte) func(data []byte) bool {
	return func(data []byte) bool {
		return slices.ContainsFunc(*values, func(v []byte) bool { return bytes.Equal(v, data) })
	}
}

// faultHolder names each contender that owns value, joined by "+", or "neither".
func faultHolder(value []byte, contenders ...*lastseqfault.Contender) string {
	var names []string
	for _, c := range contenders {
		if c.Owns(value) {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return "neither"
	}
	return strings.Join(names, "+")
}

// faultRead reads key through the read its writer's code makes before it acts on it, on o: a
// record by the adapter's leader read (Marks.Record), another key of envoy_session_marks by the
// guard's reader rule on the pinned connection (ReadLast), and a key of envoy_fanout by the
// adapter's (Marks.ReadFanoutKey).
func faultRead(ctx context.Context, o *faultOwner, key string, marks bool) ([]byte, bool, error) {
	switch sid, record := strings.CutPrefix(key, native.MarkRecordKeyPrefix); {
	case record:
		read, err := o.marks.Record(ctx, sid)
		return read.Value, read.Found, err
	case marks:
		client := o.pinned.Client()
		if client == nil {
			return nil, false, errors.New("the pinned connection is not dialled")
		}
		msg, found, err := ReadLast(ctx, client, slog.Default(), nil, marksStream, marksSubject(key), key)
		return msg.Data, found && !marker(msg), err
	}
	read, err := o.marks.ReadFanoutKey(ctx, key)
	return read.Value, read.Found, err
}

// provisionFaultStores makes the stores a case's owners read and write on the rig's cluster from
// topology's fixed settings, through internal/topology's Apply, the applier production's
// provisioning makes every store with, each stream under an identity of its own, which the owner
// and the marks store adapter read: both mark buckets, envoy_fanout and its liveness bucket, which
// NewContender opens, and the streams Acquire reads, ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES and
// ENVOY_CONTROL. It answers the trial's world with their identities.
func provisionFaultStores(t *testing.T, rig *lastseqfault.Rig) *faultWorld {
	t.Helper()
	identified := func(s topology.Store) (topology.Store, string) {
		config := s.Config()
		identity := id.New()
		config.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
		s.Stream, s.Bucket = &config, nil
		return s, identity
	}
	w := &faultWorld{}
	marks, marksID := identified(topology.SessionMarksFixedSettings())
	ends, endsID := identified(topology.SessionEndsFixedSettings())
	state, fanoutID := identified(topology.FanoutStateFixedSettings())
	mailboxes, _ := identified(topology.MailboxFixedSettings())
	control, _ := identified(topology.ControlFixedSettings())
	w.marksID, w.endsID, w.fanoutID = marksID, endsID, fanoutID
	notifications := topology.Store{
		Stream: &natsgo.StreamConfig{
			Name:       bus.Stream,
			Subjects:   append(bus.StreamCarriedSubjects(), native.CopyFencePrefix+">"),
			Retention:  natsgo.LimitsPolicy,
			MaxAge:     contracts.DeliveryDuplicateWindow,
			Duplicates: contracts.DeliveryDuplicateWindow,
			Discard:    natsgo.DiscardNew,
			DenyDelete: true,
			DenyPurge:  true,
			Storage:    natsgo.FileStorage,
			Replicas:   3,
			Metadata:   map[string]string{bus.StreamIDMetadataKey: id.New()},
		},
		Owner:  "test fixture",
		Source: "ENVOY_NOTIFICATIONS with bus's subjects and the copy fence's, the one subject of it a takeover writes, deletes and purges refused, as partition 0's owner reads it",
	}
	rows := []topology.Store{marks, ends, state, topology.FanoutLivenessFixedSettings(), notifications, mailboxes, control}

	conn := testnats.Connect(t, rig.Cluster.URL())
	defer conn.Close()
	ctx := testnats.Context(t)
	errs := make([]error, len(rows))
	var made sync.WaitGroup
	for i, row := range rows {
		made.Go(func() {
			if _, err := reconcile.Apply(ctx, conn, []topology.Store{row}); err != nil {
				errs[i] = fmt.Errorf("make %s: %w", row.Name(), err)
			}
		})
	}
	made.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("make the stores through the applier: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, row := range rows {
		testnats.AwaitStreamCopies(t, js, row.Name(), 3)
	}
	return w
}

// faultOwner is one owner of partition 0 in a case: its storage connection, named holder, and its
// pinned connection, both to the member the rig names for its contender, and, once it holds the
// partition, its owner and its marks store adapter, whose values carry the time of clock.
type faultOwner struct {
	holder string
	conn   *natsgo.Conn
	pinned *PinnedClient
	clock  clock.Clock
	owner  *Owner
	marks  *Marks
	// dropNext has the adapter answer its next record put Unknown in place of its answer
	// (MarkWriteHooks.DropRecordAnswer), as a put whose answer timed out is answered.
	dropNext atomic.Bool
}

// dialFaultOwner dials holder's connections to the member of the rig's contender.
func dialFaultOwner(t *testing.T, rig *lastseqfault.Rig, contender int, holder string, at time.Time) *faultOwner {
	t.Helper()
	url := rig.ContenderURL(contender)
	conn := testnats.Connect(t, url, natsgo.Name(holder))
	t.Cleanup(conn.Close)
	pinned := KeepPinnedClient(context.Background(), holder, []string{url}, "", slog.Default(),
		bustest.AnsweredOnTheWallClock(t, bus.WithEnvironment(faultNoCredential))...)
	t.Cleanup(pinned.Close)
	testwait.Until(t, holder+"'s pinned connection to be dialled", func() (bool, bool) {
		return true, pinned.Client() != nil
	})
	return &faultOwner{holder: holder, conn: conn, pinned: pinned, clock: clocktest.New(at)}
}

// faultNoCredential is the environment of a connection that presents no credential, since the
// rig's servers admit every client to "$G".
func faultNoCredential(string) (string, bool) { return "", false }

// acquire has o take partition 0 in every step (Acquire) and open its marks store adapter.
func (o *faultOwner) acquire(t *testing.T, ctx context.Context) error {
	owner, err := Acquire(ctx, o.conn, Config{Partition: 0, Holder: o.holder, Pinned: o.pinned})
	if err != nil {
		return fmt.Errorf("%s acquires partition 0: %w", o.holder, err)
	}
	t.Cleanup(owner.Release)
	marks, err := OpenMarks(ctx, o.pinned, MarksConfig{Partition: 0, Partitions: 1, Clock: o.clock, Hooks: MarkWriteHooks{
		DropRecordAnswer: func(string) bool { return o.dropNext.CompareAndSwap(true, false) },
	}})
	if err != nil {
		return fmt.Errorf("%s opens partition 0's marks store adapter: %w", o.holder, err)
	}
	o.owner, o.marks = owner, marks
	return nil
}

// faultUnguardedOwnKey is the planted change of an owner's create of key: WriteOwnKey's batch at
// expectation 0, sent with no read of the guard's first.
func faultUnguardedOwnKey(ctx context.Context, o *Owner, key string, value []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	none := uint64(0)
	_, err := o.commitOwnBatchLocked(ctx, []batchEntry{{key: key, value: value, last: &none}, {key: key, value: value}})
	return err
}

// faultUnguardedPut is the planted change of a create of key of envoy_session_marks: the put at
// expectation 0 on o's pinned connection, sent with no read of the guard's first.
func faultUnguardedPut(ctx context.Context, o *faultOwner, key string, value []byte) WriteResult {
	client := o.pinned.Client()
	if client == nil {
		return Unknown{Err: errors.New("the pinned connection is not dialled")}
	}
	seq, err := client.PublishIfLastSubjectSequence(ctx, marksStream, bus.SubjectWrite{Subject: marksSubject(key), Data: value}, "", 0)
	return writeResultOf(seq, err)
}

// faultStored is nil where a record put was stored, and its answer otherwise.
func faultStored(result WriteResult, err error) error {
	switch r := result.(type) {
	case nil:
		return err
	case Stored:
		return nil
	case Unknown:
		return fmt.Errorf("the put's outcome is unknown: %w", r.Err)
	}
	return fmt.Errorf("the put answered %#v", result)
}

// faultMust fails t where an encoding of a value of the case fails.
type faultMust struct{ t *testing.T }

// encoded is value, failing the test where err says its encoding failed.
func (m faultMust) encoded(value []byte, err error) []byte {
	m.t.Helper()
	if err != nil {
		m.t.Fatalf("encode a value of the case: %v", err)
	}
	return value
}

// faultMark is the session's mark n at version, written under term.
func faultMark(n, version uint64, term native.MarkTerm) native.MarkRecord {
	return native.MarkRecord{
		Owner: faultMarkOwner, Actor: "actor-legion", BindingGeneration: 1, N: n, PublicationID: "0123456789abcdef0123456789abcdef",
		Lane: native.OwnerWakePrefix + faultMarkOwner, Source: native.MarkPosition{StreamID: "NOTIFY1", Seq: 100 + n},
		MarkedAt: faultAt, Version: version, Term: term,
	}
}

// faultEndedM is rec ended by the move back's end m, written under term.
func faultEndedM(rec native.MarkRecord, term native.MarkTerm) native.MarkRecord {
	rec.Ended = &native.MarkEnded{
		Case: native.MarkEndCaseM, N: rec.N, Applied: native.MarkPosition{StreamID: "NOTIFY1", Seq: 300},
		At: faultAt.Add(2 * time.Hour), Snapshot: native.MarkPosition{StreamID: "CONTEXTS1", Seq: 1},
	}
	rec.Version++
	rec.Term = term
	return rec
}

// faultMarkWrite is the write of rec with its copy, a create of both.
func faultMarkWrite(t *testing.T, rec native.MarkRecord) MarkWrite {
	t.Helper()
	return MarkWrite{
		Session: faultSession,
		Copy:    faultMust{t}.encoded(native.EncodeMarkCopy(native.MarkCopy{Record: &rec})),
		Record:  faultMust{t}.encoded(native.EncodeMarkRecord(rec)),
	}
}

// faultCreateAgain is B's create of mark.<sid> as scan's put makes it: the copy at the revision a
// leader read of it gave and the record at expectation 0 (Marks.Write), built by build from that
// read, whose first put's answer is lost, as a put whose answer timed out is answered Unknown; then
// the put sent again at expectation 0 through the guard (Marks.PutRecordAgain), settled as put
// settles it (faultSettle). The planted change sends that resend with no read of the guard's.
func faultCreateAgain(ctx context.Context, b *faultOwner, build func(copy FanoutKey) (MarkWrite, error), plant bool) error {
	cp, err := b.marks.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+faultSession)
	if err != nil {
		return fmt.Errorf("read markcopy.%s: %w", faultSession, err)
	}
	mw, err := build(cp)
	if err != nil {
		return err
	}
	mw.CopyLast = cp.Revision
	b.dropNext.Store(true)
	result, err := b.marks.Write(ctx, b.owner, mw)
	if err != nil {
		return err
	}
	if _, ok := result.(Unknown); !ok {
		return fmt.Errorf("the create's first put answered %#v, not Unknown", result)
	}
	if plant {
		result = faultUnguardedPut(ctx, b, native.MarkRecordKeyPrefix+faultSession, mw.Record)
	} else if result, err = b.marks.PutRecordAgain(ctx, b.owner, mw, 0); err != nil {
		return err
	}
	return faultSettle(ctx, b, mw, result)
}

// faultSettle settles a resend of mw's record put as scan's put does: stored; refused for its last
// sequence, a 10071 or the guard's read of a value, settled by a leader read of the record, stored
// where it holds the put's bytes and lost otherwise; any other answer unsettled.
func faultSettle(ctx context.Context, b *faultOwner, mw MarkWrite, result WriteResult) error {
	refused, ok := result.(Refused)
	if !ok || !refused.WrongLastSequence() {
		return faultStored(result, nil)
	}
	read, err := b.marks.Record(ctx, mw.Session)
	switch {
	case err != nil:
		return fmt.Errorf("the resend was refused (%s), and the read that settles it failed: %w", refused.Reason.Description, err)
	case read.Found && bytes.Equal(read.Value, mw.Record):
		return nil
	}
	return fmt.Errorf("the resend was refused (%s), and settled lost: mark.%s holds another record", refused.Reason.Description, mw.Session)
}

// faultOwnKeyRow is a row whose write is an owner's create of key in envoy_fanout
// (Owner.WriteOwnKey at 0), each owner's value from value, A's for b false and B's for b true.
func faultOwnKeyRow(row, record, outcome, key string, value func(t *testing.T, w *faultWorld, b bool) []byte) faultRow {
	return faultRow{
		row: row, record: record, outcome: outcome, key: key,
		values: func(t *testing.T, w *faultWorld, _, _ native.MarkTerm) {
			w.first, w.second = [][]byte{value(t, w, false)}, [][]byte{value(t, w, true)}
		},
		first: func(ctx context.Context, w *faultWorld) error {
			_, err := w.a.owner.WriteOwnKey(ctx, key, w.first[0], 0)
			return err
		},
		second: func(ctx context.Context, w *faultWorld, plant bool) error {
			if plant {
				return faultUnguardedOwnKey(ctx, w.b.owner, key, w.second[0])
			}
			_, err := w.b.owner.WriteOwnKey(ctx, key, w.second[0], 0)
			return err
		},
	}
}

// faultMarksKeyRow is a row whose write is a create of key in envoy_session_marks on the pinned
// connection (Marks.PutMarksKey at 0, the put of scan's marksLoop.putMarksKey), each owner's value
// from value, A's for b false and B's for b true.
func faultMarksKeyRow(row, record, outcome, key string, value func(t *testing.T, w *faultWorld, b bool) []byte) faultRow {
	return faultRow{
		row: row, record: record, outcome: outcome, key: key, marks: true,
		values: func(t *testing.T, w *faultWorld, _, _ native.MarkTerm) {
			w.first, w.second = [][]byte{value(t, w, false)}, [][]byte{value(t, w, true)}
		},
		first: func(ctx context.Context, w *faultWorld) error {
			_, err := w.a.marks.PutMarksKey(ctx, key, w.first[0], 0)
			return err
		},
		second: func(ctx context.Context, w *faultWorld, plant bool) error {
			if plant {
				return faultStored(faultUnguardedPut(ctx, w.b, key, w.second[0]), nil)
			}
			_, err := w.b.marks.PutMarksKey(ctx, key, w.second[0], 0)
			return err
		},
	}
}

// faultIdentity is an identity record of a store as each owner read it: A's before the store was
// made again, and B's after, so the two differ.
func faultIdentity(t *testing.T, _ *faultWorld, _ bool) []byte {
	return faultMust{t}.encoded(native.EncodeIdentityRecord(native.IdentityRecord{StreamID: id.New()}))
}

// faultRowC7 is row C7: the create of mark.<sid> at a session's first mark, by the mark step
// (scan's writeMark, through Marks.Write), and its resend after a first put whose answer timed
// out (Marks.PutRecordAgain). A created the session's mark under its term; B creates the same mark
// under its own.
func faultRowC7() faultRow {
	var aWrite, bWrite MarkWrite
	return faultRow{
		row: "C7", key: native.MarkRecordKeyPrefix + faultSession, marks: true,
		record:  "mark.<sid>'s create at a session's first mark, and its resend after a first put whose answer timed out (store.Marks.Write and PutRecordAgain, scan's writeMark and put)",
		outcome: "outage under the fault; where only the leader's copy is unreadable, a create the guard's race let through silently replaces the stored mark's state, P and end",
		values: func(t *testing.T, w *faultWorld, aTerm, bTerm native.MarkTerm) {
			aWrite, bWrite = faultMarkWrite(t, faultMark(1, 1, aTerm)), faultMarkWrite(t, faultMark(1, 1, bTerm))
			w.first, w.second = [][]byte{aWrite.Record}, [][]byte{bWrite.Record}
		},
		first: func(ctx context.Context, w *faultWorld) error {
			return faultStored(w.a.marks.Write(ctx, w.a.owner, aWrite))
		},
		second: func(ctx context.Context, w *faultWorld, plant bool) error {
			return faultCreateAgain(ctx, w.b, func(FanoutKey) (MarkWrite, error) { return bWrite, nil }, plant)
		},
	}
}

// faultRowC12 is row C12: the reconcile's write-forward of a record it found missing from the
// copy it read, a create of mark.<sid> under C7's guard (scan's settleAct, through Marks.Write),
// and its resend after a first put whose answer timed out. A created the mark at N 1, then its
// raise to N 2 wrote its copy and stopped before the record's put, so the copy B writes forward
// holds N 2 while the record holds N 1.
func faultRowC12() faultRow {
	var aWrite, raise MarkWrite
	return faultRow{
		row: "C12", key: native.MarkRecordKeyPrefix + faultSession, marks: true,
		record:  "the reconcile's write-forward of a missing mark.<sid> from its copy, a create under C7's guard, and its resend after a first put whose answer timed out (store.Marks.Write and PutRecordAgain, scan's settleAct and put)",
		outcome: "outage under the fault; where only the leader's copy is unreadable, a create the guard's race let through replaces the stored record by the copy's version",
		values: func(t *testing.T, w *faultWorld, aTerm, _ native.MarkTerm) {
			aWrite, raise = faultMarkWrite(t, faultMark(1, 1, aTerm)), faultMarkWrite(t, faultMark(2, 2, aTerm))
			w.first, w.second = [][]byte{aWrite.Record}, [][]byte{raise.Record}
		},
		first: func(ctx context.Context, w *faultWorld) error {
			if err := faultStored(w.a.marks.Write(ctx, w.a.owner, aWrite)); err != nil {
				return err
			}
			cp, err := w.a.marks.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+faultSession)
			if err != nil {
				return err
			}
			_, err = w.a.owner.WriteOwnKey(ctx, native.MarkCopyKeyPrefix+faultSession, raise.Copy, cp.Revision)
			return err
		},
		second: func(ctx context.Context, w *faultWorld, plant bool) error {
			return faultCreateAgain(ctx, w.b, func(cp FanoutKey) (MarkWrite, error) {
				c, err := native.DecodeMarkCopy(cp.Value)
				if err != nil || c.Record == nil {
					return MarkWrite{}, fmt.Errorf("markcopy.%s holds no record's copy: %w", faultSession, err)
				}
				forward := *c.Record
				copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &forward})
				if err != nil {
					return MarkWrite{}, err
				}
				record, err := native.EncodeMarkRecord(forward)
				return MarkWrite{Session: faultSession, Copy: copyValue, Record: record}, err
			}, plant)
		},
	}
}

// faultRowC13 is row C13: the first put of markcopy.<sid>, in its atomic batch with the owner key,
// the copy step of a mark's create (Marks.Write, through Owner.WriteOwnKey at 0). A created the
// session's mark under its term; B creates the same mark under its own.
func faultRowC13() faultRow {
	var aWrite, bWrite MarkWrite
	return faultRow{
		row: "C13", key: native.MarkCopyKeyPrefix + faultSession,
		record:  "markcopy.<sid>'s first put, in its atomic batch with the owner key, the copy step of a mark's create (store.Marks.Write through Owner.WriteOwnKey, scan's writeMark)",
		outcome: "outage under the fault; where only the leader's copy is unreadable, a create the guard's race let through replaces the stored copy, and a tombstone replaced by a live copy brings an ended mark back",
		values: func(t *testing.T, w *faultWorld, aTerm, bTerm native.MarkTerm) {
			aWrite, bWrite = faultMarkWrite(t, faultMark(1, 1, aTerm)), faultMarkWrite(t, faultMark(1, 1, bTerm))
			w.first, w.second = [][]byte{aWrite.Copy}, [][]byte{bWrite.Copy}
		},
		first: func(ctx context.Context, w *faultWorld) error {
			return faultStored(w.a.marks.Write(ctx, w.a.owner, aWrite))
		},
		second: func(ctx context.Context, w *faultWorld, plant bool) error {
			if plant {
				return faultUnguardedOwnKey(ctx, w.b.owner, native.MarkCopyKeyPrefix+faultSession, bWrite.Copy)
			}
			return faultStored(w.b.marks.Write(ctx, w.b.owner, bWrite))
		},
	}
}

// faultRowC24 is row C24: the first write of reconcile-gen, a create at generation 0 with ended
// true (scan's createGeneration, through marksLoop.putMarksKey at 0). A created it and began
// generation 1 by compare-and-set before the takeover, so the key holds generation 1 open.
func faultRowC24() faultRow {
	var created []byte
	return faultRow{
		row: "C24", key: native.ReconcileGenKey, marks: true,
		record:  "reconcile-gen's first write, a create at generation 0 with ended true (store.Marks.PutMarksKey at 0, scan's createGeneration and putMarksKey)",
		outcome: "outage under the fault; where only the leader's copy is unreadable, a create the guard's race let through replaces the stored record by generation 0 with ended true",
		values: func(t *testing.T, w *faultWorld, _, _ native.MarkTerm) {
			created = faultMust{t}.encoded(native.EncodeReconcileGen(native.ReconcileGen{Ended: true}))
			w.first = [][]byte{faultMust{t}.encoded(native.EncodeReconcileGen(native.ReconcileGen{Generation: 1}))}
			w.second = [][]byte{created}
		},
		first: func(ctx context.Context, w *faultWorld) error {
			seq, err := w.a.marks.PutMarksKey(ctx, native.ReconcileGenKey, created, 0)
			if err != nil {
				return err
			}
			_, err = w.a.marks.PutMarksKey(ctx, native.ReconcileGenKey, w.first[0], seq)
			return err
		},
		second: func(ctx context.Context, w *faultWorld, plant bool) error {
			if plant {
				return faultStored(faultUnguardedPut(ctx, w.b, native.ReconcileGenKey, created), nil)
			}
			_, err := w.b.marks.PutMarksKey(ctx, native.ReconcileGenKey, created, 0)
			return err
		},
	}
}

// faultRowC25 is row C25: the first create of held.<sid>, the marker of a session a reconcile
// holds (scan's reconcile hold, through Marks.CreateHeld). Every writer's held.<sid> is the same
// zero-byte marker, so the harness, which tells a write by its bytes, reads A's and B's alike, and
// its planted controls show no harm.
func faultRowC25() faultRow {
	key := native.HeldKeyPrefix + faultSession
	const replaced = "every writer's held.<sid> is the same zero-byte marker; nothing reads its time; the held alert is `for: 1h` on the markheld count; and the one reader of its sequence, the owner's delete, reads the sequence again at the leader before each try (copy rules, held.<sid>); so a put that replaces A's message changes no read and no decision. The row goes back to harm lost once anything reads held.<sid>'s time or sequence"
	return faultRow{
		row: "C25", key: key, marks: true,
		record:  "held.<sid>'s first create, the marker of a session a reconcile holds (store.Marks.CreateHeld, scan's reconcile hold)",
		outcome: "outage under the fault for the held session: readers answer unavailable",
		values: func(t *testing.T, w *faultWorld, _, _ native.MarkTerm) {
			w.first = [][]byte{faultMust{t}.encoded(native.EncodeHeld(native.Held{}))}
			w.second = [][]byte{faultMust{t}.encoded(native.EncodeHeld(native.Held{}))}
		},
		first: func(ctx context.Context, w *faultWorld) error {
			_, err := w.a.marks.CreateHeld(ctx, faultSession)
			return err
		},
		second: func(ctx context.Context, w *faultWorld, plant bool) error {
			if plant {
				return faultStored(faultUnguardedPut(ctx, w.b, key, w.second[0]), nil)
			}
			_, err := w.b.marks.CreateHeld(ctx, faultSession)
			return err
		},
		expect: map[lastseqfault.Trial]lastseqfault.Expectation{
			{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.BeforeReads, Variant: lastseqfault.PlantedSuccess}: {None: replaced},
			{Fault: lastseqfault.LeaderCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:  {None: replaced},
			{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.BeforeReads, Variant: lastseqfault.PlantedSuccess}:  {None: replaced},
			{Fault: lastseqfault.EveryCopy, Placement: lastseqfault.AfterReads, Variant: lastseqfault.PlantedSuccess}:   {None: replaced},
			{Fault: lastseqfault.Transient, Variant: lastseqfault.PlantedNoGate}:                                        {None: replaced},
		},
	}
}

// faultRowC27 is row C27: retire's hook's write of the record ended m, copy first, by
// compare-and-set at the revision its leader read of mark.<sid> gave, 0 where the record is absent
// (Marks.Record, then Marks.Write). A's record holds the mark at N 2; the hook's own view is the
// mark at N 1, pending, which it writes ended m where it reads no record. A read that answers
// unavailable stores nothing, and retire reports not done. A's mark ended m by a compare-and-set at
// A's revision is A's record still, ended, so A owns it too.
//
// The planted hook takes the record's absence from a stream message get alone
// (bus.Client.LastBySubject) and writes at expectation 0 with no read of the guard's.
func faultRowC27() faultRow {
	var aWrite, endedA, endedView MarkWrite
	return faultRow{
		row: "C27", key: native.MarkRecordKeyPrefix + faultSession, marks: true, plantsSuccess: true,
		record:  "retire's hook's write of mark.<sid> ended m, copy first, by compare-and-set at the revision it read, 0 where the record is absent (store.Marks.Record and Marks.Write; scan's retire-end hook)",
		outcome: "outage under the fault; retire answers not done, and where only the leader's copy cannot be read, a write the guard's race let through replaces the stored record by one ended m",
		values: func(t *testing.T, w *faultWorld, aTerm, bTerm native.MarkTerm) {
			a := faultMark(2, 2, aTerm)
			aWrite = faultMarkWrite(t, a)
			endedA, endedView = faultMarkWrite(t, faultEndedM(a, bTerm)), faultMarkWrite(t, faultEndedM(faultMark(1, 1, aTerm), bTerm))
			w.first = [][]byte{aWrite.Record, endedA.Record}
			w.second = [][]byte{endedA.Record, endedView.Record}
		},
		first: func(ctx context.Context, w *faultWorld) error {
			return faultStored(w.a.marks.Write(ctx, w.a.owner, aWrite))
		},
		second: func(ctx context.Context, w *faultWorld, plant bool) error {
			b := w.b
			var found bool
			var revision uint64
			if plant {
				client := b.pinned.Client()
				if client == nil {
					return errors.New("retire reports not done: the pinned connection is not dialled")
				}
				msg, err := client.LastBySubject(ctx, marksStream, marksSubject(native.MarkRecordKeyPrefix+faultSession))
				switch {
				case errors.Is(err, bus.ErrNoMessage):
				case err != nil:
					return fmt.Errorf("retire reports not done: the hook's read of mark.%s: %w", faultSession, err)
				default:
					found, revision = true, msg.Sequence
				}
			} else {
				read, err := b.marks.Record(ctx, faultSession)
				if err != nil {
					return fmt.Errorf("retire reports not done: the hook's read of mark.%s: %w", faultSession, err)
				}
				found, revision = read.Found, read.Revision
			}
			mw := endedView
			if found {
				mw = endedA
			}
			mw.RecordLast = revision
			cp, err := b.marks.ReadFanoutKey(ctx, native.MarkCopyKeyPrefix+faultSession)
			if err != nil {
				return fmt.Errorf("retire reports not done: the hook's read of markcopy.%s: %w", faultSession, err)
			}
			mw.CopyLast = cp.Revision
			if plant && !found {
				if _, err := b.owner.WriteOwnKey(ctx, native.MarkCopyKeyPrefix+faultSession, mw.Copy, mw.CopyLast); err != nil {
					return fmt.Errorf("retire reports not done: the hook's copy: %w", err)
				}
				planted, cancel := context.WithTimeout(ctx, faultPlantedWait)
				defer cancel()
				return faultStored(faultUnguardedPut(planted, b, native.MarkRecordKeyPrefix+faultSession, mw.Record), nil)
			}
			if err := faultStored(b.marks.Write(ctx, b.owner, mw)); err != nil {
				return fmt.Errorf("retire reports not done: %w", err)
			}
			return nil
		},
		expect: map[lastseqfault.Trial]lastseqfault.Expectation{
			{Fault: lastseqfault.Transient, Variant: lastseqfault.PlantedNoGate}: {
				None: "the transient fault fails the check of the hook's write alone, never a read, so the planted hook's read finds A's record and its write is the compare-and-set at that record's revision, which the faulted check refuses",
			},
		},
	}
}

// faultPlantedWait bounds the planted hook's put at expectation 0 under a lasting fault: the leader
// takes it, cannot store it and answers nothing, and nats.go waits 5 s for an answer of its own.
const faultPlantedWait = 5 * time.Second

// faultRowC14 to faultRowC23 are the rows of partition 0's owner keys and each partition's own
// mark keys, each created at 0 by its writer in scan.
var (
	faultRowC14 = faultOwnKeyRow("C14",
		"marks-identity's first put in envoy_fanout (Owner.WriteOwnKey at 0, scan's writeIdentity)",
		"outage under the fault: the identity is not recorded until the block reads again, and every partition stays gated until marks-reconciled names both identities",
		native.MarksIdentityKey, faultIdentity)
	faultRowC15 = faultMarksKeyRow("C15",
		"fanout-identity's first put in envoy_session_marks (store.Marks.PutMarksKey at 0, scan's writeIdentity and putMarksKey)",
		"outage under the fault: the identity is not recorded until the block reads again, and every partition stays gated until marks-reconciled names both identities",
		native.FanoutIdentityKey, faultIdentity)
	faultRowC16 = faultOwnKeyRow("C16",
		"marks-reconciled's first put (Owner.WriteOwnKey at 0, scan's writeReconciled)",
		"outage of every partition under the fault: the gate does not open until the block reads again",
		native.MarksReconciledKey, func(t *testing.T, w *faultWorld, b bool) []byte {
			gen := uint64(0)
			if b {
				gen = 1
			}
			return faultMust{t}.encoded(native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: w.marksID, FanoutStreamID: w.fanoutID, Generation: gen}))
		})
	faultRowC17 = faultOwnKeyRow("C17",
		"marks-repair's first write, the report of a repair of envoy_session_marks (Owner.WriteOwnKey at 0, scan's repair report)",
		"outage under the fault: the repair's report is not written until the block reads again",
		native.MarksRepairKey, func(t *testing.T, w *faultWorld, b bool) []byte {
			report := native.MarksRepair{MarksStreamID: w.marksID, Restored: 3, Untouched: 1, ClosedAt: faultAt}
			if b {
				report = native.MarksRepair{MarksStreamID: w.marksID, Restored: 5, Untouched: 2, ClosedAt: faultAt.Add(time.Hour)}
			}
			return faultMust{t}.encoded(native.EncodeMarksRepair(report))
		})
	faultRowC18 = faultOwnKeyRow("C18",
		"ends-identity's first write in envoy_fanout (Owner.WriteOwnKey at 0, scan's writeIdentity)",
		"outage under the fault: the identity is not recorded, and the restore wake is stored",
		native.EndsIdentityKey, faultIdentity)
	faultRowC19 = faultMarksKeyRow("C19",
		"ends-identity's first write in envoy_session_marks (store.Marks.PutMarksKey at 0, scan's writeIdentity and putMarksKey)",
		"outage under the fault, on the store of every mark record: the identity is not recorded, and the restore wake is stored",
		native.EndsIdentityKey, faultIdentity)
	faultRowC20 = faultOwnKeyRow("C20",
		"the first write of answered.<owner>.<sid>, fan-out's record of its answer to an end key (Owner.WriteOwnKey at 0, scan's answer of an end)",
		"outage under the fault; where only the leader's copy is unreadable, a create the guard's race let through replaces the stored answer, and the end key's keep counts from the new one",
		native.AnsweredKeyPrefix+faultMarkOwner+"."+faultSession, func(t *testing.T, w *faultWorld, b bool) []byte {
			at := faultAt
			if b {
				at = at.Add(time.Hour)
			}
			return faultMust{t}.encoded(native.EncodeEndAnswered(native.EndAnswered{AnsweredAt: at, EndSeq: 4, EndsStreamID: w.endsID}))
		})
	faultRowC21 = faultOwnKeyRow("C21",
		"markheld.<sid>'s first write, in its atomic batch with the owner key, the change a reconcile holds a session under (Owner.WriteOwnKey at 0, scan's reconcile hold)",
		"outage under the fault; where only the leader's copy is unreadable, a create the guard's race let through replaces the stored change, so the session is settled under the newer change",
		native.MarkHeldKeyPrefix+faultSession, func(t *testing.T, w *faultWorld, b bool) []byte {
			before, after := id.New(), w.marksID
			if b {
				before, after = w.marksID, id.New()
			}
			return faultMust{t}.encoded(native.EncodeMarkHeld(native.MarkHeld{
				Changed: native.MarkHeldChangeMarks,
				Before:  native.MarkIdentities{Marks: before, Fanout: w.fanoutID},
				After:   native.MarkIdentities{Marks: after, Fanout: w.fanoutID},
			}))
		})
	faultRowC22 = faultOwnKeyRow("C22",
		"marks-repair.<partition>'s first write, the partition's counts after a repair of envoy_session_marks (Owner.WriteOwnKey at 0, scan's repair window)",
		"outage under the fault; where only the leader's copy is unreadable, a write the guard's race let through replaces an earlier repair's counts",
		native.MarksRepairKeyPrefix+listenerwire.PartitionToken(0), func(t *testing.T, w *faultWorld, b bool) []byte {
			counts := native.MarksRepairPartition{MarksStreamID: w.marksID, WindowStart: faultAt, Restored: 2}
			if b {
				counts = native.MarksRepairPartition{MarksStreamID: w.marksID, WindowStart: faultAt.Add(time.Hour), Restored: 3}
			}
			return faultMust{t}.encoded(native.EncodeMarksRepairPartition(counts))
		})
	faultRowC23 = faultOwnKeyRow("C23",
		"wake-key's first write, the key of fan-out's wake ids, created once (Owner.WriteOwnKey at 0, scan's wake-key create)",
		"outage under the fault: no partition sets a wake id until the key reads",
		native.WakeKeyKey, func(t *testing.T, _ *faultWorld, _ bool) []byte {
			value := native.WakeKeyValue{FirstWakeOwed: true}
			if _, err := rand.Read(value.Key[:]); err != nil {
				t.Fatalf("draw a wake key: %v", err)
			}
			return faultMust{t}.encoded(native.EncodeWakeKeyValue(value))
		})
)

// Each test is one row's case (lastseqfault.Run), its trials each on three servers of its own.

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC7(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC7())) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC12(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC12())) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC13(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC13())) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC14(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC14)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC15(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC15)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC16(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC16)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC17(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC17)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC18(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC18)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC19(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC19)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC20(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC20)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC21(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC21)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC22(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC22)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC23(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC23)) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC24(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC24())) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC25(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC25())) }

//nolint:paralleltest // lastseqfault.Run makes a block file of its three servers unreadable in each trial, and its cases run one at a time
func TestLastSeqFaultC27(t *testing.T) { lastseqfault.Run(t, faultCase(faultRowC27())) }
