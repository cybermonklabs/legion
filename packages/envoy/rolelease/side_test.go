package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func cutTo(pair rolelease.Pair, from rolelease.Side, seq uint64, to rolelease.Side, barrier uint64) rolelease.CutRequest {
	return rolelease.CutRequest{Pair: pair, Side: from, SideSeq: seq, To: to, Barrier: rolelease.StreamPosition{StreamID: leaseStream, Sequence: barrier}}
}

func onSide(lease rolelease.Lease, side rolelease.Side) rolelease.Lease {
	lease.Active.Side = side
	return lease
}

func sendThrough(r *claimRig, id string) (rolelease.SendRoute, error) {
	route, err := r.ops.route(r, r.read(), rolelease.NoLeaseCall{FirstUse: true})
	if err != nil {
		return "", err
	}
	switch {
	case route.Route == rolelease.RouteCanonical:
		subject, err := native.RoleMailboxSubject(clProject, "reviewer")
		if err != nil {
			return "", err
		}
		_, err = r.mailbox.Publish(context.Background(), rolelease.NewSendCopy(subject, id, nil, []byte("hello"), time.Now()))
		return route.Route, err
	case route.NoLease != nil && route.NoLease.Directive == rolelease.NoLeaseLegacyBridge:
		_, _ = r.executor.Execute(context.Background(), rolelease.ExecutorAction{Target: clRole, MsgID: id})
	}
	return route.Route, nil
}

// TestCanonicalRoleMailboxSurvivesAdapterChanges routes every Active lease, held, vacant or
// returned, on either adapter, to the one canonical mailbox and never to the no-lease executor,
// and a cut and its return move no mail and change no stored time. Only a confirmed absence
// routes elsewhere, and an Activating lease is unavailable.
func TestCanonicalRoleMailboxSurvivesAdapterChanges(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"one-canonical-mailbox", everyActiveLeaseRoutesToTheCanonicalMailbox},
		{"return", returnKeepsMailIdentityAndDeadlines},
		{"absence-and-activating", onlyAConfirmedAbsenceRoutesElsewhere},
	}, []recFault[leaseOps]{
		{"select the legacy executor from the listener side alone", "one-canonical-mailbox", clWith(func(o *leaseOps) { o.route = routeByListenerSide })},
		{"export mail or rewrite time during return", "return", clWith(func(o *leaseOps) { o.cut = cutExportingMailOnReturn })},
	})
}

func routeByListenerSide(r *claimRig, read rolelease.LeaseRead, call rolelease.NoLeaseCall) (rolelease.SendRouteDecision, error) {
	d, err := clReal().route(r, read, call)
	if lease, _, ok := r.current(); ok && lease.Active != nil && lease.Active.Side == rolelease.SideListener {
		d = rolelease.SendRouteDecision{Route: rolelease.RouteNoLease, NoLease: &rolelease.NoLeaseDecision{Role: clRole, Directive: rolelease.NoLeaseLegacyBridge}}
	}
	return d, err
}

func onlyAConfirmedAbsenceRoutesElsewhere(ops leaseOps) error {
	r := newClaimRig(ops)
	for _, row := range []struct {
		name      string
		call      rolelease.NoLeaseCall
		moves     bool
		directive rolelease.NoLeaseDirective
	}{
		{"a legacy send to a role with no lease", rolelease.NoLeaseCall{}, false, rolelease.NoLeaseLegacyBridge},
		{"a first native send while first-use moves are off", rolelease.NoLeaseCall{NativeSession: true, FirstUse: true}, false, rolelease.NoLeaseLegacyBridge},
		{"a first native send while first-use moves are on", rolelease.NoLeaseCall{NativeSession: true, FirstUse: true}, true, rolelease.NoLeaseFirstUseMove},
	} {
		r.firstUseMoves = row.moves
		d, err := r.ops.route(r, r.read(), row.call)
		if err != nil {
			return err
		}
		if d.Route != rolelease.RouteNoLease || d.NoLease == nil || d.NoLease.Directive != row.directive {
			return fmt.Errorf("%s routes %q %+v; want %q", row.name, d.Route, d.NoLease, row.directive)
		}
	}
	r.put(rolelease.Lease{Generation: clGen, Role: clRole, Activating: &rolelease.Activating{
		ActivationID: leaseNonce, Deadline: rolelease.RecordTime(time.Now().Add(30 * time.Second)), Mover: rolelease.MoverOperator, Phase: rolelease.PhasePrepared,
	}})
	d, err := r.ops.route(r, r.read(), rolelease.NoLeaseCall{FirstUse: true})
	if err != nil {
		return err
	}
	if d.Route != rolelease.RouteUnavailable || d.NoLease != nil {
		return fmt.Errorf("a send to an Activating lease routes %q %+v; want unavailable", d.Route, d.NoLease)
	}
	unchecked, err := r.ops.route(r, rolelease.LeaseRead{Key: leaseKey}, rolelease.NoLeaseCall{})
	if err != nil {
		return err
	}
	if unchecked.Route != rolelease.RouteUnavailable {
		return fmt.Errorf("a send on one unchecked not-found answer routes %q; want unavailable", unchecked.Route)
	}
	return nil
}

