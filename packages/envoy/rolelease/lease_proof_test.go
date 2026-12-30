package rolelease_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type leaseProver func(in rolelease.LeaseProofInput) (rolelease.LeaseProof, error)

func suspendsRead(records ...rolelease.SuspendRecord) (rolelease.SuspendRecords, error) {
	b := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
	b.Skip(1)
	for _, record := range records {
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindSuspended, Session: record.Session})
		if err != nil {
			return rolelease.SuspendRecords{}, err
		}
		value, err := rolelease.EncodeSuspendRecord(key, record)
		if err != nil {
			return rolelease.SuspendRecords{}, err
		}
		b.Put(key, value)
	}
	listing, err := b.List(context.Background(), rolelease.SuspendRecordFilter)
	if err != nil {
		return rolelease.SuspendRecords{}, err
	}
	return rolelease.ReadSuspendRecords(listing)
}

func (w *rcWorld) proofInput(ctx context.Context) (rolelease.LeaseProofInput, error) {
	fence, err := w.fenceLog(ctx)
	if err != nil {
		return rolelease.LeaseProofInput{}, err
	}
	info, err := w.mailbox.Info(ctx)
	if err != nil {
		return rolelease.LeaseProofInput{}, err
	}
	keys, err := w.leases.List(ctx, rolelease.RoleFilters(w.gen, recRole)...)
	if err != nil {
		return rolelease.LeaseProofInput{}, err
	}
	records, err := rolelease.ReadCopyRecords(w.gen, recRole, keys)
	if err != nil {
		return rolelease.LeaseProofInput{}, err
	}
	lanes, err := w.scanOld(ctx)
	if err != nil {
		return rolelease.LeaseProofInput{}, err
	}
	suspended, err := suspendsRead()
	return rolelease.LeaseProofInput{
		Generation: w.gen, Role: recRole, Lease: rolelease.LeaseRead{Key: w.key, Absent: true}, Fence: fence,
		Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, CopiesRead: true, Copies: w.roleCopies(), Records: records,
		Lanes: lanes, Suspended: rolelease.SuspendEvidence{Records: suspended}, Now: time.Now(),
	}, err
}

func (w *rcWorld) badCopy(ctx context.Context, project string) (rolelease.MailboxCopy, error) {
	w.n++
	return nlPublish(ctx, w.mailbox, rolelease.Publish{Subject: s2Subject(project), MsgID: "bad-" + s3Hex(w.n), PublicationID: "pub-bad", Body: []byte(`{"envelope":{}}`)})
}

func (w *rcWorld) misplacedCopy(ctx context.Context) (rolelease.MailboxCopy, error) {
	body, err := rolelease.EncodeStoredRoleCopy([]byte(rcEnvelope), rolelease.StoredRoleWrapper{
		PublicationID: "pub-other", Role: "INFRA.other", Project: recProject, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
		Caller: s3Caller(), Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
	})
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return nlPublish(ctx, w.mailbox, rolelease.Publish{Subject: s2Subject(recProject), MsgID: "role-copy:" + keyHash64, PublicationID: "pub-other", Body: body})
}

func (w *rcWorld) putCopyRecord(c rolelease.MailboxCopy, state rolelease.CopyState) error {
	record := rolelease.CopyRecord{State: state, StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt.UTC(), Nonce: s3Hex(0xc0)}
	if state == rolelease.CopyTold {
		record.EndedBy = &rolelease.DebtEnd{Stream: rolelease.NotificationStream, StreamID: rcOldStream, Sequence: 7}
	}
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindCopyRecord, Generation: w.gen, Role: recRole, Sequence: c.Sequence})
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeCopyRecord(key, record)
	if err == nil {
		w.leases.Put(key, value)
	}
	return err
}

func (w *rcWorld) keepAnchor(anchor rolelease.ImportAnchor, change func(o *rolelease.ImportedOccurrence)) func(in *rolelease.LeaseProofInput) {
	return func(in *rolelease.LeaseProofInput) {
		o := rolelease.ImportedOccurrence{ImportOccurrence: rolelease.ImportOccurrence{
			Kind: rolelease.OccurrenceOriginal, Subject: rcKeptLane, StreamID: anchor.StreamID, Sequence: anchor.Sequence, StoredAt: anchor.StoredAt, Identities: []string{"key-kept"},
		}, EndRead: true}
		change(&o)
		in.Lanes.Candidates = []rolelease.ImportCandidate{{Evidence: rolelease.ImportEvidence{Role: recRole, EventID: "kept", Occurrences: []rolelease.ImportedOccurrence{o}}}}
	}
}

