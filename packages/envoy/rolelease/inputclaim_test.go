package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func (w *s2World) inputReq(m s2Msg, attempt string) rolelease.InputClaimRequest {
	lease := w.lease()
	h := lease.Active.Holder
	return rolelease.InputClaimRequest{
		Session: h.Session, ClientInstanceID: h.ClientInstanceID, Pair: lease.Active.Pair, Scope: succScope(recProject, s2Bravo),
		Binding: rolelease.InputBinding{AttemptID: attempt, PublicationID: m.pub, Role: recRole, Project: m.project, StreamID: s3MailboxStream, Sequence: m.seq},
	}
}

func (w *s2World) claimInput(ctx context.Context, req rolelease.InputClaimRequest) (rolelease.InputClaimDecision, error) {
	for range 3 {
		var stored *rolelease.MailboxCopy
		var record *rolelease.SendRecord
		if c, err := w.mailbox.Get(ctx, req.Binding.Sequence); err == nil {
			stored, record = &c, w.recordOf(c)
		}
		d, err := w.impl.inputClaim(w.read(), req, stored, record)
		if err != nil || d.Write == nil {
			return d, err
		}
		if err := w.apply(ctx, d.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
			return d, err
		}
	}
	return rolelease.InputClaimDecision{}, errors.New("the input claim met a changed lease on each of 3 attempts")
}

func (w *s2World) clearOwner(ctx context.Context, owner rolelease.InputOwner, evidence rolelease.AttemptEvidence) (rolelease.OwnerClearDecision, error) {
	for range 3 {
		d, err := w.impl.ownerClear(w.read(), owner, evidence)
		if err != nil || d.Write == nil {
			return d, err
		}
		if err := w.apply(ctx, d.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
			return d, err
		}
	}
	return rolelease.OwnerClearDecision{}, errors.New("the owner clear met a changed lease on each of 3 attempts")
}

func s2Input(what string, d rolelease.InputClaimDecision, err error, want rolelease.InputOutcome) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if d.Outcome != want {
		return fmt.Errorf("%s answers %q, want %q", what, d.Outcome, want)
	}
	return nil
}

func s2Exposure(state rolelease.ProjectState) string {
	owner := "none"
	if state.Owner != nil {
		owner = fmt.Sprintf("%s@%d", state.Owner.AttemptID, state.Owner.Sequence)
	}
	return fmt.Sprintf("E %d K %d O %s", state.ExposedThrough, state.UncertainThrough, owner)
}

func s2Sends(ctx context.Context, w *s2World, project string, n int) ([]s2Msg, error) {
	var sent []s2Msg
	for range n {
		m, err := w.send(ctx, project, "")
		if err != nil {
			return sent, err
		}
		sent = append(sent, m)
	}
	return sent, nil
}

