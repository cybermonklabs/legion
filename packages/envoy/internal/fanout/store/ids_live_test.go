//go:build natslive

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	fanoutmarks "github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// idForm is the Nats-Msg-Id a write kind's writes carry.
type idForm string

const (
	// idDerived is envoy-fanout: and the write's copy or marker id.
	idDerived idForm = "envoy-fanout: and its copy or marker id"
	// idNonced is envoy-fanout:, the write's marker id, ":" and a fresh 32-hex nonce.
	idNonced idForm = "envoy-fanout:, its marker id and a fresh nonce"
	// idNone is no Nats-Msg-Id at all.
	idNone idForm = "none"
	// idLane is an owner lane's id: envoy-fanout:, its lane kind and the HMAC-SHA256 of its inputs,
	// keyed by wake-key (native.LaneMsgID).
	idLane idForm = "envoy-fanout:, its lane kind and its inputs' HMAC keyed by wake-key"
)

// writeKindRow is one write kind's row: the id form its writes carry and the one condition each
// keeps, and how the test makes one write of the kind through the code that writes it.
type writeKindRow struct {
	form idForm
	// condition names the subject whose last sequence the write expects.
	condition string
	// write makes one write of the kind and answers the stored message, the id its Nats-Msg-Id must
	// name after envoy-fanout: (for idDerived), and the subject and sequence its condition must
	// name, the subject "" where it is the write's own.
	write func(t *testing.T) (msg *bus.SubjectMessage, id, subject string, seq uint64)
	// held says why no code writes the kind, where the plan holds its writer.
	held string
	// unconditioned says the write carries no condition at all: no
	// Nats-Expected-Last-Subject-Sequence.
	unconditioned bool
}

