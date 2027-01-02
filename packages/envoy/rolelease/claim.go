package rolelease

import (
	"crypto/sha256"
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
type ClaimDecision struct {
	Answer native.RoleClaimAnswer
	Link   *Link
	Next   *Lease
}

const lossWait = 30 * time.Second

// Claim decides one claim. For lossWait after a loss of the leases, a role without a lease goes to nobody: the
// clock may still be behind that of an epoch from before. A hard claim rests on no presence. A soft one that
// rests on something unknown is unavailable. It wins against a live holder in one case: a process began a new
// session, and names its last one, of the same principal, as the one that it replaces. A process without an id
// counts as the same one there, as the listener counts it. The next process of the holder's own session goes by
// the last one's presence alone, and does not wait for the first heartbeat of a claim.
//
// A Limited session hears of no holder but itself, so a refusal could not tell it that the holder has handed the
// role back. Its claim is unavailable then, and wins once the role is free.
//
// A claim that a listener of some projects passed on writes no link, since the service cannot know
// whether the sessions that it names belong to one of those projects. Its principal in the lease is a digest
// of the caller's and of those projects, so no later claim on another way counts the two as one person.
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
	own := held.Holds && held.Holder.Session == in.By.Session
	if own {
		held.State = in.seenAs()
	}
	itself := own && held.Holder.Process == in.Ask.ClientInstanceID
	switch {
	case !held.Holds, itself && !held.Holder.HandedBackAt.IsZero():
		return in.grant()
	case itself:
		return in.keep()
	case in.Ask.Mode == native.RoleClaimModeHard:
		if in.Ask.IfEpoch == nil || *in.Ask.IfEpoch == held.Epoch {
			return in.grant()
		}
		return in.refuse(held)
	case held.State == "":
		return claimLater()
	case held.State == native.HolderLive && !in.goesOn(*held.Holder):
		return in.refuse(held)
	}
	return in.grant()
}

func (in ClaimInput) replaces(h *Holder) bool {
	return h != nil && h.Session == in.Ask.PreviousSessionID && h.Session != in.By.Session &&
		in.By.Principal != "" && h.Principal == in.principal()
}

// principal is the caller's, or behind a listener of some projects a digest of it and those projects. A claim
// that names nobody leaves the one that its session had for the role.
func (in ClaimInput) principal() string {
	if in.By.Principal == "" {
		if h := in.Lease.Holder; h != nil && h.Session == in.By.Session {
			return h.Principal
		}
		return ""
	}
	if !in.By.Ceiling.Known {
		return in.By.Principal
	}
	return digestOf(sha256.New(), append([]string{"envoy-role-claimant-v1", in.By.Principal}, in.By.Ceiling.Projects...)...)
}

func (in ClaimInput) goesOn(h Holder) bool {
	process := in.Ask.ClientInstanceID
	return in.replaces(&h) && (h.Process == process || h.Process == "" || process == "")
}

func claimLater() ClaimDecision {
	return ClaimDecision{Answer: native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: retryAfterMs}}
}

func (in ClaimInput) refuse(held Held) ClaimDecision {
	holder := in.tell(held, in.By, in.Public)
	if in.By.Limited && holder == nil && !held.Holder.HandedBackAt.IsZero() {
		return claimLater()
	}
	return ClaimDecision{Answer: native.RoleClaimAnswer{
		Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: holder,
	}}
}

func (in ClaimInput) won(epoch uint64) ClaimDecision {
	return ClaimDecision{Answer: native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: epoch}}
}

func (in ClaimInput) grant() ClaimDecision {
	next := Lease{Role: in.Lease.Role, Epoch: NextEpoch(in.Lease.Epoch, in.Now), GapAt: in.Lease.GapAt, Holder: &Holder{
		Session: in.By.Session, Process: in.Ask.ClientInstanceID, Principal: in.principal(),
		Context: in.By.Context, Sees: in.By.sight(), ClaimedAt: in.Now,
	}}
	d := in.won(next.Epoch)
	d.Next = &next
	if !in.By.Ceiling.Known && in.replaces(in.Lease.Holder) {
		d.Link = &Link{Session: in.By.Session, Replaced: in.Lease.Holder.Session, Principal: in.By.Principal, At: in.Now}
	}
	return d
}

func (in ClaimInput) keep() ClaimDecision {
	d := in.won(in.Lease.Epoch)
	h, principal, sight := *in.Lease.Holder, in.principal(), in.By.sight()
	if h.Principal == principal && h.Context == in.By.Context && h.Sees.Known == sight.Known && h.Sees.Limited == sight.Limited &&
		slices.Equal(h.Sees.Projects, sight.Projects) {
		return d
	}
	h.Principal, h.Context, h.Sees = principal, in.By.Context, sight
	next := in.Lease
	next.Holder = &h
	d.Next = &next
	return d
}

// ReleaseDecision is the answer of a release and the lease that has to be written before it is given.
type ReleaseDecision struct {
	Answer native.RoleEndAnswer
	Next   *Lease
}

// Release decides a release or a hand-back, by the word of mode. Both keep the epoch, so the next
// holder gets a higher one.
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