func TestRoleClaimAndReceiptCASPreserveOneRecord(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"claim-races-receipt", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				claim := claimIn(rolelease.ClaimRequest{Session: "ses-b", ClientInstanceID: "proc-b", Projects: []string{recProject, s2Bravo}, Mode: rolelease.ClaimHard, Coordinator: true}, 2)
				first, err := impl.claim(w, w.read(), claim)
				if err != nil {
					return err
				}
				if d, err := w.receipt(ctx, w.req(m), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
					return fmt.Errorf("A's receipt between B's read and B's write answers %q %v", d.Outcome, err)
				}
				if err := w.apply(ctx, first.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
					return fmt.Errorf("B's claim on its older read answers %v, want a failed condition", err)
				}
				again, err := impl.claim(w, w.read(), claim)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, again.Write); err != nil {
					return err
				}
				lease := w.lease()
				return errors.Join(
					s2Expect(lease.Active.Holder.Session == "ses-b", "B does not hold the role"),
					s2Expect(lease.Active.Projects[recProject].Handled == m.seq, "B's claim left handled %d over A's receipt of %d", lease.Active.Projects[recProject].Handled, m.seq),
				)
			})
		}},
		{"stale-replica-read", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				staleReceipt := w.req(m)
				cut := w.leases.Cut()
				w.presence.Heartbeat("ses-b", "proc-b", time.Now())
				if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
					return err
				}
				newer := w.lease()
				w.leases.Lag(cut, 1)
				claim := claimIn(rolelease.ClaimRequest{Session: "ses-c", ClientInstanceID: "proc-c", Projects: []string{recProject}, Mode: rolelease.ClaimSoft, Coordinator: true}, 3)
				stale, err := impl.claim(w, w.read(), claim)
				if err != nil {
					return err
				}
				if stale.Outcome == rolelease.ClaimGranted && stale.Write != nil {
					if err := w.apply(ctx, stale.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
						return fmt.Errorf("C's claim decided on the lagging replica answers %v, want a failed condition", err)
					}
				}
				again, err := impl.claim(w, w.read(), claim)
				if err != nil {
					return err
				}
				if again.Outcome != rolelease.ClaimHeld {
					return fmt.Errorf("C's claim decided again on the leader answers %q, want held while B is live", again.Outcome)
				}
				w.leases.Lag(cut, 1)
				d, err := w.receipt(ctx, staleReceipt, false)
				if err != nil {
					return err
				}
				return errors.Join(
					s2Outcome("A's receipt first decided on the lagging replica", d, rolelease.ReceiptOtherHolder),
					s2Expect(reflect.DeepEqual(w.lease(), newer), "the stale decisions changed the newer holder's lease from %+v to %+v", newer.Active, w.lease().Active),
				)
			})
		}},
		{"full-lease-ordinary", s2FullLeaseOrdinary},
		{"input-claim-dispositions", s2InputDispositions},
		{"input-claim-replacement", s2InputReplacement},
		{"owner-clear", s2OwnerClear},
		{"lost-clear-answer", s2LostClearAnswer},
		{"cancellation-and-read-ahead", s2CancellationAndReadAhead},
		{"replacement-and-failed-clear", s2ReplacementAndFailedClear},
		{"local-stop", s2LocalStop},
	}
	overwriteProgress := s2Real().with(func(i *s2Impl) {
		var first *rolelease.LeaseRead
		i.claim = func(w *s2World, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			if first == nil {
				first = &read
			}
			d, err := rolelease.DecideClaim(context.Background(), *first, req, w.presence, leasetest.NoMarkOf(*first), time.Now(), false)
			d.Write = blindWrite(w, d.Write)
			return d, err
		}
	})
	staleWrites := s2Real().with(func(i *s2Impl) {
		i.claim = func(w *s2World, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			d, err := rolelease.DecideClaim(context.Background(), read, req, w.presence, leasetest.NoMarkOf(read), time.Now(), false)
			d.Write = blindWrite(w, d.Write)
			return d, err
		}
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := receiptOn(read, req, e, scan)
			d.Write = blindWrite(w, d.Write)
			return d, err
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"let a claim overwrite newer project progress", "claim-races-receipt", overwriteProgress},
		{"write on the stale read without its revision condition", "stale-replica-read", staleWrites},
		{"keep a refused write waiting and land it after room frees", "full-lease-ordinary", s2Real().with(func(i *s2Impl) { i.waits = func(rolelease.Class) bool { return true } })},
		{"answer a refused receipt or refusal with anything but retry", "full-lease-ordinary", s2Real().with(func(i *s2Impl) {
			i.landed = func(d rolelease.ReceiptDecision, err error) (rolelease.ReceiptDecision, error) {
				if errors.Is(err, rolelease.ErrStoreFull) {
					return rolelease.ReceiptDecision{Outcome: rolelease.ReceiptOtherHolder}, nil
				}
				return d.Landed(err)
			}
		})},
		{"class the refusal's install as settling", "full-lease-ordinary", s2Real().with(func(i *s2Impl) {
			i.refusal = func(w *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				d, err := refusalOn(read, req, e, scan)
				if d.Write != nil {
					settling := *d.Write
					settling.Class = rolelease.Settling
					d.Write = &settling
				}
				return d, err
			}
		})},
		{"split a mixed batch so that a part of it waits", "full-lease-ordinary", s2Real().with(func(i *s2Impl) { i.split = s2SplitMixed })},
		{"input-replacement-loses-uncertainty", "input-claim-replacement", s2Real().with(func(i *s2Impl) {
			i.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
				before := rolelease.ProjectState{}
				if lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value); err == nil {
					before = lease.Active.Projects[req.Binding.Project]
				}
				d, err := plainInputClaim(read, req, stored, record)
				if d.Write != nil {
					d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
						state := l.Active.Projects[req.Binding.Project]
						state.UncertainThrough = before.UncertainThrough
						l.Active.Projects[req.Binding.Project] = state
					})
				}
				return d, err
			}
		})},
		{"input-clear-wrong-attempt-a", "owner-clear", s2Real().with(func(i *s2Impl) {
			i.ownerClear = func(read rolelease.LeaseRead, owner rolelease.InputOwner, e rolelease.AttemptEvidence) (rolelease.OwnerClearDecision, error) {
				if lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value); err == nil {
					if current := lease.Active.Projects[owner.Project].Owner; current != nil {
						owner = *current
					}
				}
				return rolelease.DecideOwnerClear(read, owner, e)
			}
		})},
		{"input-clear-without-quiescence-a", "owner-clear", s2Real().with(func(i *s2Impl) {
			i.ownerClear = func(read rolelease.LeaseRead, owner rolelease.InputOwner, e rolelease.AttemptEvidence) (rolelease.OwnerClearDecision, error) {
				if e == rolelease.AttemptsTimedOut || e == rolelease.AttemptsNegativeRead || e == rolelease.AttemptsCancelRequested {
					e = rolelease.AttemptsJoined
				}
				return rolelease.DecideOwnerClear(read, owner, e)
			}
		})},
		{"input-exclusive-slot-blocks-cancellation", "cancellation-and-read-ahead", s2Real().with(func(i *s2Impl) {
			i.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
				if lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value); err == nil {
					if o := lease.Active.Projects[req.Binding.Project].Owner; o != nil && o.AttemptID != req.Binding.AttemptID {
						return rolelease.InputClaimDecision{Outcome: rolelease.InputConflict}, nil
					}
				}
				return plainInputClaim(read, req, stored, record)
			}
		})},
		{"input-clear-without-quiescence-b", "cancellation-and-read-ahead", s2Real().with(func(i *s2Impl) {
			i.cancel = func(proof rolelease.CancellationProof) bool {
				return proof.Current == rolelease.AttemptsJoined || proof.Current == rolelease.AttemptsTimedOut || rolelease.CancellationPermitted(proof)
			}
		})},
		{"input-clear-wrong-attempt-b", "local-stop", s2Real().with(func(i *s2Impl) {
			i.cancel = func(proof rolelease.CancellationProof) bool {
				return proof.Current == rolelease.AttemptsLocalStop || rolelease.CancellationPermitted(proof)
			}
		})},
	})
}

