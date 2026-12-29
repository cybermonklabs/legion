package rolelease

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ClaimInput is a claim with what the stores say about its role.
type ClaimInput struct {
	Facts
	By     Caller
	Ask    native.RoleClaimRequest
	Public Public
}

// ClaimDecision is the answer of a claim and what has to be written before it is given, in the order of the
// fields. If the write of Next loses, the claim is decided again on a new read.
//
// DropKey says that the key of another session's suspended role has to go. It goes last: after a loss of the
// leases it is the only record of the holder. A session's own claim leaves its key, since the claim can be
// older than a suspend whose owner relies on the key.
type ClaimDecision struct {
	Answer  native.RoleClaimAnswer
	Link    *Link
	Next    *Lease
	DropKey bool
}

const lossWait = 30 * time.Second

// Claim decides one claim. For lossWait after a loss of the leases, a role without a lease goes to nobody:
// the clock may still be behind that of an epoch from before. To the session that a key of a suspended role
// names, the role has no lease: its claim always wins, with an epoch above the key's. A hard claim rests on
// no presence and on no mark. A soft one that rests on something unknown is unavailable.
//
// For a claim of the holder's own session no mark holds the role: it goes by the session's last process alone.
// Whoever sets marks starts a process of an agent only once the last one has ended, so that one is gone while the
// mark stands, and after the mark if it was last seen before the mark's end. With a mark that nobody can read, a
// live one is unknown.
//
// A soft claim wins against a live holder in one case: a process began a new session, and names its last one, of
// the same principal, as the one that it replaces. A process without an id counts as the same one there, as
// the listener counts it.
func Claim(in ClaimInput) ClaimDecision {
	switch in.By.Sees(in.Lease.Role.Project, in.Public) {
	case No:
		return ClaimDecision{Answer: native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}}
	case Unknown:
		return claimLater()
	}
	if in.Lease.None() && in.Now.Sub(in.LeasesLostAt) < lossWait {
		return claimLater()
	}
	held := in.Held()
	own := held.Holds != No && held.Holder.Session == in.By.Session
	if own {
		held.State = in.lastProcess()
	}
	itself := own && held.Holder.Process == in.Ask.ClientInstanceID
	switch {
	case held.Holds == No, own && held.ByKey, itself && !held.Holder.HandedBackAt.IsZero():
		return in.grant()
	case itself:
		return in.keep()
	case in.Ask.Mode == native.RoleClaimModeHard:
		if in.Ask.IfEpoch == nil || *in.Ask.IfEpoch == held.Epoch {
			return in.grant()
		}
		if held.Holds == Unknown {
			return claimLater()
		}
		return in.refuse(held)
	case !own && held.Kept == Yes:
		return in.refuse(held)
	case !own && held.Kept == Unknown, held.Holds == Unknown, held.State == "":
		return claimLater()
	case held.State == native.HolderLive && !in.goesOn(*held.Holder):
		return in.refuse(held)
	}
	return in.grant()
}

// lastProcess is how the holder's process counts for the next one of its session. One that was last seen before both
// times of its mark's end is the one that the mark stopped, and of one seen between them nobody can say that.
func (f Facts) lastProcess() native.HolderState {
	state, seen := f.seenAs(), f.Presence.Seen
	known := f.Presence.Read && !seen.IsZero()
	switch {
	case f.Mark.Stands == Yes, known && seen.Before(f.Mark.EndedAt) && seen.Before(f.Mark.StoredAt):
		return native.HolderGone
	case known && f.returning() && !seen.After(f.Mark.Over()), f.Mark.Stands == Unknown && state == native.HolderLive:
		return ""
	}
	return state
}

func (in ClaimInput) replaces(h *Holder) bool {
	return h != nil && h.Session == in.Ask.PreviousSessionID && h.Session != in.By.Session &&
		h.Principal == in.By.Principal && in.By.Principal != ""
}

