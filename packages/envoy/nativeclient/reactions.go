package nativeclient

import (
	"cmp"
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type reaction int

const (
	nothing reaction = iota
	repeat
	hold
	holdAndClaim
	pend
	lose
	forbid
	claimSoftly
	claimInTurn
	giveUp
	claimAgain
	askHolder
	settled
	take
)

// verdict is what an answer asks of the library, and what it says of the lease: named, that it speaks of it at
// all, and own, that this process has it. overtaken and doubted are of what is known (learns).
type verdict struct {
	do        reaction
	named     bool
	own       bool
	epoch     uint64
	holder    *native.RoleLeaseHolder
	overtaken bool
	doubted   bool
	wait      time.Duration
}

type standing struct {
	session   string
	instance  string
	wanted    bool
	held      bool
	epoch     uint64
	known     uint64
	knew      uint64
	lost      bool
	forbidden bool
	wishes    bool
	ending    bool
}

func (s standing) owns(h *native.RoleLeaseHolder) bool {
	return h != nil && h.Session == s.session && h.ClientInstanceID == s.instance
}

func (s standing) names(v verdict, a native.RoleLeaseRead) verdict {
	v.named = a.Result == native.LeaseResultLease || a.Result == native.LeaseResultNoLease
	v.epoch, v.holder, v.own = a.HolderEpoch, a.Holder, s.owns(a.Holder)
	return v
}

func waitOf(retryAfterMs uint64) verdict {
	return verdict{do: repeat, wait: time.Duration(min(retryAfterMs, maxWaitMs)) * time.Millisecond}
}

const maxWaitMs = 24 * 60 * 60 * 1000

func namedWait(wait time.Duration, spread func(time.Duration) time.Duration) time.Duration {
	return min(maxWaitMs*time.Millisecond, spread(wait))
}

func afterClaim(raw []byte, s standing) (verdict, error) {
	a, err := native.DecodeRoleClaimAnswer(raw)
	if err != nil {
		return verdict{}, err
	}
	held := a.Result == native.RoleClaimResultHeld
	v := verdict{
		named: held || a.Reason == native.RoleClaimRefusalHeldByOther, own: held || s.owns(a.Holder),
		epoch: a.HolderEpoch, holder: a.Holder,
	}
	switch {
	case a.Result == native.RoleClaimResultUnavailable:
		return waitOf(a.RetryAfterMs), nil
	case held && (!s.wanted || s.forbidden):
		v.do = giveUp
	case held:
		v.do = hold
	case !s.wanted:
	case a.Reason == native.RoleClaimRefusalNotAllowed:
		v.do = forbid
	case v.own:
		v.do = claimInTurn
	case a.Holder != nil && a.Holder.Session == s.session:
		v.do = pend
	default:
		v.do = lose
	}
	return v, nil
}

func afterRead(raw []byte, s standing) (verdict, error) {
	a, err := native.DecodeRoleLeaseRead(raw)
	if err != nil {
		return verdict{}, err
	}
	if a.Result == native.LeaseResultUnavailable {
		return waitOf(a.RetryAfterMs), nil
	}
	return s.names(verdict{do: s.afterLease(a)}, a), nil
}

func (s standing) afterLease(a native.RoleLeaseRead) reaction {
	concerns, h := s.held || s.lost, a.Holder
	switch {
	case a.Result == native.LeaseResultNotAllowed:
		if concerns || s.wishes {
			return forbid
		}
	case cmp.Or(a.HolderEpoch, s.knew) < s.known:
	case a.Result == native.LeaseResultNoLease:
		switch {
		case s.held:
			return claimAgain
		case s.lost:
			return lose
		}
	case s.ending && h == nil:
	case h == nil || h.Session != s.session:
		if concerns || !s.wanted || s.ending {
			return lose
		}
	case h.ClientInstanceID != s.instance:
		if !s.wanted || s.ending {
			return lose
		}
		if concerns {
			return pend
		}
	case s.ending && h.HandedBack:
	case s.ending && s.wanted:
		return hold
	case s.held && s.wanted && a.HolderEpoch == s.epoch && !h.HandedBack:
	case s.wanted && !s.forbidden && h.HandedBack:
		return claimSoftly
	case s.wanted && !s.forbidden:
		return holdAndClaim
	case !h.HandedBack:
		return giveUp
	}
	return nothing
}

var errPageStands = errors.New("nativeclient: a page says that more follows and goes no further")

func afterCatchup(raw []byte, after uint64) (verdict, native.RoleCatchupAnswer, error) {
	a, err := native.DecodeRoleCatchupAnswer(raw)
	if err != nil {
		return verdict{}, a, err
	}
	if a.More && a.Next <= after {
		return verdict{}, a, errPageStands
	}
	switch a.Result {
	case native.RoleCatchupResultPage:
		return verdict{do: take}, a, nil
	case native.RoleCatchupResultClaimAgain:
		return verdict{do: claimAgain}, a, nil
	case native.RoleCatchupResultSuperseded:
		return verdict{do: askHolder}, a, nil
	case native.RoleCatchupResultNotAllowed:
		return verdict{do: forbid}, a, nil
	}
	return waitOf(a.RetryAfterMs), a, nil
}

func afterEnd(raw []byte) (verdict, error) {
	a, err := native.DecodeRoleEndAnswer(raw)
	if err != nil {
		return verdict{}, err
	}
	switch a.Result {
	case native.RoleEndResultDone:
		return verdict{do: settled}, nil
	case native.RoleEndResultClaimAgain:
		return verdict{do: claimAgain}, nil
	case native.RoleEndResultSuperseded:
		return verdict{do: askHolder}, nil
	}
	return waitOf(a.RetryAfterMs), nil
}

func afterRelease(raw []byte) (verdict, error) {
	v, err := afterEnd(raw)
	if v.do == askHolder {
		v.do = claimAgain
	}
	return v, err
}

func beforeHardClaim(raw []byte, s standing) (v verdict, epoch *uint64, err error) {
	a, err := native.DecodeRoleLeaseRead(raw)
	if err != nil {
		return verdict{}, nil, err
	}
	switch {
	case a.Result == native.LeaseResultUnavailable:
		return waitOf(a.RetryAfterMs), nil, nil
	case a.Result == native.LeaseResultNotAllowed:
		v.do = forbid
	case s.owns(a.Holder):
		v.do = s.afterLease(a)
		if s.wanted && s.held && a.HolderEpoch == s.epoch && !a.Holder.HandedBack {
			v.do = hold
		}
	case a.Result == native.LeaseResultLease:
		epoch = &a.HolderEpoch
	}
	return s.names(v, a), epoch, nil
}

func afterBlindClaim(raw []byte, s standing) (verdict, error) {
	s.lost = true
	v, err := afterRead(raw, s)
	switch {
	case v.do == lose && v.holder == nil:
		v.do = claimSoftly
	case v.do == nothing && s.held:
		v = verdict{do: holdAndClaim, epoch: s.epoch}
	}
	return v, err
}
