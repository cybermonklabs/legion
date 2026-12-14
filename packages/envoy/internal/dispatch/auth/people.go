package auth

import (
	"context"
	"time"
)

// PersonMembership is what Dispatch holds to confirm that a person signed in through the sign-in
// issuer may still use it: the issuer's refresh token for them and how long ago their membership
// was last confirmed. A person recorded any other way (the local/test identity header, the local
// dev sign-in, the people migration), whose sign-in has ended, or whose stored refresh token does
// not open (store.PgPeopleStore keeps it sealed under the signing key), holds neither: an empty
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

// SessionMembership is what one read answers of a login's session and of the person it names
// (SessionMembershipReader): the session's generation (SessionStore.CurrentSessionGeneration) and
// the person's membership (PeopleStore.Membership). SessionFound is false where no session row holds
// the login, which is not a session at generation zero, and the rest is then zero. MembershipFound
// is false where the login names no person, which is not a person whose membership holds no
// confirmation.
type SessionMembership struct {
	Generation      int64
	SessionFound    bool
	Membership      PersonMembership
	MembershipFound bool
}

// SessionMembershipReader reads a login's session and the membership of the person it names in one
// statement, so a cookie's request makes one round trip to the database for both;
// store.PgPeopleStore is the one Dispatch uses. It writes nothing and judges nothing: its caller
// (identity.CookieIdentity) judges both on every request and keeps neither.
type SessionMembershipReader interface {
	SessionMembership(ctx context.Context, login string) (SessionMembership, error)
}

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
	// account's `sub`. When email already holds another subject, the sign-in ends every session
	// of email (SessionStore.RevokeSessions) before it records subject, so a revoke that fails
	// leaves the old subject for the next sign-in to revoke again. When email already holds a
	// refresh token stored in plain text, the sign-in retires it first. It stores the verified name,
	// keeps the stored name when the subject is unchanged and no name is supplied, and otherwise clears it.
	SignInSubject(ctx context.Context, email, subject, refreshToken, name string) error
	// Membership reads email's membership; found is false for a person who never signed in.
	Membership(ctx context.Context, email string) (membership PersonMembership, found bool, err error)
	// Confirm records a refresh that confirmed email's Cognito-pool membership now, with the
	// refresh token to use next.
	Confirm(ctx context.Context, email, refreshToken string) error
	// ConfirmSubject records a refresh that confirmed email's domain-mode membership now: the
	// write happens only while the row still records subject, the Google account the refresh
	// read, so a refresh that began before another account signed in to the address cannot
	// overwrite the new holder's token.
	ConfirmSubject(ctx context.Context, email, subject, refreshToken string) error
	// EndSubject ends email's domain-mode sign-in only while its row still records subject (an
	// empty subject: records none). In one transaction it advances email's session generation and
	// forgets the refresh token and confirmation, and ended reports that it did; a row another
	// Google account has signed in to since is left as it is, so a failed refresh of the old
	// account never ends the new account's sessions.
	EndSubject(ctx context.Context, email, subject string) (ended bool, err error)
	// End forgets email's refresh token and confirmation, keeping the person and their subject.
	End(ctx context.Context, email string) error
}