func s2SplitMixed(b rolelease.Batch) []rolelease.Batch {
	if len(b.Ops) < 2 {
		return []rolelease.Batch{b}
	}
	var split []rolelease.Batch
	for _, op := range b.Ops {
		kind := b.Kinds[0]
		switch {
		case strings.HasPrefix(op.Key, "fwd."):
			kind = rolelease.WriteForwardTransition
		case strings.HasPrefix(op.Key, "adm.") && op.Op == rolelease.OpUpdate:
			kind = rolelease.WriteAdmissionTransition
		}
		split = append(split, rolelease.NewBatch(b.Bucket, []rolelease.WriteKind{kind}, op))
	}
	return split
}

func s2FullLeaseOrdinary(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		alpha, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		bravo, err := w.send(ctx, s2Bravo, "")
		if err != nil {
			return err
		}
		start, err := rolelease.StartForward(s3Gen, time.Now().UTC(), nil)
		if err != nil {
			return err
		}
		if err := w.apply(ctx, start); err != nil {
			return err
		}
		ctl := newCtlWorld(realCtl())
		if err := ctl.admit(ctx, 1); err != nil {
			return err
		}
		if err := ctl.dispatchClaim(ctx, 1); err != nil {
			return err
		}
		lease := w.lease()
		fwdBefore, _ := w.leases.Peek(rolelease.ForwardKey(s3Gen))
		ctlBefore, ctlRead, _ := ctl.control(1)
		w.leases.SetMaxBytes(w.leases.StoredBytes())
		ctl.leases.SetMaxBytes(ctl.leases.StoredBytes())
		var ctlWaiting []rolelease.Batch
		ordinary := func(what string, bucket func(context.Context, rolelease.Batch) (rolelease.Applied, error), waiting *[]rolelease.Batch, batch *rolelease.Batch) error {
			if batch == nil {
				return fmt.Errorf("%s decided no write", what)
			}
			for _, part := range impl.split(*batch) {
				_, err := bucket(ctx, part)
				if !errors.Is(err, rolelease.ErrStoreFull) {
					return fmt.Errorf("%s at a full lease stream answered %v, want the full store's refusal", what, err)
				}
				if impl.waits(part.Class) {
					*waiting = append(*waiting, part)
				}
			}
			return nil
		}
		claim, err := impl.claim(w, w.read(), claimIn(rolelease.ClaimRequest{Session: "ses-b", ClientInstanceID: "proc-b", Projects: []string{recProject}, Mode: rolelease.ClaimHard, Coordinator: true}, 2))
		if err != nil {
			return err
		}
		if err := ordinary("a claim", w.leases.Apply, &w.waiting, claim.Write); err != nil {
			return err
		}
		release, err := rolelease.DecideRelease(ctx, w.read(), laneRelease(s2Holder, s2Proc, lease.Active.Pair), w.presence)
		if err != nil {
			return err
		}
		if err := ordinary("a release", w.leases.Apply, &w.waiting, release.Write); err != nil {
			return err
		}
		receipt, err := w.receipt(ctx, w.req(alpha), false)
		if err != nil {
			return err
		}
		refusal, err := w.refuse(ctx, w.req(bravo), false)
		if err != nil {
			return err
		}
		_, admission, err := rolelease.AdmitSend(s3Send("pub-90"), s3NewIn(w.leases, s3Key(90), s3Send("pub-90")), s3Selected())
		if err != nil {
			return err
		}
		if err := ordinary("a new admission record", w.leases.Apply, &w.waiting, &admission); err != nil {
			return err
		}
		fwdRead, err := rolelease.ReadForward(rolelease.ForwardKey(s3Gen), fwdBefore)
		if err != nil {
			return err
		}
		_, forward, err := rolelease.AdmitLegacyAction(s3Key(91), s3Legacy("pub-91", rolelease.ActionForward), legacyRoute(leasetest.NewBucket(rolelease.LeaseBucket, nil), s3Gen), &fwdRead)
		if err != nil {
			return err
		}
		if err := ordinary("a legacy-form forward's creation", w.leases.Apply, &w.waiting, &forward); err != nil {
			return err
		}
		ctlStart, err := ctl.startBatch(ctx, rolelease.ControlOperation{ID: s3ID(1), Kind: rolelease.ControlOperationCaller, Executor: "conn-1"},
			&rolelease.ControlClaim{Key: ctlKey(1), Read: ctlRead, At: time.Now().UTC()})
		if err != nil {
			return err
		}
		if err := ordinary("a CONTROL start", ctl.leases.Apply, &ctlWaiting, &ctlStart); err != nil {
			return err
		}
		receiptAnswer, err := s2Answer(receipt, alpha.seq)
		if err != nil {
			return err
		}
		refusalAnswer, err := s2Answer(refusal, bravo.seq)
		if err != nil {
			return err
		}
		w.leases.SetMaxBytes(0)
		ctl.leases.SetMaxBytes(0)
		if err := w.flush(ctx); err != nil {
			return err
		}
		for _, part := range ctlWaiting {
			if _, err := ctl.leases.Apply(ctx, part); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
				return err
			}
		}
		ctlAfter, _, _ := ctl.control(1)
		fwdAfter, _ := w.leases.Peek(rolelease.ForwardKey(s3Gen))
		_, _, admissionGone := w.record(s3Key(90))
		_, _, forwardGone := w.record(s3Key(91))
		if err := errors.Join(
			s2Expect(receiptAnswer.Outcome == "retry" && receiptAnswer.RetryAfterMs == rolelease.ReceiptRetryAfterMS, "the receipt at the full store answers %+v, want retry", receiptAnswer),
			s2Expect(refusalAnswer.Outcome == "retry" && refusalAnswer.RetryAfterMs == rolelease.ReceiptRetryAfterMS, "the recipient refusal at the full store answers %+v, want retry", refusalAnswer),
			s2Expect(reflect.DeepEqual(w.lease(), lease), "after room freed the lease is %+v, want it unchanged at %+v", w.lease().Active, lease.Active),
			s2Expect(admissionGone != nil && forwardGone != nil, "a refused admission record landed after room freed"),
			s2Expect(fwdAfter.Revision == fwdBefore.Revision, "the refused forward's count increment landed after room freed"),
			s2Expect(ctlAfter.State == ctlBefore.State, "the refused CONTROL start's claim landed after room freed: %s", ctlAfter.State),
		); err != nil {
			return err
		}
		again, err := w.receipt(ctx, w.req(alpha), false)
		return errors.Join(err, s2Outcome("the receipt decided again after room freed", again, rolelease.ReceiptCommitted))
	})
}

