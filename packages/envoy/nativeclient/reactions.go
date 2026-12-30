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
	newer     bool
	lost      bool
	forbidden bool
	wishes    bool
	ending    bool
}

func waitOf(retryAfterMs uint64) verdict {
	return verdict{do: repeat, wait: time.Duration(min(retryAfterMs, maxWaitMs)) * time.Millisecond}
}

const maxWaitMs = 24 * 60 * 60 * 1000

func namedWait(wait time.Duration, spread func(time.Duration) time.Duration) time.Duration {
	return min(maxWaitMs*time.Millisecond, max(wait, spread(wait)))
}

func afterClaim(raw []byte, s standing) (verdict, error) {
	a, err := native.DecodeRoleClaimAnswer(raw)
	if err != nil {
		return verdict{}, err
	}
	switch {
	case a.Result == native.RoleClaimResultUnavailable:
		return waitOf(a.RetryAfterMs), nil
	case a.Result == native.RoleClaimResultHeld && (!s.wanted || s.forbidden):
		return verdict{do: giveUp, epoch: a.HolderEpoch}, nil
	case a.Result == native.RoleClaimResultHeld:
		return verdict{do: hold, epoch: a.HolderEpoch}, nil
	case !s.wanted:
		return verdict{}, nil
	case a.Reason == native.RoleClaimRefusalNotAllowed:
		return verdict{do: forbid}, nil
	case a.Holder != nil && a.Holder.Session == s.session && a.Holder.ClientInstanceID != s.instance:
		return verdict{do: pend}, nil
	case a.Holder != nil && a.Holder.Session == s.session:
		return verdict{do: claimInTurn}, nil
	}
	return verdict{do: lose, holder: a.Holder}, nil
}

func afterRead(raw []byte, s standing) (verdict, error) {
	a, err := native.DecodeRoleLeaseRead(raw)
	if err != nil {
		return verdict{}, err
	}
	concerns := s.held || s.lost
	switch a.Result {
	case native.LeaseResultUnavailable:
		return waitOf(a.RetryAfterMs), nil
	case native.LeaseResultNotAllowed:
		if concerns || s.wishes {
			return verdict{do: forbid}, nil
		}
		return verdict{}, nil
	case native.LeaseResultNoLease:
		switch {
		case s.newer:
		case s.held:
			return verdict{do: claimAgain}, nil
		case s.lost:
			return verdict{do: lose}, nil
		}
		return verdict{}, nil
	}
	h := a.Holder
	switch {
	case a.HolderEpoch < s.epoch:
	case s.ending && h == nil:
		if a.HolderEpoch > s.epoch {
			return verdict{do: claimAgain}, nil
		}
	case h == nil || h.Session != s.session:
		if concerns || !s.wanted || s.ending {
			return verdict{do: lose, holder: h}, nil
		}
	case h.ClientInstanceID != s.instance:
		if !s.wanted || s.ending {
			return verdict{do: lose, holder: h}, nil
		}
		if concerns {
			return verdict{do: pend}, nil
		}
	case s.ending && h.HandedBack:
	case s.ending && s.wanted:
		return verdict{do: hold, epoch: a.HolderEpoch}, nil
	case s.held && s.wanted && a.HolderEpoch == s.epoch && !h.HandedBack:
	case s.wanted && !s.forbidden && h.HandedBack:
		return verdict{do: claimSoftly, epoch: a.HolderEpoch}, nil
	case s.wanted && !s.forbidden:
		return verdict{do: holdAndClaim, epoch: a.HolderEpoch}, nil
	case !h.HandedBack:
		return verdict{do: giveUp, epoch: a.HolderEpoch}, nil
	}
	return verdict{}, nil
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
	switch h := a.Holder; {
	case a.Result == native.LeaseResultUnavailable:
		return waitOf(a.RetryAfterMs), nil, nil
	case a.Result == native.LeaseResultNotAllowed:
		return verdict{do: forbid}, nil, nil
	case h != nil && h.Session == s.session && h.ClientInstanceID == s.instance:
		if s.wanted && s.held && a.HolderEpoch == s.epoch && !h.HandedBack {
			return verdict{do: hold, epoch: s.epoch}, nil, nil
		}
		v, err = afterRead(raw, s)
		return v, nil, err
	case a.Result == native.LeaseResultLease:
		return verdict{}, &a.HolderEpoch, nil
	}
	return verdict{}, nil, nil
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
