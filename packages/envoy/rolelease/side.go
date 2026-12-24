package rolelease

import "fmt"

// SendRoute is the path that a role send takes.
type SendRoute string

// The send routes. Canonical is the role's one canonical mailbox, whichever adapter side serves
// the role; NoLease is a confirmed absence, whose NoLeaseDecision says the way; Unavailable is an
// Activating lease or a read with no confirmed absence.
const (
	RouteCanonical   SendRoute = "canonical"
	RouteNoLease     SendRoute = "no_lease"
	RouteUnavailable SendRoute = "unavailable"
)

// SendRouteDecision is a send route and, for a confirmed absence, its NoLeaseDecision.
type SendRouteDecision struct {
	Route   SendRoute
	NoLease *NoLeaseDecision
}

// DecideSendRoute routes a role send by a read of the role's lease. Every Active lease, held or
// vacant, on either adapter side, routes to the canonical mailbox, never to the no-lease
// executor; only a confirmed absence yields the NoLeaseDecision that DecideNoLease gives call.
func DecideSendRoute(read LeaseRead, call NoLeaseCall, firstUseMoves bool) (SendRouteDecision, error) {
	r, gate, err := read.gate()
	if err != nil {
		return SendRouteDecision{}, err
	}
	switch gate {
	case MutationLeased:
		return SendRouteDecision{Route: RouteCanonical}, nil
	case MutationNoLease:
		directive := DecideNoLease(leaseRole(r.Key), call, firstUseMoves)
		return SendRouteDecision{Route: RouteNoLease, NoLease: &directive}, nil
	default:
		return SendRouteDecision{Route: RouteUnavailable}, nil
	}
}

// CutRequest is one adapter cut: the holder pair, side and side sequence that the cut read, the
// side it gives the role, and the canonical mailbox position that it records as its barrier.
type CutRequest struct {
	Pair    Pair
	Side    Side
	SideSeq uint64
	To      Side
	Barrier StreamPosition
}

// CutOutcome is the outcome of an adapter cut decision.
type CutOutcome string

// The cut outcomes. Already is the cut's own earlier write, found again after a lost answer;
// Stale refuses a cut whose pair, side or side sequence the lease no longer holds.
const (
	CutApplied     CutOutcome = "cut"
	CutAlready     CutOutcome = "already_cut"
	CutStale       CutOutcome = "stale"
	CutNoLease     CutOutcome = "no_lease"
	CutUnavailable CutOutcome = "unavailable"
)

// CutDecision is an adapter cut decision: its outcome, the compare-and-set on the revision read
// (nil when it writes nothing), and the record that the write commits or the current record.
type CutDecision struct {
	Outcome CutOutcome
	Write   *Batch
	Lease   *Lease
}

// DecideAdapterCut decides one adapter cut on a read of the role's lease, held or vacant. The cut
// lands only where the lease still holds the pair, side and side sequence that it read: it gives
// the role the new side, raises SideSeq by one and records the typed barrier, and keeps the
// holder, the pair, every project's evidence and every other field. The barrier is no receipt and
// no read floor. A cut to the listener side holds the role under legacy conservatism; no cut ends
// it.
func DecideAdapterCut(read LeaseRead, req CutRequest) (CutDecision, error) {
	if (req.To != SideListener && req.To != SideRoleService) || req.To == req.Side {
		return CutDecision{}, fmt.Errorf("%w: a cut from side %q to side %q", ErrInvalidRequest, req.Side, req.To)
	}
	r, gate, err := read.gate()
	if err != nil {
		return CutDecision{}, err
	}
	switch gate {
	case MutationNoLease:
		return CutDecision{Outcome: CutNoLease}, nil
	case MutationUnavailable:
		return CutDecision{Outcome: CutUnavailable}, nil
	}
	current := r.Lease
	a := current.Active
	switch {
	case a.Pair != req.Pair:
		return CutDecision{Outcome: CutStale, Lease: &current}, nil
	case a.Side == req.To && a.SideSeq == req.SideSeq+1 && a.AdapterCut != nil && a.AdapterCut.Barrier == req.Barrier:
		return CutDecision{Outcome: CutAlready, Lease: &current}, nil
	case a.Side != req.Side || a.SideSeq != req.SideSeq:
		return CutDecision{Outcome: CutStale, Lease: &current}, nil
	}
	cut := a.clone()
	cut.Side, cut.SideSeq, cut.AdapterCut = req.To, a.SideSeq+1, &AdapterCut{Barrier: req.Barrier}
	if req.To == SideListener {
		cut.LegacyConservative = true
	}
	next := r.with(cut)
	write, err := r.write(WriteAdapterCut, next)
	if err != nil {
		return CutDecision{}, err
	}
	return CutDecision{Outcome: CutApplied, Write: write, Lease: &next}, nil
}

// BoundaryStep is one step of a pending legacy exposure boundary.
type BoundaryStep string

// The boundary steps, in their order: the old exposure gate closed, every registered issuer
// drained, the leader upper sequence L captured with its stream identity, and the end of legacy
// conservatism. An abort drops the pending boundary and keeps conservatism.
const (
	BoundaryCloseGate BoundaryStep = "close_gate"
	BoundaryDrain     BoundaryStep = "drain"
	BoundaryCapture   BoundaryStep = "capture"
	BoundaryEnd       BoundaryStep = "end"
	BoundaryAbort     BoundaryStep = "abort"
)

