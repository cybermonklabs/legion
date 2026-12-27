package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type stageDebt func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, lostNothingSince, now time.Time) (*rolelease.Batch, error)

func (decide stageDebt) with(change func(read *rolelease.ImportStageRead)) stageDebt {
	return func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, since, now time.Time) (*rolelease.Batch, error) {
		read.Lanes = cloneLanes(read.Lanes)
		change(&read)
		return decide(lease, activation, read, since, now)
	}
}

func cloneLanes(lanes []rolelease.ImportCandidate) []rolelease.ImportCandidate {
	lanes = slices.Clone(lanes)
	for n := range lanes {
		lanes[n].Evidence.Occurrences = slices.Clone(lanes[n].Evidence.Occurrences)
	}
	return lanes
}

func eachOccurrence(lanes []rolelease.ImportCandidate, change func(o *rolelease.ImportedOccurrence)) {
	for _, c := range lanes {
		for n := range c.Evidence.Occurrences {
			change(&c.Evidence.Occurrences[n])
		}
	}
}

// onLanes is the fixtures' message on the old lanes with the given occurrences: the one that its copy is
// anchored at comes first.
func onLanes(occurrences ...rolelease.ImportedOccurrence) []rolelease.ImportCandidate {
	c := stageCandidate(recAt(0))
	c.Evidence.Occurrences = occurrences
	return []rolelease.ImportCandidate{c}
}

func anchorOccurrence(change func(o *rolelease.ImportedOccurrence)) rolelease.ImportedOccurrence {
	o := importEvidence(recAt(0)).Occurrences[0]
	change(&o)
	return o
}

func endedPlace(place uint64) func(o *rolelease.ImportedOccurrence) {
	return func(o *rolelease.ImportedOccurrence) { o.Left, o.EndSequence = rolelease.ImportEnded, place }
}

func deliveredPlace(place uint64) func(o *rolelease.ImportedOccurrence) {
	return func(o *rolelease.ImportedOccurrence) { o.DeliverySequence = place }
}

func waits(*rolelease.ImportedOccurrence) {}

// laterAttempt is the takeover that the copy was made from, stored after the copy by a clock that runs ahead.
func laterAttempt(change func(o *rolelease.ImportedOccurrence)) rolelease.ImportedOccurrence {
	o := anchorOccurrence(waits)
	o.Kind, o.Sequence, o.StoredAt = rolelease.OccurrenceTakeover, 45, recAt(3*time.Hour)
	change(&o)
	return o
}

func putCopyRecord(t testing.TB, b *leasetest.Bucket, copy rolelease.MailboxCopy, state rolelease.CopyState) {
	t.Helper()
	records, err := rolelease.ReadCopyRecords(3, recRole, stageReads(t, b).Listing)
	if err != nil {
		t.Fatal(err)
	}
	record := rolelease.CopyRecord{State: state, StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt, Nonce: leaseNonce}
	if state == rolelease.CopyTold {
		record.EndedBy = &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: recStream, Sequence: 60}
	}
	op, kind, err := rolelease.CopyRecordWrite(records, record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{kind}, op)); err != nil {
		t.Fatal(err)
	}
}

func copyRecordOf(t testing.TB, b *leasetest.Bucket, copy rolelease.MailboxCopy) *rolelease.HeldCopyRecord {
	t.Helper()
	records, err := rolelease.ReadCopyRecords(3, recRole, stageReads(t, b).Listing)
	if err != nil {
		t.Fatal(err)
	}
	held, err := records.Of(copy)
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func withoutCopyRecords(listing rolelease.Listing) rolelease.Listing {
	listing.Entries = slices.DeleteFunc(slices.Clone(listing.Entries), func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "copy.") })
	return listing
}

func garbled(copy rolelease.MailboxCopy) rolelease.MailboxCopy {
	copy.Body = []byte(`{"envelope":`)
	return copy
}

func dropStage(t testing.TB, b *leasetest.Bucket) {
	t.Helper()
	var ops []rolelease.KeyOp
	for _, e := range stageReads(t, b).Listing.Entries {
		if info, err := rolelease.ParseKey(e.Key); err != nil || info.Kind != rolelease.KindLease && !e.Deleted {
			ops = append(ops, rolelease.DeleteOp(e.Key, e.Revision))
		}
	}
	if _, err := b.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteStageDisposal}, ops...)); err != nil {
		t.Fatal(err)
	}
}