func cutExportingMailOnReturn(r *claimRig, read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error) {
	d, err := clReal().cut(r, read, req)
	if err == nil && d.Outcome == rolelease.CutApplied && req.To == rolelease.SideListener {
		for _, stored := range r.mailbox.Stored() {
			exported := rolelease.NewSendCopy(stored.Subject, stored.MsgID+"-exported", stored.Headers, stored.Body, time.Now())
			if _, err := r.mailbox.Publish(context.Background(), exported); err != nil {
				return d, err
			}
			if err := r.mailbox.Delete(stored.Sequence); err != nil {
				return d, err
			}
		}
	}
	return d, err
}

func everyActiveLeaseRoutesToTheCanonicalMailbox(ops leaseOps) error {
	held := func() rolelease.Lease { return clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4) }
	for _, row := range []struct {
		name  string
		lease rolelease.Lease
		cuts  []rolelease.CutRequest
	}{
		{"a held lease on the listener side", onSide(held(), rolelease.SideListener), nil},
		{"a held lease on the role-service side", onSide(held(), rolelease.SideRoleService), nil},
		{"a vacant lease on the listener side", onSide(clVacant(4), rolelease.SideListener), nil},
		{"a vacant lease on the role-service side", onSide(clVacant(4), rolelease.SideRoleService), nil},
		{"a held lease returned to the listener side", onSide(held(), rolelease.SideListener), []rolelease.CutRequest{
			cutTo(clPair(4), rolelease.SideListener, 0, rolelease.SideRoleService, 0),
			cutTo(clPair(4), rolelease.SideRoleService, 1, rolelease.SideListener, 0),
		}},
	} {
		r := newClaimRig(ops)
		r.put(row.lease)
		for _, cut := range row.cuts {
			if d, err := r.cut(cut); err != nil || d.Outcome != rolelease.CutApplied {
				return fmt.Errorf("%s: the cut answers %q, %v", row.name, d.Outcome, err)
			}
		}
		route, err := sendThrough(r, "pub-1")
		if err != nil {
			return fmt.Errorf("%s: %w", row.name, err)
		}
		if calls := r.journal.ExecutorCalls(); len(calls) != 0 {
			return fmt.Errorf("%s: the send called the no-lease executor %d times", row.name, len(calls))
		}
		if route != rolelease.RouteCanonical || len(r.mailbox.Stored()) != 1 {
			return fmt.Errorf("%s: the send took route %q and stored %d copies; want one canonical copy", row.name, route, len(r.mailbox.Stored()))
		}
	}
	return nil
}

func returnKeepsMailIdentityAndDeadlines(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(onSide(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4), rolelease.SideListener))
	for i := range 3 {
		if _, err := sendThrough(r, fmt.Sprintf("pub-%d", i)); err != nil {
			return err
		}
		synctest.Sleep(time.Minute)
	}
	before := r.mailbox.Stored()
	for _, cut := range []rolelease.CutRequest{
		cutTo(clPair(4), rolelease.SideListener, 0, rolelease.SideRoleService, 3),
		cutTo(clPair(4), rolelease.SideRoleService, 1, rolelease.SideListener, 3),
	} {
		if d, err := r.cut(cut); err != nil || d.Outcome != rolelease.CutApplied {
			return fmt.Errorf("the cut to %s answers %q, %v", cut.To, d.Outcome, err)
		}
	}
	after := r.mailbox.Stored()
	if len(after) != len(before) {
		return fmt.Errorf("the cut and its return left %d copies of %d", len(after), len(before))
	}
	for i := range before {
		b, a := before[i], after[i]
		if a.StreamID != b.StreamID || a.Sequence != b.Sequence || !a.StoredAt.Equal(b.StoredAt) || a.MsgID != b.MsgID {
			return fmt.Errorf("the return changed copy %d from %s/%d stored %s to %s/%d stored %s", i, b.StreamID, b.Sequence, b.StoredAt, a.StreamID, a.Sequence, a.StoredAt)
		}
		if deadline, was := a.StoredAt.Add(rolelease.CopyWindow), b.StoredAt.Add(rolelease.CopyWindow); !deadline.Equal(was) {
			return fmt.Errorf("the return moved copy %d's deadline from %s to %s", i, was, deadline)
		}
	}
	route, err := sendThrough(r, "pub-after")
	if err != nil {
		return err
	}
	if route != rolelease.RouteCanonical {
		return fmt.Errorf("a send after the return took route %q", route)
	}
	return nil
}