func s2InputDispositions(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		alpha, err := s2Sends(ctx, w, recProject, 5)
		if err != nil {
			return err
		}
		bravo, err := w.send(ctx, s2Bravo, "")
		if err != nil {
			return err
		}
		unchanged := func(what string, req rolelease.InputClaimRequest, want rolelease.InputOutcome) error {
			before, revision := w.lease(), w.leases.LastSequence()
			d, err := w.claimInput(ctx, req)
			return errors.Join(s2Input(what, d, err, want), s2NoWrite(what, w, revision),
				s2Expect(reflect.DeepEqual(w.lease(), before), "%s changed the lease", what))
		}
		req := w.inputReq(alpha[2], "attempt-3")
		other := req
		other.Session = "ses-b"
		stalePair := req
		stalePair.Pair.Count++
		lostGrant := req
		lostGrant.Scope = succScope(s2Bravo)
		otherRole := req
		otherRole.Binding.Role = "INFRA.writer"
		if err := errors.Join(
			unchanged("a claim by another session", other, rolelease.InputNotHolder),
			unchanged("a claim at another pair", stalePair, rolelease.InputNotHolder),
			unchanged("a claim of another role", otherRole, rolelease.InputNotHolder),
			unchanged("a claim whose token lost the project, with the binding it held before", lostGrant, rolelease.InputForbidden),
		); err != nil {
			return err
		}
		if _, err := w.receipt(ctx, w.req(alpha[0]), false); err != nil {
			return err
		}
		w.change(func(a *rolelease.Active) {
			state := a.Projects[recProject]
			state.Floor = alpha[1].seq
			state.Pending = &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{PublicationID: alpha[1].pub, Digest: recDigest, IDHash: recDigest, Sequence: alpha[1].seq, Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnread, Nonce: leaseNonce, EvidenceStreamID: s3MailboxStream}}
			a.Projects[recProject] = state
			b := a.Projects[s2Bravo]
			b.Pending = &rolelease.PendingSlot{Refusal: &rolelease.PendingRefusal{
				PublicationID: bravo.pub, Digest: recDigest, IDHash: recDigest, StreamID: b.StreamID, Subject: s2Subject(s2Bravo), Sequence: bravo.seq, Reason: s2RefusalKind, Nonce: leaseNonce, Holder: a.Holder.Session, Pair: a.Pair,
			}}
			a.Projects[s2Bravo] = b
		})
		wrongCopy := w.inputReq(alpha[3], "attempt-4")
		wrongCopy.Binding.PublicationID = alpha[4].pub
		if err := errors.Join(
			unchanged("a claim at the handled position", w.inputReq(alpha[0], "attempt-1"), rolelease.InputHandled),
			unchanged("a claim under the committed expiry", w.inputReq(alpha[1], "attempt-2"), rolelease.InputExpired),
			unchanged("a claim of a copy a pending refusal names", w.inputReq(bravo, "attempt-b"), rolelease.InputRefused),
			unchanged("a claim whose binding is not the stored copy's", wrongCopy, rolelease.InputUnresolved),
		); err != nil {
			return err
		}
		d, err := w.claimInput(ctx, req)
		if err := s2Input("the first claim of an undecided copy", d, err, rolelease.InputAuthorized); err != nil {
			return err
		}
		state := w.state(recProject)
		if state.ExposedThrough != alpha[2].seq || state.Owner == nil || state.Owner.AttemptID != "attempt-3" || d.Write == nil {
			return fmt.Errorf("the authorized claim left %s, want E %d and O attempt-3", s2Exposure(state), alpha[2].seq)
		}
		conflict := w.inputReq(alpha[3], "attempt-3")
		return errors.Join(
			unchanged("the same claim after a lost answer", req, rolelease.InputAuthorized),
			unchanged("the current owner's attempt id with another copy", conflict, rolelease.InputConflict),
		)
	})
}

