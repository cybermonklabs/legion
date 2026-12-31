package rolelease

import "github.com/sjawhar/envoy/listenerwire/native"

// Standing says whether a session may act as the holder of a role.
type Standing uint8

const (
	StandingHeld Standing = iota + 1
	StandingSuperseded
	StandingClaimAgain
)

// MayAct says whether a session may read the role's mail, confirm, refuse or release under epoch. The
// lease has to name both. A role without a lease is answered with StandingClaimAgain, so that no agent
// takes a lost lease for a lost role. It never looks at the presence.
func MayAct(f Facts, by Caller, epoch uint64) Standing {
	switch h := f.Lease.Holder; {
	case f.Lease.None():
		return StandingClaimAgain
	case h != nil && h.Session == by.Session && f.Lease.Epoch == epoch:
		return StandingHeld
	}
	return StandingSuperseded
}

// ReadHolder says who holds the role. To a session, a holder whose session it may not see is no lease.
//
// A daemon and Dispatch take "no lease" as "nobody has claimed the role". So no holder is hidden from
// them, a daemon asks about the projects of its own token alone, and until the agents at work have
// claimed again after a loss of the leases, a role without one is unavailable.
func ReadHolder(f Facts, by Caller, public Public) native.RoleLeaseRead {
	later := native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: retryAfterMs}
	if by.Kind == CallerDaemon {
		public = func(string) Answer { return No }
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
	switch h := f.Held(); {
	case !h.Holds && f.Lease.None():
		return none
	case !h.Holds:
		return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: f.Lease.Epoch}
	case !by.seesSession(*h.Holder):
		return none
	case h.State == "":
		return later
	default:
		return native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: f.tell(h, by), HolderEpoch: h.Epoch}
	}
}