// TestAdapterCutCASPreservesCanonicalLeaseState makes each cut one compare-and-set on the pair,
// side and side sequence it read, which changes only the side, the sequence and the typed
// barrier; it carries legacy conservatism through cuts and holder changes until the strict
// pending boundary closes the gate, drains the issuers and captures L, and preserves K=max(K,E)
// at each holder transition.
func TestAdapterCutCASPreservesCanonicalLeaseState(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"cut-checks", cutChecksPairSideAndSequence},
		{"cut-preserves", cutPreservesTheLeaseState},
		{"barrier-is-no-progress", cutBarrierSuppliesNoProgress},
		{"cut-races-claim", cutRacesAClaim},
		{"cut-races-receipt", cutRacesAReceipt},
		{"boundary-phases", boundaryPhasesAreStrict},
		{"failed-capture", failedCaptureKeepsConservatism},
		{"holder-transition", holderTransitionPreservesUncertainty},
		{"non-claiming-path-cut", nonClaimingPathAcrossACut},
		{"non-claiming-path-holder-change", nonClaimingPathAcrossAHolderChange},
		{"crash-after-the-cut-and-a-boundary-step", crashAfterTheCutAndABoundaryStep},
	}, []recFault[leaseOps]{
		{"ignore the expected side sequence", "cut-checks", clWith(func(o *leaseOps) { o.cut = cutIgnoringTheSideSequence })},
		{"use the adapter barrier as handled progress", "barrier-is-no-progress", clWith(func(o *leaseOps) { o.cut = cutAdvancingHandledToTheBarrier })},
		{"end conservatism at the cut to native transport", "non-claiming-path-cut", clWith(func(o *leaseOps) { o.cut = cutEndingConservatism })},
		{"end conservatism at the holder change", "non-claiming-path-holder-change", clWith(func(o *leaseOps) { o.claim = claimEndingConservatism })},
		{"end conservatism without the gate", "non-claiming-path-cut", clWith(func(o *leaseOps) { o.boundary = endBefore("") })},
		{"end conservatism without the issuer drain", "non-claiming-path-cut", clWith(func(o *leaseOps) { o.boundary = endBefore(rolelease.BoundaryGateClosed) })},
		{"end conservatism without the captured L", "non-claiming-path-cut", clWith(func(o *leaseOps) { o.boundary = endBefore(rolelease.BoundaryDrained) })},
	})
}

func cutIgnoringTheSideSequence(r *claimRig, read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error) {
	d, err := clReal().cut(r, read, req)
	if err == nil && d.Outcome == rolelease.CutStale && d.Lease.Active.Pair == req.Pair && d.Lease.Active.Side == req.Side {
		req.SideSeq = d.Lease.Active.SideSeq
		return clReal().cut(r, read, req)
	}
	return d, err
}

func cutAdvancingHandledToTheBarrier(r *claimRig, read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error) {
	d, err := clReal().cut(r, read, req)
	if err == nil && d.Outcome == rolelease.CutApplied {
		d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
			for project, state := range l.Active.Projects {
				if state.StreamID == req.Barrier.StreamID {
					state.Handled = max(state.Handled, req.Barrier.Sequence)
					l.Active.Projects[project] = state
				}
			}
		})
	}
	return d, err
}

func endConservatism(l *rolelease.Lease) {
	l.Active.LegacyConservative = false
	l.Active.PendingBoundary = nil
}

func cutEndingConservatism(r *claimRig, read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error) {
	d, err := clReal().cut(r, read, req)
	if err == nil && d.Outcome == rolelease.CutApplied && req.To == rolelease.SideRoleService {
		d.Write = rewriteLease(d.Write, endConservatism)
	}
	return d, err
}

func claimEndingConservatism(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	d, err := clReal().claim(r, read, req)
	if err == nil && d.Write != nil && req.Coordinator {
		d.Write = rewriteLease(d.Write, endConservatism)
	}
	return d, err
}

func endBefore(phase rolelease.BoundaryPhase) func(r *claimRig, read rolelease.LeaseRead, req rolelease.BoundaryRequest) (rolelease.BoundaryDecision, error) {
	return func(r *claimRig, read rolelease.LeaseRead, req rolelease.BoundaryRequest) (rolelease.BoundaryDecision, error) {
		if req.Step == rolelease.BoundaryEnd {
			read = rewriteRead(read, func(l *rolelease.Lease) {
				b := l.Active.PendingBoundary
				if (b == nil && phase == "") || (b != nil && b.Phase == phase) {
					l.Active.LegacyConservative = true
					l.Active.PendingBoundary = &rolelease.PendingBoundary{ID: req.ID, Phase: rolelease.BoundaryCaptured, Captured: &rolelease.StreamPosition{StreamID: leaseStream}}
				}
			})
		}
		return clReal().boundary(r, read, req)
	}
}

func crashAfterTheCutAndABoundaryStep(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4))
	cut := cutTo(clPair(4), rolelease.SideRoleService, 0, rolelease.SideListener, 50)
	r.bucket.LoseNextAnswer()
	if _, err := r.cut(cut); !errors.Is(err, rolelease.ErrAnswerLost) {
		return fmt.Errorf("the cut whose answer was lost answers %v", err)
	}
	landed := r.bucket.LastSequence()
	again, err := r.cut(cut)
	if err != nil {
		return err
	}
	a := r.lease().Active
	if again.Outcome != rolelease.CutAlready || r.bucket.LastSequence() != landed || a.Side != rolelease.SideListener || a.SideSeq != 1 || !a.LegacyConservative {
		return fmt.Errorf("after the cut's lost answer the restarted cut answers %q and the lease holds side %s, sequence %d, conservative %t; want already_cut over one landed cut", again.Outcome, a.Side, a.SideSeq, a.LegacyConservative)
	}
	gate := rolelease.BoundaryRequest{ID: keyHash32, Step: rolelease.BoundaryCloseGate}
	r.bucket.LoseNextAnswer()
	if _, err := r.boundary(gate); !errors.Is(err, rolelease.ErrAnswerLost) {
		return fmt.Errorf("the boundary step whose answer was lost answers %v", err)
	}
	landed = r.bucket.LastSequence()
	step, err := r.boundary(gate)
	if err != nil {
		return err
	}
	if b := r.lease().Active.PendingBoundary; step.Outcome != rolelease.BoundaryAlready || r.bucket.LastSequence() != landed || b == nil || b.Phase != rolelease.BoundaryGateClosed {
		return fmt.Errorf("after the gate's lost answer the restarted step answers %q and the lease holds boundary %+v; want already over the closed gate", step.Outcome, b)
	}
	return nil
}