func s2InputReplacement(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		alpha, err := s2Sends(ctx, w, recProject, 3)
		if err != nil {
			return err
		}
		first, err := w.claimInput(ctx, w.inputReq(alpha[0], "attempt-1"))
		if err := s2Input("the first claim", first, err, rolelease.InputAuthorized); err != nil {
			return err
		}
		second, err := w.claimInput(ctx, w.inputReq(alpha[1], "attempt-2"))
		if err := s2Input("the claim that replaces the owner", second, err, rolelease.InputAuthorized); err != nil {
			return err
		}
		state := w.state(recProject)
		if state.UncertainThrough != alpha[0].seq || state.ExposedThrough != alpha[1].seq {
			return fmt.Errorf("the replacement left %s, want K %d and E %d", s2Exposure(state), alpha[0].seq, alpha[1].seq)
		}
		cleared, err := w.clearOwner(ctx, *second.Owner, rolelease.AttemptsCannotCommit)
		if err != nil || cleared.Outcome != rolelease.ClearCleared {
			return fmt.Errorf("the clear of the replacement answers %q %v", cleared.Outcome, err)
		}
		lease := w.lease()
		return errors.Join(
			s2Expect(rolelease.ReadStateOf(lease.Active, recProject, s3MailboxStream, alpha[0].seq, nil) == rolelease.ReadUnknown,
				"after the replacement's clear the first owner's copy %d would expire known unread: %s", alpha[0].seq, s2Exposure(lease.Active.Projects[recProject])),
			s2Expect(rolelease.ReadStateOf(lease.Active, recProject, s3MailboxStream, alpha[2].seq, nil) == rolelease.ReadUnread, "an unexposed copy is not known unread"),
		)
	})
}