// Every kind of write fan-out makes, in its closed list (fanouttest.WriteKinds), has a row naming
// its id form and its condition, and a write of each kind, made through the code that writes it and
// read back at its stream's leader, carries that id form and that condition: application copies
// and markers expect the partition's mailbox fence; a content-free term marker instead expects its
// own mailbox subject's last sequence and adds a fresh nonce to its id. Fence records carry no
// Nats-Msg-Id and expect their own subject's last sequence, as a validation record of an authority
// subject does. Authority records, the authority index, pass records and retirement requests carry
// no Nats-Msg-Id and expect the partition's copy fence. The mark's writes carry no Nats-Msg-Id: each
// mark key of envoy_fanout, written through the owner, expects the owner key at the owner's revision
// on the batch's commit; each key of envoy_session_marks expects its own subject's last sequence, 0
// at a create; and fanout-fence, a plain put, expects nothing. A marked wake on an owner's lane, a
// copy wake, a re-wake or a lapse wake, and the restore wake of a mark store's new identity, carry
// their kind's lane id keyed by wake-key and expect nothing.
func TestEveryFanoutWriteKindHasItsIdFormAndCondition(t *testing.T) {
	w := startWorldOf(t, fanouttest.Options{Marks: true})
	const p = 0
	cfg := config(p, holderA)
	cfg.Pinned = w.rig.KeepPinned(t, w.rig.Servers[0].URL())
	a, fanoutJS, _ := w.acquire(t, 0, cfg)
	marks, openErr := store.OpenMarks(testnats.Context(t), cfg.Pinned, store.MarksConfig{Partition: p, Partitions: readerPartitions})
	if openErr != nil {
		t.Fatalf("open partition %d's marks store adapter: %v", p, openErr)
	}
	cw := writerOf(t, a, 0)
	sidB, ctxB := sid(p), ctxN(1)
	mailbox := mailboxOf(t, sidB, ctxB)
	notifications, mailboxes := w.streamID(t, bus.Stream), w.streamID(t, native.MailboxStream)
	source := w.storedSource(t, w.source(t, p))

	mailboxFenced := func(write func(t *testing.T) (uint64, string)) func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
		return func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
			seq, id := write(t)
			return w.messageAt(t, native.MailboxStream, seq), id, native.MailboxFenceSubject(p), a.MailboxFence().Seq
		}
	}
	marker := func(m store.Marker, in native.FanoutMarker) writeKindRow {
		in.MailboxSubject = mailbox
		return writeKindRow{
			form: idDerived, condition: "the partition's mailbox fence",
			write: mailboxFenced(func(t *testing.T) (uint64, string) {
				m.Mailbox = mailbox
				seq, err := cw.StoreMarker(testnats.Context(t), m)
				if err != nil {
					t.Fatalf("store the %s marker: %v", m.Kind, err)
				}
				return seq, markerIDOf(t, in)
			}),
		}
	}
	// fence reads the newest version of the fence on subject: the copy fence keeps the versions it
	// replaced until age takes them.
	fence := func(stream string, subject func(uint64) string) writeKindRow {
		return writeKindRow{
			form: idNone, condition: "its own subject's last sequence",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				if err := a.RefreshFences(testnats.Context(t)); err != nil {
					t.Fatalf("refresh the fences: %v", err)
				}
				versions := w.versions(t, stream, subject(p))
				if len(versions) == 0 {
					t.Fatalf("%s in %s holds no version after the refresh", subject(p), stream)
				}
				v := versions[len(versions)-1]
				return w.messageAt(t, stream, v.seq), "", "", v.fence.FenceSeq
			},
		}
	}
	cipher := startCipher(t, project)
	cipher.dispatch.answer(project, "acme/kinds")
	// authorityWrite makes the first pass of a new authority writer, which stores a validation
	// record, a record of each key and the index, and answers the message of it that pick chooses,
	// with the condition it expects: the copy fence's, or for a validation record its own subject's
	// at the sequence it names.
	authorityWrite := func(pick func(records []authorityRecord) authorityRecord) func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
		return func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
			after := w.lastSeq(t)
			pass(t, authorityWriter(t, a, cipher, store.AuthorityConfig{}, project))
			rec := pick(w.authorityRecords(t, after))
			if rec.validation {
				return rec.msg, "", "", rec.names
			}
			return rec.msg, "", native.CopyFenceSubject(p), a.CopyFence().Seq
		}
	}
	first := func(want func(authorityRecord) bool) func(records []authorityRecord) authorityRecord {
		return func(records []authorityRecord) authorityRecord {
			for _, rec := range records {
				if want(rec) {
					return rec
				}
			}
			t.Fatalf("the pass stored no message of the kind: %+v", records)
			return authorityRecord{}
		}
	}
	const confirmationHeld = "its writer, which writes the head key again with the registration's position before the owner applies the registration, is not written yet"
	// ownKey is a row of key, a mark key of envoy_fanout written through the owner
	// (Owner.WriteOwnKey): the key's last message, the batch's commit, expects the owner key at the
	// owner's revision.
	ownKey := func(key string, value func(t *testing.T) []byte) writeKindRow {
		return writeKindRow{
			form: idNone, condition: "the owner key at the owner's revision, the key's own last sequence on the batch's first message",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				revision := a.Revision()
				if _, err := a.WriteOwnKey(testnats.Context(t), key, value(t), 0); err != nil {
					t.Fatalf("write %s through the owner: %v", key, err)
				}
				msg := fanouttest.LastOn(t, w.ops.Leader(stateStream), stateStream, stateSubject(key))
				return &msg, "", stateSubject(store.OwnerKey(p)), revision
			},
		}
	}
	// marksKey is a row of key, a key of envoy_session_marks created through the marks store
	// adapter (write) and the expect-empty guard: it expects its own subject at 0.
	marksKey := func(key string, write func(t *testing.T) (uint64, error)) writeKindRow {
		return writeKindRow{
			form: idNone, condition: "its own subject's last sequence, 0 at a create",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				seq, err := write(t)
				if err != nil {
					t.Fatalf("write %s through the marks store adapter: %v", key, err)
				}
				return w.messageAt(t, marksStream, seq), "", "", 0
			},
		}
	}
	encoded := func(encode func() ([]byte, error)) func(t *testing.T) []byte {
		return func(t *testing.T) []byte {
			t.Helper()
			value, err := encode()
			if err != nil {
				t.Fatalf("encode the value: %v", err)
			}
			return value
		}
	}
	identity := encoded(func() ([]byte, error) {
		return native.EncodeIdentityRecord(native.IdentityRecord{StreamID: notifications})
	})
	// laneWake is a row of a marked wake of kind, stored through scan.StoreMarkWake on the rig's
	// owner's lane at now under wakeKey, whose id is id's: a plain publish, which expects nothing.
	wakeKey := []byte(strings.Repeat("k", native.WakeKeyBytes))
	lane := native.OwnerWakePrefix + nativeaccounts.RigOwner
	now := time.Date(2026, 12, 24, 10, 30, 0, 0, time.UTC)
	laneWake := func(kind protocol.WakeKind, id func(wake protocol.Write) string) writeKindRow {
		return writeKindRow{
			form: idLane, condition: "none: a plain publish, which ENVOY_NOTIFICATIONS' duplicate window merges with one stored under its id", unconditioned: true,
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				wake := protocol.Write{Kind: protocol.WriteMarkWake, Session: sidB, Source: protocol.Position{StreamID: notifications, Seq: 1}, MarkWake: &protocol.MarkWake{
					Owner: nativeaccounts.RigOwner, Lane: lane, OldestSeq: source.Seq, OldestAt: source.StoredAt, PresenceRev: 7, WakeKind: kind,
				}}
				ack, err := scan.StoreMarkWake(testnats.Context(t), fanoutJS, wakeKey, now, protocol.RewakeInterval, wake)
				if err != nil {
					t.Fatalf("store the %s: %v", kind, err)
				}
				return w.messageAt(t, bus.Stream, ack.Sequence), id(wake), "", 0
			},
		}
	}
	rows := map[string]writeKindRow{
		"session copy": {
			form: idDerived, condition: "the partition's mailbox fence",
			write: mailboxFenced(func(t *testing.T) (uint64, string) {
				write := copyTo(source, sidB, ctxB)
				digest := digestOf(t, "", native.PositionPublicationID(notifications, source.Seq), source.Subject)
				return storeOne(t, cw, write, source), copyIDOf(t, digest, mailbox)
			}),
		},
		"registration marker": marker(
			store.Marker{Kind: native.MarkerRegistration, Registration: source.Position(), RegistrationOrigin: recordsOrigin, RegistrationRevision: 1},
			native.FanoutMarker{Kind: native.MarkerRegistration, SourceStreamID: notifications, SourceSeq: source.Seq,
				RegistrationOrigin: recordsOrigin, RegistrationRevision: 1, NotificationsStreamID: notifications}),
		"rebuild_complete marker": marker(
			store.Marker{Kind: native.MarkerRebuildComplete, RecoveryID: "recovery-1"},
			native.FanoutMarker{Kind: native.MarkerRebuildComplete, RecoveryID: "recovery-1"}),
		"retention marker": marker(
			store.Marker{Kind: native.GapKindRetention, Gap: protocol.Position{StreamID: notifications, Seq: 1}},
			native.FanoutMarker{Kind: native.GapKindRetention, GapStreamID: notifications, GapFirstSeq: 1}),
		"stream_replaced marker": marker(
			store.Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: mailboxes, Seq: 1}},
			native.FanoutMarker{Kind: native.GapKindStreamReplaced, GapStreamID: mailboxes, GapFirstSeq: 1}),
		"repository_withheld marker": marker(
			store.Marker{Kind: native.GapKindRepositoryWithheld, Gap: source.Position()},
			native.FanoutMarker{Kind: native.GapKindRepositoryWithheld, GapStreamID: notifications, GapFirstSeq: source.Seq}),
		"term marker": {
			form: idNonced, condition: "its own mailbox subject's last sequence",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				ctx := ctxN(2)
				termMailbox := mailboxOf(t, sidB, ctx)
				storeOne(t, cw, copyTo(source, sidB, ctx), source)
				first := w.messagesOn(t, native.MailboxStream, termMailbox)[0]
				return &first, markerIDOf(t, native.FanoutMarker{Kind: native.MarkerTerm, MailboxSubject: termMailbox}), termMailbox, 0
			},
		},
		"copy-fence record":    fence(bus.Stream, native.CopyFenceSubject),
		"mailbox-fence record": fence(native.MailboxStream, native.MailboxFenceSubject),
		"authority change": {
			form: idNone, condition: "the partition's copy fence",
			write: authorityWrite(first(func(rec authorityRecord) bool { return rec.key != "" && !rec.validation })),
		},
		"validation record": {
			form: idNone, condition: "its own subject's last sequence",
			write: authorityWrite(first(func(rec authorityRecord) bool { return rec.validation })),
		},
		"authority index": {
			form: idNone, condition: "the partition's copy fence",
			write: authorityWrite(first(func(rec authorityRecord) bool { return rec.index != nil })),
		},
		"pass record": {
			form: idNone, condition: "the partition's copy fence",
			write: authorityWrite(first(func(rec authorityRecord) bool { return rec.pass != nil })),
		},
		"retirement request": {
			form: idNone, condition: "the partition's copy fence",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				seq, err := a.RequestRetirement(testnats.Context(t), sidB, ctxB, 1)
				if err != nil {
					t.Fatalf("store the retirement request: %v", err)
				}
				return w.messageAt(t, bus.Stream, seq), "", native.CopyFenceSubject(p), a.CopyFence().Seq
			},
		},
		"registration confirmation": {form: idNone, condition: "the registration's revision of its head key", held: confirmationHeld},
		"witness record": {
			form: idNone, condition: "the revision of its head key the owner read",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				c := fanouttest.ContextHeads(t, w.ops).Context(sidB, testScope.Scope, testScope.ReadOnly, testScope.Projects...)
				cut := c.Register(backfillTopic)
				attempt, err := a.HeadAttempt()
				if err != nil {
					t.Fatalf("start an attempt on the head key: %v", err)
				}
				key, err := attempt.ReadHead(testnats.Context(t), c.SID, c.Ctx)
				if err != nil {
					t.Fatalf("read the head key: %v", err)
				}
				if err := attempt.WriteWitness(testnats.Context(t), key, native.ContextRetirementPair{Seq: cut, Stream: c.Head().Registration.Stream}); err != nil {
					t.Fatalf("write the witness record: %v", err)
				}
				subject, err := native.ContextHeadKeySubject(c.SID, c.Ctx)
				if err != nil {
					t.Fatal(err)
				}
				msg := fanouttest.LastOn(t, w.ops.Leader(store.ContextRecordsStream), store.ContextRecordsStream, subject)
				return &msg, "", "", key.Revision
			},
		},
		"control-fence record": fence(topology.ControlStream, func(uint64) string { return store.ControlFenceSubject }),
		"pass copy": {
			form: idNone, condition: "partition 0's control fence",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				pass(t, authorityWriter(t, a, cipher, store.AuthorityConfig{}, project))
				copies := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Passes()
				return w.messageAt(t, topology.ControlStream, copies[len(copies)-1].Seq), "", store.ControlFenceSubject, a.ControlFence().Seq
			},
		},
		"control validation record": {
			form: idNone, condition: "its own subject's last sequence",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				pass(t, authorityWriter(t, a, cipher, store.AuthorityConfig{}, project))
				links := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control.Links
				for i := len(links) - 1; i >= 0; i-- {
					if links[i].Validation {
						return w.messageAt(t, topology.ControlStream, links[i].Seq), "", "", links[i].Names
					}
				}
				t.Fatalf("ENVOY_CONTROL's pass subject holds no validation record: %+v", links)
				return nil, "", "", 0
			},
		},
		"mark copy": {
			form: idNone, condition: "the owner key at the owner's revision, the copy's own last sequence on the batch's first message",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				const session = "ses_kind_copy"
				revision := a.Revision()
				rec := markAt(session, 1, w.termOf(t, a))
				if result, err := marks.Write(testnats.Context(t), a, store.MarkWrite{Session: session, Copy: copyOf(t, rec), Record: encodedMark(t, rec)}); err != nil {
					t.Fatalf("write %s's mark: %#v, %v", session, result, err)
				}
				msg := fanouttest.LastOn(t, w.ops.Leader(stateStream), stateStream, stateSubject(native.MarkCopyKeyPrefix+session))
				return &msg, "", stateSubject(store.OwnerKey(p)), revision
			},
		},
		"mark record": {
			form: idNone, condition: "its own subject's last sequence, the record's revision its writer read",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				const session = "ses_kind_record"
				ctx := testnats.Context(t)
				term := w.termOf(t, a)
				first := markAt(session, 1, term)
				result, err := marks.Write(ctx, a, store.MarkWrite{Session: session, Copy: copyOf(t, first), Record: encodedMark(t, first)})
				created, ok := result.(store.Stored)
				if err != nil || !ok {
					t.Fatalf("create %s's mark: %#v, %v", session, result, err)
				}
				copied := fanouttest.LastOn(t, w.ops.Leader(stateStream), stateStream, stateSubject(native.MarkCopyKeyPrefix+session))
				raise := markAt(session, 2, term)
				result, err = marks.Write(ctx, a, store.MarkWrite{Session: session, Copy: copyOf(t, raise), CopyLast: copied.Sequence, Record: encodedMark(t, raise), RecordLast: created.Revision})
				raised, ok := result.(store.Stored)
				if err != nil || !ok {
					t.Fatalf("raise %s's mark: %#v, %v", session, result, err)
				}
				return w.messageAt(t, marksStream, raised.Revision), "", "", created.Revision
			},
		},
		"held key": marksKey(native.HeldKeyPrefix+"ses_kind_held", func(t *testing.T) (uint64, error) {
			return marks.CreateHeld(testnats.Context(t), "ses_kind_held")
		}),
		"markheld key": ownKey(native.MarkHeldKeyPrefix+"ses_kind_markheld", encoded(func() ([]byte, error) {
			return native.EncodeMarkHeld(native.MarkHeld{Changed: native.MarkHeldChangeMarks,
				Before: native.MarkIdentities{Marks: notifications, Fanout: notifications}, After: native.MarkIdentities{Marks: mailboxes, Fanout: notifications}})
		})),
		"answered key": ownKey(native.AnsweredKeyPrefix+"legion.ses_kind_answered", encoded(func() ([]byte, error) {
			return native.EncodeEndAnswered(native.EndAnswered{AnsweredAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), EndSeq: 1, EndsStreamID: notifications})
		})),
		"fanout-fence": {
			form: idNone, condition: "none: a plain put every owner makes", unconditioned: true,
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				seq, err := marks.PutFence(testnats.Context(t))
				if err != nil {
					t.Fatalf("put %s: %v", native.FanoutFenceKey, err)
				}
				return w.messageAt(t, marksStream, seq), "", "", 0
			},
		},
		"reconcile-gen": marksKey(native.ReconcileGenKey, func(t *testing.T) (uint64, error) {
			gen := encoded(func() ([]byte, error) { return native.EncodeReconcileGen(native.ReconcileGen{Generation: 1}) })
			return marks.PutMarksKey(testnats.Context(t), native.ReconcileGenKey, gen(t), 0)
		}),
		"wake-key": ownKey(native.WakeKeyKey, encoded(func() ([]byte, error) {
			return native.EncodeWakeKeyValue(native.WakeKeyValue{FirstWakeOwed: true})
		})),
		"marks-identity": ownKey(native.MarksIdentityKey, identity),
		"fanout-identity": marksKey(native.FanoutIdentityKey, func(t *testing.T) (uint64, error) {
			return marks.PutMarksKey(testnats.Context(t), native.FanoutIdentityKey, identity(t), 0)
		}),
		"ends-identity of envoy_session_marks": marksKey(native.EndsIdentityKey, func(t *testing.T) (uint64, error) {
			return marks.PutMarksKey(testnats.Context(t), native.EndsIdentityKey, identity(t), 0)
		}),
		"ends-identity of envoy_fanout": ownKey(native.EndsIdentityKey, identity),
		"marks-reconciled": ownKey(native.MarksReconciledKey, encoded(func() ([]byte, error) {
			return native.EncodeMarksReconciled(native.MarksReconciled{MarksStreamID: mailboxes, FanoutStreamID: notifications, Generation: 1})
		})),
		"marks-repair of a partition": ownKey(native.MarksRepairKeyPrefix+"0", encoded(func() ([]byte, error) {
			return native.EncodeMarksRepairPartition(native.MarksRepairPartition{MarksStreamID: mailboxes, WindowStart: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), Restored: 1})
		})),
		"marks-repair": ownKey(native.MarksRepairKey, encoded(func() ([]byte, error) {
			return native.EncodeMarksRepair(native.MarksRepair{MarksStreamID: mailboxes, Restored: 1, ClosedAt: time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)})
		})),
		"copy wake": laneWake(protocol.WakeCopy, func(wake protocol.Write) string {
			return fanoutmarks.WakeID(wakeKey, wake.Session, lane, wake.Source.Seq, wake.MarkWake.OldestSeq)
		}),
		"re-wake": laneWake(protocol.WakeRewake, func(wake protocol.Write) string {
			return fanoutmarks.RewakeID(wakeKey, wake.Session, lane, wake.Source.Seq, now.UnixNano()/int64(protocol.RewakeInterval))
		}),
		"lapse wake": laneWake(protocol.WakeLapse, func(wake protocol.Write) string {
			return fanoutmarks.LapseWakeID(wakeKey, wake.Session, lane, wake.Source.Seq, wake.MarkWake.OldestSeq, wake.MarkWake.PresenceRev)
		}),
		"restore wake": {
			form: idLane, condition: "none: a plain publish, which ENVOY_NOTIFICATIONS' duplicate window merges with one stored under its id", unconditioned: true,
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				ack, err := scan.StoreRestoreWake(testnats.Context(t), fanoutJS, wakeKey, nativeaccounts.RigOwner, native.MarksBucket, mailboxes)
				if err != nil {
					t.Fatalf("store the restore wake: %v", err)
				}
				return w.messageAt(t, bus.Stream, ack.Sequence), fanoutmarks.RestoreWakeID(wakeKey, nativeaccounts.RigOwner, native.MarksBucket, mailboxes), "", 0
			},
		},
		// The repair copy's row plants the copy of a next pass of A's under A's control fence, as an
		// owner that stopped before that pass's ENVOY_NOTIFICATIONS write leaves it, and B's takeover
		// repairs it.
		"repair copy": {
			form: idNone, condition: "the last sequence of the pass subject it repairs",
			write: func(t *testing.T) (*bus.SubjectMessage, string, string, uint64) {
				pass(t, authorityWriter(t, a, cipher, store.AuthorityConfig{}, project))
				control := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Control
				copies := control.Passes()
				planted := copies[len(copies)-1].Record
				planted.CoveredSeq++
				planted.PredecessorSeq = control.Links[len(control.Links)-1].Seq
				if _, err := (&bus.Client{Conn: w.ops.Conn(topology.ControlStream)}).PublishIfLastSubjectSequence(testnats.Context(t), topology.ControlStream,
					bus.SubjectWrite{Subject: store.ControlPassSubject, Data: mustCatchup(t, planted)}, store.ControlFenceSubject, a.ControlFence().Seq); err != nil {
					t.Fatalf("plant A's copy of its next pass: %v", err)
				}
				b, _, _ := w.acquire(t, 1, config(p, holderB))
				if err := authorityWriter(t, b, cipher, store.AuthorityConfig{}, project).TakeOver(testnats.Context(t)); err != nil {
					t.Fatalf("B's takeover of partition 0's lead: %v", err)
				}
				passes := fanouttest.CheckLead(t, w.ops, fanouttest.LeadOptions{}).Notifications.Passes()
				repair := passes[len(passes)-1]
				if !fanouttest.SameDecided(repair.Record, planted) {
					t.Fatalf("ENVOY_NOTIFICATIONS' newest pass is %+v, want the repair of A's planted copy, %+v", repair.Record, planted)
				}
				return w.messageAt(t, bus.Stream, repair.Seq), "", "", repair.Names
			},
		},
	}

	for _, kind := range fanouttest.WriteKinds() {
		t.Run(kind, func(t *testing.T) {
			row, ok := rows[kind]
			if !ok || row.form == "" || row.condition == "" {
				t.Fatalf("the write kind %q has no row naming its id form and its condition", kind)
			}
			if row.held != "" {
				t.Skipf("the kind %q, with %s as its id form and %s as its condition, is held: %s", kind, row.form, row.condition, row.held)
			}
			msg, id, subject, seq := row.write(t)
			if msg == nil {
				t.Fatalf("the %s is not stored", kind)
			}
			msgID, hasID := msg.Header[jetstream.MsgIDHeader]
			switch row.form {
			case idDerived:
				if !slices.Equal(msgID, []string{native.FanoutMsgIDPrefix + id}) {
					t.Errorf("the %s carries Nats-Msg-Id %q, want %s", kind, msgID, native.FanoutMsgIDPrefix+id)
				}
			case idNonced:
				nonce, nonced := strings.CutPrefix(strings.Join(msgID, ""), native.FanoutMsgIDPrefix+id+":")
				if len(msgID) != 1 || !nonced || len(nonce) != 32 {
					t.Errorf("the %s carries Nats-Msg-Id %q, want %s%s: and a 32-hex nonce", kind, msgID, native.FanoutMsgIDPrefix, id)
				}
			case idNone:
				if hasID {
					t.Errorf("the %s carries Nats-Msg-Id %q, want none", kind, msgID)
				}
			case idLane:
				if !slices.Equal(msgID, []string{id}) {
					t.Errorf("the %s carries Nats-Msg-Id %q, want %s", kind, msgID, id)
				}
			}
			if row.unconditioned {
				if got, named := msg.Header[jetstream.ExpectedLastSubjSeqHeader]; named {
					t.Errorf("the %s expects the last sequence %q, want no condition (%s)", kind, got, row.condition)
				}
			} else if got := natsgo.Header(msg.Header).Get(jetstream.ExpectedLastSubjSeqHeader); got != native.FormatSequence(seq) {
				t.Errorf("the %s expects the last sequence %q, want %d (%s)", kind, got, seq, row.condition)
			}
			gotSubject, named := msg.Header[jetstream.ExpectedLastSubjSeqSubjHeader]
			if subject == "" && named || subject != "" && !slices.Equal(gotSubject, []string{subject}) {
				t.Errorf("the %s names the condition's subject %q, want %q (%s)", kind, gotSubject, subject, row.condition)
			}
		})
	}
}

