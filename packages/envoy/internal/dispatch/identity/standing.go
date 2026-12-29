package identity

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/fold"
)

const (
	standingWait  = 2 * time.Second
	standingPause = 60 * time.Second
	graceAge      = 24 * time.Hour
)

type HoldRule int

const (
	RuleNone HoldRule = iota
	RuleRecorded
	RuleEarlierAccount
	RuleGrace
	RuleUnopenable
)

type Standing struct {
	Held bool
	Rule HoldRule
	AsOf time.Time
}

type StandingReader interface {
	Standing(ctx context.Context, email string) (Standing, error)
}

type RowFacts struct {
	Held, EarlierAccount    bool
	TokenStored, Unopenable bool
	ConfirmedAge            time.Duration
	ReadAt                  time.Time
}

func DecideFromRow(holds bool, f RowFacts) (answer Standing, decided bool) {
	answer = Standing{AsOf: f.ReadAt}
	switch {
	case !holds:
		return answer, true
	case f.Held:
		return recordedHold(f), true
	case f.Unopenable:
		return graceRule(f, RuleUnopenable), true
	case !f.TokenStored, f.ConfirmedAge < MembershipMaxAge:
		return answer, true
	default:
		return answer, false
	}
}

func DecideFromRowWithoutRefresh(f RowFacts, canRefresh bool) Standing {
	if answer, decided := DecideFromRow(true, f); decided {
		return answer
	}
	return lapsedStanding(f, canRefresh)
}

func (m *Membership) Holds() bool {
	return m.Rule != nil && m.Rule.Holds()
}

func (m *Membership) Standing(ctx context.Context, email string) (Standing, error) {
	called := time.Now()
	email = fold.Login(email)
	membership, _, err := m.People.Membership(ctx, email)
	if err != nil {
		return Standing{}, err
	}
	facts := rowFacts(membership, m.Rule)
	if answer, decided := DecideFromRow(m.Rule.Holds(), facts); decided {
		return answer, nil
	}
	lapsed := func() Standing {
		return lapsedStanding(facts, m.Rule.CanRefresh(membership.Subject))
	}
	if at, paused := m.paused.Load(email); paused && time.Since(at.(time.Time)) < m.TimingScale.Duration(standingPause) {
		return lapsed(), nil
	}
	waitLimit := m.TimingScale.Duration(standingWait)
	if at, running := m.started.Load(email); running && time.Since(at.(time.Time)) > waitLimit {
		return lapsed(), nil
	}
	flight := m.flight(ctx, email)
	wait := time.NewTimer(waitLimit - time.Since(called))
	defer wait.Stop()
	select {
	case result := <-flight:
		switch {
		case result.Err == nil, errors.Is(result.Err, ErrNoIdentity):
			reread, _, err := m.People.Membership(ctx, email)
			if err != nil {
				return Standing{}, err
			}
			return recordedHold(rowFacts(reread, m.Rule)), nil
		case errors.Is(result.Err, ErrSignInUnavailable), facts.ConfirmedAge >= graceAge:
			return lapsed(), nil
		default:
			return Standing{}, result.Err
		}
	case <-wait.C:
		return lapsed(), nil
	case <-ctx.Done():
		return Standing{}, context.Cause(ctx)
	}
}

func rowFacts(membership auth.PersonMembership, rule SignInRule) RowFacts {
	return RowFacts{
		Held:           membership.Held,
		EarlierAccount: membership.HeldEarlierSub != "",
		TokenStored:    membership.RefreshToken != "",
		Unopenable:     membership.Unopenable && rule.CanRefresh(membership.Subject),
		ConfirmedAge:   membership.ConfirmedAge,
		ReadAt:         membership.ReadAt,
	}
}

func recordedHold(f RowFacts) Standing {
	switch {
	case f.Held && f.EarlierAccount:
		return Standing{Held: true, Rule: RuleEarlierAccount, AsOf: f.ReadAt}
	case f.Held:
		return Standing{Held: true, Rule: RuleRecorded, AsOf: f.ReadAt}
	default:
		return Standing{AsOf: f.ReadAt}
	}
}

func lapsedStanding(f RowFacts, canRefresh bool) Standing {
	if !canRefresh {
		return recordedHold(f)
	}
	return graceRule(f, RuleGrace)
}

func graceRule(f RowFacts, rule HoldRule) Standing {
	if f.ConfirmedAge >= graceAge {
		return Standing{Held: true, Rule: rule, AsOf: f.ReadAt}
	}
	return Standing{AsOf: f.ReadAt}
}
