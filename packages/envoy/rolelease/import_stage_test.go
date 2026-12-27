package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

// stagePlace is the fence of the activation that stages the fixtures' imports, on the stream of their
// occurrences: an end at 14 lies before it, and one at 100 or 200 after it.
var stagePlace = rolelease.StreamPosition{StreamID: recStream, Sequence: 50}

// StageImport stores a canonical import copy, verifies its leader readback, and stages its keys.
func StageImport(ctx context.Context, b *leasetest.Bucket, mailbox *leasetest.Mailbox, lease rolelease.RoleRecord, activation string, candidate rolelease.ImportCandidate) (rolelease.ImportDecision, rolelease.Entry, rolelease.MailboxCopy, error) {
	return stageImportNoting(ctx, b, mailbox, lease, activation, candidate, lifeAsIs)
}

func stageImportNoting(ctx context.Context, b *leasetest.Bucket, mailbox *leasetest.Mailbox, lease rolelease.RoleRecord, activation string, candidate rolelease.ImportCandidate, note func(*rolelease.Batch) *rolelease.Batch) (rolelease.ImportDecision, rolelease.Entry, rolelease.MailboxCopy, error) {
	return stageImportUnder(ctx, b, mailbox, lease, activation, activation, candidate, note)
}

func stageImportUnder(ctx context.Context, b *leasetest.Bucket, mailbox *leasetest.Mailbox, lease rolelease.RoleRecord, activation, copyActivation string, candidate rolelease.ImportCandidate, note func(*rolelease.Batch) *rolelease.Batch) (rolelease.ImportDecision, rolelease.Entry, rolelease.MailboxCopy, error) {
	info, err := rolelease.ParseKey(lease.Key)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	candidate.Send.PublicationID = candidate.SenderKey
	fence := stagePlace
	if a := lease.Lease.Activating; a != nil && a.Quiesced != nil && a.Quiesced.FenceAck.StreamID == candidate.Evidence.Occurrences[0].StreamID {
		fence = a.Quiesced.FenceAck
	}
	plan := rolelease.PlannedImport{Candidate: candidate, ActivationID: copyActivation, Fence: fence, PublicationID: candidate.SenderKey}
	stream, err := mailbox.Info(ctx)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	publish, err := plan.Copy(stream.StreamID)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	for _, copy := range mailbox.Stored() {
		if copy.Subject == publish.Subject {
			plan.Predecessor = max(plan.Predecessor, copy.Sequence)
		}
	}
	publish, err = plan.Copy(stream.StreamID)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	published, err := mailbox.Publish(ctx, publish)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	copy, err := mailbox.Get(ctx, published.Sequence)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	verify := candidate.Send
	verify.OriginSubject, verify.Anchor = "", &rolelease.ImportAnchor{}
	for _, header := range copy.Headers {
		if header.Name == native.HeaderOriginSubject {
			verify.OriginSubject = header.Value
		}
	}
	target, err := rolelease.VerifyRoleCopy(verify, published, copy)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	d, err := rolelease.DecideImport(info.Generation, candidate.Evidence, target)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	listing, err := b.List(ctx)
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	key := rolelease.AdmissionKey(info.Generation, rolelease.ImportedKeyHash(candidate.SenderKey))
	read := rolelease.ImportStageRead{Read: true, Listing: listing, Mailbox: rolelease.StreamPosition{StreamID: stream.StreamID, Sequence: max(stream.LastSequence, copy.Sequence)}, Copies: mailbox.Stored()}
	batch, err := d.Batch(rolelease.ImportBatchInput{Lease: lease, ActivationID: activation, Key: key, Record: candidate.Send, Reads: read})
	if err != nil {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
	}
	if len(batch.Ops) != 0 {
		if _, err := b.Apply(ctx, *note(&batch)); err != nil {
			return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, err
		}
	}
	entry, ok := b.Peek(key)
	if !ok || entry.Deleted {
		return rolelease.ImportDecision{}, rolelease.Entry{}, rolelease.MailboxCopy{}, fmt.Errorf("no staged admission at %s", key)
	}
	return d, entry, copy, nil
}