func cutChecksPairSideAndSequence(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(onSide(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4), rolelease.SideListener))
	first := cutTo(clPair(4), rolelease.SideListener, 0, rolelease.SideRoleService, 50)
	d, err := r.cut(first)
	if err != nil {
		return err
	}
	if err := wantOutcome("the first cut", d.Outcome, rolelease.CutApplied); err != nil {
		return err
	}
	if a := r.lease().Active; a.Side != rolelease.SideRoleService || a.SideSeq != 1 || a.AdapterCut == nil || a.AdapterCut.Barrier.Sequence != 50 {
		return fmt.Errorf("the first cut leaves side %s, sequence %d, barrier %+v", a.Side, a.SideSeq, a.AdapterCut)
	}
	before := r.bucket.LastSequence()
	if d, err := r.cut(first); err != nil || d.Outcome != rolelease.CutAlready {
		return fmt.Errorf("the first cut's retry answers %q, %v; want already cut", d.Outcome, err)
	}
	if err := wantNoWrite("the first cut's retry", r, before); err != nil {
		return err
	}
	if d, err := r.cut(cutTo(clPair(4), rolelease.SideRoleService, 1, rolelease.SideListener, 55)); err != nil || d.Outcome != rolelease.CutApplied {
		return fmt.Errorf("the return cut answers %q, %v", d.Outcome, err)
	}
	newest := r.lease()
	before = r.bucket.LastSequence()
	for _, stale := range []rolelease.CutRequest{
		cutTo(clPair(4), rolelease.SideListener, 0, rolelease.SideRoleService, 50),
		cutTo(clPair(3), rolelease.SideListener, 2, rolelease.SideRoleService, 60),
		cutTo(clPair(4), rolelease.SideRoleService, 2, rolelease.SideListener, 60),
	} {
		d, err := r.cut(stale)
		if err != nil {
			return err
		}
		if err := wantOutcome(fmt.Sprintf("a stale cut %+v", stale), d.Outcome, rolelease.CutStale); err != nil {
			return err
		}
	}
	if err := wantNoWrite("the stale cuts", r, before); err != nil {
		return err
	}
	if after := r.lease(); !reflect.DeepEqual(after, newest) {
		return fmt.Errorf("a stale cut overwrote the newer cut: %+v, want %+v", after.Active, newest.Active)
	}
	return nil
}

func fullEvidenceLease(side rolelease.Side) rolelease.Lease {
	lease := evidenceLease(clHolder("ses-a", "proc-a", 1, time.Now()))
	lease.Active.Holder.HandBack = &rolelease.HandBack{AgeBase: rolelease.RecordTime(time.Now())}
	lease.Active.Side = side
	lease.Active.PendingBoundary.Phase = rolelease.BoundaryDrained
	return lease
}

func cutPreservesTheLeaseState(ops leaseOps) error {
	for _, row := range []struct {
		name  string
		lease rolelease.Lease
	}{
		{"a held lease", fullEvidenceLease(rolelease.SideRoleService)},
		{"a vacant lease", vacatedLease(fullEvidenceLease(rolelease.SideRoleService))},
	} {
		r := newClaimRig(ops)
		r.put(row.lease)
		before := r.lease()
		d, err := r.cut(rolelease.CutRequest{Pair: before.Active.Pair, Side: rolelease.SideRoleService, SideSeq: 2, To: rolelease.SideListener, Barrier: rolelease.StreamPosition{StreamID: leaseStream, Sequence: 70}})
		if err != nil {
			return err
		}
		if err := wantOutcome(row.name+"'s cut", d.Outcome, rolelease.CutApplied); err != nil {
			return err
		}
		after := r.lease()
		if a := after.Active; a.Side != rolelease.SideListener || a.SideSeq != 3 || a.AdapterCut.Barrier.Sequence != 70 {
			return fmt.Errorf("%s's cut leaves side %s, sequence %d, barrier %+v", row.name, a.Side, a.SideSeq, a.AdapterCut)
		}
		kept := *after.Active
		kept.Side, kept.SideSeq, kept.AdapterCut = before.Active.Side, before.Active.SideSeq, before.Active.AdapterCut
		if !reflect.DeepEqual(&kept, before.Active) {
			return fmt.Errorf("%s's cut changed more than the side: %+v, want %+v", row.name, kept, *before.Active)
		}
	}
	return nil
}

