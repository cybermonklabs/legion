package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// PersonMembership is what Dispatch holds to confirm that a person signed in through the sign-in
// issuer may still use it: the issuer's refresh token for them and how long ago their membership
// was last confirmed. A person recorded any other way (the local/test identity header, the local
// dev sign-in, the people migration), or whose sign-in has ended, holds neither: an empty
// RefreshToken and Confirmed false. A stored refresh token that does not open (peoplestore.PgPeopleStore
// keeps it sealed under the signing key) is no RefreshToken either, and Confirmed is false, but
// Unopenable tells it from no token and TokenRead holds it. ConfirmedAge is the confirmation's age
// as the store's clock measures it (the database's now() minus the time it recorded), never a
// server process's clock, so every process judges a confirmation's age alike; it is zero when the
// row records no confirmation, and is the row's own for a token that does not open, from which the
// 24-hour rule measures. Subject is the Google account (`sub`) that last signed in to the address
// with Google for a Workspace domain; empty for an address no such sign-in recorded. Ending a
// sign-in keeps it.
type PersonMembership struct {
	RefreshToken string
	Confirmed    bool
	ConfirmedAge time.Duration
	Subject      string
	// TokenRead is the refresh_token column exactly as the read found it, sealed, "" for none: the
	// value ConfirmSubject and EndSubject compare, so a write after a refresh applies only while the
	// row still holds the token that refresh read.
	TokenRead  string
	Unopenable bool
	// Held is a recorded hold: held_since later than signed_in_at. HeldEarlierSub is the Google
	// account whose access another account's sign-in holds the address for, "" for every other
	// hold.
	Held           bool
	HeldEarlierSub string
	// SignedOut is a sign-out that kept the refresh token for membership checks alone:
	// signed_out_at later than signed_in_at.
	SignedOut    bool
	SignedInAt   time.Time
	HostedDomain string
	// ReadAt is the database's now() of the read every other field rests on, also for a read
	// that found no row (PeopleStore.Membership).
	ReadAt time.Time
}

// ConfirmationClaim records the stamp a membership pass wrote to reserve a
// refresh, and what it replaced in case the pass cannot start that refresh.
type ConfirmationClaim struct {
	Email        string
	TriedAt      time.Time
	PriorTriedAt *time.Time
}

// SignedOutClaim records which sign-out the membership pass is checking and
// both check stamps, so it can release a claim it could not use.
type SignedOutClaim struct {
	Email          string
	SignedOutAt    time.Time
	SignedInAt     time.Time
	CheckedAt      time.Time
	PriorCheckedAt *time.Time
}

// EndMode is what EndSubject does besides ending the address's browser sessions.
type EndMode int

const (
	// EndForget forgets the refresh token and the confirmation.
	EndForget EndMode = iota
	// EndHold does what EndForget does and records a hold, held_since at the database's
	// clock_timestamp(), so the person's personal tokens and broker credentials are refused until
	// they sign in again.
	EndHold
	// EndKeep keeps the refresh token for membership checks and dates the confirmation and the
	// sign-out at the database's clock_timestamp(): Google answered for the account, so the 24-hour
	// rule measures from that answer.
	EndKeep
)

// OutlivingAsk answers whether email has access that outlives the browser: an unrevoked personal
// token, a live broker credential, an exchange entry or a pod account mapping naming it. An error
// means it cannot be asked, which every caller treats as such access. A nil OutlivingAsk asks
// nothing, and its answer is no.
type OutlivingAsk func(ctx context.Context, email string) (bool, error)

// PassOutlivingAsk bounds the personal-token read by the start window and
// starts the broker call only while mayStart is true. Once started, the call
// has its own budget under ctx, not the earlier start window.
type PassOutlivingAsk func(ctx, beforeStart context.Context, email string, mayStart func() bool) (bool, error)

// ErrOutlivingStartWindow means the pass ran out of time before it could get
// a local answer or start the broker's check. An ask already started does not
// return this error.
var ErrOutlivingStartWindow = errors.New("the membership pass's signed-out check start window ended")