func stageLease(t testing.TB, b *leasetest.Bucket, active bool) rolelease.RoleRecord {
	t.Helper()
	l := rolelease.Lease{Generation: 3, Role: recRole}
	if active {
		l.Active = vacantActive(3)
		l.Active.PendingImport = stageDescriptor()
	} else {
		l.Activating = quiesced(recActivation, rolelease.MoverFirstUse, recAt(time.Minute), drainEvidence())
		putClosedHead(b, 3, recRole, recActivation)
	}
	key, err := l.Key()
	if err != nil {
		t.Fatal(err)
	}
	value, err := rolelease.EncodeLease(l)
	if err != nil {
		t.Fatal(err)
	}
	b.Put(key, value)
	return stageReadLease(t, b)
}

func stageDescriptor() *rolelease.ImportDescriptor {
	return &rolelease.ImportDescriptor{ActivationID: recActivation, Boundary: rolelease.StreamPosition{StreamID: recStream, Sequence: 120}, LegacyBase: rolelease.LegacyBase{Revision: 812}, ScanID: recWakeID}
}

func stageReadLease(t testing.TB, b *leasetest.Bucket) rolelease.RoleRecord {
	t.Helper()
	r, err := rolelease.ReadRoleRecord(context.Background(), b, 3, recRole)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func stageReads(t testing.TB, b *leasetest.Bucket, copies ...rolelease.MailboxCopy) rolelease.ImportStageRead {
	t.Helper()
	listing, err := b.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rolelease.ImportStageRead{
		Read: true, LanesRead: true, History: rolelease.StreamHistory{StreamID: recStream}, Listing: listing,
		Mailbox: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: rolelease.MaxCounter}, Copies: copies,
	}
}

func stageFence(activation string) rolelease.FenceLog {
	return rolelease.FenceLog{Read: true, Role: recRole, Subject: classFenceSubject, StreamID: recStream, Messages: []rolelease.StoredTurn{{RoleTurn: rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: activation}, Sequence: 121, StoredAt: recAt(0)}}}
}

func stageCandidate(at time.Time) rolelease.ImportCandidate {
	return rolelease.ImportCandidate{Evidence: importEvidence(at), SenderKey: importBase().PublicationID, Send: importBase()}
}

func stageWorld(t *testing.T) (*leasetest.Bucket, *leasetest.Mailbox, rolelease.ImportDecision, rolelease.Entry, rolelease.MailboxCopy) {
	t.Helper()
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	lease := stageLease(t, b, false)
	mailbox := leasetest.NewMailbox("mailboxes", recOtherStream, nil)
	mailbox.NextStoredAt(recAt(2 * time.Hour))
	d, entry, copy, err := StageImport(context.Background(), b, mailbox, lease, recActivation, stageCandidate(recAt(0)))
	if err != nil {
		t.Fatal(err)
	}
	return b, mailbox, d, entry, copy
}

func stageRecord(t testing.TB, b *leasetest.Bucket, key string) rolelease.SendRecord {
	t.Helper()
	entry, _ := b.Peek(key)
	r, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
	if err != nil || r.Send == nil {
		t.Fatalf("record %s: %+v, %v", key, r, err)
	}
	return *r.Send
}

func stageCommit(t testing.TB, b *leasetest.Bucket, mailbox *leasetest.Mailbox) rolelease.RoleRecord {
	t.Helper()
	request := rolelease.CommitRequest{
		Lease: stageReadLease(t, b), ActivationID: recActivation, Mover: rolelease.MoverFirstUse,
		At: recAt(0), ScanID: recWakeID, Scan: scanOver(drainEvidence()), Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase}, Stages: stageReads(t, b, mailbox.Stored()...),
		Drain: drainRead(b, 3, recRole, recActivation, nil),
	}
	committed, err := rolelease.DecideCommit(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Apply(context.Background(), committed.Batch); err != nil {
		t.Fatal(err)
	}
	return stageReadLease(t, b)
}