func cutBarrierSuppliesNoProgress(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(onSide(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4), rolelease.SideListener))
	if err := storeRetainedMail(r, 1, 60); err != nil {
		return err
	}
	before := evidenceOf(r.lease())
	if _, err := r.cut(cutTo(clPair(4), rolelease.SideListener, 0, rolelease.SideRoleService, 60)); err != nil {
		return err
	}
	if after := evidenceOf(r.lease()); !reflect.DeepEqual(after, before) {
		return fmt.Errorf("the cut with barrier 60 moved the projects from %+v to %+v; the unread copies 41 to 60 would be skipped", before, after)
	}
	if progress := r.journal.HandledProgress(); len(progress) != 0 {
		return fmt.Errorf("the cut landed handled progress %+v", progress)
	}
	return nil
}

func cutRacesAClaim(ops leaseOps) error {
	cut := cutTo(clPair(4), rolelease.SideListener, 0, rolelease.SideRoleService, 50)
	claim := hardClaim("ses-b", "proc-b", 2)
	for _, claimFirst := range []bool{true, false} {
		r := newClaimRig(ops)
		r.put(onSide(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4), rolelease.SideListener))
		read := r.read()
		claimed, err := r.ops.claim(r, read, claim)
		if err != nil {
			return err
		}
		cutDecision, err := r.ops.cut(r, read, cut)
		if err != nil {
			return err
		}
		first, second := claimed.Write, cutDecision.Write
		if !claimFirst {
			first, second = second, first
		}
		if err := r.ops.apply(r, first); err != nil {
			return err
		}
		if err := r.ops.apply(r, second); err == nil {
			return fmt.Errorf("with the claim first %t, both writes on one read landed", claimFirst)
		}
		lease := r.lease()
		if claimFirst {
			again, err := r.cut(cut)
			if err != nil {
				return err
			}
			if err := wantOutcome("the cut decided again after the claim landed", again.Outcome, rolelease.CutStale); err != nil {
				return err
			}
			if a := r.lease().Active; a.Side != rolelease.SideListener || a.SideSeq != 0 || a.Pair != clPair(5) {
				return fmt.Errorf("the stale cut left side %s, sequence %d, pair %+v", a.Side, a.SideSeq, a.Pair)
			}
			continue
		}
		if _, err := r.claim(claim); err != nil {
			return err
		}
		after := r.lease().Active
		if after.Side != rolelease.SideRoleService || after.SideSeq != 1 || !reflect.DeepEqual(after.AdapterCut, lease.Active.AdapterCut) || after.Pair != clPair(5) {
			return fmt.Errorf("the claim decided again after the cut leaves side %s, sequence %d, barrier %+v, pair %+v", after.Side, after.SideSeq, after.AdapterCut, after.Pair)
		}
	}
	return nil
}

func cutRacesAReceipt(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(onSide(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4), rolelease.SideListener))
	read := r.read()
	c, err := roleCopy(r, clProject, 44, time.Now())
	if err != nil {
		return err
	}
	req := rolelease.ReceiptRequest{
		Session: "ses-a", ClientInstanceID: "proc-a", Pair: clPair(4), Scope: succScope(clProject), Project: clProject, PublicationID: c.PublicationID, Sequence: 44,
	}
	record := recordNaming(c, clProject)
	evidence := copyEvidence{Stored: &c, Record: &record}
	decided, err := plainReceipt(read, req, evidence, rolelease.PrefixScan{})
	if err != nil {
		return err
	}
	scan, err := r.scanPage(decided.Scan)
	if err != nil {
		return err
	}
	if decided, err = plainReceipt(read, req, evidence, scan); err != nil || decided.Write == nil {
		return fmt.Errorf("the receipt decided before the cut answers %q %v", decided.Outcome, err)
	}
	receipt := decided.Write
	if _, err := r.cut(cutTo(clPair(4), rolelease.SideListener, 0, rolelease.SideRoleService, 50)); err != nil {
		return err
	}
	if err := r.ops.apply(r, receipt); err == nil {
		return fmt.Errorf("a receipt decided before the cut landed over it")
	}
	if err := r.ops.receipt(r, clReceipt{"ses-a", "proc-a", clPair(4), clProject, 44}); err != nil {
		return err
	}
	a := r.lease().Active
	if a.Side != rolelease.SideRoleService || a.SideSeq != 1 || a.AdapterCut.Barrier.Sequence != 50 || a.Projects[clProject].Handled != 44 {
		return fmt.Errorf("the receipt after the cut leaves side %s, sequence %d, barrier %+v, handled %d", a.Side, a.SideSeq, a.AdapterCut, a.Projects[clProject].Handled)
	}
	return nil
}

func conservativeLease() rolelease.Lease {
	lease := onSide(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4), rolelease.SideListener)
	lease.Active.LegacyConservative = true
	return lease
}

func boundary(id string, step rolelease.BoundaryStep) rolelease.BoundaryRequest {
	return rolelease.BoundaryRequest{ID: id, Step: step}
}