// SignInOutlivingAsk uses the transaction that holds the person's row; acquiring
// another connection here can stall all sign-ins on a busy pool.
type SignInOutlivingAsk func(ctx context.Context, tx pgx.Tx, email string) (bool, error)

// PeopleStore persists the people who have signed in to Dispatch, keyed by lowercase email: the
// assignee picker's options, and each sign-in's membership. Every sign-in and confirmation is
// dated by the store's own clock (the database's now()), not by the caller's.
type PeopleStore interface {
	// Record notes that email has signed in, keeping any membership it already holds.
	Record(ctx context.Context, email string) error
	// SignIn records a Cognito sign-in and its verified name claim; an empty name keeps any stored name.
	// The stored subject is neither read nor written. A refresh token stored in plain text is
	// retired first.
	SignIn(ctx context.Context, email, refreshToken, name string) error
	// SignInSubject records a sign-in for a Workspace domain, confirmed now: subject is the Google
	// account's `sub`, and hostedDomain the ID token's `hd`, "" for none. When email already holds
	// another subject, the sign-in ends every session of email (SessionStore.RevokeSessions) before
	// it records subject, so a revoke that fails leaves the old subject for the next sign-in to
	// revoke again. When email already holds a refresh token stored in plain text, the sign-in
	// retires it first. It stores the verified name, keeps the stored name when the subject is
	// unchanged and no name is supplied, and otherwise clears it. It ends a recorded hold and a
	// sign-out, except where another Google account takes the address (or the row holds the hold
	// such a sign-in recorded): it then asks outlives while it holds email's row, and when the answer
	// is yes or the question fails it records a hold for the earlier account in the same
	// transaction, answering held true.
	SignInSubject(ctx context.Context, email, subject, refreshToken, name, hostedDomain string, outlives SignInOutlivingAsk) (held bool, err error)
	// Membership reads email's membership; found is false for a person who never signed in, whose
	// membership is empty but for ReadAt.
	Membership(ctx context.Context, email string) (membership PersonMembership, found bool, err error)
	// Confirm records a refresh that confirmed email's Cognito-pool membership now, with the
	// refresh token to use next.
	Confirm(ctx context.Context, email, refreshToken string) error
	// ConfirmSubject records a refresh that confirmed email's domain-mode membership now, with the
	// refreshed ID token's hostedDomain: the write happens only while the row still records
	// subject and tokenRead (PersonMembership.TokenRead), the Google account and the token the
	// refresh read, so a refresh that began before a later sign-in to the address, of another
	// account or of the same one, cannot overwrite that sign-in's token. wrote reports that it did.
	ConfirmSubject(ctx context.Context, email, subject, tokenRead, refreshToken, hostedDomain string) (wrote bool, err error)
	// EndSubject ends email's domain-mode sign-in only while its row still records subject (an
	// empty subject: records none) and tokenRead (PersonMembership.TokenRead). In one transaction
	// it advances email's session generation and writes what mode says, and ended reports that it
	// did; a row signed in to since is left as it is, so a failed refresh of the old token never
	// ends or holds a later sign-in.
	EndSubject(ctx context.Context, email, subject, tokenRead string, mode EndMode) (ended bool, err error)
	// KeepAfterSignOut marks email signed out at the database's clock, keeping the refresh token
	// and the confirmation for membership checks, and ForgetAfterSignOut forgets both: each writes
	// only while the row's signed_in_at is still signedInAt, the sign-in the sign-out read, so a
	// sign-in that commits meanwhile keeps its token. wrote reports that it did.
	KeepAfterSignOut(ctx context.Context, email string, signedInAt time.Time) (wrote bool, err error)
	ForgetAfterSignOut(ctx context.Context, email string, signedInAt time.Time) (wrote bool, err error)
	// End forgets email's refresh token and confirmation, keeping the person and their subject.
	End(ctx context.Context, email string) error
}