// Stream-wide deduplication can name a role copy on another subject, including one removed before
// the identity read. Neither answer identifies the session copy.
func TestADuplicateAnswerFromAForeignMessageIsStoredAgainUnderARecordedNonce(t *testing.T) {
	for _, removed := range []bool{false, true} {
		name := "foreign_still_present"
		if removed {
			name = "foreign_deleted_before_exact_read"
		}
		t.Run(name, func(t *testing.T) {
			w := startWorld(t)
			const p = 0
			a, _, proxy := w.acquire(t, 0, config(p, holderA))
			cw := writerOf(t, a, 0)
			src := w.storedSource(t, w.source(t, p))
			w.advanceTo(t, a, src.Seq-1)
			write := copyTo(src, sid(p), ctxN(1))
			digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
			copyID := copyIDOf(t, digest, write.Mailbox)
			foreign := w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
			read := proxy.Withhold(fanouttest.MessageGet(native.MailboxStream), fanouttest.SeqRead(foreign))
			t.Cleanup(read.Release)
			held := proxy.Withhold(write.Mailbox, native.FanoutMsgIDPrefix+copyID+":")
			t.Cleanup(held.Release)
			type stored struct {
				seq uint64
				err error
			}
			ctx, cancel := context.WithTimeout(testnats.Context(t), 10*time.Second)
			defer cancel()
			done := make(chan stored, 1)
			go func() {
				seq, err := cw.Store(ctx, write, src)
				done <- stored{seq, err}
			}()
			testwait.Receive(t, "the duplicate's exact identity read", read.Held())
			if removed {
				stream, err := w.ops.JetStream(native.MailboxStream).Stream(testnats.Context(t), native.MailboxStream)
				if err != nil {
					t.Fatal(err)
				}
				if err := stream.DeleteMsg(testnats.Context(t), foreign); err != nil {
					t.Fatal(err)
				}
			}
			read.Release()
			testwait.Until(t, "the copy's nonced republish or its store's end", func() (int, bool) {
				select {
				case <-held.Held():
					return 0, true
				default:
				}
				return len(done), len(done) != 0
			})
			select {
			case <-held.Held():
			default:
				result := <-done
				t.Fatalf("the unconfirmed duplicate answered %d, %v without a nonced republish", result.seq, result.err)
			}
			nonces := w.nonceKeys(t, p)
			recorded, ok := nonces[copyID]
			if len(nonces) != 1 || !ok || len(recorded.Nonce) != 32 || recorded.SettleSeq != src.Seq {
				t.Fatalf("before the republish the nonce keys are %+v, want %s's fresh nonce settled by %d", nonces, copyID, src.Seq)
			}
			if checkpoint, _ := w.checkpoint(t, p); checkpoint.SourceSeq != src.Seq-1 {
				t.Fatalf("the unconfirmed duplicate advanced the checkpoint to %d, want %d", checkpoint.SourceSeq, src.Seq-1)
			}
			if copies := w.mailboxItems(t, write.Mailbox); len(copies) != 0 {
				t.Fatalf("the held republish left %d application copies, want none", len(copies))
			}
			term := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, write.Mailbox)
			requireTermMarker(t, term, write.Mailbox, 0)
			held.Release()
			first := testwait.Receive(t, "the copy's nonced republish", done)
			if first.err != nil || first.seq == foreign {
				t.Fatalf("the republish answered %d, %v, want its own stored sequence, not %d", first.seq, first.err, foreign)
			}
			msg := w.requireOneMessage(t, write.Mailbox, first.seq)
			header := natsgo.Header(msg.Header)
			if got, want := header.Get(jetstream.MsgIDHeader), native.FanoutMsgIDPrefix+copyID+":"+recorded.Nonce; got != want {
				t.Fatalf("the republish carries id %q, want %q", got, want)
			}
			if got := header.Get(native.HeaderPublicationDigest); got != digest.String() {
				t.Fatalf("the republish carries digest %q, want %s", got, digest)
			}
			pred, ok := native.ParseMailboxPredecessor(header.Get(native.HeaderMailboxPredecessor))
			if !ok || pred.Seq != term.Sequence || pred.Seq == foreign {
				t.Fatalf("the republish names predecessor %+v, want term marker %d, never unknown sequence %d", pred, term.Sequence, foreign)
			}
			wantForeign, wantUnknown := uint64(1), uint64(0)
			if removed {
				wantForeign, wantUnknown = 0, 1
			}
			if cw.ForeignDuplicates() != wantForeign || cw.UnconfirmedDuplicates() != wantUnknown {
				t.Fatalf("duplicate counts: foreign %d, unconfirmed %d; want %d and %d", cw.ForeignDuplicates(), cw.UnconfirmedDuplicates(), wantForeign, wantUnknown)
			}
			if again := storeOne(t, cw, write, src); again != first.seq {
				t.Fatalf("the retry stored at %d, want confirmed copy %d", again, first.seq)
			}
			w.requireOneMessage(t, write.Mailbox, first.seq)
			w.advanceTo(t, a, src.Seq)
			if keys := w.nonceKeys(t, p); len(keys) != 0 {
				t.Fatalf("the settled source left nonce keys %+v", keys)
			}
		})
	}
}