func capture(id string, sequence uint64) rolelease.BoundaryRequest {
	return rolelease.BoundaryRequest{ID: id, Step: rolelease.BoundaryCapture, Captured: rolelease.StreamPosition{StreamID: leaseStream, Sequence: sequence}}
}

func wantBoundaryStep(r *claimRig, what string, req rolelease.BoundaryRequest, want rolelease.BoundaryOutcome) error {
	before := r.bucket.LastSequence()
	d, err := r.boundary(req)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := wantOutcome(what, d.Outcome, want); err != nil {
		return err
	}
	if want != rolelease.BoundaryApplied {
		return wantNoWrite(what, r, before)
	}
	return nil
}

func wantBoundary(what string, lease rolelease.Lease, conservative bool, phase rolelease.BoundaryPhase) error {
	a := lease.Active
	got := rolelease.BoundaryPhase("")
	if a.PendingBoundary != nil {
		got = a.PendingBoundary.Phase
	}
	if a.LegacyConservative != conservative || got != phase {
		return fmt.Errorf("%s leaves conservatism %t and boundary %q; want %t and %q", what, a.LegacyConservative, got, conservative, phase)
	}
	return nil
}

func boundaryPhasesAreStrict(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(conservativeLease())
	steps := []struct {
		what  string
		req   rolelease.BoundaryRequest
		want  rolelease.BoundaryOutcome
		phase rolelease.BoundaryPhase
	}{
		{"a drain before the gate", boundary(keyHash32, rolelease.BoundaryDrain), rolelease.BoundaryRefused, ""},
		{"a capture before the gate", capture(keyHash32, 60), rolelease.BoundaryRefused, ""},
		{"the gate's close", boundary(keyHash32, rolelease.BoundaryCloseGate), rolelease.BoundaryApplied, rolelease.BoundaryGateClosed},
		{"the gate's close again", boundary(keyHash32, rolelease.BoundaryCloseGate), rolelease.BoundaryAlready, rolelease.BoundaryGateClosed},
		{"another boundary's gate", boundary(leaseNonce, rolelease.BoundaryCloseGate), rolelease.BoundaryRefused, rolelease.BoundaryGateClosed},
		{"a capture before the drain", capture(keyHash32, 60), rolelease.BoundaryRefused, rolelease.BoundaryGateClosed},
		{"an end before the drain", boundary(keyHash32, rolelease.BoundaryEnd), rolelease.BoundaryRefused, rolelease.BoundaryGateClosed},
		{"the drain", boundary(keyHash32, rolelease.BoundaryDrain), rolelease.BoundaryApplied, rolelease.BoundaryDrained},
		{"another boundary's drain", boundary(leaseNonce, rolelease.BoundaryDrain), rolelease.BoundaryRefused, rolelease.BoundaryDrained},
		{"an end before the capture", boundary(keyHash32, rolelease.BoundaryEnd), rolelease.BoundaryRefused, rolelease.BoundaryDrained},
		{"the capture of L", capture(keyHash32, 60), rolelease.BoundaryApplied, rolelease.BoundaryCaptured},
		{"the capture again", capture(keyHash32, 60), rolelease.BoundaryAlready, rolelease.BoundaryCaptured},
		{"another capture of the same boundary", capture(keyHash32, 61), rolelease.BoundaryRefused, rolelease.BoundaryCaptured},
	}
	for _, s := range steps {
		if err := wantBoundaryStep(r, s.what, s.req, s.want); err != nil {
			return err
		}
		if err := wantBoundary(s.what, r.lease(), true, s.phase); err != nil {
			return err
		}
	}
	if l := r.lease().Active.PendingBoundary.Captured; l == nil || *l != (rolelease.StreamPosition{StreamID: leaseStream, Sequence: 60}) {
		return fmt.Errorf("the capture holds L %+v; want 60 of stream %s", l, leaseStream)
	}
	before := r.lease()
	end := rolelease.BoundaryRequest{ID: keyHash32, Step: rolelease.BoundaryEnd, Projects: []string{"NEW"}}
	if err := wantBoundaryStep(r, "the end", end, rolelease.BoundaryApplied); err != nil {
		return err
	}
	after := r.lease()
	if err := wantBoundary("the end", after, false, ""); err != nil {
		return err
	}
	for project, state := range after.Active.Projects {
		was := before.Active.Projects[project]
		if state.ExposedThrough != max(was.ExposedThrough, 60) || state.UncertainThrough != max(was.UncertainThrough, 60) || state.Handled != was.Handled || state.Floor != was.Floor {
			return fmt.Errorf("the end leaves project %s at %+v from %+v; want E and K raised to at least L 60 and nothing else moved", project, state, was)
		}
	}
	if state, ok := after.Active.Projects["NEW"]; !ok || state.StreamID != leaseStream || state.ExposedThrough != 60 || state.UncertainThrough != 60 {
		return fmt.Errorf("the end leaves the captured project NEW at %+v; want E and K at L 60", state)
	}

	r = newClaimRig(ops)
	other := conservativeLease()
	state := other.Active.Projects[clOther]
	state.StreamID = leaseStream2
	other.Active.Projects[clOther] = state
	r.put(other)
	for _, req := range []rolelease.BoundaryRequest{boundary(keyHash32, rolelease.BoundaryCloseGate), boundary(keyHash32, rolelease.BoundaryDrain), capture(keyHash32, 60)} {
		if err := wantBoundaryStep(r, fmt.Sprintf("step %s with a project of another stream history", req.Step), req, rolelease.BoundaryApplied); err != nil {
			return err
		}
	}
	if err := wantBoundaryStep(r, "an end over a project of another stream history", boundary(keyHash32, rolelease.BoundaryEnd), rolelease.BoundaryRefused); err != nil {
		return err
	}
	if err := wantBoundary("an end over a project of another stream history", r.lease(), true, rolelease.BoundaryCaptured); err != nil {
		return err
	}
	if err := wantBoundaryStep(r, "the abort", boundary(keyHash32, rolelease.BoundaryAbort), rolelease.BoundaryApplied); err != nil {
		return err
	}
	return wantBoundary("the abort", r.lease(), true, "")
}