func TestARecoveryLooksOnceForAStagedCopysMessage(t *testing.T) {
	early := recAt(3 * time.Hour)
	past := recAt(73 * time.Hour)
	// look runs the decision to its end over lanes, for a copy whose stage the recovery still finds and for one
	// that lost its record with the bucket, and then again with the lanes empty, past the copy's deadline.
	look := func(decide stageDebt, lanes []rolelease.ImportCandidate, history rolelease.StreamHistory) (ends []rolelease.DebtEnd, owed []bool, err error) {
		for _, recorded := range []bool{true, false} {
			b, mailbox, _, entry, copy := stageWorld(t)
			if !recorded {
				dropStage(t, b)
			}
			for _, step := range []struct {
				lanes []rolelease.ImportCandidate
				now   time.Time
			}{{lanes, early}, {nil, past}} {
				for n := 0; ; n++ {
					read := stageReads(t, b, mailbox.Stored()...)
					read.Lanes, read.History = step.lanes, history
					batch, err := decide(stageReadLease(t, b), recActivation, read, time.Time{}, step.now)
					if err != nil {
						return nil, nil, err
					}
					if batch == nil {
						break
					}
					if n == 5 {
						return nil, nil, errors.New("the look reached no end in 5 steps")
					}
					if _, err := b.Apply(context.Background(), *batch); err != nil {
						return nil, nil, err
					}
				}
			}
			if held := copyRecordOf(t, b, copy); held != nil && held.State == rolelease.CopyTold {
				ends = append(ends, *held.EndedBy)
			}
			left, ok := b.Peek(entry.Key)
			owed = append(owed, ok && !left.Deleted && stageRecord(t, b, entry.Key).StageDebt)
		}
		return ends, owed, nil
	}
	history := rolelease.StreamHistory{StreamID: recStream}
	answered := func(decide stageDebt, name string, lanes []rolelease.ImportCandidate, h rolelease.StreamHistory, place uint64) error {
		ends, owed, err := look(decide, lanes, h)
		want := rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: h.StreamID, Sequence: place}
		return errors.Join(err, s2Expect(err != nil || slices.Equal(ends, []rolelease.DebtEnd{want, want}) && slices.Equal(owed, []bool{false, false}),
			"%s: with its record and without one the copy is told by %+v and still owes %t, want it told by %+v and nothing owed", name, ends, owed, want))
	}
	owes := func(decide stageDebt, name string, lanes []rolelease.ImportCandidate, h rolelease.StreamHistory) error {
		ends, owed, err := look(decide, lanes, h)
		return errors.Join(err, s2Expect(err != nil || len(ends) == 0 && slices.Equal(owed, []bool{true, true}),
			"%s: with its record and without one the copy is told by %+v and still owes %t, want its report owed", name, ends, owed))
	}

	restored := rolelease.StreamHistory{StreamID: histZ, Recoveries: []rolelease.StreamRecovery{recovered(recStream, histY, 30), recovered(histY, histZ, 45)}}
	inRestored := func(o rolelease.ImportedOccurrence) rolelease.ImportedOccurrence {
		o.StreamID = histZ
		return o
	}
	forward := importEvidence(recAt(0)).Occurrences[1]
	forward.Sequence, forward.DeliverySequence = 70, 70

	rows := []recRow[stageDebt]{
		{"an-occurrence-that-waits", func(decide stageDebt) error {
			return errors.Join(
				answered(decide, "the original waits", onLanes(anchorOccurrence(waits)), history, 10),
				answered(decide, "its later attempt waits", onLanes(anchorOccurrence(endedPlace(14)), laterAttempt(waits)), history, 45),
			)
		}},
		{"handed-over-or-ended-after-the-fence", func(decide stageDebt) error {
			return errors.Join(
				answered(decide, "handed over at 60", onLanes(anchorOccurrence(deliveredPlace(60))), history, 10),
				answered(decide, "ended at 60", onLanes(anchorOccurrence(endedPlace(60))), history, 60),
			)
		}},
		{"handed-over-or-ended-before-the-fence", func(decide stageDebt) error {
			return errors.Join(
				owes(decide, "ended at 14", onLanes(anchorOccurrence(endedPlace(14))), history),
				owes(decide, "handed over at 49, stored after the copy by its own clock", onLanes(anchorOccurrence(endedPlace(14)), laterAttempt(deliveredPlace(49))), history),
				owes(decide, "handed over at the fence", onLanes(anchorOccurrence(deliveredPlace(50))), history),
				owes(decide, "off the lanes", nil, history),
			)
		}},
		{"a-forward-of-an-original-that-is-gone", func(decide stageDebt) error {
			return answered(decide, "a forward at 70", onLanes(forward), history, 70)
		}},
		{"after-two-restores", func(decide stageDebt) error {
			return errors.Join(
				answered(decide, "handed over at 40, above the lowest end", onLanes(inRestored(anchorOccurrence(deliveredPlace(40)))), restored, 10),
				owes(decide, "handed over at 30, the lowest end", onLanes(inRestored(anchorOccurrence(deliveredPlace(30)))), restored),
			)
		}},
		{"a-look-that-cannot-tell", func(decide stageDebt) error {
			var errs []error
			for name, change := range map[string]func(read *rolelease.ImportStageRead){
				"a scan that was cut off": func(read *rolelease.ImportStageRead) { read.LanesRead = false },
				"a message that no build reads": func(read *rolelease.ImportStageRead) {
					read.Unreadable = []rolelease.StreamPosition{{StreamID: recStream, Sequence: 33}}
				},
				"an unread history": func(read *rolelease.ImportStageRead) { read.History = rolelease.StreamHistory{} },
				"a history that does not reach the fence": func(read *rolelease.ImportStageRead) {
					read.History = rolelease.StreamHistory{StreamID: histZ}
					eachOccurrence(read.Lanes, func(o *rolelease.ImportedOccurrence) { o.StreamID, o.DeliverySequence = histZ, 60 })
				},
				"an unread delivery": func(read *rolelease.ImportStageRead) {
					eachOccurrence(read.Lanes, func(o *rolelease.ImportedOccurrence) { o.DeliveryRead = false })
				},
				"an unread end notice": func(read *rolelease.ImportStageRead) {
					eachOccurrence(read.Lanes, func(o *rolelease.ImportedOccurrence) { o.EndRead = false })
				},
				"an end with no place": func(read *rolelease.ImportStageRead) {
					eachOccurrence(read.Lanes, func(o *rolelease.ImportedOccurrence) { o.Left = rolelease.ImportEnded })
				},
				"a lane of another scan": func(read *rolelease.ImportStageRead) {
					eachOccurrence(read.Lanes, func(o *rolelease.ImportedOccurrence) { o.StreamID = histY })
				},
			} {
				b, mailbox, _, _, copy := stageWorld(t)
				read := stageReads(t, b, mailbox.Stored()...)
				read.Lanes = onLanes(anchorOccurrence(waits))
				change(&read)
				batch, err := decide(stageReadLease(t, b), recActivation, read, time.Time{}, early)
				errs = append(errs, s2Expect(batch == nil && errors.Is(err, rolelease.ErrIncompleteEvidence), "%s decides %+v, %v; want nothing decided", name, batch, err))
				batch, err = decide(stageReadLease(t, b), recActivation, read, copy.StoredAt, early)
				errs = append(errs, s2Expect(batch == nil && err == nil, "%s holds back a copy that needs no look: %+v, %v", name, batch, err))
			}
			return errors.Join(errs...)
		}},
		{"a-debt-of-an-earlier-recovery", func(decide stageDebt) error {
			b, mailbox, _, entry, copy := stageWorld(t)
			send := stageRecord(t, b, entry.Key)
			send.StageDebt = true
			b.Put(entry.Key, encodeSend(t, entry.Key, send))
			read := stageReads(t, b, mailbox.Stored()...)
			read.Lanes = onLanes(anchorOccurrence(waits))
			batch, err := decide(stageReadLease(t, b), recActivation, read, time.Time{}, early)
			if err != nil || batch == nil {
				return fmt.Errorf("a debt whose message waits decides %+v, %v", batch, err)
			}
			if _, err := b.Apply(context.Background(), *batch); err != nil {
				return err
			}
			left, _ := b.Peek(entry.Key)
			held := copyRecordOf(t, b, copy)
			return s2Expect(left.Deleted && held != nil && held.State == rolelease.CopyTold, "the debt's record is deleted %t, and the copy has the record %+v; want the debt gone and the copy told", left.Deleted, held)
		}},
		{"a-copy-with-its-own-record", func(decide stageDebt) error {
			var errs []error
			for _, state := range []rolelease.CopyState{rolelease.CopyPending, rolelease.CopyUnread, rolelease.CopyTold} {
				b, _, _, _, copy := stageWorld(t)
				dropStage(t, b)
				putCopyRecord(t, b, copy, state)
				for name, c := range map[string]rolelease.MailboxCopy{"readable": copy, "unreadable": garbled(copy)} {
					batch, err := decide(stageReadLease(t, b), recActivation, stageReads(t, b, c), time.Time{}, past)
					errs = append(errs, s2Expect(batch == nil && err == nil, "a %s copy whose record says %s decides %+v, %v; want it passed over", name, state, batch, err))
				}
			}
			return errors.Join(errs...)
		}},
	}
	real := stageDebt(rolelease.DecideStageDebt)
	places := func(place func(o rolelease.ImportedOccurrence, at uint64) uint64) func(read *rolelease.ImportStageRead) {
		return func(read *rolelease.ImportStageRead) {
			eachOccurrence(read.Lanes, func(o *rolelease.ImportedOccurrence) {
				if o.DeliverySequence != 0 {
					o.DeliverySequence = place(*o, o.DeliverySequence)
				}
				if o.EndSequence != 0 {
					o.EndSequence = place(*o, o.EndSequence)
				}
			})
		}
	}
	recRunRows(t, real, rows, []recFault[stageDebt]{
		{"look-at-the-deadline-and-not-in-the-recovery", "an-occurrence-that-waits", real.with(func(read *rolelease.ImportStageRead) { read.Lanes = nil })},
		{"let-only-a-waiting-occurrence-answer", "handed-over-or-ended-after-the-fence", real.with(places(func(rolelease.ImportedOccurrence, uint64) uint64 { return 1 }))},
		{"count-a-delivery-or-an-end-from-before-the-fence", "handed-over-or-ended-before-the-fence", real.with(places(func(_ rolelease.ImportedOccurrence, at uint64) uint64 { return at + 1000 }))},
		{"compare-the-stored-times", "handed-over-or-ended-before-the-fence", real.with(places(func(o rolelease.ImportedOccurrence, _ uint64) uint64 {
			if o.StoredAt.After(recAt(2 * time.Hour)) {
				return 1000
			}
			return 1
		}))},
		{"match-the-anchors-occurrence-alone", "a-forward-of-an-original-that-is-gone", real.with(func(read *rolelease.ImportStageRead) {
			read.Lanes = slices.DeleteFunc(read.Lanes, func(c rolelease.ImportCandidate) bool { return c.Evidence.Occurrences[0].Sequence != 10 })
		})},
		{"take-the-last-recoverys-end-alone", "after-two-restores", real.with(func(read *rolelease.ImportStageRead) {
			if len(read.History.Recoveries) == 2 {
				read.History.Recoveries = []rolelease.StreamRecovery{recovered(recStream, histZ, 45)}
			}
		})},
		{"take-an-unread-delivery-for-a-waiting-one", "a-look-that-cannot-tell", real.with(func(read *rolelease.ImportStageRead) {
			eachOccurrence(read.Lanes, func(o *rolelease.ImportedOccurrence) { o.DeliveryRead = true })
		})},
		{"pass-over-an-unreadable-message", "a-look-that-cannot-tell", real.with(func(read *rolelease.ImportStageRead) { read.Unreadable = nil })},
		{"keep-the-debt-of-an-earlier-recovery", "a-debt-of-an-earlier-recovery", func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, since, now time.Time) (*rolelease.Batch, error) {
			batch, err := rolelease.DecideStageDebt(lease, activation, read, since, now)
			if batch != nil {
				batch.Ops = slices.DeleteFunc(slices.Clone(batch.Ops), func(op rolelease.KeyOp) bool { return op.Op == rolelease.OpDelete })
			}
			return batch, err
		}},
		{"go-by-the-copy-and-not-by-its-record", "a-copy-with-its-own-record", real.with(func(read *rolelease.ImportStageRead) { read.Listing = withoutCopyRecords(read.Listing) })},
	})
}