func TestImportEligibilityPreservesEndedAnchor(t *testing.T) {
	real := importDecide(rolelease.DecideImport)
	dropEnded := importDecide(func(g uint64, e rolelease.ImportEvidence, target rolelease.StoredCopy) (rolelease.ImportDecision, error) {
		var kept []rolelease.ImportedOccurrence
		for _, o := range e.Occurrences {
			if o.Left == "" {
				kept = append(kept, o)
			}
		}
		e.Occurrences = kept
		return rolelease.DecideImport(g, e, target)
	})
	rows := []recRow[importDecide]{{"ended-anchor-live-later-attempt", func(decide importDecide) error {
		e := importEvidence(recAt(0))
		e.Occurrences[0].Left, e.Occurrences[0].EndSequence = rolelease.ImportEnded, 14
		d, err := decide(3, e, importTarget(recAt(0)))
		if err != nil {
			return err
		}
		return s2Expect(d.Anchor.Sequence == 10 && d.Group.Deadline.Equal(recAt(72*time.Hour)), "ended anchor was replaced: %+v", d.Anchor)
	}}, {"all-ended-and-incomplete-notice", func(decide importDecide) error {
		e := importEvidence(recAt(0))
		e.Occurrences = e.Occurrences[:1]
		e.Occurrences[0].Left, e.Occurrences[0].EndSequence = rolelease.ImportEnded, 14
		_, ended := decide(3, e, importTarget(recAt(0)))
		e.Occurrences[0].EndRead = false
		_, unread := decide(3, e, importTarget(recAt(0)))
		return errors.Join(s2Expect(errors.Is(ended, rolelease.ErrNoImportOccurrence), "all ended: %v", ended), s2Expect(errors.Is(unread, rolelease.ErrIncompleteEvidence), "incomplete exact notice: %v", unread))
	}}}
	recRunRows(t, real, rows, []recFault[importDecide]{{"drop-ended-before-anchor", "ended-anchor-live-later-attempt", dropEnded}})
}

func TestImportStageBatchUsesExactLeaseAndRevisions(t *testing.T) {
	recBubble(t, "copy-readback-stage-and-stale-cas", func(t *testing.T) {
		b, mailbox, d, entry, copy := stageWorld(t)
		record := stageRecord(t, b, entry.Key)
		lease := stageReadLease(t, b)
		if record.StagedBy != recActivation || rolelease.ImportRecordEffective(lease, record) {
			t.Fatalf("uncommitted record has authority: %+v", record)
		}
		in := rolelease.ImportBatchInput{Lease: lease, ActivationID: recActivation, Key: entry.Key, Record: importBase(), Reads: stageReads(t, b, mailbox.Stored()...)}
		again, err := d.Batch(in)
		if err != nil || len(again.Ops) != 0 {
			t.Fatalf("repeated exact stage: %+v, %v", again, err)
		}
		in.Reads.Copies = nil
		if _, err := d.Batch(in); !errors.Is(err, rolelease.ErrCopyUnverified) {
			t.Fatalf("missing duplicate readback: %v", err)
		}
		in.Reads.Copies = []rolelease.MailboxCopy{copy}
		in.Reads.Listing.Entries = nil
		stale, err := d.Batch(in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Apply(context.Background(), stale); !errors.Is(err, rolelease.ErrConditionFailed) {
			t.Fatalf("stale stage CAS: %v", err)
		}
	})
}

func stageTargetCopy(t testing.TB, d rolelease.ImportDecision, base rolelease.SendRecord) rolelease.MailboxCopy {
	t.Helper()
	d.Anchor.Fence = stagePlace
	publish, err := d.Copy(base, recActivation, d.Group.Target.StreamID, 0)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := native.ComputePublicationDigest(base.StatedSender, native.MsgIDPublicationID(base.PublicationID), d.OriginSubject)
	if err != nil {
		t.Fatal(err)
	}
	return rolelease.MailboxCopy{
		StreamID: d.Group.Target.StreamID, Sequence: d.Group.Target.Sequence, StoredAt: d.Group.Target.StoredAt,
		Subject: publish.Subject, MsgID: publish.MsgID, PublicationID: base.PublicationID, Digest: digest, Headers: publish.Headers, Body: publish.Body,
	}
}

func TestImportCommitRefusesAListingFromBeforeItsLastStage(t *testing.T) {
	recBubble(t, "stale-listing", func(t *testing.T) {
		b, mailbox, _, _, _ := stageWorld(t)
		stale := stageReads(t, b, mailbox.Stored()...)
		candidate := stageCandidate(recAt(0))
		candidate.Evidence.EventID, candidate.SenderKey = "dispatch-43", "dk-43"
		if _, _, _, err := StageImport(t.Context(), b, mailbox, stageReadLease(t, b), recOtherMove, candidate); err == nil {
			t.Fatal("another activation staged an import under this move's lease")
		}
		if _, _, _, err := StageImport(t.Context(), b, mailbox, stageReadLease(t, b), recActivation, candidate); err != nil {
			t.Fatal(err)
		}
		request := rolelease.CommitRequest{Lease: stageReadLease(t, b), ActivationID: recActivation, Mover: rolelease.MoverFirstUse, At: recAt(0), ScanID: recWakeID, Scan: scanOver(drainEvidence()), Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase}, Stages: stale, Drain: drainRead(b, 3, recRole, recActivation, nil)}
		if _, err := rolelease.DecideCommit(request); !errors.Is(err, rolelease.ErrIncompleteEvidence) && !errors.Is(err, rolelease.ErrReadBehind) {
			t.Fatalf("a commit on a listing from before the last stage answers %v", err)
		}
	})
	rows := []recRow[listingTaken]{{"partial-or-lagged-listing", func(taken listingTaken) error {
		var errs []error
		roleFilters := rolelease.RoleFilters(s3Gen, recRole)
		for _, mode := range []string{"commit", "completion", "disposal"} {
			for _, omit := range append(slices.Clone(roleFilters), "lag") {
				b, mailbox, _, _, _ := stageWorld(t)
				if mode == "completion" {
					stageCommit(t, b, mailbox)
				}
				want, asked := rolelease.ErrIncompleteEvidence, slices.DeleteFunc(slices.Clone(roleFilters), func(f string) bool { return f == omit })
				if omit == "lag" {
					want = rolelease.ErrReadBehind
					cut := b.Cut()
					b.Put(rolelease.ProbeKey, []byte("{}"))
					b.Lag(cut, 1)
				}
				listing, err := b.List(context.Background(), asked...)
				if err != nil {
					return err
				}
				read := rolelease.ImportStageRead{Read: true, Listing: taken(listing), Mailbox: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 1}, Copies: mailbox.Stored(), Fence: stageFence(recActivation)}
				switch mode {
				case "commit":
					_, err = rolelease.DecideCommit(rolelease.CommitRequest{
						Lease: stageReadLease(t, b), ActivationID: recActivation, Mover: rolelease.MoverFirstUse, At: recAt(0), ScanID: recWakeID, Scan: scanOver(drainEvidence()),
						Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase}, Stages: read, Drain: drainRead(b, 3, recRole, recActivation, nil),
					})
				case "completion":
					_, err = rolelease.DecideImportCompletion(stageReadLease(t, b), recActivation, read, recAt(time.Hour))
				case "disposal":
					_, err = rolelease.DecideDisposal(stageReadLease(t, b), recActivation, read)
				}
				errs = append(errs, s2Expect(errors.Is(err, want), "%s without %s answers %v, want %v", mode, omit, err, want))
			}
		}
		return errors.Join(errs...)
	}}}
	recRunRows(t, listingTaken(func(l rolelease.Listing) rolelease.Listing { return l }), rows, []recFault[listingTaken]{
		{"take-a-partial-listing-as-whole", "partial-or-lagged-listing", func(l rolelease.Listing) rolelease.Listing {
			l.Filters = nil
			return l
		}},
		{"take-a-lagged-listing-as-whole", "partial-or-lagged-listing", func(l rolelease.Listing) rolelease.Listing {
			l.Tail = l.LastSequence
			return l
		}},
	})
}