func TestALostNoncedAcknowledgementKeepsItsNonceAcrossATakeover(t *testing.T) {
	w := startWorld(t)
	a, _, proxy := w.acquire(t, 0, config(0, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, 0))
	w.advanceTo(t, a, src.Seq-1)
	write := copyTo(src, sid(0), ctxN(1))
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	copyID := copyIDOf(t, digest, write.Mailbox)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
	lost := proxy.LoseAnswers(write.Mailbox, native.FanoutMsgIDPrefix+copyID+":", 1, 0)
	attempt, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
	_, err := cw.Store(attempt, write, src)
	cancel()
	if err == nil {
		t.Fatal("the lost nonced acknowledgement settled the source")
	}
	fanouttest.RequireLost(t, "the first nonced copy's acknowledgement", lost)
	originals := w.mailboxItems(t, write.Mailbox)
	if len(originals) != 1 {
		t.Fatalf("A's mailbox holds %d copies, want its unacknowledged nonced copy", len(originals))
	}
	nonce := w.nonceKeys(t, 0)[copyID]
	if len(nonce.Nonce) != 32 {
		t.Fatalf("A left nonce %+v, want its durable fresh nonce", nonce)
	}
	var logs logtest.Recorder
	cfg := config(0, holderB)
	cfg.Logger = slog.New(&logs)
	b, _, bProxy := w.acquire(t, 1, cfg)
	bw := writerOf(t, b, 0)
	answers := bProxy.RecordAnswers(write.Mailbox, native.FanoutMsgIDPrefix+copyID+":")
	confirmed := bProxy.RecordAnswers(fanouttest.MessageGet(native.MailboxStream), fanouttest.SeqRead(originals[0].Sequence))
	missing := bProxy.NoMessageAnswers(t, fanouttest.MessageGet(native.MailboxStream), fanouttest.SeqRead(originals[0].Sequence), 2)
	for attempt := uint64(1); attempt <= 2; attempt++ {
		seq, err := bw.Store(testnats.Context(t), write, src)
		if seq != 0 || !errors.Is(err, store.ErrUndecided) {
			t.Fatalf("unconfirmed nonced attempt %d answered %d, %v, want unsettled", attempt, seq, err)
		}
		if got := bw.UnconfirmedDuplicates(); got != attempt {
			t.Fatalf("unconfirmed attempt count %d, want %d", got, attempt)
		}
		if persisted := w.nonceKeys(t, 0)[copyID]; persisted.Nonce != nonce.Nonce || persisted.SettleSeq != nonce.SettleSeq {
			t.Fatalf("attempt %d changed nonce %+v to %+v", attempt, nonce, persisted)
		}
		if checkpoint, _ := w.checkpoint(t, 0); checkpoint.SourceSeq != src.Seq-1 {
			t.Fatalf("the unconfirmed nonced copy advanced the checkpoint to %d, want %d", checkpoint.SourceSeq, src.Seq-1)
		}
		w.requireOneMessage(t, write.Mailbox, originals[0].Sequence)
		term := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, write.Mailbox)
		requireTermMarker(t, term, write.Mailbox, originals[0].Sequence)
	}
	fanouttest.RequireReplaced(t, "the successor's unconfirmed nonced duplicate reads", missing)
	warnings := 0
	for _, record := range logs.Records() {
		mailbox, copied := "", ""
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "mailbox":
				mailbox = attr.Value.String()
			case "copy_id":
				copied = attr.Value.String()
			}
			return true
		})
		if record.Level == slog.LevelWarn && mailbox == write.Mailbox && copied == copyID {
			warnings++
		}
	}
	if warnings != 2 || bw.ForeignDuplicates() != 0 {
		t.Fatalf("unconfirmed attempts logged %d warnings and counted %d foreign collisions, want 2 and 0", warnings, bw.ForeignDuplicates())
	}
	seq := storeOne(t, bw, write, src)
	if seq != originals[0].Sequence {
		t.Fatalf("B stored another copy at %d instead of confirming A's %d", seq, originals[0].Sequence)
	}
	if persisted := w.nonceKeys(t, 0)[copyID]; persisted.Nonce != nonce.Nonce || persisted.SettleSeq != nonce.SettleSeq {
		t.Fatalf("B changed nonce %+v to %+v", nonce, persisted)
	}
	reply := answers.Answers()
	var ack jetstream.PubAck
	if len(reply) != 3 || len(confirmed.Answers()) != 3 {
		t.Fatalf("B made %d nonced attempts and %d exact reads, want three of each", len(reply), len(confirmed.Answers()))
	}
	for _, response := range reply {
		if err := json.Unmarshal(response.Data, &ack); err != nil || !ack.Duplicate || ack.Sequence != seq {
			t.Fatalf("B did not reuse A's nonce: answer %s, ack %+v, error %v", response.Data, ack, err)
		}
	}
	if bw.UnconfirmedDuplicates() != 2 {
		t.Fatalf("a confirmed read changed the unconfirmed count to %d", bw.UnconfirmedDuplicates())
	}
	msg := w.requireOneMessage(t, write.Mailbox, seq)
	requireHeader(t, "B's recovered nonced copy", msg, jetstream.MsgIDHeader, native.FanoutMsgIDPrefix+copyID+":"+nonce.Nonce)
	requireHeader(t, "B's recovered logical digest", msg, native.HeaderPublicationDigest, digest.String())
	term := fanouttest.LastOn(t, w.ops.Leader(native.MailboxStream), native.MailboxStream, write.Mailbox)
	requireTermMarker(t, term, write.Mailbox, originals[0].Sequence)
	later := w.storedSource(t, w.source(t, 0))
	next := storeOne(t, bw, copyTo(later, sid(0), ctxN(1)), later)
	pred, ok := native.ParseMailboxPredecessor(natsgo.Header(w.messageAt(t, native.MailboxStream, next).Header).Get(native.HeaderMailboxPredecessor))
	if !ok || pred.Seq != term.Sequence {
		t.Fatalf("the copy after confirming A's older nonced duplicate names %+v, want B's term marker %d", pred, term.Sequence)
	}
}

