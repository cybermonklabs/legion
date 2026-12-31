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

// Claim decides one claim. To the session that a key of a suspended role names, the role has no lease:
// its claim always wins, with an epoch above the key's. A hard claim rests on no presence and on no
// mark. A soft one that rests on something unknown is unavailable. It wins against a live holder in one
// case: a process began a new session, and names its last one, of the same principal, as the one that
// it replaces. A process without an id counts as the same one there, as the listener counts it.
//
// A claim that a listener of some projects passed on writes no link, since the service cannot know
// whether the sessions that it names belong to one of those projects. Its principal in the lease is a digest
// of the caller's and of those projects, so no later claim on another way counts the two as one person.
func Claim(in ClaimInput) ClaimDecision {
	switch in.By.MayHold(in.Lease.Role.Project, in.Public) {
	case No:
		return ClaimDecision{Answer: native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}}
	case Unknown:
		return claimLater()
	}
	held := in.Held()
	own := held.Holds != No && held.Holder.Session == in.By.Session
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

func (in ClaimInput) replaces(h *Holder) bool {
	return h != nil && h.Session == in.Ask.PreviousSessionID && h.Session != in.By.Session &&
		in.By.Principal != "" && h.Principal == in.principal()
}

// principal is the caller's, or behind a listener of some projects a digest of it and those projects. A claim
// that names nobody leaves the one that its session had for the role.
func (in ClaimInput) principal() string {
	if in.By.Principal == "" {
		if h := in.Named(); h != nil && h.Session == in.By.Session {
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
	return ClaimDecision{Answer: native.RoleClaimAnswer{
		Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: in.tell(held, in.By, in.Public),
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
	if !in.By.Ceiling.Known && in.replaces(in.Lease.Holder) {
		d.Link = &Link{Session: in.By.Session, Replaced: in.Lease.Holder.Session, Principal: in.By.Principal, At: in.Now}
	}
	return d
}

func (in ClaimInput) keep() ClaimDecision {
	d := in.won(in.Lease.Epoch)
	h, principal, sight := *in.Lease.Holder, in.principal(), in.By.sight()
	if h.Principal == principal && h.Context == in.By.Context && h.Owner == in.By.Owner &&
		h.Sees.Known == sight.Known && h.Sees.Limited == sight.Limited && slices.Equal(h.Sees.Projects, sight.Projects) {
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
