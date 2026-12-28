package nativeclient

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// reaction is what one answer of the role service asks of the library.
type reaction int

const (
	// nothing: the role goes on as it is.
	nothing reaction = iota
	// repeat: the service named a time to wait, and the same call goes again after it.
	repeat
	// hold: the session holds the role under an epoch.
	hold
	// pend: another process of the session still counts as the holder.
	pend
	// lose: the session does not hold the role.
	lose
	// forbid: the rights do not reach the role.
	forbid
	// claimSoftly: the lease names this process, and the host wants the role.
	claimSoftly
	// claimInTurn: a claim was refused, and the holder that it names is this process.
	claimInTurn
	// giveUp: the lease names this process, and it should not.
	giveUp
	// claimAgain: the role has no lease.
	claimAgain
	// askHolder: somebody else holds the role, and the answer does not say who.
	askHolder
	// settled: a receipt, a refusal or a release is done with.
	settled
	// take: a page of the mailbox came.
	take
)

// verdict is a reaction with what it needs.
type verdict struct {
	do     reaction
	epoch  uint64
	holder *native.RoleLeaseHolder
	wait   time.Duration
}

// standing is what a role was to the session when an answer came.
type standing struct {
	session  string
	instance string
	wanted   bool
	held     bool
	epoch    uint64
	// lost: a call was answered superseded, and the holder is not known yet.
	lost bool
	// forbidden: a call under the present rights was answered not_allowed.
	forbidden bool
}

func waitOf(retryAfterMs uint64) verdict {
	return verdict{do: repeat, wait: time.Duration(min(retryAfterMs, maxWaitMs)) * time.Millisecond}
}

// maxWaitMs is a day: a longer wait than any that the service means.
const maxWaitMs = 24 * 60 * 60 * 1000

func afterClaim(raw []byte, s standing) (verdict, error) {
	a, err := native.DecodeRoleClaimAnswer(raw)
	if err != nil {
		return verdict{}, err
	}
	switch {
	case a.Result == native.RoleClaimResultUnavailable:
		return waitOf(a.RetryAfterMs), nil
	case a.Result == native.RoleClaimResultHeld && !s.wanted:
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
		if concerns {
			return verdict{do: forbid}, nil
		}
		return verdict{}, nil
	case native.LeaseResultNoLease:
		switch {
		case s.held:
			return verdict{do: claimAgain}, nil
		case s.lost:
			return verdict{do: lose}, nil
		}
		return verdict{}, nil
	}
	h := a.Holder
	switch {
	case h == nil || h.Session != s.session:
		if concerns {
			return verdict{do: lose, holder: h}, nil
		}
	case h.ClientInstanceID != s.instance:
		if concerns && s.wanted {
			return verdict{do: pend}, nil
		}
	case s.held && a.HolderEpoch == s.epoch && !h.HandedBack:
	case s.wanted && !s.forbidden:
		return verdict{do: claimSoftly}, nil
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

// afterEnd reads the answer to a receipt or a refusal, and afterRelease that to a release, which
// ends the hold whatever it says but unavailable.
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
	if err == nil && v.do != repeat {
		v = verdict{do: settled}
	}
	return v, err
}

// beforeHardClaim reads who holds a role that the host wants from anybody. nothing says that the claim
// may go, on the condition of epoch where the answer gave one.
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
		if s.held && a.HolderEpoch == s.epoch && !h.HandedBack {
			return verdict{do: hold, epoch: s.epoch}, nil, nil
		}
		return verdict{do: claimSoftly}, nil, nil
	case a.Result == native.LeaseResultLease:
		return verdict{}, &a.HolderEpoch, nil
	}
	return verdict{}, nil, nil
}

// afterBlindClaim reads who holds a role after a claim from anybody that named no epoch and got no
// answer. Another holder may have got the role since, so nothing but a soft claim follows.
func afterBlindClaim(raw []byte, s standing) (verdict, error) {
	s.lost = true
	v, err := afterRead(raw, s)
	if v.do == lose && v.holder == nil {
		v.do = claimSoftly
	}
	return v, err
}