// A settled nonce key leaves envoy_fanout whole. A copy's store is answered as a duplicate of a
// role copy, so the owner creates the copy's nonce key and stores the copy again under its nonce.
// The checkpoint that passes the source sends, in a state batch conditional on the owner key's
// revision, a purge marker of the key that rolls up its subject and carries Nats-TTL 1s, and the
// key's value is gone from the stream once the checkpoint commits. Once the TTL passes, the marker
// is gone too: envoy_fanout holds no message on the key's subject, read at its leader.
func TestASettledNonceKeysPurgeMarkerLeavesAfterItsTTL(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, src.Seq-1)
	write := copyTo(src, sid(p), ctxN(1))
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	copyID := copyIDOf(t, digest, write.Mailbox)
	w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
	storeOne(t, cw, write, src)
	key := store.NonceKey(p, copyID)
	if _, ok := w.nonceKeys(t, p)[copyID]; !ok {
		t.Fatalf("the copy's nonce key %s holds no value before the checkpoint passes the source", key)
	}
	_, valueSeq, _ := w.stateAt(t, key)

	subject := stateSubject(key)
	sent := make(chan *natsgo.Msg, 1)
	sub, err := w.ops.Conn(stateStream).ChanSubscribe(subject, sent)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := w.ops.Conn(stateStream).Flush(); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	w.advanceTo(t, a, src.Seq)
	marker := testwait.Receive(t, "the message the checkpoint's batch sends on the nonce key", sent)
	for name, want := range map[string]string{
		"KV-Operation":                          "PURGE",
		jetstream.MsgRollup:                     jetstream.MsgRollupSubject,
		jetstream.MsgTTLHeader:                  "1s",
		jetstream.ExpectedLastSubjSeqSubjHeader: stateSubject(store.OwnerKey(p)),
	} {
		if got := marker.Header.Get(name); got != want {
			t.Fatalf("the message the checkpoint sends on %s carries %s %q, want %q", subject, name, got, want)
		}
	}
	if marker.Header.Get("Nats-Batch-Id") == "" {
		t.Fatalf("the message the checkpoint sends on %s belongs to no atomic batch", subject)
	}
	if w.stored(t, stateStream, valueSeq) {
		t.Fatalf("the nonce key's value at %d is stored still once the checkpoint that purges it committed", valueSeq)
	}
	testwait.Until(t, "the purge marker to leave the key's subject", func() (uint64, bool) {
		_, seq, held := w.stateAt(t, key)
		return seq, !held
	})
	stream, err := w.ops.JetStream(stateStream).Stream(testnats.Context(t), stateStream)
	if err != nil {
		t.Fatalf("open %s: %v", stateStream, err)
	}
	info, err := stream.Info(testnats.Context(t), jetstream.WithSubjectFilter(subject))
	if err != nil {
		t.Fatalf("read %s's state on %s: %v", stateStream, subject, err)
	}
	if held := info.State.Subjects[subject]; held != 0 {
		t.Fatalf("%s holds %d messages on %s after the marker's TTL, want none", stateStream, held, subject)
	}
}