func TestAStagedCopysLossGoesByWhatLiesAfterItsFence(t *testing.T) {
	type outcome struct {
		undecided, deleted, owed bool
	}
	lose := func(loss stageLoss, change func(in *rolelease.StageLossInput, send rolelease.SendRecord, copy rolelease.MailboxCopy, b *leasetest.Bucket)) (outcome, error) {
		b, mailbox, d, entry, copy := stageWorld(t)
		send := stageRecord(t, b, entry.Key)
		send.StageDebt = true
		b.Put(entry.Key, encodeSend(t, entry.Key, send))
		dropGroup := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteStageDisposal}, rolelease.DeleteOp(d.GroupKey, stageEntry(b, d.GroupKey).Revision))
		if _, err := b.Apply(context.Background(), dropGroup); err != nil {
			return outcome{}, err
		}
		entry, _ = b.Peek(entry.Key)
		in := rolelease.StageLossInput{
			Key: entry.Key, Read: entry, CanonicalRead: true, Mailbox: rolelease.StreamPosition{StreamID: copy.StreamID, Sequence: copy.Sequence}, Copies: mailbox.Stored(),
			OldEndRead: true, History: rolelease.StreamHistory{StreamID: recStream}, Now: recAt(72 * time.Hour),
		}
		change(&in, send, copy, b)
		in.Keys = stageReads(t, b).Listing
		batch, err := loss(in)
		if err != nil || batch == nil {
			return outcome{undecided: true}, err
		}
		if batch.Ops[0].Op == rolelease.OpDelete {
			return outcome{deleted: true}, nil
		}
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, batch.Ops[0].Value)
		if err != nil {
			return outcome{}, err
		}
		return outcome{owed: record.Send.Decision.Owed}, nil
	}
	lanes := func(occurrences ...rolelease.ImportedOccurrence) func(in *rolelease.StageLossInput, _ rolelease.SendRecord, _ rolelease.MailboxCopy, _ *leasetest.Bucket) {
		return func(in *rolelease.StageLossInput, _ rolelease.SendRecord, _ rolelease.MailboxCopy, _ *leasetest.Bucket) {
			in.Lanes = onLanes(occurrences...)
		}
	}
	noticeAt := func(place uint64) func(in *rolelease.StageLossInput, send rolelease.SendRecord, copy rolelease.MailboxCopy, _ *leasetest.Bucket) {
		return func(in *rolelease.StageLossInput, send rolelease.SendRecord, copy rolelease.MailboxCopy, _ *leasetest.Bucket) {
			digest, err := rolelease.RecordDigest(send)
			if err != nil {
				t.Error(err)
			}
			in.Notices = []rolelease.SentNotice{{
				Reason: rolelease.NoticeLost, Original: &rolelease.StreamPosition{StreamID: send.Copy.StreamID, Sequence: send.Copy.Sequence},
				MailboxCopy: rolelease.MailboxCopy{
					StreamID: recStream, Sequence: place, MsgID: rolelease.NoticeMsgID(send.PublicationID, leaseNonce), StoredAt: copy.StoredAt.Add(time.Hour),
					Headers: native.Headers{{Name: native.HeaderPublicationDigest, Value: digest.String()}},
				},
			}}
		}
	}
	expect := func(loss stageLoss, name string, change func(in *rolelease.StageLossInput, send rolelease.SendRecord, copy rolelease.MailboxCopy, b *leasetest.Bucket), want outcome) error {
		got, err := lose(loss, change)
		return errors.Join(err, s2Expect(err != nil || got == want, "%s: the loss decides %+v, want %+v", name, got, want))
	}
	rows := []recRow[stageLoss]{
		{"a-notice-before-and-after-the-fence", func(loss stageLoss) error {
			return errors.Join(expect(loss, "a notice at 49", noticeAt(49), outcome{owed: true}), expect(loss, "a notice at 51", noticeAt(51), outcome{}))
		}},
		{"an-earlier-attempts-end-and-the-later-one-lost", func(loss stageLoss) error {
			return errors.Join(
				expect(loss, "the anchor's attempt ended at 14", lanes(anchorOccurrence(endedPlace(14))), outcome{owed: true}),
				expect(loss, "the anchor's attempt ended at 60", lanes(anchorOccurrence(endedPlace(60))), outcome{}),
				expect(loss, "the first attempt ended at 14 and the second at 60", lanes(anchorOccurrence(endedPlace(14)), laterAttempt(endedPlace(60))), outcome{}),
			)
		}},
		{"an-original-that-was-handed-over", func(loss stageLoss) error {
			return errors.Join(
				expect(loss, "handed over at 49", lanes(anchorOccurrence(deliveredPlace(49))), outcome{owed: true}),
				expect(loss, "handed over at 60", lanes(anchorOccurrence(deliveredPlace(60))), outcome{deleted: true}),
				expect(loss, "still waiting", lanes(anchorOccurrence(waits)), outcome{deleted: true}),
			)
		}},
		{"evidence-that-cannot-tell", func(loss stageLoss) error {
			var errs []error
			for name, change := range map[string]func(in *rolelease.StageLossInput, send rolelease.SendRecord, copy rolelease.MailboxCopy, b *leasetest.Bucket){
				"an unread history": func(in *rolelease.StageLossInput, _ rolelease.SendRecord, _ rolelease.MailboxCopy, _ *leasetest.Bucket) {
					in.History = rolelease.StreamHistory{}
				},
				"a message that no build reads": func(in *rolelease.StageLossInput, _ rolelease.SendRecord, _ rolelease.MailboxCopy, _ *leasetest.Bucket) {
					in.Unreadable = []rolelease.StreamPosition{{StreamID: recStream, Sequence: 33}}
				},
				"an unread delivery": lanes(anchorOccurrence(func(o *rolelease.ImportedOccurrence) { o.DeliveryRead = false })),
				"a notice of another stream": func(in *rolelease.StageLossInput, send rolelease.SendRecord, copy rolelease.MailboxCopy, b *leasetest.Bucket) {
					noticeAt(60)(in, send, copy, b)
					in.Notices[0].StreamID = histY
				},
			} {
				got, err := lose(loss, change)
				errs = append(errs, s2Expect(got.undecided && errors.Is(err, rolelease.ErrIncompleteEvidence), "%s: the loss decides %+v, %v; want nothing decided", name, got, err))
			}
			return errors.Join(errs...)
		}},
		{"a-copy-with-its-own-record", func(loss stageLoss) error {
			return expect(loss, "a copy that its own record tells", func(_ *rolelease.StageLossInput, _ rolelease.SendRecord, copy rolelease.MailboxCopy, b *leasetest.Bucket) {
				putCopyRecord(t, b, copy, rolelease.CopyPending)
			}, outcome{undecided: true})
		}},
	}
	with := func(change func(in *rolelease.StageLossInput)) stageLoss {
		return func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
			in.Lanes, in.Notices = cloneLanes(in.Lanes), slices.Clone(in.Notices)
			change(&in)
			return rolelease.DecideStageLoss(in)
		}
	}
	recRunRows(t, stageLoss(rolelease.DecideStageLoss), rows, []recFault[stageLoss]{
		{"count-a-notice-from-before-the-fence", "a-notice-before-and-after-the-fence", with(func(in *rolelease.StageLossInput) {
			for n := range in.Notices {
				in.Notices[n].Sequence += 1000
			}
		})},
		{"count-an-end-from-before-the-fence", "an-earlier-attempts-end-and-the-later-one-lost", with(func(in *rolelease.StageLossInput) {
			eachOccurrence(in.Lanes, func(o *rolelease.ImportedOccurrence) { o.EndSequence += 1000 })
		})},
		{"let-an-original-answer-that-was-handed-over", "an-original-that-was-handed-over", with(func(in *rolelease.StageLossInput) {
			eachOccurrence(in.Lanes, func(o *rolelease.ImportedOccurrence) { o.DeliverySequence = 0 })
		})},
		{"take-an-unread-delivery-for-a-waiting-one", "evidence-that-cannot-tell", with(func(in *rolelease.StageLossInput) {
			eachOccurrence(in.Lanes, func(o *rolelease.ImportedOccurrence) { o.DeliveryRead = true })
		})},
		{"tell-a-sender-beside-the-copys-own-record", "a-copy-with-its-own-record", with(func(in *rolelease.StageLossInput) { in.Keys = withoutCopyRecords(in.Keys) })},
	})
}

