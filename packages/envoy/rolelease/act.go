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

// MayAct says whether a session may read the role's mail, confirm, refuse or release under epoch. The
// lease has to name both. A role without a lease is answered with StandingClaimAgain, so that no agent
// takes a lost lease for a lost role. It looks at the mark only if a key names another session, and
// never at the presence. A call that came through a listener whose ceiling leaves the role's project out
// gets StandingUnknown: that listener learns nothing, and the session keeps its role.
func MayAct(f Facts, by Caller, epoch uint64) Standing {
	if !by.Reaches(f.Lease.Role.Project) {
		return StandingUnknown
	}
	if h := f.Lease.Holder; !f.Lease.None() {
		if h != nil && h.Session == by.Session && f.Lease.Epoch == epoch {
			return StandingHeld
		}
		return StandingSuperseded
	}
	if f.Key == nil || f.Key.Session == by.Session {
		return StandingClaimAgain
	}
	switch f.Mark.keepsKey(f.Now) {
	case Yes:
		return StandingSuperseded
	case No:
		return StandingClaimAgain
	}
	return StandingUnknown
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

// ReadHolder says who holds the role. To a session, a holder that it may not hear of is no lease, and so
// is a role that a key keeps for the session itself. A session hears of a holder if it sees one of that
// holder's projects. A holder whose token names no project is hidden only by a ceiling, and one whose
// projects nobody knows is hidden from every other session.
//
// A daemon and Dispatch take "no lease" as "nobody has claimed the role". So no holder is hidden from
// them, a daemon asks about the projects of its own token alone, never about a role with no project, and
// until the agents at work have claimed again after a loss of the leases, a role without one is unavailable.
//
// A listener that names nobody is answered as a session that sees the public projects alone.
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
	switch by.Sees(f.Lease.Role.Project, public) {
	case No:
		return native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}
	case Unknown:
		return later
	}
	none := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
	if by.Kind != CallerSession && f.justLost() {
		none = later
	}
	by = by.hearsHolders()
	h := f.Held()
	switch {
	case h.Holds == No && f.Lease.None(), h.ByKey && h.Holder.Session == by.Session:
		return none
	case h.Holds == No:
		return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: f.Lease.Epoch}
	case h.Holds == Unknown:
		return later
	}
	switch sight := by.seesSession(*h.Holder, public); {
	case sight == No:
		return none
	case sight == Unknown, h.shown() == "":
		return later
	}
	return native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: f.leaseHolder(h), HolderEpoch: h.Epoch}
}
