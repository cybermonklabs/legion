package auth

import (
	"context"
	"time"
)

// PersonMembership is what Dispatch holds to confirm that a person signed in through the sign-in
// issuer may still use it: the issuer's refresh token for them and how long ago their membership
// was last confirmed. A person recorded any other way (the local/test identity header, the local
// dev sign-in, the people migration), whose sign-in has ended, or whose stored refresh token does
// not open (peoplestore.PgPeopleStore keeps it sealed under the signing key), holds neither: an empty
// RefreshToken and Confirmed false. ConfirmedAge is the confirmation's age as the store's clock
// measures it (the database's now() minus the time it recorded), never a server process's clock,
// so every process judges a confirmation's age alike; it is zero when Confirmed is false. Subject
// is the Google account (`sub`) that last signed in to the address with Google for a Workspace
// domain; empty for an address no such sign-in recorded. Ending a sign-in keeps it.
type PersonMembership struct {
	RefreshToken string
	Confirmed    bool
	ConfirmedAge time.Duration
	Subject      string
}

// PeopleStore persists the people who have signed in to Dispatch, keyed by lowercase email: the
// assignee picker's options, and each sign-in's membership. Every sign-in and confirmation is
// dated by the store's own clock (the database's now()), not by the caller's.
type PeopleStore interface {
	Record(ctx context.Context, email string) error
	SignIn(ctx context.Context, email, refreshToken, name string) error
	SignInSubject(ctx context.Context, email, subject, refreshToken, name string) error
	Membership(ctx context.Context, email string) (membership PersonMembership, found bool, err error)
	Confirm(ctx context.Context, email, refreshToken string) error
	ConfirmSubject(ctx context.Context, email, subject, refreshToken string) error
	EndSubject(ctx context.Context, email, subject string) (ended bool, err error)
	End(ctx context.Context, email string) error
}