// BoundaryRequest is one boundary step that its driver certifies: the boundary's id, the step,
// for a capture the captured L, and for the end the projects whose copies at or below L the end
// covers besides those the lease holds.
type BoundaryRequest struct {
	ID       string
	Step     BoundaryStep
	Captured StreamPosition
	Projects []string
}

// BoundaryOutcome is the outcome of a boundary decision.
type BoundaryOutcome string

// The boundary outcomes. Already is the same step found landed; Refused is a step out of order,
// of another boundary, or an end that cannot cover every project through L.
const (
	BoundaryApplied     BoundaryOutcome = "applied"
	BoundaryAlready     BoundaryOutcome = "already"
	BoundaryRefused     BoundaryOutcome = "refused"
	BoundaryNoLease     BoundaryOutcome = "no_lease"
	BoundaryUnavailable BoundaryOutcome = "unavailable"
)

// BoundaryDecision is a boundary decision: its outcome, the compare-and-set on the revision read
// (nil when it writes nothing), and the record that the write commits or the current record.
type BoundaryDecision struct {
	Outcome BoundaryOutcome
	Write   *Batch
	Lease   *Lease
}

// DecideLegacyBoundary decides one step of the pending legacy exposure boundary on a read of the
// role's lease. The gate closes only under legacy conservatism with no other boundary pending;
// the drain follows only the gate, and the capture of L only the drain, each of the same
// boundary. Only the end of a captured boundary ends legacy conservatism, and only where every
// project the lease holds is of L's stream identity: in one compare-and-set it raises E and K of
// each such project, and of each project the request names, to at least L's sequence, and drops
// the boundary. An unfinished or failed capture keeps conservatism.
func DecideLegacyBoundary(read LeaseRead, req BoundaryRequest) (BoundaryDecision, error) {
	if !isNonce(req.ID) {
		return BoundaryDecision{}, fmt.Errorf("%w: the boundary id %q is not 32 lowercase hex characters", ErrInvalidRequest, req.ID)
	}
	r, gate, err := read.gate()
	if err != nil {
		return BoundaryDecision{}, err
	}
	switch gate {
	case MutationNoLease:
		return BoundaryDecision{Outcome: BoundaryNoLease}, nil
	case MutationUnavailable:
		return BoundaryDecision{Outcome: BoundaryUnavailable}, nil
	}
	current := r.Lease
	settled := func(outcome BoundaryOutcome) (BoundaryDecision, error) {
		return BoundaryDecision{Outcome: outcome, Lease: &current}, nil
	}
	a := current.Active
	b := a.PendingBoundary
	same := b != nil && b.ID == req.ID
	next := a.clone()
	switch req.Step {
	case BoundaryCloseGate:
		switch {
		case same:
			return settled(BoundaryAlready)
		case !a.LegacyConservative || b != nil:
			return settled(BoundaryRefused)
		}
		next.PendingBoundary = &PendingBoundary{ID: req.ID, Phase: BoundaryGateClosed}
	case BoundaryDrain:
		switch {
		case same && b.Phase != BoundaryGateClosed:
			return settled(BoundaryAlready)
		case !same:
			return settled(BoundaryRefused)
		}
		next.PendingBoundary = &PendingBoundary{ID: req.ID, Phase: BoundaryDrained}
	case BoundaryCapture:
		switch {
		case same && b.Phase == BoundaryCaptured && *b.Captured == req.Captured:
			return settled(BoundaryAlready)
		case !same || b.Phase != BoundaryDrained:
			return settled(BoundaryRefused)
		}
		captured := req.Captured
		next.PendingBoundary = &PendingBoundary{ID: req.ID, Phase: BoundaryCaptured, Captured: &captured}
	case BoundaryEnd:
		if !same || b.Phase != BoundaryCaptured {
			return settled(BoundaryRefused)
		}
		l := *b.Captured
		for _, state := range a.Projects {
			if state.StreamID != l.StreamID {
				return settled(BoundaryRefused)
			}
		}
		for _, project := range req.Projects {
			if _, held := next.Projects[project]; !held {
				next.Projects[project] = ProjectState{StreamID: l.StreamID}
			}
		}
		for project, state := range next.Projects {
			state.ExposedThrough = max(state.ExposedThrough, l.Sequence)
			state.UncertainThrough = max(state.UncertainThrough, l.Sequence)
			next.Projects[project] = state
		}
		next.LegacyConservative, next.PendingBoundary = false, nil
	case BoundaryAbort:
		if !same {
			return settled(BoundaryRefused)
		}
		next.PendingBoundary = nil
	default:
		return BoundaryDecision{}, fmt.Errorf("%w: %q is no boundary step", ErrInvalidRequest, req.Step)
	}
	lease := r.with(next)
	write, err := r.write(WriteLegacyBoundary, lease)
	if err != nil {
		return BoundaryDecision{}, err
	}
	return BoundaryDecision{Outcome: BoundaryApplied, Write: write, Lease: &lease}, nil
}