func TestADisposalPassesOverACopyWithItsOwnRecord(t *testing.T) {
	aborted := func() (*leasetest.Bucket, rolelease.MailboxCopy, rolelease.Entry) {
		b, _, _, entry, copy := stageWorld(t)
		if err := putQuiesced(b, recOtherMove); err != nil {
			t.Fatal(err)
		}
		return b, copy, entry
	}
	rows := []recRow[stageDisposal]{
		{"an-aborted-moves-copy", func(decide stageDisposal) error {
			var errs []error
			for _, state := range []rolelease.CopyState{rolelease.CopyPending, rolelease.CopyUnread, rolelease.CopyTold} {
				for name, change := range map[string]func(rolelease.MailboxCopy) rolelease.MailboxCopy{"readable": func(c rolelease.MailboxCopy) rolelease.MailboxCopy { return c }, "unreadable": garbled} {
					b, copy, _ := aborted()
					putCopyRecord(t, b, copy, state)
					got, err := decide(stageReadLease(t, b), recOtherMove, stageReads(t, b, change(copy)))
					errs = append(errs, s2Expect(err == nil && got.Write == nil && len(got.Copies) == 0, "over a %s copy whose record says %s the disposal decides %+v, %v; want the copy and its keys left", name, state, got, err))
				}
			}
			return errors.Join(errs...)
		}},
		{"another-moves-debt", func(decide stageDisposal) error {
			b, copy, entry := aborted()
			send := stageRecord(t, b, entry.Key)
			send.StageDebt = true
			b.Put(entry.Key, encodeSend(t, entry.Key, send))
			got, err := decide(stageReadLease(t, b), recOtherMove, stageReads(t, b, copy))
			return s2Expect(err == nil && got.Write == nil && len(got.Copies) == 0, "before the loss of a debt is decided the disposal decides %+v, %v; want its copy and keys left", got, err)
		}},
		{"an-own-stage-that-ended-before-the-fence", func(decide stageDisposal) error {
			var errs []error
			for place, want := range map[uint64]bool{14: false, 60: true} {
				b, mailbox, _, _, _ := stageWorld(t)
				read := stageReads(t, b, mailbox.Stored()...)
				read.Lanes = onLanes(anchorOccurrence(endedPlace(place)))
				got, err := decide(stageReadLease(t, b), recActivation, read)
				errs = append(errs, s2Expect(err == nil && (got.Write != nil) == want, "the original ended at %d: the disposal decides %+v, %v; want the stage given up: %t", place, got, err, want))
			}
			b, mailbox, _, _, _ := stageWorld(t)
			read := stageReads(t, b, mailbox.Stored()...)
			read.Lanes, read.History = onLanes(anchorOccurrence(endedPlace(60))), rolelease.StreamHistory{}
			got, err := decide(stageReadLease(t, b), recActivation, read)
			return errors.Join(append(errs, s2Expect(errors.Is(err, rolelease.ErrIncompleteEvidence) && got.Write == nil, "with no history of the stream the disposal decides %+v, %v", got, err))...)
		}},
	}
	with := func(change func(read *rolelease.ImportStageRead)) stageDisposal {
		return func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead) (rolelease.StageDisposal, error) {
			read.Lanes = cloneLanes(read.Lanes)
			change(&read)
			return rolelease.DecideDisposal(lease, activation, read)
		}
	}
	recRunRows(t, stageDisposal(rolelease.DecideDisposal), rows, []recFault[stageDisposal]{
		{"name-a-recorded-copy-for-deletion", "an-aborted-moves-copy", with(func(read *rolelease.ImportStageRead) { read.Listing = withoutCopyRecords(read.Listing) })},
		{"give-up-a-debts-copy-before-its-deadline", "another-moves-debt", with(func(read *rolelease.ImportStageRead) {
			read.Listing.Entries = slices.Clone(read.Listing.Entries)
			for n, e := range read.Listing.Entries {
				if record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && record.Send != nil {
					record.Send.StageDebt = false
					read.Listing.Entries[n].Value = encodeSend(t, e.Key, *record.Send)
				}
			}
		})},
		{"count-an-end-from-before-the-fence", "an-own-stage-that-ended-before-the-fence", with(func(read *rolelease.ImportStageRead) {
			eachOccurrence(read.Lanes, func(o *rolelease.ImportedOccurrence) { o.EndSequence += 1000 })
		})},
	})
}

