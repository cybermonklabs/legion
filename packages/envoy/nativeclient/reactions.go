package nativeclient

import (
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

type verdict struct {
	do     reaction
	named  bool
	own    bool
	epoch  uint64
	holder *native.RoleLeaseHolder
	wait   time.Duration
}

type standing struct {
	session   string
	instance  string
	wanted    bool
	held      bool
	epoch     uint64
	lost      bool
	forbidden bool
	wishes    bool
	ending    bool
}

func (s standing) owns(h *native.RoleLeaseHolder) bool {
	return h != nil && h.Session == s.session && h.ClientInstanceID == s.instance
}

func (s standing) names(do reaction, epoch uint64, h *native.RoleLeaseHolder) verdict {
	v := verdict{do: do, named: true, epoch: epoch}
	if s.owns(h) {
		v.own = !h.HandedBack
	} else {
		v.holder = h
	}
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
	do := lose
	switch {
	case a.Result == native.RoleClaimResultUnavailable:
		return waitOf(a.RetryAfterMs), nil
	case a.Result == native.RoleClaimResultHeld:
		do = hold
		if !s.wanted || s.forbidden {
			do = giveUp
		}
		return verdict{do: do, named: true, own: true, epoch: a.HolderEpoch}, nil
	case a.Reason == native.RoleClaimRefusalNotAllowed:
		if s.wanted {
			return verdict{do: forbid}, nil
		}
		return verdict{}, nil
	case !s.wanted:
		do = nothing
	case s.owns(a.Holder):
		do = claimInTurn
	case a.Holder != nil && a.Holder.Session == s.session:
		do = pend
	}
	return s.names(do, 0, a.Holder), nil
}

func afterRead(raw []byte, s standing) (verdict, error) {
	a, err := native.DecodeRoleLeaseRead(raw)
	if err != nil {
		return verdict{}, err
	}
	switch a.Result {
	case native.LeaseResultUnavailable:
		return waitOf(a.RetryAfterMs), nil
	case native.LeaseResultNotAllowed:
		if s.held || s.lost || s.wishes {
			return verdict{do: forbid}, nil
		}
		return verdict{}, nil
	}
	return s.names(s.afterLease(a), a.HolderEpoch, a.Holder), nil
}

func (s standing) afterLease(a native.RoleLeaseRead) reaction {
	concerns, h := s.held || s.lost, a.Holder
	switch {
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

func beforeHardClaim(raw []byte, s standing) (_ verdict, epoch *uint64, err error) {
	a, err := native.DecodeRoleLeaseRead(raw)
	if err != nil {
		return verdict{}, nil, err
	}
	do := nothing
	switch {
	case a.Result == native.LeaseResultUnavailable:
		return waitOf(a.RetryAfterMs), nil, nil
	case a.Result == native.LeaseResultNotAllowed:
		return verdict{do: forbid}, nil, nil
	case s.owns(a.Holder):
		do = s.afterLease(a)
		if s.wanted && s.held && a.HolderEpoch == s.epoch && !a.Holder.HandedBack {
			do = hold
		}
	case a.Result == native.LeaseResultLease:
		epoch = &a.HolderEpoch
	}
	return s.names(do, a.HolderEpoch, a.Holder), epoch, nil
}

func afterBlindClaim(raw []byte, s standing) (verdict, error) {
	s.lost = true
	v, err := afterRead(raw, s)
	switch {
	case v.do == lose && v.holder == nil:
		v.do = claimSoftly
	case v.do == nothing && s.held:
		v.do = holdAndClaim
	}
	return v, err
}