// A nonce purge's state batch that the stream answers as a wrong last sequence, 10071 and then
// 10164, decides nothing by itself: the owner reads the owner key at envoy_fanout's leader before it
// acts. While the key holds the owner's revision, the owner sends the purge again, five batches in
// all, each after its read, and then leaves the nonce key for a later commit: it reports the purge
// unavailable (store.ErrWriteUnavailable) and does not stop, the checkpoint that settled the key
// stands, and its next commit purges the key. Once another term holds the owner key, which the
// test makes so while the proxy holds the purge back, the purge's read finds it and the owner stops
// (store.ErrStateWriteRefused).
func TestANoncePurgeRefusedAsAWrongLastSequenceReadsTheOwnerKeyFirst(t *testing.T) {
	w := startWorld(t)
	ctx := testnats.Context(t)
	for _, row := range []struct {
		name  string
		moved bool
	}{
		{"the owner key still the owner's", false},
		{"the owner key moved", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := uint32(0)
			if row.moved {
				p = 1
			}
			logs := &logtest.Recorder{}
			cfg := config(p, holderA)
			cfg.Logger = slog.New(logs)
			conn, _, proxy := w.fanout(t, 0)
			a, err := store.Acquire(ctx, conn, cfg)
			if err != nil {
				t.Fatalf("acquire partition %d: %v", p, err)
			}
			cw := writerOf(t, a, 0)
			src := w.storedSource(t, w.source(t, p))
			w.advanceTo(t, a, src.Seq-1)
			write := copyTo(src, sid(p), ctxN(1))
			copyID := copyIDOf(t, digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject), write.Mailbox)
			w.roleCopy(t, w.roleService(t, 1), native.FanoutMsgIDPrefix+copyID)
			storeOne(t, cw, write, src)
			key := stateSubject(store.NonceKey(p, copyID))
			if err := a.Advance(ctx, w.checkpointAt(t, src.Seq), nil); err != nil {
				t.Fatalf("A's progress through %d: %v", src.Seq, err)
			}
			reads := proxy.RecordAnswers(fanouttest.StreamInfo(stateStream), filterOf(stateSubject(store.OwnerKey(p))))

			if row.moved {
				held := proxy.Withhold(key, "PURGE")
				done := make(chan error, 1)
				go func() { done <- a.Checkpoint(ctx) }()
				testwait.Receive(t, "A's purge of the settled nonce key", held.Held())
				b, _, _ := w.contender(t, 1, config(p, holderB))
				defer b.Close()
				takeKey(t, b)
				held.Release()
				requireStop(t, "A's purge once B took the owner key", testwait.Receive(t, "A's checkpoint", done), store.ErrStateWriteRefused)
				if read := len(reads.Answers()); read != 1 {
					t.Fatalf("A read the owner key %d times before it stopped, want 1", read)
				}
				return
			}

			refused := refuseWrites(proxy, key, "PURGE")
			err = a.Checkpoint(ctx)
			refused.release()
			if err != nil || a.Err() != nil {
				t.Fatalf("a checkpoint whose purge the stream answered as a wrong last sequence under the owner's revision answered %v with the owner's stop %v, want its checkpoint committed and no stop", err, a.Err())
			}
			w.awaitCheckpoint(t, p, src.Seq)
			if sent, read := refused.sent(), len(reads.Answers()); sent != 5 || read != 5 {
				t.Fatalf("A sent the purge %d times and read the owner key %d times, want 5 purges, each answered by a read", sent, read)
			}
			if !slices.ContainsFunc(logs.Records(), func(r slog.Record) bool {
				unavailable := false
				r.Attrs(func(attr slog.Attr) bool {
					err, ok := attr.Value.Any().(error)
					unavailable = unavailable || ok && errors.Is(err, store.ErrWriteUnavailable)
					return true
				})
				return r.Level == slog.LevelWarn && unavailable
			}) {
				t.Fatal("A reported no unavailable purge")
			}
			later := w.source(t, p)
			purges := proxy.RecordAnswers(key, "PURGE")
			w.advanceTo(t, a, later)
			if purged := len(purges.Answers()); purged != 1 {
				t.Fatalf("A's next commit sent %d purges of the nonce key, want 1", purged)
			}
		})
	}
}

