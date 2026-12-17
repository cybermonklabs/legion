package identity

import (
	"context"
	"time"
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
	// person's row, or the read after a refresh. An answer read before a hold was recorded thus
	// carries an earlier time than any answer read after it.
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
	// TokenStored is a stored refresh token, and Unopenable a stored one that does not open.
	TokenStored, Unopenable bool
	// ConfirmedAge is how long before ReadAt the person was last confirmed.
	ConfirmedAge time.Duration
	// ReadAt is the database's time of the read.
	ReadAt time.Time
}
