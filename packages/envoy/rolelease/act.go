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
	switch f.keepsKey() {
	case Yes:
		return StandingSuperseded
	case No:
		return StandingClaimAgain
	}
	return StandingUnknown
}

// ReadHolder says who holds the role. To a session, a holder whose session it may not see is no lease,
// and so is a role that a key keeps for the session itself. The session that the lease names hears so also
// once it no longer sees the project: it can have missed the answer of its claim, and it needs the epoch to
// release the role.
//
// A daemon and Dispatch take "no lease" as "nobody has claimed the role". So no holder is hidden from
// them, a daemon asks about the projects of its own token alone, and until the agents at work have
// claimed again after a loss of the leases, a role without one is unavailable.
func ReadHolder(f Facts, by Caller, public Public) native.RoleLeaseRead {
	later := native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: retryAfterMs}
	if by.Kind == CallerDaemon {
		public = func(string) Answer { return No }
	}
	h := f.Held()
	itself := by.Kind == CallerSession && h.Holds == Yes && !h.ByKey && h.Holder.Session == by.Session
	switch sees := by.Sees(f.Lease.Role.Project, public); {
	case itself:
	case sees == No:
		return native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}
	case sees == Unknown:
		return later
	}
	none := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
	if by.Kind != CallerSession {
		by.SeesAll = true
		if f.justLost() {
			none = later
		}
	}
	switch {
	case h.Holds == No && f.Lease.None(), h.ByKey && h.Holder.Session == by.Session:
		return none
	case h.Holds == No:
		return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: f.Lease.Epoch}
	case h.Holds == Unknown:
		return later
	case !by.seesSession(*h.Holder):
		return none
	case h.shown() == "":
		return later
	default:
		return native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: f.tell(h, by), HolderEpoch: h.Epoch}
	}
}
