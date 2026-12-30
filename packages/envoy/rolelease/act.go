package rolelease

import "github.com/sjawhar/envoy/listenerwire/native"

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
// never at the presence.
func MayAct(f Facts, by Caller, epoch uint64) Standing {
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

// LeaseNotAllowed answers a read of the holder for a caller that does not see the role's project. It
// says nothing about the role.
const LeaseNotAllowed native.LeaseResult = "not_allowed"

// ReadHolder says who holds the role. A holder whose session the caller may not see is no lease, and
// so is a role that a key keeps for the caller's own session.
func ReadHolder(f Facts, by Caller, public Public) native.RoleLeaseRead {
	later := native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: retryAfterMs}
	switch by.Sees(f.Lease.Role.Project, public) {
	case No:
		return native.RoleLeaseRead{Result: LeaseNotAllowed}
	case Unknown:
		return later
	}
	none := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
	switch h := f.Held(); {
	case h.Holds == No && f.Lease.None(), h.ByKey && h.Holder.Session == by.Session:
		return none
	case h.Holds == No:
		return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: f.Lease.Epoch}
	case h.Holds == Unknown:
		return later
	case !by.seesSession(*h.Holder):
		return none
	case h.State == "":
		return later
	default:
		return native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: f.tell(h, by), HolderEpoch: h.Epoch}
	}
}