func s2OwnerClear(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		alpha, err := s2Sends(ctx, w, recProject, 4)
		if err != nil {
			return err
		}
		if _, err := w.receipt(ctx, w.req(alpha[0]), false); err != nil {
			return err
		}
		w.change(func(a *rolelease.Active) {
			state := a.Projects[recProject]
			state.UncertainThrough = alpha[1].seq
			a.Projects[recProject] = state
		})
		old, err := w.claimInput(ctx, w.inputReq(alpha[2], "attempt-old"))
		if err != nil {
			return err
		}
		for _, evidence := range []rolelease.AttemptEvidence{rolelease.AttemptsTimedOut, rolelease.AttemptsNegativeRead, rolelease.AttemptsCancelRequested, rolelease.AttemptsQueueEmpty, rolelease.AttemptsLocalStop, rolelease.AttemptsAdmitted} {
			before := w.leases.LastSequence()
			d, err := w.clearOwner(ctx, *old.Owner, evidence)
			if err != nil {
				return err
			}
			if d.Outcome == rolelease.ClearCleared {
				return fmt.Errorf("a clear with evidence %q cleared the owner", evidence)
			}
			if err := s2NoWrite(fmt.Sprintf("a clear with evidence %q", evidence), w, before); err != nil {
				return err
			}
		}
		newer, err := w.claimInput(ctx, w.inputReq(alpha[3], "attempt-new"))
		if err != nil {
			return err
		}
		before, revision := w.lease(), w.leases.LastSequence()
		late, err := w.clearOwner(ctx, *old.Owner, rolelease.AttemptsJoined)
		if err != nil {
			return err
		}
		if err := errors.Join(
			s2Expect(late.Outcome == rolelease.ClearStale, "the old owner's late clear answers %q, want stale", late.Outcome),
			s2NoWrite("the old owner's late clear", w, revision),
			s2Expect(reflect.DeepEqual(w.lease(), before), "the late clear changed the newer owner's evidence"),
		); err != nil {
			return err
		}
		k := w.state(recProject).UncertainThrough
		cleared, err := w.clearOwner(ctx, *newer.Owner, rolelease.AttemptsJoined)
		if err != nil {
			return err
		}
		state := w.state(recProject)
		return errors.Join(
			s2Expect(cleared.Outcome == rolelease.ClearCleared, "the newer owner's clear with positive proof answers %q", cleared.Outcome),
			s2Expect(state.Owner == nil && state.UncertainThrough == k && state.ExposedThrough == max(state.Handled, state.Floor, k), "the clear left %s, want no owner, K %d and E at the greatest of handled, floor and K", s2Exposure(state), k),
		)
	})
}

func s2LostClearAnswer(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		alpha, err := s2Sends(ctx, w, recProject, 3)
		if err != nil {
			return err
		}
		old, err := w.claimInput(ctx, w.inputReq(alpha[0], "attempt-1"))
		if err != nil {
			return err
		}
		w.leases.LoseNextAnswer()
		if _, err := w.clearOwner(ctx, *old.Owner, rolelease.AttemptsJoined); !errors.Is(err, rolelease.ErrAnswerLost) {
			return fmt.Errorf("the clear whose answer was lost ended with %v", err)
		}
		next, err := w.claimInput(ctx, w.inputReq(alpha[1], "attempt-2"))
		if err := s2Input("a different attempt's claim", next, err, rolelease.InputAuthorized); err != nil {
			return err
		}
		before, revision := w.lease(), w.leases.LastSequence()
		replay, err := w.clearOwner(ctx, *old.Owner, rolelease.AttemptsJoined)
		if err != nil {
			return err
		}
		conflict := w.inputReq(alpha[2], "attempt-2")
		d, err := w.claimInput(ctx, conflict)
		if err := errors.Join(
			s2Expect(replay.Outcome == rolelease.ClearStale, "the replayed clear answers %q", replay.Outcome),
			s2Input("the current owner's id with other coordinates", d, err, rolelease.InputConflict),
			s2NoWrite("the replay and the conflicting claim", w, revision),
			s2Expect(reflect.DeepEqual(w.lease(), before), "the replay changed the new owner or its exposure"),
		); err != nil {
			return err
		}
		k := w.state(recProject).ExposedThrough
		reused, err := w.claimInput(ctx, w.inputReq(alpha[2], "attempt-1"))
		state := w.state(recProject)
		return errors.Join(
			s2Input("an older id once the owner moved on", reused, err, rolelease.InputAuthorized),
			s2Expect(reused.Write != nil, "the older id's claim wrote nothing; the lease promises no historical-reuse check, so it is a new claim"),
			s2Expect(state.UncertainThrough >= k, "the new claim lost K: %s", s2Exposure(state)),
		)
	})
}