type proofPlant func(ctx context.Context, w *rcWorld) (func(in *rolelease.LeaseProofInput), error)

func proofRow(name string, want rolelease.LeaseProof, plant proofPlant) recRow[leaseProver] {
	return recRow[leaseProver]{name, func(prove leaseProver) error {
		return rcRun(rcReal(), s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			change, err := plant(ctx, w)
			if err != nil {
				return err
			}
			in, err := w.proofInput(ctx)
			if err != nil {
				return err
			}
			if change != nil {
				change(&in)
			}
			got, err := prove(in)
			return errors.Join(err, s2Expect(got == want, "the stores prove %q, want %q", got, want))
		})
	}}
}

func TestOneFunctionProvesThatARoleHadALease(t *testing.T) {
	type in = rolelease.LeaseProofInput
	alone := func(change func(in *in)) proofPlant {
		return func(context.Context, *rcWorld) (func(*in), error) { return change, nil }
	}
	posted := func(after time.Duration, change func(w *rcWorld, m s2Msg, in *in)) proofPlant {
		return func(ctx context.Context, w *rcWorld) (func(*in), error) {
			m, err := w.post(ctx, recProject)
			synctest.Sleep(after)
			return func(in *in) {
				if change != nil {
					change(w, m, in)
				}
			}, err
		}
	}
	recorded := func(state rolelease.CopyState) proofPlant {
		return func(ctx context.Context, w *rcWorld) (func(*in), error) {
			m, err := w.post(ctx, recProject)
			return nil, errors.Join(err, w.putCopyRecord(m.copy, state))
		}
	}
	imported := func(after time.Duration, change func(w *rcWorld, anchor rolelease.ImportAnchor) func(in *in)) proofPlant {
		return func(ctx context.Context, w *rcWorld) (func(*in), error) {
			w.lossless = time.Now().Add(-100 * time.Hour)
			_, anchor, err := w.postImported(ctx, recProject, rcKeptLane, recSender)
			synctest.Sleep(after)
			if change == nil {
				return nil, err
			}
			return change(w, anchor), err
		}
	}
	lanes := func(change func(anchor rolelease.ImportAnchor, l *rolelease.RecoveryLanes)) func(*rcWorld, rolelease.ImportAnchor) func(*in) {
		return func(_ *rcWorld, anchor rolelease.ImportAnchor) func(*in) {
			return func(in *in) { change(anchor, &in.Lanes) }
		}
	}
	bad := func(age time.Duration, change func(in *in)) proofPlant {
		return func(ctx context.Context, w *rcWorld) (func(*in), error) {
			_, err := w.badCopy(ctx, recProject)
			synctest.Sleep(age)
			return change, err
		}
	}
	fenced := func(turns ...rolelease.RoleTurn) proofPlant {
		return func(ctx context.Context, w *rcWorld) (func(*in), error) {
			var errs []error
			for _, turn := range turns {
				_, err := w.frame(ctx, turn)
				errs = append(errs, err)
			}
			return nil, errors.Join(errs...)
		}
	}
	suspended := func(record rolelease.SuspendRecord) proofPlant {
		return func(context.Context, *rcWorld) (func(*in), error) {
			records, err := suspendsRead(record)
			return func(in *in) { in.Suspended.Records = records }, err
		}
	}
	names := suspendForm(4, suspendedRole(recSession, recRole, 3))
	others := suspendForm(4, suspendedRole(recSession, "INFRA.planner", 3))
	unread := func(change func(in *in)) proofPlant {
		return func(ctx context.Context, w *rcWorld) (func(*in), error) {
			_, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: recActivation})
			return change, err
		}
	}
	fence := rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: recActivation}
	rows := []recRow[leaseProver]{
		proofRow("nothing-stored", rolelease.LeaseUnproved, alone(nil)),
		proofRow("active-lease", rolelease.LeaseProved, func(_ context.Context, w *rcWorld) (func(*in), error) {
			return func(in *in) {
				*in = rolelease.LeaseProofInput{Generation: in.Generation, Role: in.Role, Lease: w.read(), Now: in.Now}
			}, nil
		}),
		proofRow("bare-undecided-mark", rolelease.LeaseUnproved, func(_ context.Context, w *rcWorld) (func(*in), error) {
			w.put(rolelease.Lease{Generation: w.gen, Role: recRole, Undecided: &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 4}})
			return func(in *in) { in.Lease = w.read() }, nil
		}),
		proofRow("commit-mark-of-a-move", rolelease.LeaseProved, fenced(fence, rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: recActivation})),
		proofRow("commit-mark-of-a-recovery-under-a-later-fence", rolelease.LeaseProved, fenced(rolelease.RoleTurn{Kind: rolelease.TurnCommit, Generation: 2}, fence)),
		proofRow("fence-and-unknown-mark", rolelease.LeaseUnproved, fenced(fence, rolelease.RoleTurn{Kind: rolelease.TurnUnknown, Generation: 3})),
		proofRow("live-canonical-copy", rolelease.LeaseProved, posted(rolelease.ExpiryWindow-time.Second, nil)),
		proofRow("canonical-copy-at-its-deadline", rolelease.LeaseUnproved, posted(rolelease.ExpiryWindow, nil)),
		proofRow("expired-marker", rolelease.LeaseUnproved, func(ctx context.Context, w *rcWorld) (func(*in), error) {
			_, _, err := toldExpiry(ctx, w)
			return nil, err
		}),
		proofRow("copy-with-a-told-record", rolelease.LeaseUnproved, recorded(rolelease.CopyTold)),
		proofRow("copy-with-a-pending-record", rolelease.LeaseUnproved, recorded(rolelease.CopyPending)),
		proofRow("imported-copy-whose-original-is-gone", rolelease.LeaseProved, imported(time.Hour, nil)),
		proofRow("imported-copy-whose-original-waits", rolelease.LeaseUnproved, imported(time.Hour, func(w *rcWorld, anchor rolelease.ImportAnchor) func(*in) {
			return w.keepAnchor(anchor, func(*rolelease.ImportedOccurrence) {})
		})),
		proofRow("imported-copy-whose-original-ended", rolelease.LeaseUnproved, imported(time.Hour, func(w *rcWorld, anchor rolelease.ImportAnchor) func(*in) {
			return w.keepAnchor(anchor, func(o *rolelease.ImportedOccurrence) { o.Left, o.EndSequence = rolelease.ImportEnded, 9 })
		})),
		proofRow("look-after-the-originals-deadline", rolelease.LeaseUnproved, imported(rolelease.ExpiryWindow-time.Hour, nil)),
		proofRow("notifications-lost-since-the-original", rolelease.LeaseUnproved, imported(time.Hour, lanes(func(anchor rolelease.ImportAnchor, l *rolelease.RecoveryLanes) {
			l.LostNothingSince = anchor.StoredAt.Add(time.Nanosecond)
		}))),
		proofRow("no-proof-of-the-notifications", rolelease.LeaseUnproved, imported(time.Hour, lanes(func(_ rolelease.ImportAnchor, l *rolelease.RecoveryLanes) { l.LostNothingSince = time.Time{} }))),
		proofRow("look-cut-off", rolelease.LeaseProofUnknown, imported(time.Hour, lanes(func(_ rolelease.ImportAnchor, l *rolelease.RecoveryLanes) { l.Scan.Complete = false }))),
		proofRow("look-that-met-an-unreadable-message", rolelease.LeaseUndecidable, imported(time.Hour, lanes(func(_ rolelease.ImportAnchor, l *rolelease.RecoveryLanes) {
			l.Unreadable = []rolelease.StreamPosition{{StreamID: rcOldStream, Sequence: 6}}
		}))),
		proofRow("look-that-nothing-needs", rolelease.LeaseUnproved, alone(func(in *in) {
			in.Lanes = rolelease.RecoveryLanes{Unreadable: []rolelease.StreamPosition{{StreamID: rcOldStream, Sequence: 6}}}
		})),
		proofRow("young-unreadable-copy", rolelease.LeaseUndecidable, bad(rolelease.ExpiryWindow-time.Second, nil)),
		proofRow("unreadable-copy-at-72-hours", rolelease.LeaseUnproved, bad(rolelease.ExpiryWindow, nil)),
		proofRow("copy-of-another-role", rolelease.LeaseUndecidable, func(ctx context.Context, w *rcWorld) (func(*in), error) {
			_, err := w.misplacedCopy(ctx)
			return nil, err
		}),
		proofRow("unreadable-copy-beside-a-live-one", rolelease.LeaseProved, func(ctx context.Context, w *rcWorld) (func(*in), error) {
			_, bad := w.badCopy(ctx, recProject)
			_, err := w.post(ctx, recProject)
			return nil, errors.Join(bad, err)
		}),
		proofRow("unreadable-copy-beside-an-incomplete-read", rolelease.LeaseProofUnknown, bad(0, func(in *in) { in.Suspended = rolelease.SuspendEvidence{} })),
		proofRow("complete-suspend-record", rolelease.LeaseProved, suspended(suspendRecord(rolelease.SuspendComplete, names, nil))),
		proofRow("suspend-record-of-another-role", rolelease.LeaseUnproved, suspended(suspendRecord(rolelease.SuspendComplete, others, nil))),
		proofRow("remade-suspend-record", rolelease.LeaseProved, suspended(suspendRecord(rolelease.SuspendIncomplete, others, &names))),
		proofRow("suspend-record-that-was-never-complete", rolelease.LeaseUnproved, suspended(suspendRecord(rolelease.SuspendIncomplete, names, nil))),
		proofRow("lost-suspend-record", rolelease.LeaseProved, suspended(suspendRecord(rolelease.SuspendLost, names, nil))),
		proofRow("held-command-reads-no-suspend-record", rolelease.LeaseUnproved, alone(func(in *in) { in.Suspended = rolelease.SuspendEvidence{NotRead: true} })),
		proofRow("suspend-records-unread", rolelease.LeaseProofUnknown, alone(func(in *in) { in.Suspended = rolelease.SuspendEvidence{} })),
		proofRow("fence-unread", rolelease.LeaseProofUnknown, unread(func(in *in) { in.Fence.Read = false })),
		proofRow("copies-cut-off", rolelease.LeaseProofUnknown, posted(0, func(_ *rcWorld, _ s2Msg, in *in) { in.CopiesRead, in.Copies = false, nil })),
		proofRow("copy-records-unread", rolelease.LeaseProofUnknown, posted(0, func(_ *rcWorld, _ s2Msg, in *in) { in.Records = rolelease.CopyRecords{} })),
		proofRow("lease-absence-unconfirmed", rolelease.LeaseProofUnknown, alone(func(in *in) { in.Lease.Absent = false })),
		proofRow("commit-mark-beside-unread-copies", rolelease.LeaseProved, unread(func(in *in) { in.CopiesRead, in.Copies = false, nil })),
	}
	real := leaseProver(rolelease.ProveLease)
	changing := func(change func(in *in)) leaseProver {
		return func(in rolelease.LeaseProofInput) (rolelease.LeaseProof, error) {
			in.Copies, in.Fence.Messages = slices.Clone(in.Copies), slices.Clone(in.Fence.Messages)
			change(&in)
			return real(in)
		}
	}
	answering := func(from, to rolelease.LeaseProof) leaseProver {
		return func(in rolelease.LeaseProofInput) (rolelease.LeaseProof, error) {
			got, err := real(in)
			if got == from {
				got = to
			}
			return got, err
		}
	}
	readable := changing(func(in *in) {
		in.Copies = slices.DeleteFunc(in.Copies, func(c rolelease.MailboxCopy) bool {
			_, _, err := rolelease.DecodeStoredRoleCopy(c.Body)
			return err != nil && !s2IsMarker(c)
		})
	})
	noRecords := changing(func(in *in) {
		for n := range in.Copies {
			in.Copies[n].StoredAt = in.Copies[n].StoredAt.Add(time.Nanosecond)
		}
	})
	recRunRows(t, real, rows, []recFault[leaseProver]{
		{"take-an-undecided-mark-for-a-lease", "bare-undecided-mark", changing(func(in *in) {
			if held, err := in.Lease.Record(); err == nil && held.State == rolelease.RecordUndecided {
				in.Fence.Messages = append(in.Fence.Messages, rolelease.StoredTurn{RoleTurn: rolelease.RoleTurn{Kind: rolelease.TurnCommit, Generation: 1}, Sequence: 1 << 20})
			}
		})},
		{"take-a-mark-only-where-it-is-last", "commit-mark-of-a-recovery-under-a-later-fence", changing(func(in *in) { in.Fence.Messages = in.Fence.Messages[len(in.Fence.Messages)-1:] })},
		{"take-an-unknown-mark-as-proof", "fence-and-unknown-mark", changing(func(in *in) {
			for n := range in.Fence.Messages {
				if in.Fence.Messages[n].Kind == rolelease.TurnUnknown {
					in.Fence.Messages[n].Kind = rolelease.TurnCommit
				}
			}
		})},
		{"take-a-copy-past-its-deadline-as-proof", "canonical-copy-at-its-deadline", changing(func(in *in) { in.Now = in.Now.Add(-time.Second) })},
		{"take-an-expired-marker-as-proof", "expired-marker", func(in rolelease.LeaseProofInput) (rolelease.LeaseProof, error) {
			if slices.ContainsFunc(in.Copies, func(c rolelease.MailboxCopy) bool { return s2Header(c, native.HeaderGapKind) == native.GapKindExpired }) {
				return rolelease.LeaseProved, nil
			}
			return real(in)
		}},
		{"take-a-copy-with-its-own-record-as-proof", "copy-with-a-told-record", noRecords},
		{"take-a-copy-with-its-own-record-as-proof", "copy-with-a-pending-record", noRecords},
		{"take-a-staged-copy-as-proof", "imported-copy-whose-original-waits", changing(func(in *in) { in.Lanes.Candidates = nil })},
		{"take-an-ended-original-for-a-missing-one", "imported-copy-whose-original-ended", changing(func(in *in) { in.Lanes.Candidates = nil })},
		{"take-an-absence-past-the-deadline-as-proof", "look-after-the-originals-deadline", changing(func(in *in) {
			in.Lanes.Scan.CapturedAt, in.Now = in.Lanes.Scan.CapturedAt.Add(-time.Hour), in.Now.Add(-time.Hour)
		})},
		{"take-an-absence-after-a-loss-as-proof", "notifications-lost-since-the-original", changing(func(in *in) { in.Lanes.LostNothingSince = in.Lanes.LostNothingSince.Add(-time.Hour) })},
		{"take-an-absence-after-a-loss-as-proof", "no-proof-of-the-notifications", changing(func(in *in) { in.Lanes.LostNothingSince = in.Now.Add(-100 * time.Hour) })},
		{"take-a-cut-off-look-for-a-whole-one", "look-cut-off", changing(func(in *in) { in.Lanes.Scan.Complete = true })},
		{"skip-an-unreadable-old-message", "look-that-met-an-unreadable-message", changing(func(in *in) { in.Lanes.Unreadable = nil })},
		{"skip-an-unreadable-copy", "young-unreadable-copy", readable},
		{"skip-an-unreadable-copy", "copy-of-another-role", answering(rolelease.LeaseUndecidable, rolelease.LeaseUnproved)},
		{"hold-a-role-for-a-copy-past-72-hours", "unreadable-copy-at-72-hours", changing(func(in *in) { in.Now = in.Now.Add(-time.Second) })},
		{"let-a-bad-copy-hide-the-proof", "unreadable-copy-beside-a-live-one", answering(rolelease.LeaseProved, rolelease.LeaseUndecidable)},
		{"decide-over-an-incomplete-read", "unreadable-copy-beside-an-incomplete-read", changing(func(in *in) { in.Suspended.NotRead = true })},
		{"leave-the-suspend-records-out", "complete-suspend-record", changing(func(in *in) { in.Suspended.NotRead = true })},
		{"leave-the-last-complete-form-out", "remade-suspend-record", changing(func(in *in) { in.Suspended.NotRead = true })},
		{"take-unread-suspend-records-for-none", "suspend-records-unread", changing(func(in *in) { in.Suspended.NotRead = true })},
		{"take-an-unread-fence-for-an-empty-one", "fence-unread", changing(func(in *in) { in.Fence.Read, in.Fence.Messages = true, nil })},
		{"take-a-cut-off-list-for-a-whole-one", "copies-cut-off", changing(func(in *in) { in.CopiesRead = true })},
		{"take-an-unconfirmed-absence", "lease-absence-unconfirmed", changing(func(in *in) { in.Lease.Absent = true })},
	})

	if _, err := rolelease.ProveLease(rolelease.LeaseProofInput{Generation: s3Gen, Role: recRole, Lease: rolelease.LeaseRead{Key: "lease.3.INFRA.other", Absent: true}, Now: recNow}); !errors.Is(err, rolelease.ErrInvalidRequest) {
		t.Errorf("the lease read of another role is judged with %v, want ErrInvalidRequest", err)
	}
}

func toldExpiry(ctx context.Context, w *rcWorld) (s2Msg, leasetest.MailboxCut, error) {
	m, err := w.post(ctx, recProject)
	if err != nil {
		return m, leasetest.MailboxCut{}, err
	}
	before := w.mailbox.Cut()
	synctest.Sleep(rolelease.ExpiryWindow)
	if _, err := w.expire(ctx, recProject); err != nil {
		return m, before, err
	}
	return m, before, s2Expired(w.s2World, m, 0, "")
}