func TestAnImportNamesItsFenceAndTakesNoRecordedCopy(t *testing.T) {
	recoverys := rolelease.StreamPosition{StreamID: recStream, Sequence: 77}
	plan := func(decide importPlan, b *leasetest.Bucket, lease rolelease.RoleRecord, copies ...rolelease.MailboxCopy) (rolelease.PlannedImport, error) {
		plans, err := decide(rolelease.ImportPlanInput{
			Generation: 3, ActivationID: recActivation, Lease: lease, Restored: lease.Authority() != nil, Fence: recoverys,
			Candidates: []rolelease.ImportCandidate{stageCandidate(recAt(0))}, Records: stageReads(t, b).Listing, Copies: copies,
		})
		if err != nil || len(plans) != 1 {
			return rolelease.PlannedImport{}, fmt.Errorf("the original is planned as %+v, %v", plans, err)
		}
		return plans[0], nil
	}
	rows := []recRow[importPlan]{
		{"the-fence-of-the-activation", func(decide importPlan) error {
			var errs []error
			for name, c := range map[string]struct {
				active bool
				want   rolelease.StreamPosition
			}{"a move": {false, drainEvidence().FenceAck}, "a recovery": {true, recoverys}} {
				b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
				planned, err := plan(decide, b, stageLease(t, b, c.active))
				if err != nil {
					return err
				}
				copy, err := planned.Copy(recOtherStream)
				if err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
				_, wrapper, err := rolelease.DecodeStoredRoleCopy(copy.Body)
				errs = append(errs, err, s2Expect(err != nil || wrapper.Anchor.Fence == c.want, "the copy of %s names the fence %+v, want %+v", name, wrapper.Anchor, c.want))
			}
			return errors.Join(errs...)
		}},
		{"a-copy-with-its-own-record", func(decide importPlan) error {
			var errs []error
			for name, change := range map[string]func(rolelease.MailboxCopy) rolelease.MailboxCopy{"readable": func(c rolelease.MailboxCopy) rolelease.MailboxCopy { return c }, "unreadable": garbled} {
				b, _, _, _, copy := stageWorld(t)
				dropStage(t, b)
				putCopyRecord(t, b, copy, rolelease.CopyTold)
				planned, err := plan(decide, b, stageReadLease(t, b), change(copy))
				errs = append(errs, err, s2Expect(err != nil || planned.Target == nil && !planned.Join, "the original beside a %s copy with a record is planned over %+v, joined %t; want a copy of its own", name, planned.Target, planned.Join))
			}
			return errors.Join(errs...)
		}},
	}
	recRunRows(t, importPlan(rolelease.PlanImports), rows, []recFault[importPlan]{
		{"take-the-callers-fence-for-a-moves", "the-fence-of-the-activation", func(in rolelease.ImportPlanInput) ([]rolelease.PlannedImport, error) {
			plans, err := rolelease.PlanImports(in)
			for n := range plans {
				plans[n].Fence = in.Fence
			}
			return plans, err
		}},
		{"bind-a-recorded-copy", "a-copy-with-its-own-record", func(in rolelease.ImportPlanInput) ([]rolelease.PlannedImport, error) {
			in.Records = withoutCopyRecords(in.Records)
			return rolelease.PlanImports(in)
		}},
	})

	recBubble(t, "a-stage-keeps-the-stored-copys-fence", func(t *testing.T) {
		b, mailbox, d, entry, copy := stageWorld(t)
		if got := stageRecord(t, b, entry.Key).Anchor.Fence; got != stagePlace {
			t.Fatalf("the staged record names the fence %+v, want the stored copy's %+v", got, stagePlace)
		}
		dropStage(t, b)
		putCopyRecord(t, b, copy, rolelease.CopyTold)
		in := rolelease.ImportBatchInput{Lease: stageReadLease(t, b), ActivationID: recActivation, Key: entry.Key, Record: importBase(), Reads: stageReads(t, b, mailbox.Stored()...)}
		if batch, err := d.Batch(in); !errors.Is(err, rolelease.ErrCopyUnverified) {
			t.Fatalf("a stage over a copy with a record of its own writes %+v, %v", batch, err)
		}
	})
}
