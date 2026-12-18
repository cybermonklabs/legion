package identity

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/fold"
)

const (
	// standingWait is how long Standing waits on a refresh before it answers by the 24-hour rule.
	standingWait = 2 * time.Second
	// standingPause is how long, after a refresh of a person in this process ended with Google not
	// reached, Standing starts no new refresh of that person and answers as that refresh did.
	standingPause = 60 * time.Second
	// graceAge is how long after the last confirmation a person whom no refresh confirms since
	// stays not held: the 24-hour rule, and the unopenable rule.
	graceAge = 24 * time.Hour
)

// HoldRule is what holds a person. A refusal of the person's credential says what ends the hold,
// which differs by rule.
type HoldRule int

const (
	// RuleNone holds nobody: the rule of a person who is not held.
	RuleNone HoldRule = iota
	// RuleRecorded is a hold the person's row records (held_since later than signed_in_at), after
	// Google refused to confirm them. Their next sign-in ends it.
	RuleRecorded
	// RuleEarlierAccount is a hold the row records because another Google account signed in to
	// the address while the earlier account's personal tokens, machine logins or broker access
	// still worked (held_earlier_sub). An operator ends that access, then the new account signs in
	// again.
	RuleEarlierAccount
	// RuleGrace holds a person no refresh confirmed in 24 hours. It records nothing, and the next
	// refresh that confirms the person ends it.
	RuleGrace
	// RuleUnopenable holds a person whose stored refresh token does not open, from 24 hours after
	// their last confirmation: no refresh can confirm them, so only a sign-in ends it.
	RuleUnopenable
)

// Standing is whether a person is held.
type Standing struct {
	Held bool
	// Rule is what holds the person, and RuleNone where Held is false.
	Rule HoldRule
	// AsOf is the database's time of the read the answer rests on: the first read of the
	// person's row, which a person with no row is answered too, or the read after a refresh. An
	// answer read before a hold was recorded thus carries an earlier time than any answer read
	// after it.
	AsOf time.Time
}

// StandingReader answers whether the person email names is held. An error is no answer, which
// a credential's check never takes for not held.
type StandingReader interface {
	Standing(ctx context.Context, email string) (Standing, error)
}

// RowFacts are what a credential's check reads of its person's row in the statement it already
// runs, so it can answer without a second read where no refresh is needed.
type RowFacts struct {
	// Held is a recorded hold, and EarlierAccount a recorded hold of an account another account's
	// sign-in replaced (RuleEarlierAccount).
	Held, EarlierAccount bool
	// TokenStored is a stored refresh token. Unopenable is a stored one that does not open, on a
	// row that records a Google account, and answers by the unopenable rule; a check that cannot
	// open the token leaves it false, and the token's confirmation, or Standing, answers.
	TokenStored, Unopenable bool
	// ConfirmedAge is how long before ReadAt the person was last confirmed.
	ConfirmedAge time.Duration
	// ReadAt is the database's time of the read.
	ReadAt time.Time
}

// DecideFromRow answers whether a person is held from the facts a credential's check read of their
// row, under a rule that holds people when holds is true (SignInRule.Holds), taking Standing's
// first steps: under a rule that holds nobody, nobody is held; a recorded hold holds; a stored
// token that does not open answers by the unopenable rule; no stored token holds nobody; and a
// confirmation younger than MembershipMaxAge holds nobody. decided is false where only a refresh
// can answer, which Standing makes. The answer's AsOf is f.ReadAt.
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

// Holds is whether m's sign-in rule holds people (SignInRule.Holds). A credential's check that
// reads its person's row in a statement of its own decides from it under this (DecideFromRow), as
// Standing's first step does.
func (m *Membership) Holds() bool {
	return m.Rule != nil && m.Rule.Holds()
}

// Standing answers whether email is held (StandingReader). It reads email as model.CanonicalLogin
// spells it, as people.email holds it, reading the row and the database's time in one statement,
// and answers from that row where it can (DecideFromRow). Otherwise, within standingPause after a
// refresh of the person in this process ended with Google not reached, and while a refresh of the
// person in this process has run longer than standingWait, it starts no refresh and answers by the
// 24-hour rule. Otherwise it starts, or joins, the person's refresh (the flight Confirm shares)
// and waits for it at most standingWait from its own call, leaving the refresh to run on to its own
// bound. A refresh that confirmed the person or ended their sign-in answers the recorded hold of
// the row read again, since another process can record a hold while this refresh's guarded write
// misses. Google not reached and the wait running out answer the 24-hour rule, except on a row
// that records no Google account, whose refresh only forgets its token: that row answers its
// recorded hold, since it holds nobody however its forget goes. Any other failure is returned
// while the last confirmation is younger than graceAge, and answers the same way after.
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
		if !m.Rule.CanRefresh(membership.Subject) {
			return recordedHold(facts)
		}
		return graceRule(facts, RuleGrace)
	}
	if at, paused := m.paused.Load(email); paused && time.Since(at.(time.Time)) < standingPause {
		return lapsed(), nil
	}
	if at, running := m.started.Load(email); running && time.Since(at.(time.Time)) > standingWait {
		return lapsed(), nil
	}
	flight := m.flight(ctx, email)
	wait := time.NewTimer(standingWait - time.Since(called))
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

// rowFacts are the facts of a membership read under rule. A token that does not open counts as
// such only on a row that records a Google account (SignInRule.CanRefresh): on any other row no
// refresh could check it, so it holds nobody, as no token does.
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

// recordedHold is f's recorded hold: held by the earlier account's access when another account's
// sign-in recorded it, held by Google's refusal otherwise, and not held without one.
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

// graceRule is rule, the 24-hour rule or the unopenable rule, on f: held once f's last
// confirmation is graceAge old, and not held before.
func graceRule(f RowFacts, rule HoldRule) Standing {
	if f.ConfirmedAge >= graceAge {
		return Standing{Held: true, Rule: rule, AsOf: f.ReadAt}
	}
	return Standing{AsOf: f.ReadAt}
}