type listingTaken func(rolelease.Listing) rolelease.Listing

func TestImportStageLossAndCommitHaveOneWinner(t *testing.T) {
	for _, lossFirst := range []bool{false, true} {
		name := "commit-first"
		if lossFirst {
			name = "loss-first"
		}
		recBubble(t, name, func(t *testing.T) {
			b, mailbox, _, entry, _ := stageWorld(t)
			send := stageRecord(t, b, entry.Key)
			send.StageDebt = true
			b.Put(entry.Key, encodeSend(t, entry.Key, send))
			entry, _ = b.Peek(entry.Key)
			loss, err := rolelease.DecideStageLoss(rolelease.StageLossInput{Key: entry.Key, Read: entry, CanonicalRead: true, Mailbox: rolelease.StreamPosition{StreamID: recOtherStream, Sequence: 1}, OldEndRead: true, History: rolelease.StreamHistory{StreamID: recStream}, Copies: mailbox.Stored(), Keys: stageReads(t, b).Listing, Now: recAt(72 * time.Hour)})
			if err != nil || loss == nil {
				t.Fatalf("loss at deadline: %+v, %v", loss, err)
			}
			request := rolelease.CommitRequest{Lease: stageReadLease(t, b), ActivationID: recActivation, Mover: rolelease.MoverFirstUse, At: recAt(0), ScanID: recWakeID, Scan: scanOver(drainEvidence()), Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase}, Stages: stageReads(t, b, mailbox.Stored()...), Drain: drainRead(b, 3, recRole, recActivation, nil)}
			commit, err := rolelease.DecideCommit(request)
			if err != nil {
				t.Fatal(err)
			}
			first, second := commit.Batch, *loss
			if lossFirst {
				first, second = second, first
			}
			if _, err := b.Apply(context.Background(), first); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Apply(context.Background(), second); !errors.Is(err, rolelease.ErrConditionFailed) {
				t.Fatalf("second writer: %v", err)
			}
			got := stageRecord(t, b, entry.Key)
			lease := stageReadLease(t, b)
			if lossFirst {
				if got.Decision == nil || got.Decision.Origin != rolelease.LossRecovery || lease.Authority() != nil {
					t.Fatalf("loss was revived: %+v, lease %+v", got, lease)
				}
				candidate := stageCandidate(recAt(0))
				plans, err := rolelease.PlanImports(rolelease.ImportPlanInput{Generation: 3, ActivationID: recActivation, Lease: lease, Candidates: []rolelease.ImportCandidate{candidate}, Records: stageReads(t, b).Listing, Copies: mailbox.Stored()})
				if err != nil || len(plans) != 1 || !plans[0].Join || plans[0].Existing.Decision == nil {
					t.Fatalf("loss-first original does not join retained loss: %+v, %v", plans, err)
				}
			} else if got.StageDebt || !lease.Commits(recActivation) {
				t.Fatalf("import did not commit authority and cancel debt: %+v, lease %+v", got, lease)
			}
		})
	}
}