func failedCaptureKeepsConservatism(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(conservativeLease())
	for _, req := range []rolelease.BoundaryRequest{boundary(keyHash32, rolelease.BoundaryCloseGate), boundary(keyHash32, rolelease.BoundaryDrain)} {
		if err := wantBoundaryStep(r, fmt.Sprintf("the %s step", req.Step), req, rolelease.BoundaryApplied); err != nil {
			return err
		}
	}
	if err := wantBoundaryStep(r, "an end with no capture", boundary(keyHash32, rolelease.BoundaryEnd), rolelease.BoundaryRefused); err != nil {
		return err
	}
	if err := wantBoundary("an end with no capture", r.lease(), true, rolelease.BoundaryDrained); err != nil {
		return err
	}
	if err := wantBoundaryStep(r, "the abort of the unfinished boundary", boundary(keyHash32, rolelease.BoundaryAbort), rolelease.BoundaryApplied); err != nil {
		return err
	}
	return wantBoundary("the abort of the unfinished boundary", r.lease(), true, "")
}

func holderTransitionPreservesUncertainty(ops leaseOps) error {
	for _, row := range []struct {
		name   string
		change func(r *claimRig) error
		holder string
	}{
		{"a hard claim by another session", func(r *claimRig) error { _, err := r.claim(hardClaim("ses-b", "proc-b", 2)); return err }, "ses-b"},
		{"the holder's release", func(r *claimRig) error { _, err := r.release(laneRelease("ses-a", "proc-a", clPair(4))); return err }, ""},
	} {
		r := newClaimRig(ops)
		r.put(fullEvidenceLease(rolelease.SideRoleService))
		before := r.lease()
		if err := row.change(r); err != nil {
			return err
		}
		after := r.lease()
		for project, state := range after.Active.Projects {
			was := before.Active.Projects[project]
			if state.Owner != nil || state.ExposedThrough != was.ExposedThrough || state.UncertainThrough != max(was.UncertainThrough, was.ExposedThrough) {
				return fmt.Errorf("%s leaves project %s at E %d K %d owner %+v; want E %d, K %d and no owner",
					row.name, project, state.ExposedThrough, state.UncertainThrough, state.Owner, was.ExposedThrough, max(was.UncertainThrough, was.ExposedThrough))
			}
		}
		if err := wantHolder(row.name, after, row.holder, "proc-b"); err != nil {
			return err
		}
		want := vacatedLease(before)
		want.Active.Holder = after.Active.Holder
		if !reflect.DeepEqual(after, want) {
			return fmt.Errorf("%s changed more than the holder, the count, K and O: %+v, want %+v", row.name, *after.Active, *want.Active)
		}
	}
	return nil
}

func frozenReadState(r *claimRig, seq uint64) (rolelease.ReadState, error) {
	c, err := r.mailbox.Get(context.Background(), seq)
	if err != nil {
		return "", err
	}
	lease := r.lease()
	state := lease.Active.Projects[clProject]
	state.Pending, state.Floor = nil, max(state.Floor, seq-1)
	lease.Active.Projects[clProject] = state
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		return "", err
	}
	read := rolelease.LeaseRead{Key: r.key, Found: true, Entry: rolelease.Entry{Key: r.key, Value: value, Revision: r.revision()}}
	d, err := r.decideExpiry(read, c, clProject, rolelease.ExpiryDeadline(c, nil))
	if err != nil || d.Notice == nil {
		return "", fmt.Errorf("the expiry of the copy %d decided %q: %v", seq, d.Outcome, err)
	}
	return d.Notice.ReadState, nil
}

func wantCovered(what string, r *claimRig, seq uint64) error {
	state, err := frozenReadState(r, seq)
	if err != nil {
		return err
	}
	if state != rolelease.ReadUnknown {
		return fmt.Errorf("after %s the expiry of the copy %d shown on a path that takes no input claim freezes read state %q: %+v", what, seq, state, r.lease().Active)
	}
	return nil
}