func s2CancellationAndReadAhead(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		alpha, err := s2Sends(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		paused, err := w.claimInput(ctx, w.inputReq(alpha[0], "attempt-paused"))
		if err := s2Input("the earlier attempt's claim", paused, err, rolelease.InputAuthorized); err != nil {
			return err
		}
		ahead, err := w.claimInput(ctx, w.inputReq(alpha[1], "attempt-ahead"))
		if err := s2Input("a read-ahead claim while the earlier call is paused", ahead, err, rolelease.InputAuthorized); err != nil {
			return err
		}
		if k := w.state(recProject).UncertainThrough; k != alpha[0].seq {
			return fmt.Errorf("the read-ahead claim left K %d, want the earlier exposure %d", k, alpha[0].seq)
		}
		if d, err := w.clearOwner(ctx, *ahead.Owner, rolelease.AttemptsJoined); err != nil || d.Outcome != rolelease.ClearCleared {
			return fmt.Errorf("the clear of the read-ahead answers %q %v", d.Outcome, err)
		}
		lease := w.lease()
		if rolelease.ReadStateOf(lease.Active, recProject, s3MailboxStream, alpha[0].seq, nil) != rolelease.ReadUnknown {
			return fmt.Errorf("after the read-ahead's clear the earlier copy is no longer unknown: %s", s2Exposure(lease.Active.Projects[recProject]))
		}
		for _, inherited := range []rolelease.AttemptEvidence{"", rolelease.AttemptsTimedOut} {
			if impl.cancel(rolelease.CancellationProof{Current: rolelease.AttemptsJoined, Inherited: inherited}) {
				return fmt.Errorf("a cancellation was permitted on the current session's join and %q for the earlier attempts", inherited)
			}
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		_, body, ok := w.noticeOf(alpha[0].pub)
		if !ok || body["read_state"] != string(rolelease.ReadUnknown) {
			return fmt.Errorf("the uncancelled input's notice holds %v, want read_state unknown", body)
		}
		if !impl.cancel(rolelease.CancellationProof{Current: rolelease.AttemptsCannotCommit, Inherited: rolelease.AttemptsCannotCommit}) {
			return errors.New("a cancellation with proof for every prior attempt was not permitted")
		}
		d, err := w.receipt(ctx, w.req(alpha[1]), false)
		return errors.Join(err, s2Outcome("the authorized-cancellation receipt", d, rolelease.ReceiptCommitted))
	})
}

func s2ReplacementAndFailedClear(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		alpha, err := s2Sends(ctx, w, recProject, 3)
		if err != nil {
			return err
		}
		a, err := w.claimInput(ctx, w.inputReq(alpha[0], "attempt-a"))
		if err != nil {
			return err
		}
		replaced, err := w.claimInput(ctx, w.inputReq(alpha[1], "attempt-a2"))
		if err := s2Input("the replacement of A's owner", replaced, err, rolelease.InputAuthorized); err != nil {
			return err
		}
		if d, err := w.receipt(ctx, w.req(alpha[0]), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
			return fmt.Errorf("the current holder's receipt after an owner replacement answers %q %v", d.Outcome, err)
		}
		oldReceipt := w.req(alpha[1])
		oldClaim := w.inputReq(alpha[2], "attempt-a3")
		if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
			return err
		}
		k := w.state(recProject).UncertainThrough
		before, revision := w.lease(), w.leases.LastSequence()
		claim, err := w.claimInput(ctx, oldClaim)
		receipt, rerr := w.receipt(ctx, oldReceipt, false)
		clear, cerr := w.clearOwner(ctx, *a.Owner, rolelease.AttemptsJoined)
		return errors.Join(rerr, cerr,
			s2Input("A's new claim after the holder move", claim, err, rolelease.InputNotHolder),
			s2Outcome("A's old receipt after the holder move", receipt, rolelease.ReceiptOtherHolder),
			s2Expect(clear.Outcome == rolelease.ClearStale, "A's late clear answers %q", clear.Outcome),
			s2NoWrite("A's claim, receipt and clear after the move", w, revision),
			s2Expect(reflect.DeepEqual(w.lease(), before) && k >= alpha[1].seq, "A's operations changed the lease or K %d lost A's exposure", k),
		)
	})
}