// A source with no Nats-Msg-Id takes its stream position as a publication id of its own kind. A
// test session publishes, with the stated sender and destination subject of a later source that
// carries no Nats-Msg-Id, a message whose Nats-Msg-Id is the text of that later source's stream
// position. The two copies into session B's mailbox carry different digests, each the shared
// function's over its own kind of publication id, and both are stored.
func TestAPositionAndAMessageIdOfTheSameTextGetDifferentCopyIds(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	cw := writerOf(t, a, 0)
	const sender = "ses_stated_sender"
	subject := sourceSubjectOf(p)
	notifications := w.streamID(t, bus.Stream)

	s, err := w.ops.JetStream(bus.Stream).Stream(testnats.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	info, err := s.Info(testnats.Context(t))
	if err != nil {
		t.Fatalf("read %s's state: %v", bus.Stream, err)
	}
	laterSeq := info.State.LastSeq + 2
	positionText := notifications + native.PublicationPositionSeparator + native.FormatSequence(laterSeq)
	header := natsgo.Header{}
	header.Set(jetstream.MsgIDHeader, positionText)
	first := w.publishMsg(t, &natsgo.Msg{Subject: subject, Header: header, Data: envelope(sender)})
	later := w.publishMsg(t, &natsgo.Msg{Subject: subject, Data: envelope(sender)})
	if later != laterSeq {
		t.Fatalf("the later source is at %d, want %d, the position the first one's message id names", later, laterSeq)
	}
	w.advanceTo(t, a, first-1)

	want := []native.PublicationDigest{
		digestOf(t, sender, native.MsgIDPublicationID(positionText), subject),
		digestOf(t, sender, native.PositionPublicationID(notifications, laterSeq), subject),
	}
	if want[0] == want[1] {
		t.Fatalf("the shared function gives a message id and a position of the same text one digest, %s", want[0])
	}
	var seqs []uint64
	for i, seq := range []uint64{first, later} {
		src := w.storedSource(t, seq)
		write := copyTo(src, sid(p), ctxN(1))
		stored := storeOne(t, cw, write, src)
		msg := w.messageAt(t, native.MailboxStream, stored)
		header := natsgo.Header(msg.Header)
		if got := header.Get(native.HeaderPublicationDigest); got != want[i].String() {
			t.Fatalf("the copy of the source at %d carries the digest %q, want %s", seq, got, want[i])
		}
		if got := header.Get(jetstream.MsgIDHeader); got != native.FanoutMsgIDPrefix+copyIDOf(t, want[i], write.Mailbox) {
			t.Fatalf("the copy of the source at %d carries Nats-Msg-Id %q, want its own copy id", seq, got)
		}
		seqs = append(seqs, stored)
	}
	var got []uint64
	for _, msg := range w.mailboxItems(t, mailboxOf(t, sid(p), ctxN(1))) {
		got = append(got, msg.Sequence)
	}
	if !slices.Equal(got, seqs) {
		t.Fatalf("B's mailbox holds messages at %v, want both copies at %v", got, seqs)
	}
}

// No count of foreign duplicates stalls a partition. One source owes a copy into each of 300
// mailboxes, and the role-service stand-in stored a foreign message under each copy's id first.
// Owner A stores the first 150, each again under a nonce whose key it creates first; it creates
// the next copy's key too, and its connection is cut while that copy's store again is held back,
// so that store never lands. B takes the partition over, reads the 151 keys at its activation and
// processes the source again from the checkpoint before it: the copies A stored are found under
// their recorded nonces and stored no second time, the held copy is stored under its recorded
// nonce, and B stores the other 149 under nonces of its own, counting each duplicate answer. Every
// mailbox holds its copy once. Once B's progress passes the source, every one of the 300 nonce keys
// stays until the checkpoint that covers the source commits, and once it commits every key is gone.
func TestThreeHundredForeignDuplicatesOfOneSourceSettleAcrossATakeover(t *testing.T) {
	w := startWorld(t)
	const p = 0
	const duplicates, half = 300, 150
	a, _, aProxy := w.acquire(t, 0, config(p, holderA))
	aw := writerOf(t, a, 0)
	src := w.storedSource(t, w.source(t, p))
	w.advanceTo(t, a, src.Seq-1)

	writes := make([]protocol.Write, duplicates)
	ids := make([]string, duplicates)
	role := w.roleService(t, 1)
	digest := digestOf(t, "", native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	for i := range writes {
		writes[i] = copyTo(src, fmt.Sprintf("ses_dup_%03d", i), ctxN(1))
		ids[i] = copyIDOf(t, digest, writes[i].Mailbox)
		w.roleCopy(t, role, native.FanoutMsgIDPrefix+ids[i])
	}
	aSeqs := storeAll(t, aw, src, writes[:half])

	held := aProxy.Withhold(writes[half].Mailbox, native.FanoutMsgIDPrefix+ids[half]+":")
	aDone := make(chan error, 1)
	go func() {
		_, err := aw.Store(testnats.Context(t), writes[half], src)
		aDone <- err
	}()
	testwait.Receive(t, "A's store again of the copy past the first half", held.Held())
	aProxy.Cut()
	if err := testwait.Receive(t, "A's store to end once its connection is cut", aDone); err == nil {
		t.Fatal("A's store again completed with its connection cut")
	}
	recorded := w.nonceKeys(t, p)
	if len(recorded) != half+1 {
		t.Fatalf("A left %d nonce keys, want one for each of the %d copies it stored again or began to", len(recorded), half+1)
	}
	for _, id := range ids[:half+1] {
		if n, ok := recorded[id]; !ok || n.SettleSeq != src.Seq {
			t.Fatalf("the nonce key of copy %s is %+v (present %t), want one settled by the source at %d", id, n, ok, src.Seq)
		}
	}

	b, _, _ := w.acquire(t, 1, config(p, holderB))
	bw := writerOf(t, b, 0)
	w.advanceTo(t, b, src.Seq-1)
	bSeqs := storeAll(t, bw, src, writes)
	for i, write := range writes {
		msg := w.requireOneMessage(t, write.Mailbox, bSeqs[i])
		if i < half && bSeqs[i] != aSeqs[i] {
			t.Fatalf("B stored the copy into %s at %d, want the one A stored at %d", write.Mailbox, bSeqs[i], aSeqs[i])
		}
		nonce := natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader)
		if i <= half && nonce != native.FanoutMsgIDPrefix+ids[i]+":"+recorded[ids[i]].Nonce {
			t.Fatalf("the copy into %s carries Nats-Msg-Id %q, want its id and the nonce A recorded, %s", write.Mailbox, nonce, recorded[ids[i]].Nonce)
		}
		if !strings.HasPrefix(nonce, native.FanoutMsgIDPrefix+ids[i]+":") {
			t.Fatalf("the copy into %s carries Nats-Msg-Id %q, want its id and a nonce", write.Mailbox, nonce)
		}
	}
	if got := bw.ForeignDuplicates(); got != duplicates-half-1 {
		t.Fatalf("B counted %d duplicate answers of a foreign message, want %d, one for each copy past the ones A recorded", got, duplicates-half-1)
	}
	if got := len(w.nonceKeys(t, p)); got != duplicates {
		t.Fatalf("partition %d holds %d nonce keys before its checkpoint passes the source, want %d", p, got, duplicates)
	}

	if err := b.Advance(testnats.Context(t), w.checkpointAt(t, src.Seq), nil); err != nil {
		t.Fatalf("advance B to the checkpoint at the source %d: %v", src.Seq, err)
	}
	if got := len(w.nonceKeys(t, p)); got != duplicates {
		t.Fatalf("partition %d holds %d nonce keys once the source settled and before the checkpoint that covers it commits, want %d", p, got, duplicates)
	}
	if err := b.Checkpoint(testnats.Context(t)); err != nil {
		t.Fatalf("commit B's checkpoint at the source %d: %v", src.Seq, err)
	}
	if checkpoint, _ := w.checkpoint(t, p); checkpoint.SourceSeq != src.Seq {
		t.Fatalf("B's checkpoint is at %d, want the source at %d", checkpoint.SourceSeq, src.Seq)
	}
	if nonces := w.nonceKeys(t, p); len(nonces) != 0 {
		t.Fatalf("once B's checkpoint passes the source, partition %d holds %d nonce keys, want none", p, len(nonces))
	}
}

// A Nats-Msg-Id the digest function refuses counts as no id, and the writer counts each such source
// once, by its stream position. A source carries a Nats-Msg-Id that is not UTF-8: its copy is
// stored at once, with the digest of its stream position as a publication id of the position kind;
// its copy into a second mailbox and its first copy stored again leave the count at one, and a
// second such source raises it to two. A third such source's body is no supported envelope but
// names sender.session_id, a body of the shared stated-sender vectors: its digest takes the stated
// sender the shared rule reads, none, and the count is three. An owner that takes the partition
// over and stores both copies of the first source again, as a rebuild does, computes the same
// digest and copy ids, finds the copies stored, and counts the source once.
func TestAMessageIdTheDigestRefusesCountsAsNoMessageId(t *testing.T) {
	w := startWorld(t)
	const p = 0
	a, _, _ := w.acquire(t, 0, config(p, holderA))
	aw := writerOf(t, a, 0)
	const sender = "ses_stated_sender"
	refused := func(msgID string, body []byte) protocol.Source {
		t.Helper()
		header := natsgo.Header{}
		header.Set(jetstream.MsgIDHeader, msgID)
		src := w.storedSource(t, w.publishMsg(t, &natsgo.Msg{Subject: sourceSubjectOf(p), Header: header, Data: body}))
		if got := natsgo.Header(src.Header).Get(jetstream.MsgIDHeader); got != msgID {
			t.Fatalf("the stored source carries Nats-Msg-Id %q, want the one it was published with, %q", got, msgID)
		}
		if _, err := native.ComputePublicationDigest(sender, native.MsgIDPublicationID(msgID), src.Subject); err == nil {
			t.Fatalf("the digest function takes the Nats-Msg-Id %q", msgID)
		}
		return src
	}
	requireRefused := func(cw *store.CopyWriter, when string, want uint64) {
		t.Helper()
		if got := cw.MsgIDRefused(); got != want {
			t.Fatalf("%s, the writer counted %d sources whose message id the digest refuses, want %d", when, got, want)
		}
	}

	src := refused("refused-\xff\xfe-id", envelope(sender))
	writes := []protocol.Write{copyTo(src, sid(p), ctxN(1)), copyTo(src, "ses_refused_second", ctxN(1))}
	want := digestOf(t, sender, native.PositionPublicationID(src.StreamID, src.Seq), src.Subject)
	seqs := make([]uint64, len(writes))
	for i, write := range writes {
		seqs[i] = storeOne(t, aw, write, src)
		msg := w.requireOneMessage(t, write.Mailbox, seqs[i])
		requireHeader(t, "the copy", msg, native.HeaderPublicationDigest, want.String())
		requireHeader(t, "the copy", msg, jetstream.MsgIDHeader, native.FanoutMsgIDPrefix+copyIDOf(t, want, write.Mailbox))
	}
	if again := storeOne(t, aw, writes[0], src); again != seqs[0] {
		t.Fatalf("the first copy stored again is at %d, want the one at %d", again, seqs[0])
	}
	requireRefused(aw, "after two copies of the source and one stored again", 1)
	second := refused("refused-\xc0-second", envelope(sender))
	storeOne(t, aw, copyTo(second, "ses_refused_third", ctxN(1)), second)
	requireRefused(aw, "after the copy of a second such source", 2)
	unsupported := []byte(`{"sender":{"session_id":"ses_a"}}`)
	third := refused("refused-\xfe-third", unsupported)
	thirdWrite := copyTo(third, "ses_refused_fourth", ctxN(1))
	thirdWant := digestOf(t, "", native.PositionPublicationID(third.StreamID, third.Seq), third.Subject)
	thirdCopy := w.requireOneMessage(t, thirdWrite.Mailbox, storeOne(t, aw, thirdWrite, third))
	requireHeader(t, "the copy of a source whose body is no supported envelope", thirdCopy, native.HeaderPublicationDigest, thirdWant.String())
	requireRefused(aw, "after the copy of a third such source", 3)

	b, _, _ := w.acquire(t, 1, config(p, holderB))
	bw := writerOf(t, b, 0)
	for i, write := range writes {
		if again := storeOne(t, bw, write, src); again != seqs[i] {
			t.Fatalf("the copy into %s the owner after the takeover stores is at %d, want the one at %d", write.Mailbox, again, seqs[i])
		}
		w.requireOneMessage(t, write.Mailbox, seqs[i])
	}
	requireRefused(bw, "after the takeover", 1)
}