func handOverToACoordinator(r *claimRig, seq uint64) error {
	steps := []rolelease.BoundaryRequest{
		boundary(keyHash32, rolelease.BoundaryCloseGate),
		boundary(keyHash32, rolelease.BoundaryDrain),
		capture(keyHash32, seq),
	}
	for _, req := range steps {
		if _, err := r.boundary(boundary(keyHash32, rolelease.BoundaryEnd)); err != nil {
			return err
		}
		if err := wantCovered("an early end", r, seq); err != nil {
			return err
		}
		if err := wantBoundaryStep(r, fmt.Sprintf("the %s step", req.Step), req, rolelease.BoundaryApplied); err != nil {
			return err
		}
		if err := wantCovered(fmt.Sprintf("the %s step", req.Step), r, seq); err != nil {
			return err
		}
	}
	if err := wantBoundaryStep(r, "the end", boundary(keyHash32, rolelease.BoundaryEnd), rolelease.BoundaryApplied); err != nil {
		return err
	}
	if err := wantBoundary("the end", r.lease(), false, ""); err != nil {
		return err
	}
	return wantCovered("the end", r, seq)
}

func nonClaimingPathAcrossACut(ops leaseOps) error {
	r := newClaimRig(ops)
	lease := conservativeLease()
	r.put(lease)
	const shown = 60
	if err := storeRetainedMail(r, 1, shown); err != nil {
		return err
	}
	if _, err := r.cut(cutTo(clPair(4), rolelease.SideListener, 0, rolelease.SideRoleService, shown)); err != nil {
		return err
	}
	if err := wantCovered("the cut to native transport", r, shown); err != nil {
		return err
	}
	if _, err := r.claim(softClaim("ses-a", "proc-a", 2)); err != nil {
		return err
	}
	if err := wantCovered("the holder's claim through an activated coordinator", r, shown); err != nil {
		return err
	}
	return handOverToACoordinator(r, shown)
}

func nonClaimingPathAcrossAHolderChange(ops leaseOps) error {
	r := newClaimRig(ops)
	lease := clHeld(clHolder("ses-c", "proc-c", 1, time.Now()), 4)
	r.put(lease)
	nonClaiming := hardClaim("ses-a", "proc-a", 2)
	nonClaiming.Coordinator = false
	if _, err := r.claim(nonClaiming); err != nil {
		return err
	}
	if !r.lease().Active.LegacyConservative {
		return fmt.Errorf("a holder whose path takes no input claim holds the role without legacy conservatism")
	}
	const shown = 60
	if err := storeRetainedMail(r, 1, shown); err != nil {
		return err
	}
	if _, err := r.claim(hardClaim("ses-b", "proc-b", 3)); err != nil {
		return err
	}
	if err := wantCovered("the holder change to an activated coordinator", r, shown); err != nil {
		return err
	}
	if err := wantHolder("the holder change", r.lease(), "ses-b", "proc-b"); err != nil {
		return err
	}
	return handOverToACoordinator(r, shown)
}

func TestAnUndecidedRoleTakesNoRouteAndNoCut(t *testing.T) {
	type impl struct {
		route    func(read rolelease.LeaseRead, call rolelease.NoLeaseCall, firstUseMoves bool) (rolelease.SendRouteDecision, error)
		cut      func(read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error)
		boundary func(read rolelease.LeaseRead, req rolelease.BoundaryRequest) (rolelease.BoundaryDecision, error)
	}
	real := impl{route: rolelease.DecideSendRoute, cut: rolelease.DecideAdapterCut, boundary: rolelease.DecideLegacyBoundary}
	rows := []recRow[impl]{{"marked-and-bare", func(i impl) error {
		var errs []error
		for _, form := range []string{"marked", "bare"} {
			errs = append(errs, copyRun(func(_ context.Context, w *copyWorld) error {
				w.change(func(a *rolelease.Active) { a.LegacyConservative = true })
				pair := w.lease().Active.Pair
				w.closeAs(form)
				route, routeErr := i.route(w.read(), rolelease.NoLeaseCall{}, false)
				cut, cutErr := i.cut(w.read(), cutTo(pair, rolelease.SideRoleService, 0, rolelease.SideListener, 50))
				gate, gateErr := i.boundary(w.read(), rolelease.BoundaryRequest{ID: s3Hex(0x51), Step: rolelease.BoundaryCloseGate})
				return errors.Join(routeErr, cutErr, gateErr, s2Expect(route.Route == rolelease.RouteUnavailable && route.NoLease == nil, "%s: a send takes the route %q", form, route.Route),
					s2Expect(cut.Write == nil, "%s: the cut answers %q and writes", form, cut.Outcome), s2Expect(gate.Write == nil, "%s: the boundary answers %q and writes", form, gate.Outcome))
			}))
		}
		return errors.Join(errs...)
	}}}
	recRunRows(t, real, rows, []recFault[impl]{
		{"route-on-the-active-state-alone", "marked-and-bare", impl{cut: real.cut, boundary: real.boundary, route: func(read rolelease.LeaseRead, call rolelease.NoLeaseCall, firstUseMoves bool) (rolelease.SendRouteDecision, error) {
			if r, err := read.Record(); err != nil || r.State == rolelease.RecordActive {
				return rolelease.SendRouteDecision{Route: rolelease.RouteCanonical}, err
			}
			return rolelease.DecideSendRoute(read, call, firstUseMoves)
		}}},
	})
}