func s2LocalStop(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		a, err := w.claimInput(ctx, w.inputReq(m, "attempt-a"))
		if err != nil {
			return err
		}
		oldReceipt := w.req(m)
		if impl.cancel(rolelease.CancellationProof{Current: rolelease.AttemptsLocalStop}) {
			if d, err := w.receipt(ctx, oldReceipt, false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
				return fmt.Errorf("the cancellation receipt answers %q %v", d.Outcome, err)
			}
		}
		if d, err := w.clearOwner(ctx, *a.Owner, rolelease.AttemptsLocalStop); err != nil || d.Outcome == rolelease.ClearCleared {
			return fmt.Errorf("A's local stop cleared its owner: %q %v", d.Outcome, err)
		}
		if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
			return err
		}
		lost, err := w.receipt(ctx, oldReceipt, false)
		if err != nil {
			return err
		}
		b, err := w.claimInput(ctx, w.inputReq(m, "attempt-b"))
		return errors.Join(
			s2Outcome("A's receipt that lost the holder-pair race", lost, rolelease.ReceiptOtherHolder),
			s2Input("the successor's claim of the unread original under its own id", b, err, rolelease.InputAuthorized),
			s2Expect(b.Owner != nil && b.Owner.AttemptID == "attempt-b", "the successor's owner is %+v", b.Owner),
		)
	})
}

func TestAnInputClaimGetsNoCopyWithItsOwnRecord(t *testing.T) {
	type impl func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord, copies rolelease.CopyRecords) (rolelease.InputClaimDecision, error)
	rows := []recRow[impl]{
		{"in-every-state", func(i impl) error {
			var errs []error
			for state, want := range map[rolelease.CopyState]rolelease.InputOutcome{rolelease.CopyUnread: rolelease.InputUnresolved, rolelease.CopyPending: rolelease.InputExpired, rolelease.CopyTold: rolelease.InputExpired} {
				for _, handled := range []bool{false, true} {
					errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
						m, err := w.send(ctx, recProject, "")
						if err != nil {
							return err
						}
						w.recorded(m.copy, state)
						if handled {
							setBound(w, m.seq, 0)
						}
						d, err := i(w.read(), w.inputReq(m, "attempt-1"), &m.copy, w.recordOf(m.copy), w.copyRecords())
						gone, goneErr := i(w.read(), w.inputReq(m, "attempt-1"), nil, nil, w.copyRecords())
						return errors.Join(err, goneErr, s2Expect(d.Outcome == want && d.Write == nil && d.Owner == nil, "the claim of a copy that says %s, handled %t, answers %q and writes %t; want %q", state, handled, d.Outcome, d.Write != nil, want),
							s2Expect(gone.Outcome == want && gone.Write == nil, "the claim of a gone copy that says %s, handled %t, answers %q; want %q", state, handled, gone.Outcome, want))
					}))
				}
			}
			return errors.Join(errs...)
		}},
		{"an-undecided-role", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.closeAs("marked")
				d, err := i(w.read(), w.inputReq(m, "attempt-1"), &m.copy, w.recordOf(m.copy), w.copyRecords())
				return errors.Join(err, s2Expect(d.Outcome == rolelease.InputUnavailable && d.Write == nil, "the claim under an undecided mark answers %q and writes %t", d.Outcome, d.Write != nil))
			})
		}},
		{"records-from-before-the-lease", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				early := w.copyRecords()
				w.recorded(m.copy, rolelease.CopyPending)
				w.put(w.lease())
				d, err := i(w.read(), w.inputReq(m, "attempt-1"), &m.copy, w.recordOf(m.copy), early)
				return s2Expect(errors.Is(err, rolelease.ErrIncompleteEvidence) && d.Write == nil, "over older records the claim answers %q, %v", d.Outcome, err)
			})
		}},
	}
	plain := func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord, _ rolelease.CopyRecords) (rolelease.InputClaimDecision, error) {
		return plainInputClaim(read, req, stored, record)
	}
	recRunRows(t, impl(inputClaimOn), rows, []recFault[impl]{
		{"claim-by-the-positions-alone", "in-every-state", plain},
		{"claim-under-an-undecided-mark", "an-undecided-role", func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord, copies rolelease.CopyRecords) (rolelease.InputClaimDecision, error) {
			return inputClaimOn(unmarkedRead(read), req, stored, record, copies)
		}},
		{"take-older-records", "records-from-before-the-lease", plain},
	})
}