func (in ClaimInput) principal() string {
	if h := in.Named(); in.By.Principal == "" && h != nil && h.Session == in.By.Session {
		return h.Principal
	}
	return in.By.Principal
}

func (in ClaimInput) goesOn(h Holder) bool {
	process := in.Ask.ClientInstanceID
	return in.replaces(&h) && (h.Process == process || h.Process == "" || process == "")
}

func claimLater() ClaimDecision {
	return ClaimDecision{Answer: native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: retryAfterMs}}
}

func (in ClaimInput) refuse(held Held) ClaimDecision {
	return ClaimDecision{Answer: native.RoleClaimAnswer{
		Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: in.tell(held, in.By),
	}}
}

func (in ClaimInput) won(epoch uint64) ClaimDecision {
	return ClaimDecision{Answer: native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: epoch}, DropKey: in.Key != nil && in.Key.Session != in.By.Session}
}

func (in ClaimInput) grant() ClaimDecision {
	last := in.Lease.Epoch
	if in.Key != nil {
		last = max(last, in.Key.Epoch)
	}
	next := Lease{Role: in.Lease.Role, Epoch: NextEpoch(last, in.Now), GapAt: in.Lease.GapAt, Holder: &Holder{
		Session: in.By.Session, Process: in.Ask.ClientInstanceID, Principal: in.principal(),
		Context: in.By.Context, Owner: in.By.Owner, Sees: in.By.sight(), ClaimedAt: in.Now,
	}}
	d := in.won(next.Epoch)
	d.Next = &next
	if in.replaces(in.Lease.Holder) {
		d.Link = &Link{Session: in.By.Session, Replaced: in.Lease.Holder.Session, Principal: in.By.Principal, At: in.Now}
	}
	return d
}

func (in ClaimInput) keep() ClaimDecision {
	d := in.won(in.Lease.Epoch)
	h, principal, sight := *in.Lease.Holder, in.principal(), in.By.sight()
	if h.Principal == principal && h.Context == in.By.Context && h.Owner == in.By.Owner && h.Sees.Known == sight.Known && slices.Equal(h.Sees.Projects, sight.Projects) {
		return d
	}
	h.Principal, h.Context, h.Owner, h.Sees = principal, in.By.Context, in.By.Owner, sight
	next := in.Lease
	next.Holder = &h
	d.Next = &next
	return d
}

// ReleaseDecision is the answer of a release and what has to be written before it is given, in the order of
// the fields after it. The key of a suspended role goes before Next is written, the other way round than in a
// claim: a key that outlives the lease would give the role back to a session that released it, once the
// leases are lost.
type ReleaseDecision struct {
	Answer  native.RoleEndAnswer
	DropKey bool
	Next    *Lease
}

// Release decides a release or a hand-back, by the word of mode. Both keep the epoch, so the next
// holder gets a higher one. A hand-back leaves the key of a suspended role, since the holder stays.
func Release(f Facts, by Caller, epoch uint64, mode string) ReleaseDecision {
	switch MayAct(f, by, epoch) {
	case StandingSuperseded:
		return ReleaseDecision{Answer: native.RoleEndAnswer{Result: native.RoleEndResultSuperseded}}
	case StandingClaimAgain:
		return ReleaseDecision{Answer: native.RoleEndAnswer{Result: native.RoleEndResultClaimAgain}}
	case StandingUnknown:
		return ReleaseDecision{Answer: native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: retryAfterMs}}
	}
	done := ReleaseDecision{Answer: native.RoleEndAnswer{Result: native.RoleEndResultDone}}
	next := f.Lease
	switch {
	case mode == native.RoleReleaseModeRelease:
		next.Holder, next.ReleasedAt, next.GoneAt = nil, f.Now, time.Time{}
		done.DropKey = f.Key != nil
	case next.Holder.HandedBackAt.IsZero():
		back := *next.Holder
		back.HandedBackAt = f.Now
		next.Holder = &back
	default:
		return done
	}
	done.Next = &next
	return done
}