type stageCompletion func(rolelease.RoleRecord, string, rolelease.ImportStageRead, time.Time) (rolelease.ImportCompletion, error)

func TestImportCompletionRequiresMarkAndExpiresOverdueBeforeData(t *testing.T) {
	real := stageCompletion(rolelease.DecideImportCompletion)
	noMark := stageCompletion(func(lease rolelease.RoleRecord, activation string, read rolelease.ImportStageRead, now time.Time) (rolelease.ImportCompletion, error) {
		read.Fence = stageFence(activation)
		return rolelease.DecideImportCompletion(lease, activation, read, now)
	})
	rows := []recRow[stageCompletion]{{"own-mark-before-finalize", func(complete stageCompletion) error {
		b, mailbox, _, _, _ := stageWorld(t)
		lease := stageCommit(t, b, mailbox)
		read := stageReads(t, b, mailbox.Stored()...)
		for _, fence := range []rolelease.FenceLog{{}, stageFence(recOtherMove)} {
			read.Fence = fence
			got, err := complete(lease, recActivation, read, recAt(73*time.Hour))
			if err == nil || got.Write != nil || got.Retire != nil {
				return fmt.Errorf("completion without own mark: %+v, %v", got, err)
			}
		}
		read.Fence = stageFence(recActivation)
		read.Fence.Role = "INFRA.implementer"
		got, err := complete(lease, recActivation, read, recAt(73*time.Hour))
		return s2Expect(err != nil && got.Write == nil, "another role's mark grants completion: %+v, %v", got, err)
	}}, {"overdue-never-data", func(complete stageCompletion) error {
		b, mailbox, _, entry, copy := stageWorld(t)
		lease := stageCommit(t, b, mailbox)
		read := stageReads(t, b, mailbox.Stored()...)
		read.Fence = stageFence(recActivation)
		result, err := complete(lease, recActivation, read, recAt(73*time.Hour))
		if err != nil || result.Write == nil {
			return fmt.Errorf("overdue completion: %+v, %v", result, err)
		}
		if _, err := b.Apply(context.Background(), *result.Write); err != nil {
			return err
		}
		send := stageRecord(t, b, entry.Key)
		if send.StagedBy != "" || send.Decision == nil || send.Decision.Reason != rolelease.NoticeExpired || !send.Decision.Owed {
			return fmt.Errorf("overdue completion exposed undecided DATA: %+v", send)
		}
		delivery, err := rolelease.DeliverCopy(lease.Lease, copy, &send)
		return errors.Join(err, s2Expect(!delivery.Data, "overdue import delivered DATA"))
	}}}
	recRunRows(t, real, rows, []recFault[stageCompletion]{{"skip-own-mark", "own-mark-before-finalize", noMark}})
}
