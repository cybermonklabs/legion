package rolelease

import (
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Standing says whether a session may act as the holder of a role.
type Standing uint8

const (
	// StandingUnknown is answered as unavailable.
	StandingUnknown Standing = iota
	StandingHeld
	StandingSuperseded
	StandingClaimAgain
)

// MayAct says whether a session may confirm a message of the role under epoch. MayDecide builds on it for the
// other calls of a holder. The lease has to name both the session and the epoch. A role without a lease is answered with StandingClaimAgain, so that no agent
// takes a lost lease for a lost role. It never looks at the presence. A call that came through a listener whose
// ceiling leaves the role's project out gets StandingUnknown: that listener learns nothing, and the session
// keeps its role.
func MayAct(f Facts, by Caller, epoch uint64) Standing {
	if !by.Reaches(f.Lease.Role.Project) {
		return StandingUnknown
	}
	switch h := f.Lease.Holder; {
	case f.Lease.None():
		return StandingClaimAgain
	case h != nil && h.Session == by.Session && f.Lease.Epoch == epoch:
		return StandingHeld
	}
	return StandingSuperseded
}

// MayDecide is MayAct for a read of the mail, a refusal and a release. Once a holder has claimed at the
// service by itself, such a call through a listener is superseded: it comes from an older client of the
// session, which could refuse what the newer one takes, or give up its role. A receipt still counts, since
// the older client has handled that message.
func MayDecide(f Facts, by Caller, epoch uint64) Standing {
	standing := MayAct(f, by, epoch)
	if standing == StandingHeld && by.Context == "" && f.Lease.Holder.Context != "" {
		return StandingSuperseded
	}
	return standing
}

// ReadHolder says who holds the role. To a session, a holder that it may not hear of is no lease. A session hears
// of a holder if it sees one of that holder's projects. A holder whose token names no project is hidden only by a
// ceiling, and one whose projects nobody knows is hidden from every other session. The holder itself hears of its
// hold also once it no longer sees the project, unless the listener that passed the call on does not serve it: it
// can have missed the answer of its claim, and it needs the epoch to release the role.
//
// A daemon and Dispatch take "no lease" as "nobody has claimed the role". So no holder is hidden from
// them, a daemon asks about the projects of its own token alone, never about a role with no project, and
// until the agents at work have claimed again after a loss of the leases, a role without one is unavailable.
//
// A listener that names nobody is answered as a session that sees the public projects alone.
//
// A session that sees the role's project hears unavailable with the lease's epoch if somebody holds the role and it is
// unknown whether that holder runs or whether the session sees it: Claim grants a hard claim over that epoch in both
// cases, so the session need not wait with one. Unavailable without an epoch says nothing of a holder. A daemon and
// Dispatch hear no epoch, because a released daemon refuses the field.
func ReadHolder(f Facts, by Caller, public Public) native.RoleLeaseRead {
	later := native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: retryAfterMs}
	switch by.Kind {
	case CallerDaemon:
		if !slices.Contains(by.Projects, f.Lease.Role.Project) {
			return native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}
		}
	case CallerListener:
		by = Caller{Kind: CallerSession, Ceiling: by.Ceiling}
	}
	h := f.Held()
	itself := by.Kind == CallerSession && h.Holds && h.Holder.Session == by.Session && by.Reaches(f.Lease.Role.Project)
	switch sees := by.Sees(f.Lease.Role.Project, public); {
	case itself:
	case sees == No:
		return native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}
	case sees == Unknown:
		return later
	}
	none := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
	if by.Kind != CallerSession && f.justLost() {
		none = later
	}
	switch {
	case !h.Holds && f.Lease.None():
		return none
	case !h.Holds:
		return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: f.Lease.Epoch}
	}
	switch sight := by.seesSession(*h.Holder, public); {
	case sight == No:
		return none
	case sight == Unknown, h.State == "":
		if by.Kind == CallerSession {
			later.HolderEpoch = h.Epoch
		}
		return later
	}
	return native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: f.leaseHolder(h), HolderEpoch: h.Epoch}
}
